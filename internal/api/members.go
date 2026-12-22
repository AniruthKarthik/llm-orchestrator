package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"regexp"

	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type memberKey struct{}

var memberID = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.@-]{0,127}$")

func keyDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func validRole(role string) bool {
	switch role {
	case "reader", "operator", "builder", "approver":
		return true
	}
	return false
}

func allowed(role, route string) bool {
	if role == "owner" {
		return true
	}
	switch route {
	case "GET /api/v1/files", "GET /api/v1/files/{id}/versions/{version}", "GET /api/v1/workflows", "GET /api/v1/workflows/{id}", "GET /api/v1/workflows/{id}/plan", "GET /api/v1/workflows/{id}/events",
		"GET /api/v1/agents", "GET /api/v1/artifacts", "GET /api/v1/queues", "GET /api/v1/metrics", "GET /api/v1/events", "GET /api/v1/executions",
		"GET /api/v1/executions/{runID}", executionStatusRoute, "GET /api/v1/executions/{runID}/events", "GET /api/v1/executions/{runID}/trace",
		"GET /api/v1/meta/providers", "GET /api/v1/ws", "GET /api/v1/approvals", "GET /api/v1/effects",
		"GET /api/v1/models/connections", "GET /api/v1/models/connections/{id}", "POST /api/v1/models/route",
		"GET /api/v1/connectors", "GET /api/v1/connectors/{id}", "GET /api/v1/connectors/{id}/health",
		"GET /api/v1/memories", "GET /api/v1/memories/{id}",
		"GET /api/v1/schedules", "GET /api/v1/schedules/{id}", "GET /api/v1/schedules/{id}/deliveries",
		"GET /api/v1/triggers", "GET /api/v1/triggers/{id}", "GET /api/v1/triggers/{id}/deliveries",
		"GET /api/v1/knowledge/documents", "GET /api/v1/knowledge/documents/{id}", "POST /api/v1/knowledge/search",
		"GET /api/v1/social/capabilities",
		"GET /api/v1/voice/sessions", "GET /api/v1/voice/sessions/{callID}",
		"GET /api/v1/metrics/export", "GET /api/v1/alerts", "GET /api/v1/budget",
		"GET /api/v1/catalog/skills", "GET /api/v1/catalog/skills/{id}/versions", "GET /api/v1/catalog/skills/{id}/versions/{version}",
		"GET /api/v1/catalog/agents", "GET /api/v1/catalog/agents/{id}/versions", "GET /api/v1/catalog/agents/{id}/versions/{version}",
		"GET /api/v1/templates", "GET /api/v1/templates/{id}/versions", "GET /api/v1/templates/{id}/versions/{version}",
		"GET /api/v1/template-instances",
		"GET /api/v1/published-apps", "GET /api/v1/published-apps/{slug}",
		"GET /api/v1/tools", "GET /api/v1/tools/{name}",
		"GET /api/v1/mcp/servers", "GET /api/v1/mcp/servers/{id}",
		mcpRoute, "GET /api/v1/a2a/agent", "GET /api/v1/a2a/tasks/{runID}", "GET /api/v1/goals", "GET /api/v1/goals/{runID}":
		return validRole(role)
	case "POST /api/v1/workflows/validate":
		return role == "builder" || role == "operator"
	case "GET /api/v1/templates/{id}/versions/{version}/export", "POST /api/v1/templates/{id}/instantiate",
		"POST /api/v1/template-instances/{id}/upgrade", "POST /api/v1/template-instances/{id}/pin":
		return role == "builder" || role == "operator"
	case "POST /api/v1/files", "PUT /api/v1/files/{id}", "DELETE /api/v1/files/{id}", "POST /api/v1/workflows", "PUT /api/v1/workflows/{id}", "DELETE /api/v1/workflows/{id}",
		"POST /api/v1/catalog/skills", "POST /api/v1/catalog/skills/{id}/versions/{version}/publish",
		"POST /api/v1/catalog/agents", "POST /api/v1/catalog/agents/{id}/versions/{version}/publish",
		"POST /api/v1/templates", "POST /api/v1/templates/package", "POST /api/v1/templates/import",
		"POST /api/v1/templates/{id}/versions/{version}/publish", "POST /api/v1/templates/{id}/rollback",
		"POST /api/v1/published-apps", "POST /api/v1/published-apps/{slug}/rollback",
		"PUT /api/v1/tools/{name}", "DELETE /api/v1/tools/{name}",
		"POST /api/v1/memories", "PUT /api/v1/memories/{id}", "DELETE /api/v1/memories/{id}",
		"POST /api/v1/knowledge/documents", "DELETE /api/v1/knowledge/documents/{id}", "POST /api/v1/knowledge/documents/{id}/status":
		return role == "builder"
	case executeWorkflowRoute, "POST /api/v1/executions/{runID}/resume", "POST /api/v1/executions/{runID}/cancel",
		"POST /api/v1/a2a/tasks", "POST /api/v1/a2a/tasks/{runID}/cancel", "POST /api/v1/a2a/tasks/{runID}/resume",
		"POST /api/v1/goals", "POST /api/v1/goals/{runID}/cancel",
		"POST /api/v1/decisions/classify", "POST /api/v1/decisions/evaluate",
		"POST /api/v1/mcp/servers/{id}/tools",
		"POST /api/v1/connectors", "DELETE /api/v1/connectors/{id}",
		"POST /api/v1/connectors/{id}/connect", "POST /api/v1/connectors/{id}/refresh", "POST /api/v1/connectors/{id}/revoke",
		"POST /api/v1/memories/prune",
		"POST /api/v1/schedules", "PUT /api/v1/schedules/{id}", "DELETE /api/v1/schedules/{id}",
		"POST /api/v1/schedules/{id}/pause", "POST /api/v1/schedules/{id}/resume", "POST /api/v1/schedules/{id}/trigger",
		"POST /api/v1/triggers", "PUT /api/v1/triggers/{id}", "DELETE /api/v1/triggers/{id}", "POST /api/v1/triggers/{id}/renew", "POST /api/v1/triggers/{id}/test",
		"POST /api/v1/published-apps/{slug}/revoke",
		"POST /api/v1/voice/sessions/{callID}/cancel", "POST /api/v1/voice/sessions/{callID}/handoff", "POST /api/v1/voice/sessions/prune":
		return role == "operator"
	case "POST /api/v1/workflows/{id}/tasks/{taskID}/approve", "POST /api/v1/workflows/{id}/tasks/{taskID}/reject", "POST /api/v1/effects/{key}/resolve":
		return role == "approver"
	}
	return false
}

