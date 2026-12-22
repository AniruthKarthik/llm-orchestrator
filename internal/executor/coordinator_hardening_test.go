package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

type orderedGoalHandoffs struct {
	store.Store
	firstDone chan struct{}
}

func (s orderedGoalHandoffs) RecordHandoff(ctx context.Context, handoff store.HandoffRecord) error {
	if handoff.Capability == "second" {
		select {
		case <-s.firstDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.Store.RecordHandoff(ctx, handoff)
}

func (s orderedGoalHandoffs) UpdateHandoff(ctx context.Context, id, status string, output map[string]any, message string) error {
	err := s.Store.UpdateHandoff(ctx, id, status, output, message)
	// Only the first child can update a handoff while the channel is open.
	select {
	case <-s.firstDone:
	default:
		close(s.firstDone)
	}
	return err
}

func TestBudgetRejectedGoalChildReleasesSlot(t *testing.T) {
	for _, backend := range []struct {
		name string
		open func(*testing.T) store.Store
	}{
		{"memory", func(*testing.T) store.Store { return store.NewMemoryStore() }},
		{"postgres", func(t *testing.T) store.Store { return newExecutorPostgresTestStore(t) }},
	} {
		t.Run(backend.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			db := backend.open(t)
			provider := &coordExecFakeProvider{tokens: 360}
			providers.Register(provider)
			t.Cleanup(providers.Clear)
			for _, capability := range []string{"first", "second"} {
				if _, err := db.SaveAgentVersion(ctx, core.AgentSpec{
					ID: capability, Name: capability, Role: "EXECUTOR",
					Provider: provider.Name(), Model: "m1", Capabilities: []string{capability},
				}, "owner"); err != nil {
					t.Fatal(err)
				}
				if _, err := db.PublishAgentVersion(ctx, capability, 1); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.SetBudget(ctx, store.BudgetPolicy{MaxConcurrentRuns: 3}); err != nil {
				t.Fatal(err)
			}
			exec := newLifecycleExecutor(orderedGoalHandoffs{Store: db, firstDone: make(chan struct{})}, nil)
			plan, err := exec.StartGoal(ctx, GoalRequest{
				Goal: "Summarize this", RequiredCapabilities: []string{"first", "second"}, MaxTokens: 360,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := exec.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			handoffs, err := db.ListHandoffs(ctx, plan.RunID)
			if err != nil || len(handoffs) != 2 {
				t.Fatalf("handoffs = %+v: %v", handoffs, err)
			}
			for _, handoff := range handoffs {
				child, err := db.GetRunSummary(ctx, handoff.ChildRunID)
				if err != nil {
					t.Fatal(err)
				}
				if handoff.Capability == "first" && (handoff.Status != store.HandoffCompleted || child.Status != store.RunCompleted) {
					t.Errorf("first child must complete: run %s, handoff %s", child.Status, handoff.Status)
				}
				if handoff.Capability == "second" && (handoff.Status != store.HandoffFailed || child.Status != store.RunFailed) {
					t.Errorf("budget-denied child must be terminal: run %s, handoff %s", child.Status, handoff.Status)
				}
			}
			summary, err := db.GetBudgetSummary(ctx, time.Now())
			if err != nil || summary.ActiveRuns != 0 || summary.UsedTokens != 360 {
				t.Errorf("expected a released slot and one charged call: %+v, err = %v", summary, err)
			}
		})
	}
}

type transientGoalFinalizationFailure struct {
	store.Store
	failedOnce atomic.Bool
}

func (s *transientGoalFinalizationFailure) FinishRun(ctx context.Context, workflow store.WorkflowRecord, status, message string) error {
	if workflow.Name == "specialist" && s.failedOnce.CompareAndSwap(false, true) {
		return store.ErrUnavailable
	}
	return s.Store.FinishRun(ctx, workflow, status, message)
}

func TestGoalQuotaRejectionRetriesFailedTerminalWrite(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	db := store.NewMemoryStore()
	if _, err := db.SetBudget(ctx, store.BudgetPolicy{MaxConcurrentRuns: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveAgentVersion(ctx, core.AgentSpec{
		ID: "specialist", Name: "specialist", Role: "EXECUTOR",
		Provider: "coord-pg-fake", Model: "m1", Capabilities: []string{"specialty"},
	}, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PublishAgentVersion(ctx, "specialist", 1); err != nil {
		t.Fatal(err)
	}
	exec := newLifecycleExecutor(&transientGoalFinalizationFailure{Store: db}, nil)
	plan, err := exec.StartGoal(ctx, GoalRequest{Goal: "Summarize this", RequiredCapabilities: []string{"specialty"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	handoffs, err := db.ListHandoffs(ctx, plan.RunID)
	if err != nil || len(handoffs) != 1 {
		t.Fatalf("handoffs = %+v, err = %v", handoffs, err)
	}
	child, err := db.GetRunSummary(ctx, handoffs[0].ChildRunID)
	if err != nil || child.Status != store.RunFailed {
		t.Fatalf("child status = %s, want FAILED after retry, err = %v", child.Status, err)
	}
}

type failedGoalHandoffUpdate struct{ store.Store }

func (failedGoalHandoffUpdate) UpdateHandoff(context.Context, string, string, map[string]any, string) error {
	return store.ErrUnavailable
}

func TestGoalCannotSucceedWithAnUnpersistedHandoff(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	db := store.NewMemoryStore()
	provider := &coordExecFakeProvider{tokens: 1}
	providers.Register(provider)
	t.Cleanup(providers.Clear)
	if _, err := db.SaveAgentVersion(ctx, core.AgentSpec{
		ID: "specialist", Name: "specialist", Role: "EXECUTOR",
		Provider: provider.Name(), Model: "m1", Capabilities: []string{"specialty"},
	}, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PublishAgentVersion(ctx, "specialist", 1); err != nil {
		t.Fatal(err)
	}
	exec := newLifecycleExecutor(failedGoalHandoffUpdate{Store: db}, nil)
	plan, err := exec.StartGoal(ctx, GoalRequest{Goal: "Summarize this", RequiredCapabilities: []string{"specialty"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	parent, err := db.GetRunSummary(ctx, plan.RunID)
	if err != nil || parent.Status != store.RunFailed {
		t.Fatalf("parent status = %s, want FAILED after handoff write failure, err = %v", parent.Status, err)
	}
}

type goalDispatchProvider struct {
	coordExecFakeProvider
	requests chan providers.GenerateRequest
	release  chan struct{}
}

func (p *goalDispatchProvider) Generate(ctx context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	p.requests <- req
	select {
	case <-p.release:
		return p.coordExecFakeProvider.Generate(ctx, req)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type goalHandoffCompletion struct {
	store.Store
	done chan string
}

func (s goalHandoffCompletion) UpdateHandoff(ctx context.Context, id, status string, output map[string]any, message string) error {
	if err := s.Store.UpdateHandoff(ctx, id, status, output, message); err != nil {
		return err
	}
	s.done <- status
	return nil
}

func TestGoalReservesTokensBeforeDispatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	db := store.NewMemoryStore()
	provider := &goalDispatchProvider{
		coordExecFakeProvider: coordExecFakeProvider{tokens: 360},
		requests:              make(chan providers.GenerateRequest, 2), release: make(chan struct{}),
	}
	providers.Register(provider)
	t.Cleanup(providers.Clear)
	for _, capability := range []string{"first", "second"} {
		if _, err := db.SaveAgentVersion(ctx, core.AgentSpec{
			ID: capability, Name: capability, Role: "EXECUTOR",
			Provider: provider.Name(), Model: "m1", Capabilities: []string{capability},
		}, "owner"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.PublishAgentVersion(ctx, capability, 1); err != nil {
			t.Fatal(err)
		}
	}

	handoffs := make(chan string, 2)
	exec := newLifecycleExecutor(goalHandoffCompletion{Store: db, done: handoffs}, nil)
	defer func() {
		close(provider.release)
		if err := exec.Wait(ctx); err != nil {
			t.Error(err)
		}
	}()
	_, err := exec.StartGoal(ctx, GoalRequest{
		Goal: "Summarize this", RequiredCapabilities: []string{"first", "second"}, MaxTokens: 360,
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case first := <-provider.requests:
		if first.MaxTokens <= 0 || first.MaxTokens >= 360 {
			t.Errorf("provider output cap = %d, must leave part of the 360-token envelope for input", first.MaxTokens)
		}
	case <-ctx.Done():
		t.Fatal("the first provider call never started")
	}
	select {
	case <-provider.requests:
		t.Fatal("a second specialist dispatched while the first held the remaining goal budget")
	case status := <-handoffs:
		if status != store.HandoffFailed {
			t.Errorf("the handoff denied before dispatch should fail, got %s", status)
		}
	case <-ctx.Done():
		t.Fatal("the competing specialist did not reach a budget decision")
	}
}

func TestGoalOverspendWithFailedSettlementPreventsFurtherDispatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	db := store.NewMemoryStore()
	provider := &textUsageProvider{response: &providers.GenerateResponse{
		Content: "completed", Usage: providers.TokenUsage{TotalTokens: 6000},
	}}
	providers.Register(provider)
	t.Cleanup(providers.Clear)
	for _, capability := range []string{"first", "second"} {
		if _, err := db.SaveAgentVersion(ctx, core.AgentSpec{
			ID: capability, Name: capability, Role: "EXECUTOR",
			Provider: provider.Name(), Model: "m1", Capabilities: []string{capability},
		}, "owner"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.PublishAgentVersion(ctx, capability, 1); err != nil {
			t.Fatal(err)
		}
	}
	exec := newLifecycleExecutor(orderedGoalHandoffs{
		Store: failingTextSettlement{Store: db}, firstDone: make(chan struct{}),
	}, nil)
	_, err := exec.StartGoal(ctx, GoalRequest{
		Goal: "Summarize this", RequiredCapabilities: []string{"first", "second"}, MaxTokens: 4500,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if provider.calls.Load() != 1 {
		t.Fatalf("dispatched %d calls after the goal overspent, want 1", provider.calls.Load())
	}
}

type blockedUsageSettlement struct {
	store.Store
	started chan struct{}
	release chan struct{}
}

func (s blockedUsageSettlement) SettleUsage(ctx context.Context, id string, tokens, micros int64, priced bool) error {
	close(s.started)
	select {
	case <-s.release:
		return s.Store.SettleUsage(ctx, id, tokens, micros, priced)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestGoalChargesReportedOverspendBeforeWorkspaceSettlement(t *testing.T) {
	db := blockedUsageSettlement{Store: store.NewMemoryStore(), started: make(chan struct{}), release: make(chan struct{})}
	hook := executorBudgetHook{executor: newLifecycleExecutor(db, nil), goal: &goalTokenBudget{limit: 1000}}
	ctx := t.Context()
	task := core.NewTask("task", "workflow", "Support", "", nil, nil)
	task.RunID = "run"
	firstRequest := providers.GenerateRequest{Model: "test", MaxTokens: 100}
	finish, err := hook.Reserve(ctx, "fake", "test", task, &firstRequest)
	if err != nil {
		t.Fatal(err)
	}
	settled := make(chan error, 1)
	go func() {
		settled <- finish(ctx, providers.TokenUsage{TotalTokens: 1200}, nil)
	}()
	defer func() {
		close(db.release)
		select {
		case err := <-settled:
			if !errors.Is(err, store.ErrBudgetExhausted) {
				t.Errorf("reported overspend settled with %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Error("workspace settlement did not finish")
		}
	}()
	select {
	case <-db.started:
	case <-time.After(3 * time.Second):
		t.Fatal("workspace settlement did not start")
	}
	secondRequest := providers.GenerateRequest{Model: "test", MaxTokens: 100}
	if _, err := hook.Reserve(ctx, "fake", "test", task, &secondRequest); !errors.Is(err, store.ErrBudgetExhausted) {
		t.Fatalf("reservation after reported overspend: %v, want ErrBudgetExhausted", err)
	}
}

type pausedGoalHandoff struct {
	store.Store
	release chan struct{}
}

func (s pausedGoalHandoff) RecordHandoff(ctx context.Context, handoff store.HandoffRecord) error {
	select {
	case <-s.release:
		return s.Store.RecordHandoff(ctx, handoff)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestGoalSnapshotsSkillAtAdmission(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	db := store.NewMemoryStore()
	provider := &goalDispatchProvider{
		coordExecFakeProvider: coordExecFakeProvider{tokens: 12},
		requests:              make(chan providers.GenerateRequest, 1), release: make(chan struct{}),
	}
	close(provider.release)
	providers.Register(provider)
	t.Cleanup(providers.Clear)
	skill := core.SkillSpec{ID: "summaries", Name: "Summaries", Instructions: "Keep summaries concise."}
	publishSkill := func(spec core.SkillSpec) {
		t.Helper()
		version, err := db.SaveSkillVersion(ctx, spec, "owner")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.PublishSkillVersion(ctx, spec.ID, version.Version); err != nil {
			t.Fatal(err)
		}
	}
	publishSkill(skill)
	if _, err := db.SaveAgentVersion(ctx, core.AgentSpec{
		ID: "summarizer", Name: "Summarizer", Role: "EXECUTOR",
		Provider: provider.Name(), Model: "m1", Capabilities: []string{"summarize"},
		SkillRefs: []core.SkillRef{{ID: skill.ID}},
	}, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PublishAgentVersion(ctx, "summarizer", 1); err != nil {
		t.Fatal(err)
	}

	release := make(chan struct{})
	var once sync.Once
	exec := newLifecycleExecutor(pausedGoalHandoff{Store: db, release: release}, nil)
	defer func() {
		once.Do(func() { close(release) })
		if err := exec.Wait(ctx); err != nil {
			t.Error(err)
		}
	}()
	plan, err := exec.StartGoal(ctx, GoalRequest{Goal: "Summarize", RequiredCapabilities: []string{"summarize"}, MaxTokens: 600})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := db.GetRun(ctx, plan.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(parent.Definition.Skills) != 1 || parent.Definition.Skills[0].Version != 1 {
		t.Errorf("parent must snapshot skill v1 at admission: %+v", parent.Definition.Skills)
	}
	encoded, err := json.Marshal(parent.Definition)
	if err != nil {
		t.Fatal(err)
	}
	var stored struct {
		GoalPlan struct {
			MaxTokens  int64
			Selections []SpecialistSelection
		}
	}
	if err := json.Unmarshal(encoded, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.GoalPlan.MaxTokens != 600 || len(stored.GoalPlan.Selections) != 1 ||
		stored.GoalPlan.Selections[0].AgentID != "summarizer" {
		t.Errorf("parent goal plan missing or incorrect: %+v", stored.GoalPlan)
	}
	skill.Instructions = "Switch to a different format."
	publishSkill(skill)
	once.Do(func() { close(release) })
	if err := exec.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	handoffs, err := db.ListHandoffs(ctx, plan.RunID)
	if err != nil || len(handoffs) != 1 {
		t.Fatalf("handoffs = %+v, err = %v", handoffs, err)
	}
	child, err := db.GetRun(ctx, handoffs[0].ChildRunID)
	if err != nil || len(child.Definition.Skills) != 1 || child.Definition.Skills[0].Version != 1 {
		t.Fatalf("child must use the admitted v1 skill: skills = %+v, err = %v", child.Definition.Skills, err)
	}
	select {
	case request := <-provider.requests:
		for _, message := range request.Messages {
			if strings.Contains(message.Content, "Keep summaries concise.") {
				return
			}
		}
		t.Error("provider did not receive the admitted skill instructions")
	default:
		t.Error("goal never dispatched a provider request")
	}
}
