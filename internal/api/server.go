package api

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
	"github.com/gorilla/websocket"
	"gopkg.in/yaml.v3"
)

const maxBodyBytes = 1 << 20 // 1 MiB — reject larger request bodies

type Server struct {
	shared         bool
	sso            *ssoClient
	vault          *secrets.Vault
	triggerKeys    WorkflowTriggerKeys
	executor       *executor.Executor
	store          store.Store
	eb             *events.EventBus
	allowedOrigin  string // CORS origin, "*" by default
	sessionKey     []byte
	composeEditing bool
	apiKey         string // optional — empty means no auth
	storageMode    string // "memory" or "postgres"

	connOAuthMu     sync.Mutex
	connOAuthStates map[string]pendingConnectorOAuth

	ctx    context.Context
	cancel context.CancelFunc

	memberSockets map[*websocket.Conn]string
	socketMu      sync.Mutex
	socketCount   int
	socketsDone   chan struct{}

	modelPricing map[string]observer.ModelRate
}

func NewServer(e *executor.Executor, s store.Store, eb *events.EventBus, storageMode string) *Server {
	origin := os.Getenv("ALLOWED_ORIGIN")
	if origin == "" {
		origin = "*"
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv := &Server{
		executor:       e,
		store:          s,
		eb:             eb,
		allowedOrigin:  origin,
		apiKey:         os.Getenv("API_KEY"),
		sessionKey:     []byte(rand.Text()),
		composeEditing: os.Getenv("ENABLE_COMPOSE_EDITING") == "true" && os.Getenv("API_KEY") != "",
		storageMode:    storageMode,
		ctx:            ctx,
		cancel:         cancel,
	}

	rates, err := observer.ParseModelPricing(os.Getenv("MODEL_PRICING_JSON"))
	if err != nil {
		slog.Warn("invalid MODEL_PRICING_JSON; execution cost estimates are unavailable", "error", err)
	} else {
		srv.modelPricing = rates
		if e != nil {
			e.SetModelPricing(rates)
		}
	}

	return srv
}

func (s *Server) Context() context.Context { return s.ctx }

// BeginShutdown stops admission and cancels requests, sockets and runs.
func (s *Server) BeginShutdown() {
	s.executor.StopAdmission()
	s.socketMu.Lock()
	defer s.socketMu.Unlock()
	if s.ctx.Err() == nil {
		s.cancel()
	}
}

func (s *Server) Shutdown(ctx context.Context) error {
	s.BeginShutdown()
	runErr := s.executor.Wait(ctx)
	s.socketMu.Lock()
	done := s.socketsDone
	s.socketMu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return errors.Join(runErr, ctx.Err())
		}
	}
	return runErr
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	// Health (unauthenticated — used by load-balancer probes)
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("GET /api/v1/ready", s.handleReady)
	mux.HandleFunc("GET /api/v1/session", s.handleGetSession)
	mux.HandleFunc("POST /api/v1/session", s.handleCreateSession)
	mux.HandleFunc("DELETE /api/v1/session", s.handleDeleteSession)

	if s.sso != nil {
		mux.HandleFunc("GET /api/v1/sso/start", s.startSSO)
		mux.HandleFunc("GET /api/v1/sso/callback", s.finishSSO)
	}
	if s.apiKey != "" {
		mux.HandleFunc("GET /api/v1/members", s.handleMembers)
		mux.HandleFunc("POST /api/v1/members", s.handleMembers)
		mux.HandleFunc("PUT /api/v1/members/{id}", s.handleMembers)
		mux.HandleFunc("DELETE /api/v1/members/{id}", s.handleMembers)
	}
	if s.vault != nil {
		mux.HandleFunc("PUT /api/v1/credentials/{id}", s.handleCredential)
		mux.HandleFunc("DELETE /api/v1/credentials/{id}", s.handleCredential)
	}
	// Meta
	mux.HandleFunc("GET /api/v1/meta/providers", s.handleListProviders)
	mux.HandleFunc("GET /api/v1/models/connections", s.handleModelConnections)
	mux.HandleFunc("GET /api/v1/models/connections/{id}", s.handleModelConnections)
	mux.HandleFunc("PUT /api/v1/models/connections/{id}", s.handleModelConnections)
	mux.HandleFunc("DELETE /api/v1/models/connections/{id}", s.handleModelConnections)
	mux.HandleFunc("POST /api/v1/models/connections/{id}/verify", s.handleVerifyModelConnection)
	mux.HandleFunc("POST /api/v1/models/route", s.handleRouteModel)

	// Config
	if s.composeEditing {
		mux.HandleFunc("GET /api/v1/config/compose", s.handleGetCompose)
		mux.HandleFunc("PUT /api/v1/config/compose", s.handleUpdateCompose)
	}

	// Workflows
	mux.HandleFunc("GET /api/v1/workflows", s.handleListWorkflows)
	mux.HandleFunc("POST /api/v1/workflows", s.handleCreateWorkflow)
	mux.HandleFunc("POST /api/v1/workflows/validate", s.handleValidateWorkflow)
	mux.HandleFunc("GET /api/v1/workflows/{id}", s.handleGetWorkflow)
	mux.HandleFunc("GET /api/v1/workflows/{id}/plan", s.handleGetWorkflowPlan)
	mux.HandleFunc("GET /api/v1/workflows/{id}/events", s.handleListWorkflowEvents)
	mux.HandleFunc("PUT /api/v1/workflows/{id}", s.handleUpdateWorkflow)
	mux.HandleFunc("DELETE /api/v1/workflows/{id}", s.handleDeleteWorkflow)
	mux.HandleFunc(executeWorkflowRoute, s.handleExecuteWorkflow)
	mux.HandleFunc("POST /api/v1/workflows/{id}/tasks/{taskID}/approve", s.handleApproveTask)
	mux.HandleFunc("POST /api/v1/workflows/{id}/tasks/{taskID}/reject", s.handleRejectTask)
	mux.HandleFunc("GET /api/v1/approvals", s.handleListApprovals)
	mux.HandleFunc("GET /api/v1/effects", s.handleListEffects)
	mux.HandleFunc("POST /api/v1/effects/{key}/resolve", s.handleResolveEffect)

	mux.HandleFunc("GET /api/v1/files", s.handleFiles)
	mux.HandleFunc("POST /api/v1/files", s.handleFiles)
	mux.HandleFunc("PUT /api/v1/files/{id}", s.handleFile)
	mux.HandleFunc("DELETE /api/v1/files/{id}", s.handleFile)
	mux.HandleFunc("GET /api/v1/files/{id}/versions/{version}", s.handleFile)
	// Resources
	mux.HandleFunc("GET /api/v1/agents", s.handleListAgents)
	mux.HandleFunc("GET /api/v1/catalog/skills", s.handleSkillVersions)
	mux.HandleFunc("POST /api/v1/catalog/skills", s.handleSkillVersions)
	mux.HandleFunc("GET /api/v1/catalog/skills/{id}/versions", s.handleSkillVersions)
	mux.HandleFunc("GET /api/v1/catalog/skills/{id}/versions/{version}", s.handleSkillVersions)
	mux.HandleFunc("POST /api/v1/catalog/skills/{id}/versions/{version}/publish", s.handleSkillVersions)
	mux.HandleFunc("GET /api/v1/catalog/agents", s.handleAgentVersions)
	mux.HandleFunc("POST /api/v1/catalog/agents", s.handleAgentVersions)
	mux.HandleFunc("GET /api/v1/catalog/agents/{id}/versions", s.handleAgentVersions)
	mux.HandleFunc("GET /api/v1/catalog/agents/{id}/versions/{version}", s.handleAgentVersions)
	mux.HandleFunc("POST /api/v1/catalog/agents/{id}/versions/{version}/publish", s.handleAgentVersions)
	mux.HandleFunc("GET /api/v1/templates", s.handleTemplates)
	mux.HandleFunc("POST /api/v1/templates", s.handleTemplates)
	mux.HandleFunc("POST /api/v1/templates/package", s.handleTemplatePackage)
	mux.HandleFunc("POST /api/v1/templates/import", s.handleTemplateImport)
	mux.HandleFunc("GET /api/v1/templates/{id}/versions", s.handleTemplateVersions)
	mux.HandleFunc("GET /api/v1/templates/{id}/versions/{version}", s.handleTemplateVersions)
	mux.HandleFunc("POST /api/v1/templates/{id}/versions/{version}/publish", s.handleTemplateVersions)
	mux.HandleFunc("GET /api/v1/templates/{id}/versions/{version}/export", s.handleTemplateExport)
	mux.HandleFunc("POST /api/v1/templates/{id}/rollback", s.handleTemplateRollback)
	mux.HandleFunc("POST /api/v1/templates/{id}/instantiate", s.handleTemplateInstantiate)
	mux.HandleFunc("GET /api/v1/template-instances", s.handleTemplateInstances)
	mux.HandleFunc("POST /api/v1/template-instances/{id}/upgrade", s.handleTemplateInstanceUpgrade)
	mux.HandleFunc("POST /api/v1/template-instances/{id}/pin", s.handleTemplateInstancePin)
	mux.HandleFunc("GET /api/v1/published-apps", s.handlePublishedApps)
	mux.HandleFunc("POST /api/v1/published-apps", s.handlePublishedApps)
	mux.HandleFunc("GET /api/v1/published-apps/{slug}", s.handlePublishedAppBySlug)
	mux.HandleFunc("POST /api/v1/published-apps/{slug}/rollback", s.handlePublishedAppRollback)
	mux.HandleFunc("POST /api/v1/published-apps/{slug}/revoke", s.handlePublishedAppRevoke)
	mux.HandleFunc("GET /api/v1/apps/{slug}", s.handleAppView)
	mux.HandleFunc("GET /api/v1/apps/{slug}/runs", s.handleAppRuns)
	mux.HandleFunc("POST /api/v1/apps/{slug}/runs", s.handleAppRuns)
	mux.HandleFunc("GET /api/v1/apps/{slug}/runs/{runId}", s.handleAppRunDetail)
	mux.HandleFunc("GET /api/v1/apps/{slug}/runs/{runId}/artifacts/{artifactId}", s.handleAppArtifactDownload)
	mux.HandleFunc("GET /api/v1/apps/{slug}/runs/{runId}/files/{fileId}/versions/{version}", s.handleAppFileDownload)
	mux.HandleFunc("GET /api/v1/tools", s.handleTools)
	mux.HandleFunc("GET /api/v1/tools/{name}", s.handleTools)
	mux.HandleFunc("PUT /api/v1/tools/{name}", s.handleTools)
	mux.HandleFunc("DELETE /api/v1/tools/{name}", s.handleTools)
	mux.HandleFunc("GET /api/v1/artifacts", s.handleListArtifacts)
	mux.HandleFunc("GET /api/v1/queues", s.handleListQueues)
	mux.HandleFunc("GET /api/v1/metrics", s.handleGetMetrics)
	mux.HandleFunc("GET /api/v1/metrics/export", s.handleExportMetrics)
	mux.HandleFunc("GET /api/v1/alerts", s.handleListAlerts)
	mux.HandleFunc("GET /api/v1/budget", s.handleGetBudget)
	mux.HandleFunc("PUT /api/v1/budget", s.handleSetBudget)
	mux.HandleFunc("GET /api/v1/workers", s.handleWorkers)
	mux.HandleFunc("POST /api/v1/workers", s.handleWorkers)
	mux.HandleFunc("DELETE /api/v1/workers/{id}", s.handleWorkers)
	mux.HandleFunc(workerClaimRoute, s.handleWorkerClaim)
	mux.HandleFunc(workerResultRoute, s.handleWorkerResult)
	mux.HandleFunc(mcpRoute, s.handleMCP)
	mux.HandleFunc("GET /api/v1/mcp/servers", s.handleMCPServers)
	mux.HandleFunc("GET /api/v1/mcp/servers/{id}", s.handleMCPServers)
	mux.HandleFunc("PUT /api/v1/mcp/servers/{id}", s.handleMCPServers)
	mux.HandleFunc("DELETE /api/v1/mcp/servers/{id}", s.handleMCPServers)
	mux.HandleFunc("POST /api/v1/mcp/servers/{id}/tools", s.handleDiscoverMCPServerTools)
	mux.HandleFunc("GET /.well-known/agent.json", s.handleWellKnownAgentCard)
	mux.HandleFunc("GET /api/v1/a2a/agent", s.handleA2AAgentCard)
	mux.HandleFunc("POST /api/v1/a2a/tasks", s.handleA2ACreateTask)
	mux.HandleFunc("GET /api/v1/a2a/tasks/{runID}", s.handleA2AGetTask)
	mux.HandleFunc("POST /api/v1/a2a/tasks/{runID}/cancel", s.handleA2ACancelTask)
	mux.HandleFunc("POST /api/v1/a2a/tasks/{runID}/resume", s.handleA2AResumeTask)
	mux.HandleFunc("GET /api/v1/goals", s.handleListGoals)
	mux.HandleFunc("POST /api/v1/goals", s.handleStartGoal)
	mux.HandleFunc("GET /api/v1/goals/{runID}", s.handleGetGoal)
	mux.HandleFunc("POST /api/v1/goals/{runID}/cancel", s.handleCancelGoal)
	mux.HandleFunc("POST /api/v1/decisions/classify", s.handleClassifyDecision)
	mux.HandleFunc("POST /api/v1/decisions/evaluate", s.handleEvaluateDecision)
	mux.HandleFunc("GET /api/v1/connectors", s.handleConnectors)
	mux.HandleFunc("POST /api/v1/connectors", s.handleConnectors)
	mux.HandleFunc("GET /api/v1/connectors/callback", s.handleConnectorCallback)
	mux.HandleFunc("GET /api/v1/connectors/{id}", s.handleConnectors)
	mux.HandleFunc("DELETE /api/v1/connectors/{id}", s.handleConnectors)
	mux.HandleFunc("POST /api/v1/connectors/{id}/connect", s.handleConnectorConnect)
	mux.HandleFunc("GET /api/v1/connectors/{id}/health", s.handleConnectorHealth)
	mux.HandleFunc("POST /api/v1/connectors/{id}/refresh", s.handleConnectorRefresh)
	mux.HandleFunc("POST /api/v1/connectors/{id}/revoke", s.handleConnectorRevoke)
	mux.HandleFunc("GET /api/v1/channels/identities", s.handleChannelIdentities)
	mux.HandleFunc("PUT /api/v1/channels/identities/{channel}/{externalUserID}", s.handleChannelIdentities)
	mux.HandleFunc("DELETE /api/v1/channels/identities/{channel}/{externalUserID}", s.handleChannelIdentities)
	mux.HandleFunc("POST /api/v1/channels/slack/events", s.handleSlackInboundEvents)
	mux.HandleFunc("POST /api/v1/channels/discord/interactions", s.handleDiscordInteractions)
	mux.HandleFunc("GET /api/v1/channels/whatsapp/webhook", s.handleWhatsAppWebhook)
	mux.HandleFunc("POST /api/v1/channels/whatsapp/webhook", s.handleWhatsAppWebhook)
	mux.HandleFunc("POST /api/v1/channels/voice/webhook", s.handleVoiceWebhook)
	mux.HandleFunc("GET /api/v1/voice/sessions", s.handleVoiceSessions)
	mux.HandleFunc("POST /api/v1/voice/sessions/prune", s.handleVoiceSessionsPrune)
	mux.HandleFunc("GET /api/v1/voice/sessions/{callID}", s.handleVoiceSession)
	mux.HandleFunc("POST /api/v1/voice/sessions/{callID}/cancel", s.handleVoiceSessionCancel)
	mux.HandleFunc("POST /api/v1/voice/sessions/{callID}/handoff", s.handleVoiceSessionHandoff)
	mux.HandleFunc("GET /api/v1/memories", s.handleMemories)
	mux.HandleFunc("POST /api/v1/memories", s.handleMemories)
	mux.HandleFunc("POST /api/v1/memories/prune", s.handlePruneMemories)
	mux.HandleFunc("GET /api/v1/memories/{id}", s.handleMemoryByID)
	mux.HandleFunc("PUT /api/v1/memories/{id}", s.handleMemoryByID)
	mux.HandleFunc("DELETE /api/v1/memories/{id}", s.handleMemoryByID)
	mux.HandleFunc("GET /api/v1/schedules", s.handleSchedules)
	mux.HandleFunc("POST /api/v1/schedules", s.handleSchedules)
	mux.HandleFunc("GET /api/v1/schedules/{id}", s.handleScheduleByID)
	mux.HandleFunc("PUT /api/v1/schedules/{id}", s.handleScheduleByID)
	mux.HandleFunc("DELETE /api/v1/schedules/{id}", s.handleScheduleByID)
	mux.HandleFunc("POST /api/v1/schedules/{id}/pause", s.handleSchedulePause)
	mux.HandleFunc("POST /api/v1/schedules/{id}/resume", s.handleScheduleResume)
	mux.HandleFunc("POST /api/v1/schedules/{id}/trigger", s.handleScheduleTrigger)
	mux.HandleFunc("GET /api/v1/schedules/{id}/deliveries", s.handleScheduleDeliveries)
	mux.HandleFunc("GET /api/v1/triggers", s.handleEventTriggers)
	mux.HandleFunc("POST /api/v1/triggers", s.handleEventTriggers)
	mux.HandleFunc("GET /api/v1/triggers/{id}", s.handleEventTriggerByID)
	mux.HandleFunc("PUT /api/v1/triggers/{id}", s.handleEventTriggerByID)
	mux.HandleFunc("DELETE /api/v1/triggers/{id}", s.handleEventTriggerByID)
	mux.HandleFunc("POST /api/v1/triggers/{id}/renew", s.handleEventTriggerRenew)
	mux.HandleFunc("POST /api/v1/triggers/{id}/test", s.handleEventTriggerTest)
	mux.HandleFunc("GET /api/v1/triggers/{id}/deliveries", s.handleEventTriggerDeliveries)
	mux.HandleFunc("POST /api/v1/triggers/{id}/events", s.handleEventTriggerIngress)
	mux.HandleFunc("GET /api/v1/knowledge/documents", s.handleKnowledgeDocuments)
	mux.HandleFunc("POST /api/v1/knowledge/documents", s.handleKnowledgeDocuments)
	mux.HandleFunc("GET /api/v1/knowledge/documents/{id}", s.handleKnowledgeDocumentByID)
	mux.HandleFunc("DELETE /api/v1/knowledge/documents/{id}", s.handleKnowledgeDocumentByID)
	mux.HandleFunc("POST /api/v1/knowledge/documents/{id}/status", s.handleKnowledgeDocumentStatus)
	mux.HandleFunc("POST /api/v1/knowledge/search", s.handleKnowledgeSearch)
	mux.HandleFunc("GET /api/v1/social/capabilities", s.handleSocialCapabilities)
	mux.HandleFunc("GET /api/v1/events", s.handleListEvents)
	mux.HandleFunc("GET /api/v1/executions", s.handleListExecutions)
	mux.HandleFunc("GET /api/v1/executions/{runID}", s.handleGetExecution)
	mux.HandleFunc(executionStatusRoute, s.handleExecutionStatus)
	mux.HandleFunc("GET /api/v1/executions/{runID}/events", s.handleRunEvents)
	mux.HandleFunc("GET /api/v1/executions/{runID}/trace", s.handleRunTrace)
	mux.HandleFunc("POST /api/v1/executions/{runID}/cancel", s.handleCancelExecution)
	mux.HandleFunc("POST /api/v1/executions/{runID}/resume", s.handleResumeExecution)

	// WebSocket
	mux.HandleFunc("GET /api/v1/ws", s.handleWebSocket)

	// Static UI (production mode — ui/dist must be present)
	// In dev, the Vite dev server handles the UI; this is skipped when the dir is absent.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "API route not found")
	})
	uiDir := "ui/dist"
	if _, err := os.Stat(uiDir); err == nil {
		fs := http.FileServer(http.Dir(uiDir))
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			// Serve the SPA's index.html for all non-file routes (client-side routing)
			if _, err := os.Stat(filepath.Join(uiDir, strings.TrimPrefix(r.URL.Path, "/"))); os.IsNotExist(err) {
				http.ServeFile(w, r, uiDir+"/index.html")
				return
			}
			fs.ServeHTTP(w, r)
		})
	}

	handler := s.loggingMiddleware(s.enableCORS(s.authMiddleware(mux, s.bodyLimitMiddleware(mux))))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		stop := context.AfterFunc(s.ctx, cancel)
		defer cancel()
		defer stop()
		if s.ctx.Err() != nil {
			writeError(w, http.StatusServiceUnavailable, "server is shutting down")
			return
		}
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
}