func (s *Server) handleMembers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	id := r.PathValue("id")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		members, err := s.store.ListMembers(ctx)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, 200, members)
	case http.MethodPost:
		var request struct {
			store.Member
			Subject string `json:"subject"`
		}
		if !decodeRequest(w, r, &request) {
			return
		}
		member := request.Member
		if !memberID.MatchString(member.ID) || member.ID == "owner" || !validRole(member.Role) || (member.Kind != "user" && member.Kind != "service" && member.Kind != "sso") {
			writeError(w, 400, "invalid member ID, role or kind")
			return
		}
		key := rand.Text()
		member.KeyDigest = keyDigest(key)
		if member.Kind == "sso" {
			if s.sso == nil || len(request.Subject) == 0 || len(request.Subject) > 255 {
				writeError(w, 400, "SSO requires an issuer and subject")
				return
			}
			member.SubjectDigest = s.sso.subject(request.Subject)
			key = ""
		} else if request.Subject != "" {
			writeError(w, 400, "only SSO identities accept a subject")
			return
		}
		if err := s.store.CreateMember(ctx, member); err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, 201, map[string]any{"member": member, "key": key})
	case http.MethodPut:
		var body struct {
			Role string `json:"role"`
		}
		if !decodeRequest(w, r, &body) {
			return
		}
		if !validRole(body.Role) {
			writeError(w, 400, "invalid member role")
			return
		}
		if err := s.store.SetMemberRole(ctx, id, body.Role); err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, 200, body)
	case http.MethodDelete:
		if err := s.store.DeleteMember(ctx, id); err != nil {
			s.writeStoreError(w, err)
			return
		}
		s.socketMu.Lock()
		for conn, member := range s.memberSockets {
			if member == id {
				_ = conn.Close()
			}
		}
		s.socketMu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) identify(ctx context.Context, digest string) (store.Member, error) {
	if digest == "owner" {
		return store.Member{ID: "owner", Kind: "user", Role: "owner", KeyDigest: "owner"}, nil
	}
	return s.store.MemberByDigest(ctx, digest)
}

func requestAdmissionIdentity(ctx context.Context) store.AdmissionIdentity {
	member, _ := ctx.Value(memberKey{}).(store.Member)
	return store.AdmissionIdentity{MemberID: member.ID, KeyDigest: member.KeyDigest}
}
