package executor

import (
	"errors"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestGoalRespectsStopAdmissionAndWait(t *testing.T) {
	ctx := t.Context()
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)
	e.StopAdmission()

	if _, err := e.StartGoal(ctx, GoalRequest{Goal: "run after shutdown", RequiredCapabilities: []string{"cap"}}); !errors.Is(err, ErrShuttingDown) {
		t.Fatalf("expected ErrShuttingDown after StopAdmission, got %v", err)
	}
	if err := e.Wait(ctx); err != nil {
		t.Fatalf("Wait after StopAdmission failed: %v", err)
	}
}

func TestDecisionReviewerRespectsPrimaryPrivacyCeiling(t *testing.T) {
	ctx := t.Context()
	e, db := newDecisionTestExecutor(t)
	cloud := &decisionFakeProvider{name: "cloud-rev"}
	providers.Register(cloud)
	defer providers.Clear()

	if _, err := db.PutModelConnection(ctx, store.ModelConnection{
		ID: "local-primary", Provider: "local", AccountType: store.AccountLocal, Endpoint: "http://127.0.0.1:11434/v1",
		Privacy: store.PrivacyLocalOnly, Models: []string{"m1"}, Capabilities: store.ModelCapabilities{Local: true}, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	task := core.NewTask("d1", "wf-priv", "decision.classify", "", map[string]any{"text": "secret"}, nil)
	task.Options = &core.ExecutionOptions{
		ModelPolicy: &core.ModelRoutingPolicy{ConnectionID: "local-primary", Privacy: store.PrivacyLocalOnly},
		Decision:    &core.DecisionSpec{Kind: "bool"},
	}

	// Cloud provider reviewer under local_only must be denied.
	if _, err := e.resolveDecisionTarget(ctx, nil, task, &core.DecisionReviewer{Provider: "cloud-rev", Model: "m1"}); !errors.Is(err, ErrPrivacyViolation) {
		t.Fatalf("expected ErrPrivacyViolation for cloud reviewer under local_only, got %v", err)
	}

	// Cloud agent reviewer under local_only must be denied.
	if err := db.SaveAgent(ctx, store.AgentRecord{ID: "ag-cloud", Name: "Cloud", Role: "REVIEWER", Provider: "cloud-rev", Model: "m1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.resolveDecisionTarget(ctx, nil, task, &core.DecisionReviewer{AgentID: "ag-cloud"}); !errors.Is(err, ErrPrivacyViolation) || !strings.Contains(err.Error(), "local_only") {
		t.Fatalf("expected ErrPrivacyViolation for cloud agent reviewer under local_only, got %v", err)
	}

	// Cloud provider reviewer under enterprise_zero_retention must also require an approved connectionId.
	task.Options.ModelPolicy.Privacy = store.PrivacyEnterpriseZeroRetention
	if _, err := e.resolveDecisionTarget(ctx, nil, task, &core.DecisionReviewer{Provider: "cloud-rev", Model: "m1"}); !errors.Is(err, ErrPrivacyViolation) {
		t.Fatalf("expected ErrPrivacyViolation for raw provider under enterprise_zero_retention, got %v", err)
	}
}