// --- Middleware ---

// responseWriter wraps http.ResponseWriter to capture the status code for logging.
type responseWriter struct {
	http.ResponseWriter
	statusCode int
}

func newResponseWriter(w http.ResponseWriter) *responseWriter {
	return &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}
}

func (rw *responseWriter) WriteHeader(code int) {
	rw.statusCode = code
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *responseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := rw.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("webserver doesn't support hijacking")
	}
	return hj.Hijack()
}

func (s *Server) loggingMiddleware(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := newResponseWriter(w)
		h.ServeHTTP(rw, r)
		slog.Info("http", "workspace_id", s.store.WorkspaceID(),
			"method", r.Method,
			"path", r.URL.Path,
			"status", rw.statusCode,
			"latency_ms", time.Since(start).Milliseconds(),
			"remote", r.RemoteAddr,
		)
	})
}

func (s *Server) enableCORS(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", s.allowedOrigin)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-API-Key, X-CSRF-Token, Idempotency-Key, If-Match, X-File-Name, X-File-Expires-At")

		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}

		h.ServeHTTP(w, r)
	})
}

func (s *Server) bodyLimitMiddleware(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
			limit := int64(maxBodyBytes)
			if r.URL.Path == "/api/v1/files" || strings.HasPrefix(r.URL.Path, "/api/v1/files/") {
				limit = int64(store.MaxFileBytes())
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		h.ServeHTTP(w, r)
	})
}

