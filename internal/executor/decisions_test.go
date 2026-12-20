package executor

import (
	"context"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type decisionFakeProvider struct {
	name  string
	reply func(req providers.GenerateRequest) string
}

func (p *decisionFakeProvider) Name() string { return p.name }
func (p *decisionFakeProvider) Capabilities() providers.Capabilities {
	return providers.Capabilities{}
}
func (p *decisionFakeProvider) ListModels(context.Context) ([]string, error) {
	return []string{"lite-1"}, nil
}
func (p *decisionFakeProvider) GenerateStream(context.Context, providers.GenerateRequest) (<-chan providers.StreamChunk, error) {
	return nil, nil
}
func (p *decisionFakeProvider) Generate(_ context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	return &providers.GenerateResponse{Model: req.Model, Content: p.reply(req)}, nil
}

func newDecisionTestExecutor(t *testing.T) (*Executor, store.Store) {
	t.Helper()
	s := store.NewMemoryStore()
	e := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)
	return e, s
}

func TestDecisionBranchingInvalidAbstainReviewAndDisagreement(t *testing.T) {
	primary := &decisionFakeProvider{
		name: "dec-primary",
		reply: func(req providers.GenerateRequest) string {
			joined := req.Messages[1].Content
			switch {
			case strings.Contains(joined, "CASE_BOOL_TRUE"):
				return "```json\n{\"decision\":true,\"confidence\":0.95,\"rationale\":\"urgent\"}\n```"
			case strings.Contains(joined, "CASE_INVALID"):
				return `{"decision":"mystery-label","confidence":0.9}`
			case strings.Contains(joined, "CASE_LOW_CONF"):
				return `{"decision":"billing","confidence":0.3,"rationale":"unsure"}`
			case strings.Contains(joined, "CASE_DISAGREE"):
				return `{"decision":"billing","confidence":0.85,"rationale":"invoice keyword"}`
			case strings.Contains(joined, "CASE_AGREE"):
				return `{"decision":"escalate","confidence":0.92,"rationale":"security risk"}`
			default:
				return `not json`
			}
		},
	}
	reviewer := &decisionFakeProvider{
		name: "dec-reviewer",
		reply: func(req providers.GenerateRequest) string {
			if strings.Contains(req.Messages[1].Content, "CASE_AGREE") {
				return `{"decision":"escalate","confidence":0.9}`
			}
			return `{"decision":"escalate","confidence":0.88,"rationale":"disagrees with billing"}`
		},
	}
	providers.Register(primary)
	providers.Register(reviewer)
	defer providers.Clear()

	ctx := t.Context()
	exec, s := newDecisionTestExecutor(t)

	// 1. Bool decision drives deterministic downstream branch.
	classify := core.NewTask("classify", "wf-bool", "decision.classify", "", map[string]any{"text": "CASE_BOOL_TRUE"}, nil)
	classify.Provider, classify.Model = "dec-primary", "lite-1"
	classify.Options = &core.ExecutionOptions{Decision: &core.DecisionSpec{Kind: "bool", MinConfidence: 0.7}}

	trueBranch := core.NewTask("on-true", "wf-bool", "file.create", "", map[string]any{"name": "yes.txt", "mediaType": "text/plain", "content": "urgent"}, []string{"classify"})
	trueBranch.Options = &core.ExecutionOptions{When: &core.BranchCondition{Source: core.OutputReference{TaskID: "classify", Path: []string{"decision"}}, Operator: "equals", Value: true}}

	falseBranch := core.NewTask("on-false", "wf-bool", "file.create", "", map[string]any{"name": "no.txt", "mediaType": "text/plain", "content": "normal"}, []string{"classify"})
	falseBranch.Options = &core.ExecutionOptions{When: &core.BranchCondition{Source: core.OutputReference{TaskID: "classify", Path: []string{"decision"}}, Operator: "equals", Value: false}}

	wf := testWorkflow(t, "wf-bool", classify, trueBranch, falseBranch)
	if err := exec.Execute(ctx, wf); err != nil {
		t.Fatalf("bool decision workflow failed: %v", err)
	}
	if trueBranch.GetStatus() != core.TaskCompleted || falseBranch.GetStatus() != core.TaskSkipped {
		t.Fatalf("expected true branch COMPLETED and false SKIPPED, got true=%s false=%s", trueBranch.GetStatus(), falseBranch.GetStatus())
	}

	// 2. Invalid closed-set label with onInvalid=review routes to REVIEW with decision=null.
	invTask := core.NewTask("inv", "wf-inv", "decision.classify", "", map[string]any{"text": "CASE_INVALID"}, nil)
	invTask.Provider, invTask.Model = "dec-primary", "lite-1"
	invSpec := core.DecisionSpec{Kind: "enum", Labels: []string{"billing", "technical", "escalate"}, OnInvalid: "review"}
	res, err := exec.ExecuteDecision(ctx, NewExecutionContext("wf-inv", core.NewArtifactRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy()), invTask, invSpec, invTask.Input)
	if err != nil {
		t.Fatalf("expected review handling on invalid label, got err: %v", err)
	}
	if res.Outcome != DecisionOutcomeReview || !res.Invalid || !res.NeedsReview || res.Decision != nil {
		t.Fatalf("unexpected invalid->review result: %+v", res)
	}

	// 3. Invalid label with onInvalid=fail returns error.
	failSpec := core.DecisionSpec{Kind: "enum", Labels: []string{"billing", "technical", "escalate"}, OnInvalid: "fail"}
	if _, err := exec.ExecuteDecision(ctx, nil, invTask, failSpec, invTask.Input); err == nil {
		t.Fatal("expected error for invalid label with onInvalid=fail")
	}

	// 4. Low confidence with allowAbstain=true yields ABSTAIN and decision=null.
	lowTask := core.NewTask("low", "wf-low", "decision.classify", "", map[string]any{"text": "CASE_LOW_CONF"}, nil)
	lowTask.Provider, lowTask.Model = "dec-primary", "lite-1"
	lowSpec := core.DecisionSpec{Kind: "enum", Labels: []string{"billing", "technical"}, MinConfidence: 0.7, AllowAbstain: true}
	lowRes, err := exec.ExecuteDecision(ctx, nil, lowTask, lowSpec, lowTask.Input)
	if err != nil || lowRes.Outcome != DecisionOutcomeAbstain || !lowRes.Abstained || lowRes.Decision != nil {
		t.Fatalf("unexpected low-confidence abstain result: %+v (%v)", lowRes, err)
	}

	// 5. Cross-check reviewer disagreement routes to REVIEW and records both votes + versions.
	disTask := core.NewTask("dis", "wf-dis", "decision.classify", "", map[string]any{"text": "CASE_DISAGREE"}, nil)
	disTask.Provider, disTask.Model = "dec-primary", "lite-1"
	disSpec := core.DecisionSpec{
		Kind:       "enum",
		Labels:     []string{"billing", "escalate"},
		OnDisagree: "review",
		Reviewers:  []core.DecisionReviewer{{ID: "sec-rev", Provider: "dec-reviewer", Model: "rev-2", Version: "v2"}},
	}
	disRes, err := exec.ExecuteDecision(ctx, nil, disTask, disSpec, disTask.Input)
	if err != nil {
		t.Fatalf("expected REVIEW on disagreement, got err: %v", err)
	}
	if disRes.Outcome != DecisionOutcomeReview || !disRes.Disagreed || disRes.Consensus || !disRes.NeedsReview || disRes.Decision != nil || len(disRes.Votes) != 2 {
		t.Fatalf("unexpected disagreement result: %+v", disRes)
	}
	if disRes.Votes[1].Reviewer != "sec-rev" || disRes.Votes[1].Version != "v2" {
		t.Fatalf("missing reviewer attribution: %+v", disRes.Votes)
	}

	// 6. Disagreement with onDisagree=fail fails closed.
	disSpec.OnDisagree = "fail"
	if failRes, err := exec.ExecuteDecision(ctx, nil, disTask, disSpec, disTask.Input); err == nil || failRes.Outcome != DecisionOutcomeDisagreed {
		t.Fatalf("expected DISAGREED error, got %+v (%v)", failRes, err)
	}

	// 7. Agreement keeps DECIDED with consensus=true.
	agreeTask := core.NewTask("agr", "wf-agr", "decision.classify", "", map[string]any{"text": "CASE_AGREE"}, nil)
	agreeTask.Provider, agreeTask.Model = "dec-primary", "lite-1"
	agreeRes, err := exec.ExecuteDecision(ctx, nil, agreeTask, disSpec, agreeTask.Input)
	if err != nil || agreeRes.Outcome != DecisionOutcomeDecided || !agreeRes.Consensus || agreeRes.Disagreed || agreeRes.Decision != "escalate" {
		t.Fatalf("unexpected consensus result: %+v (%v)", agreeRes, err)
	}

	// Verify DECISION_RECORDED event persisted in workflow trace.
	trace, err := s.ReadTrace(ctx, wf.RunID, "", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	sawEvent := false
	for _, ev := range trace {
		if ev.Type == string(events.DecisionRecorded) && ev.Payload["model"] == "lite-1" {
			sawEvent = true
			break
		}
	}
	if !sawEvent {
		t.Fatalf("expected DECISION_RECORDED event in run trace, got %d events", len(trace))
	}
}

func TestDecisionEvaluateStepAndEdgeCases(t *testing.T) {
	p := &decisionFakeProvider{
		name: "dec-edge",
		reply: func(req providers.GenerateRequest) string {
			s := req.Messages[1].Content
			switch {
			case strings.Contains(s, "ABSTAIN_ME"):
				return `{"decision":null,"abstain":true,"confidence":0.1}`
			case strings.Contains(s, "BAD_JSON"):
				return `plain prose not json`
			case strings.Contains(s, "LOW_REVIEW"):
				return `{"decision":true,"confidence":0.2}`
			default:
				return `{"decision":true,"confidence":0.9}`
			}
		},
	}
	providers.Register(p)
	defer providers.Clear()

	ctx := t.Context()
	exec, _ := newDecisionTestExecutor(t)

	// 1. Abstain never triggers true or false branch; abstained==true branch runs.
	dec := core.NewTask("d", "wf-abs", "decision.classify", "", map[string]any{"text": "ABSTAIN_ME"}, nil)
	dec.Provider, dec.Model = "dec-edge", "lite-1"
	dec.Options = &core.ExecutionOptions{Decision: &core.DecisionSpec{Kind: "bool", AllowAbstain: true}}
	bTrue := core.NewTask("bt", "wf-abs", "file.create", "", map[string]any{"name": "t.txt", "mediaType": "text/plain", "content": "t"}, []string{"d"})
	bTrue.Options = &core.ExecutionOptions{When: &core.BranchCondition{Source: core.OutputReference{TaskID: "d", Path: []string{"decision"}}, Operator: "equals", Value: true}}
	bFalse := core.NewTask("bf", "wf-abs", "file.create", "", map[string]any{"name": "f.txt", "mediaType": "text/plain", "content": "f"}, []string{"d"})
	bFalse.Options = &core.ExecutionOptions{When: &core.BranchCondition{Source: core.OutputReference{TaskID: "d", Path: []string{"decision"}}, Operator: "equals", Value: false}}
	bAbs := core.NewTask("ba", "wf-abs", "file.create", "", map[string]any{"name": "a.txt", "mediaType": "text/plain", "content": "a"}, []string{"d"})
	bAbs.Options = &core.ExecutionOptions{When: &core.BranchCondition{Source: core.OutputReference{TaskID: "d", Path: []string{"abstained"}}, Operator: "equals", Value: true}}
	if err := exec.Execute(ctx, testWorkflow(t, "wf-abs", dec, bTrue, bFalse, bAbs)); err != nil {
		t.Fatal(err)
	}
	if bTrue.GetStatus() != core.TaskSkipped || bFalse.GetStatus() != core.TaskSkipped || bAbs.GetStatus() != core.TaskCompleted {
		t.Fatalf("abstain branch leak: true=%s false=%s abs=%s", bTrue.GetStatus(), bFalse.GetStatus(), bAbs.GetStatus())
	}

	// 2. onInvalid=abstain.
	badTask := core.NewTask("bad", "wf-bad", "decision.classify", "", map[string]any{"text": "BAD_JSON"}, nil)
	badTask.Provider, badTask.Model = "dec-edge", "lite-1"
	badRes, err := exec.ExecuteDecision(ctx, nil, badTask, core.DecisionSpec{Kind: "bool", OnInvalid: "abstain"}, badTask.Input)
	if err != nil || badRes.Outcome != DecisionOutcomeAbstain || !badRes.Invalid || !badRes.Abstained || badRes.Decision != nil {
		t.Fatalf("unexpected onInvalid=abstain result: %+v (%v)", badRes, err)
	}

	// 3. minConfidence with allowAbstain=false routes to REVIEW.
	lowRev := core.NewTask("lr", "wf-lr", "decision.classify", "", map[string]any{"text": "LOW_REVIEW"}, nil)
	lowRev.Provider, lowRev.Model = "dec-edge", "lite-1"
	lrRes, err := exec.ExecuteDecision(ctx, nil, lowRev, core.DecisionSpec{Kind: "bool", MinConfidence: 0.7, AllowAbstain: false}, lowRev.Input)
	if err != nil || lrRes.Outcome != DecisionOutcomeReview || !lrRes.NeedsReview || lrRes.Decision != nil {
		t.Fatalf("unexpected low-conf->review result: %+v (%v)", lrRes, err)
	}

	// 4. Reviewer missing/unavailable marks disagreed=true (never silent consensus).
	revErrRes, err := exec.ExecuteDecision(ctx, nil, lowRev, core.DecisionSpec{
		Kind: "bool", OnDisagree: "review",
		Reviewers: []core.DecisionReviewer{{ID: "missing-rev", Provider: "nonexistent", Model: "m"}},
	}, map[string]any{"text": "OK"})
	if err != nil || !revErrRes.Disagreed || revErrRes.Consensus || revErrRes.Outcome != DecisionOutcomeReview || revErrRes.Decision != nil {
		t.Fatalf("expected disagreed REVIEW on unavailable reviewer, got %+v (%v)", revErrRes, err)
	}

	// 5. decision.evaluate workflow step.
	evalTask := core.NewTask("ev", "wf-eval", "decision.evaluate", "", map[string]any{
		"decision": map[string]any{"kind": "bool", "allowAbstain": true},
		"fixture": []any{
			map[string]any{"id": "1", "input": map[string]any{"text": "OK"}, "expected": true},
			map[string]any{"id": "2", "input": map[string]any{"text": "ABSTAIN_ME"}, "expected": false},
		},
	}, nil)
	evalTask.Provider, evalTask.Model = "dec-edge", "lite-1"
	if err := exec.Execute(ctx, testWorkflow(t, "wf-eval", evalTask)); err != nil {
		t.Fatalf("decision.evaluate workflow failed: %v", err)
	}
	if out := evalTask.GetOutput(); out["total"] != float64(2) || out["correct"] != float64(1) || out["abstained"] != float64(1) {
		t.Fatalf("unexpected decision.evaluate output: %+v", out)
	}
}

