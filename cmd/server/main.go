package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/api"
	"github.com/AniruthKarthik/llm-orchestrator/internal/config"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg := config.Load()
	triggerKeys, err := api.ParseWorkflowTriggerKeys(os.Getenv("WORKFLOW_TRIGGER_KEYS_JSON"), os.Getenv("API_KEY"))
	if err != nil {
		return err
	}
	// Configure structured logging after loading the environment.
	logLevel := slog.LevelInfo
	if os.Getenv("LOG_LEVEL") == "debug" {
		logLevel = slog.LevelDebug
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel}))
	slog.SetDefault(logger)

	slog.Info("llm-orchestrator starting")

	sm := secrets.NewEnvSecretManager()

	// 2. Initialize Store
	var s store.Store
	storageMode := "memory"
	if cfg.Database.URL != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		pgStore, err := store.NewPostgresStore(ctx, cfg.Database.URL, cfg.Database.MigrationsPath)
		cancel()
		if err != nil {
			if !cfg.Database.AllowMemoryFallback {
				return fmt.Errorf("initialize configured PostgreSQL store: %w", err)
			}
			slog.Warn("PostgreSQL initialization failed, using explicitly enabled memory fallback", "error", err)
			s = store.NewMemoryStore()
		} else {
			slog.Info("connected to PostgreSQL")
			defer pgStore.Close()
			ownerCtx, stopOwner := context.WithTimeout(context.Background(), 5*time.Second)
			releaseOwner, ownerErr := pgStore.AcquireExecutionOwner(ownerCtx)
			stopOwner()
			if ownerErr != nil {
				return fmt.Errorf("claim PostgreSQL execution ownership: %w", ownerErr)
			}
			defer releaseOwner()
			s = pgStore
			storageMode = "postgres"
		}
	} else {
		slog.Info("DATABASE_URL not set, using in-memory store (data will not persist)")
		s = store.NewMemoryStore()
	}

	reconcileCtx, stopReconciliation := context.WithTimeout(context.Background(), 15*time.Second)
	interrupted, err := s.InterruptRuns(reconcileCtx)
	stopReconciliation()
	if err != nil {
		return fmt.Errorf("reconcile interrupted executions: %w", err)
	}
	if interrupted > 0 {
		slog.Info("reconciled interrupted executions", "count", interrupted)
	}

	// 3. Register LLM Providers
	registered := config.RegisterProviders(sm)
	if registered == 0 {
		slog.Warn("no LLM providers registered — set GROQ_API_KEY, OPENAI_API_KEY, ANTHROPIC_API_KEY, or GEMINI_API_KEY")
	}

	// 4. Initialize Core Components
	eb := events.NewEventBus(1)
	wr := executor.NewWorkerRegistry()
	ar := agents.NewAgentRegistry()

	mem := core.NewMemoryRegistry()
	tr := core.NewToolRegistry()
	tp := core.NewToolPolicy()

	exec := executor.NewExecutor(wr, ar, mem, tr, tp, eb, s)
	exec.UseTaskMiddleware(executor.PanicRecoveryMiddleware)
	exec.UseTaskMiddleware(executor.OutputValidationMiddleware)

	// 5. Start the supervisor for active workflows
	sup := executor.NewSupervisor(s, exec, 30*time.Second)
	sup.Start()
	defer sup.Stop()

	// 6. Wire Audit Logger to EventBus
	al := observer.NewAuditLogger(s)
	eb.SubscribeBuffered([]events.EventType{
		events.WorkflowStarted,
		events.WorkflowCompleted,
		events.WorkflowFailed,
		events.TaskStarted,
		events.TaskWaitingForApproval,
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
	srv.SetWorkflowTriggerKeys(triggerKeys)
	handler := srv.Routes()

	httpServer := &http.Server{
		Addr:         net.JoinHostPort(cfg.Server.Host, strings.TrimPrefix(cfg.Server.Port, ":")),
		Handler:      handler,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 60 * time.Second, // longer for streaming responses
		IdleTimeout:  120 * time.Second,
	}

	// 8. Start HTTP server in background
	serverErr := make(chan error, 1)
	go func() {
		slog.Info("HTTP server listening", "addr", httpServer.Addr)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			serverErr <- err
		}
	}()

	// 9. Graceful shutdown on SIGINT / SIGTERM
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(quit)

	var serveErr error
	select {
	case err := <-serverErr:
		serveErr = fmt.Errorf("serve HTTP: %w", err)
	case sig := <-quit:
		slog.Info("shutdown signal received", "signal", sig.String())
	}

	slog.Info("shutting down gracefully (30s timeout)...")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	srv.BeginShutdown()
	sup.Stop()
	httpErr := httpServer.Shutdown(ctx)
	if httpErr != nil {
		httpErr = errors.Join(httpErr, httpServer.Close())
	}
	executorErr := srv.Shutdown(ctx)
	eventsErr := eb.Shutdown(ctx)
	return errors.Join(serveErr, httpErr, executorErr, eventsErr)
}