// --- Helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("writeJSON encode", "error", err)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// --- Handlers ---

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status":      "ok",
		"storageMode": s.storageMode,
	})
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	if err := s.Readiness(r.Context()); err != nil {
		writeError(w, http.StatusServiceUnavailable, "storage unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready", "storageMode": s.storageMode})
}

func (s *Server) Readiness(ctx context.Context) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if backend, ok := s.store.(interface{ Ping(context.Context) error }); ok {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := backend.Ping(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) handleGetCompose(w http.ResponseWriter, r *http.Request) {
	data, err := os.ReadFile("docker-compose.yaml")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			data, err = os.ReadFile("docker-compose.yaml.example")
			if err != nil {
				writeError(w, http.StatusNotFound, "docker-compose.yaml not found")
				return
			}
		} else {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(data)
}

func (s *Server) handleUpdateCompose(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Content string `json:"content"`
	}
	if !decodeRequest(w, r, &req) {
		return
	}
	var compose struct {
		Services map[string]any `yaml:"services"`
	}
	if err := yaml.Unmarshal([]byte(req.Content), &compose); err != nil || len(compose.Services) == 0 {
		writeError(w, http.StatusBadRequest, "expected a Compose YAML document with services")
		return
	}
	if err := writeComposeFile("docker-compose.yaml", req.Content); err != nil {
		slog.Error("write compose file", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to write Compose file")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

func writeComposeFile(path, content string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".compose-*")
	if err != nil {
		return err
	}
	defer func() {
		_ = os.Remove(f.Name())
	}()
	_, writeErr := f.WriteString(content)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
