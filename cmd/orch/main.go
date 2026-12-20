package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/config"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func main() {
	if handled, err := runCommand(os.Args[1:], os.Stdout, os.Stderr); handled {
		if err != nil {
			if err == flag.ErrHelp {
				return
			}
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	// 1. Parse Flags
	autoApprove := flag.Bool("auto-approve", false, "Auto-approve tasks waiting for manual intervention")
	flag.Parse()

	// 2. Load Configuration (this also loads .env)
	_ = config.Load()

	if flag.NArg() < 1 {
		fmt.Println("Usage: orch [-auto-approve] <workflow.yaml|workflow.json> | lint | scaffold | trace | replay")
		os.Exit(1)
	}

	workflow, err := loadWorkflow(flag.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	config.RegisterProviders(secrets.NewEnvSecretManager())

	// 3. Setup core dependencies
	memoryStore := store.NewMemoryStore()
	eventBus := events.NewEventBus(10)
	wr := executor.NewWorkerRegistry()
	ar := agents.NewAgentRegistry()

	mem := core.NewMemoryRegistry()
	tr := core.NewToolRegistry()
	tp := core.NewToolPolicy()

	registerLegacyAgents(ar, workflow)

	// 5. Create Executor
	exec := executor.NewExecutor(wr, ar, mem, tr, tp, eventBus, memoryStore)
	exec.UseTaskMiddleware(executor.PanicRecoveryMiddleware)
	exec.UseTaskMiddleware(executor.OutputValidationMiddleware)

	// 5. Start Supervisor
	sup := executor.NewSupervisor(memoryStore, exec, 30*time.Second)
	sup.Start()
	defer sup.Stop()

	// Listen to events
	auditLogger := observer.NewAuditLogger(memoryStore)
	lifecycle := []events.EventType{events.TaskStarted, events.TaskCompleted, events.TaskFailed}
	eventBus.SubscribeBuffered(lifecycle, auditLogger.Handle)

	eventBus.SubscribeBuffered(lifecycle, func(e events.Event) {
		label := map[events.EventType]string{
			events.TaskStarted: "Started", events.TaskCompleted: "Completed", events.TaskFailed: "Failed",
		}[e.Type]
		fmt.Printf("[Orch] Task %s: %s\n", label, e.TaskID)
	})

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go processApprovals(ctx, exec, *autoApprove, bufio.NewScanner(os.Stdin))

	fmt.Printf("Executing Workflow: %s (%s)\n", workflow.Name, workflow.ID)

	// 6. Execute Workflow
	runErr := exec.Execute(ctx, workflow)
	cancel()
	sup.Stop()
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 5*time.Second)
	drainErr := eventBus.Shutdown(drainCtx)
	drainCancel()
	if drainErr != nil {
		log.Printf("Event delivery shutdown: %v", drainErr)
	}
	if runErr != nil {
		fmt.Printf("Execution failed: %v\n", runErr)
		os.Exit(1)
	}

	fmt.Println("Execution completed successfully!")

	// Print Results
	fmt.Println("\n--- Workflow Results ---")
	for _, task := range workflow.GetTasks() {
		fmt.Printf("Task: %s\n", task.ID)
		fmt.Printf("Status: %s\n", task.Status)
		outputJSON, _ := json.MarshalIndent(task.Output, "  ", "  ")
		fmt.Printf("Output: %s\n", string(outputJSON))
		fmt.Println("-----------------------")
	}

	run, err := memoryStore.GetRun(context.Background(), workflow.RunID)
	if err != nil {
		slog.Warn("run usage unavailable", "error", err)
		return
	}
	usage, err := memoryStore.ReadTrace(context.Background(), run.ID, "", 0, true)
	if err != nil {
		slog.Warn("model usage unavailable", "error", err)
		return
	}
	rates, err := observer.ParseModelPricing(os.Getenv("MODEL_PRICING_JSON"))
	if err != nil {
		slog.Warn("invalid MODEL_PRICING_JSON", "error", err)
	}
	analytics := observer.ModelUsage(run, usage, rates)
	if len(analytics.Models) > 0 {
		fmt.Println("Model usage")
		for _, model := range analytics.Models {
			fmt.Printf("%s/%s: %d calls, %d input tokens, %d output tokens\n",
				model.Provider, model.Model, model.Calls, model.InputTokens, model.OutputTokens)
		}
		if analytics.EstimatedUSD != nil {
			fmt.Printf("Estimated cost: USD %.6f (%d unpriced calls)\n", *analytics.EstimatedUSD, analytics.UnpricedCalls)
		}
	}
}

func processApprovals(ctx context.Context, exec *executor.Executor, auto bool, input *bufio.Scanner) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, approval := range exec.PendingApprovals() {
				if ctx.Err() != nil {
					return
				}
				approved := auto
				if !auto {
					fmt.Printf("\nApprove task %q [%s %s] -> %s (scope: %s)?\n  Preview: %s\n(y/N): ",
						approval.TaskName, approval.Category, approval.Operation, approval.Destination, approval.Scope, approval.Preview)
					approved = input.Scan() && strings.EqualFold(strings.TrimSpace(input.Text()), "y")
				}
				if err := exec.DecideApproval(executor.WithActor(ctx, "cli"), approval.WorkflowID, approval.TaskID, approval.ID, approved); err != nil {
					log.Printf("Approval %s: %v", approval.TaskID, err)
				}
			}
		}
	}
}
