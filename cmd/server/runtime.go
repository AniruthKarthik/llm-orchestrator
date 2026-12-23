package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/api"
	"github.com/AniruthKarthik/llm-orchestrator/internal/config"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type workspaceRuntime struct {
	prepareRecovery func() (func(), func(), error)
	srv             *api.Server
	sup             *executor.Supervisor
	sched           *executor.Scheduler
	eb              *events.EventBus
	handler         http.Handler
	closeStore      func()
	releaseOwner    func()
}

func (rt *workspaceRuntime) close(ctx context.Context) error {
	var err error
	if rt.sup != nil {
		rt.sup.Stop()
	}
	if rt.sched != nil {
		rt.sched.Stop()
	}
	if rt.srv != nil {
		err = rt.srv.Shutdown(ctx)
	}
	if rt.eb != nil {
		err = errors.Join(err, rt.eb.Shutdown(ctx))
	}
	if rt.releaseOwner != nil {
		rt.releaseOwner()
	}
	if rt.closeStore != nil {
		rt.closeStore()
	}
	return err
}
func openRuntime(cfg *config.Config, spec config.Workspace, shared bool) (_ *workspaceRuntime, err error) {
	rt := &workspaceRuntime{}
	defer func() {
		if err != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = rt.close(ctx)
		}
	}()

	// 2. Initialize Store
	var s store.Store
	storageMode := "memory"
	if spec.DatabaseURL != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		pgStore, err := store.OpenWorkspace(ctx, spec.DatabaseURL, cfg.Database.MigrationsPath, spec.ID)
		cancel()
		if err != nil {
			if shared || !cfg.Database.AllowMemoryFallback || spec.ID != store.DefaultWorkspace || errors.Is(err, store.ErrWorkspace) {
				return nil, fmt.Errorf("initialize configured PostgreSQL store: %w", err)
			}
			slog.Warn("PostgreSQL initialization failed, using explicitly enabled memory fallback", "error", err)
			s = store.NewMemoryStore()
		} else {
			slog.Info("connected to PostgreSQL")
			rt.closeStore = pgStore.Close
			ownerCtx, stopOwner := context.WithTimeout(context.Background(), 5*time.Second)
			releaseOwner, ownerErr := pgStore.AcquireExecutionOwner(ownerCtx)
			stopOwner()
			if ownerErr != nil {
				return nil, fmt.Errorf("claim PostgreSQL execution ownership: %w", ownerErr)
			}
			rt.releaseOwner = releaseOwner
			s = pgStore
			storageMode = "postgres"
		}
	} else {
		slog.Info("DATABASE_URL not set, using in-memory store (data will not persist)")
		s, err = store.NewMemoryWorkspace(spec.ID)
		if err != nil {
			return nil, err
		}
	}

	reconcileCtx, stopReconciliation := context.WithTimeout(context.Background(), 15*time.Second)
	if err := s.PruneFiles(reconcileCtx, time.Now()); err != nil {
		stopReconciliation()
		return nil, err
	}
	if _, err := s.PruneVoiceSessions(reconcileCtx, time.Now()); err != nil {
		stopReconciliation()
		return nil, err
	}
	interrupted, err := s.InterruptRuns(reconcileCtx)
	stopReconciliation()
	if err != nil {
		return nil, fmt.Errorf("reconcile interrupted executions: %w", err)
	}
	if interrupted > 0 {
		slog.Info("reconciled interrupted executions", "count", interrupted)
	}

	// 4. Initialize Core Components
	eb := events.NewEventBus(1)
	rt.eb = eb
	wr := executor.NewWorkerRegistry()
	ar := agents.NewAgentRegistry()

	mem := core.NewMemoryRegistry()
	tr := core.NewToolRegistry()
	tp := core.NewToolPolicy()

	exec := executor.NewExecutor(wr, ar, mem, tr, tp, eb, s)
	if cfg.MaxFileBytes > 0 {
		if err := store.SetMaxFileBytes(cfg.MaxFileBytes); err != nil {
			return nil, fmt.Errorf("configure MAX_FILE_BYTES: %w", err)
		}
	}
	if cfg.Embedding.URL != "" {
		emb, err := providers.NewHTTPEmbeddingProvider(providers.HTTPEmbeddingConfig{
			BaseURL:   cfg.Embedding.URL,
			APIKey:    cfg.Embedding.APIKey,
			Model:     cfg.Embedding.Model,
			LocalOnly: cfg.Embedding.LocalOnly,
			Timeout:   cfg.Embedding.Timeout,
		})
		if err != nil {
			return nil, fmt.Errorf("configure embedding provider: %w", err)
		}
		exec.SetEmbeddingProvider(emb)
	}
	if err := exec.SetOverlapPolicies(spec.OverlapPolicies); err != nil {
		return nil, err
	}
	if cfg.Decision.BackendURL != "" {
		backend, err := executor.NewHTTPDecisionBackend(executor.HTTPDecisionBackendConfig{
			Name:          cfg.Decision.BackendName,
			Endpoint:      cfg.Decision.BackendURL,
			AllowedHosts:  cfg.Decision.AllowedHosts,
			Timeout:       cfg.Decision.Timeout,
			CredentialID:  cfg.Decision.CredentialID,
			Model:         cfg.Decision.Model,
			LocalOnly:     cfg.Decision.LocalOnly,
			FallbackToLLM: cfg.Decision.FallbackToLLM,
		})
		if err != nil {
			return nil, fmt.Errorf("configure decision backend: %w", err)
		}
		exec.SetDecisionBackend(backend)
	}
	exec.UseTaskMiddleware(executor.PanicRecoveryMiddleware)
	exec.UseTaskMiddleware(executor.OutputValidationMiddleware)

	// 5. Start the supervisor for active workflows
	sup := executor.NewSupervisor(s, exec, 30*time.Second)
	rt.sup = sup

	// 6. Wire Audit Logger to EventBus
	al := observer.NewAuditLogger(s)
	eb.SubscribeBuffered([]events.EventType{
		events.WorkflowStarted,
		events.WorkflowCompleted,
		events.WorkflowFailed,
		events.TaskStarted,
		events.TaskWaitingForApproval,
		events.ApprovalDecided,
		events.ActionUncertain,
		events.ActionResolved,
		events.BudgetExhausted,
		events.ToolInvoked,
		events.ToolFailed,
		events.HandoffRecorded,
		events.DecisionRecorded,
		events.VoiceSessionUpdated,
		events.TaskRetried,
		events.TaskCompleted,
		events.TaskFailed,
		events.TaskSkipped,
		events.TaskCanceled,
		events.TaskTokenUsage,
		events.StageStarted,
		events.StageCompleted,
		events.StageFailed,
	}, al.Handle)

	// 7. Build HTTP Server
	srv := api.NewServer(exec, s, eb, storageMode)
	rt.srv = srv
	rt.eb = eb
	if shared {
		srv.ConfigureWorkspace(spec.APIKey, spec.Origin)
	}
	if err := srv.EnableVault(spec.VaultKey); err != nil {
		return nil, err
	}
	if cfg.GoalPlanner.Model != "" {
		exec.SetGoalPlanner(exec.WorkspaceGoalPlanner(cfg.GoalPlanner.Provider, cfg.GoalPlanner.Model))
	}
	if !shared {
		triggerKeys, err := api.ParseWorkflowTriggerKeys(os.Getenv("WORKFLOW_TRIGGER_KEYS_JSON"), spec.APIKey)
		if err != nil {
			return nil, err
		}
		srv.SetWorkflowTriggerKeys(triggerKeys)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.EnableSSO(ctx, spec.OIDCIssuer, spec.OIDCClientID, spec.OIDCClientSecret); err != nil {
		return nil, err
	}
	rt.handler = srv.Routes()
	sched := executor.NewScheduler(s, exec, 15*time.Second)
	rt.sched = sched
	rt.prepareRecovery = func() (func(), func(), error) {
		start, discard, err := exec.PrepareQueued(srv.Context())
		if err != nil {
			return nil, nil, err
		}
		return func() {
			start()
			sched.Start(srv.Context())
		}, discard, nil
	}
	return rt, nil

}
