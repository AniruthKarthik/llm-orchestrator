package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type coordFakeProvider struct {
	name      string
	inFlight  atomic.Int32
	maxFlight atomic.Int32
	fn        func(ctx context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error)
}

func (p *coordFakeProvider) Name() string { return p.name }
func (p *coordFakeProvider) Capabilities() providers.Capabilities {
	return providers.Capabilities{}
}
func (p *coordFakeProvider) ListModels(context.Context) ([]string, error) {
	return []string{"m1"}, nil
}
func (p *coordFakeProvider) GenerateStream(context.Context, providers.GenerateRequest) (<-chan providers.StreamChunk, error) {
	return nil, nil
}
func (p *coordFakeProvider) Generate(ctx context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	cur := p.inFlight.Add(1)
	for {
		prev := p.maxFlight.Load()
		if cur <= prev || p.maxFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer p.inFlight.Add(-1)
	return p.fn(ctx, req)
}

type goalView struct {
	RunID      string                `json:"runId"`
	WorkflowID string                `json:"workflowId"`
	Status     string                `json:"status"`
	Error      string                `json:"error"`
	Result     map[string]any        `json:"result"`
	Handoffs   []store.HandoffRecord `json:"handoffs"`
}

func waitForGoal(t *testing.T, call func(key, method, path, body string, want int) *httptest.ResponseRecorder, key, runID string) goalView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		res := call(key, "GET", "/api/v1/goals/"+runID, "", 200)
		var view goalView
		if err := json.Unmarshal(res.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		if view.Status != store.RunQueued && view.Status != store.RunRunning {
			return view
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("goal %s did not finish in time", runID)
	return goalView{}
}

func seedSpecialistAgent(t *testing.T, call func(key, method, path, body string, want int) *httptest.ResponseRecorder, ownerKey, id, capability, prompt, provider string) {
	t.Helper()
	body := fmt.Sprintf(`{"id":%q,"name":%q,"role":"EXECUTOR","provider":%q,"model":"m1","systemPrompt":%q,"capabilities":[%q]}`,
		id, "Agent "+id, provider, prompt, capability)
	call(ownerKey, "POST", "/api/v1/catalog/agents", body, 201)
	call(ownerKey, "POST", "/api/v1/catalog/agents/"+id+"/versions/1/publish", "", 200)
}

func TestGoalCoordinationScaleParallelReplayAndRBAC(t *testing.T) {
	bothReady := make(chan struct{})
	var arrived atomic.Int32
	fp := &coordFakeProvider{
		name: "coord-fake",
		fn: func(ctx context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
			var combined strings.Builder
			for _, m := range req.Messages {
				combined.WriteString(m.Content)
			}
			// Wait until both parallel specialists enter Generate so parallelism is deterministic.
			if arrived.Add(1) == 2 {
				close(bothReady)
			}
			select {
			case <-bothReady:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			tag := "unknown"
			if strings.Contains(combined.String(), "SPEC_ALPHA") {
				tag = "alpha-v1"
			} else if strings.Contains(combined.String(), "SPEC_BETA") {
				tag = "beta-v1"
			}
			return &providers.GenerateResponse{
				Model:   req.Model,
				Content: fmt.Sprintf(`{"summary":%q}`, tag),
				Usage:   providers.TokenUsage{PromptTokens: 10, CompletionTokens: 10, TotalTokens: 20},
			}, nil
		},
	}
	providers.Register(fp)
	defer providers.Clear()

	server, storage := testServer(t)
	server.apiKey = "owner-key"
	h := server.Routes()

	call := func(key, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}

	opRes := call("owner-key", "POST", "/api/v1/members", `{"id":"op-1","role":"operator","kind":"user"}`, 201)
	rdRes := call("owner-key", "POST", "/api/v1/members", `{"id":"rd-1","role":"reader","kind":"user"}`, 201)
	var opGrant, rdGrant struct{ Key string }
	_ = json.Unmarshal(opRes.Body.Bytes(), &opGrant)
	_ = json.Unmarshal(rdRes.Body.Bytes(), &rdGrant)

	// Seed >=100 specialist definitions with no manual per-run assignment.
	for i := 0; i < 100; i++ {
		seedSpecialistAgent(t, call, "owner-key", fmt.Sprintf("spec-%03d", i), fmt.Sprintf("cap.%03d", i), fmt.Sprintf("SPEC_%03d", i), "coord-fake")
	}
	seedSpecialistAgent(t, call, "owner-key", "spec-alpha", "alpha.analyze", "SPEC_ALPHA", "coord-fake")
	seedSpecialistAgent(t, call, "owner-key", "spec-beta", "beta.summarize", "SPEC_BETA", "coord-fake")

	// RBAC: reader cannot start a goal.
	call(rdGrant.Key, "POST", "/api/v1/goals", `{"goal":"Run alpha.analyze and beta.summarize"}`, 403)

	// Capability discovery directly from goal text (no requiredCapabilities passed).
	startRes := call(opGrant.Key, "POST", "/api/v1/goals", `{"goal":"Please run alpha.analyze and beta.summarize for Q4"}`, 202)
	var plan struct {
		RunID      string `json:"runId"`
		WorkflowID string `json:"workflowId"`
		Selections []struct {
			Capability string `json:"capability"`
			AgentID    string `json:"agentId"`
			Version    int    `json:"version"`
		} `json:"selections"`
	}
	if err := json.Unmarshal(startRes.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Selections) != 2 {
		t.Fatalf("expected 2 discovered specialists, got %+v", plan.Selections)
	}

	view := waitForGoal(t, call, rdGrant.Key, plan.RunID)
	if view.Status != store.RunCompleted {
		t.Fatalf("goal failed: %+v", view)
	}
	if fp.maxFlight.Load() < 2 {
		t.Fatalf("expected parallel child execution (maxFlight >= 2), got %d", fp.maxFlight.Load())
	}
	if len(view.Handoffs) != 2 {
		t.Fatalf("expected 2 handoffs, got %d", len(view.Handoffs))
	}
	for _, hf := range view.Handoffs {
		if hf.Status != store.HandoffCompleted || hf.SelectedAgentVersion != 1 || hf.ParentRunID != plan.RunID || hf.Depth != 1 {
			t.Fatalf("unexpected handoff record: %+v", hf)
		}
		if !strings.Contains(hf.Reason, "catalog size 102") {
			t.Fatalf("expected catalog size 102 in selection reason, got %q", hf.Reason)
		}
		childRun, err := storage.GetRun(t.Context(), hf.ChildRunID)
		if err != nil {
			t.Fatalf("child run %s missing: %v", hf.ChildRunID, err)
		}
		if childRun.ParentID != plan.RunID || childRun.WorkflowID != plan.WorkflowID || childRun.Status != store.RunCompleted {
			t.Fatalf("bad child lineage: %+v", childRun.RunRecord)
		}
	}
	mergedMap, ok := view.Result["merged"].(map[string]any)
	if !ok || mergedMap["alpha.analyze"] == nil || mergedMap["beta.summarize"] == nil {
		t.Fatalf("expected merged results for both capabilities, got %+v", view.Result)
	}
	if pf, _ := view.Result["partialFailure"].(bool); pf {
		t.Fatalf("expected partialFailure=false, got %+v", view.Result)
	}

	// Publish v2 of spec-alpha and verify replay/read retains v1 decision & HANDOFF_RECORDED trace events.
	call("owner-key", "POST", "/api/v1/catalog/agents", `{"id":"spec-alpha","name":"Alpha V2","role":"EXECUTOR","provider":"coord-fake","model":"m1","systemPrompt":"SPEC_ALPHA_V2","capabilities":["alpha.analyze"]}`, 201)
	call("owner-key", "POST", "/api/v1/catalog/agents/spec-alpha/versions/2/publish", "", 200)

	replay := waitForGoal(t, call, rdGrant.Key, plan.RunID)
	foundV1 := false
	for _, hf := range replay.Handoffs {
		if hf.SelectedAgentID == "spec-alpha" && hf.SelectedAgentVersion == 1 {
			foundV1 = true
		}
	}
	if !foundV1 {
		t.Fatalf("replay lost selectedAgentVersion=1: %+v", replay.Handoffs)
	}
	traceRes := call(rdGrant.Key, "GET", "/api/v1/executions/"+plan.RunID+"/trace", "", 200)
	if !strings.Contains(traceRes.Body.String(), "HANDOFF_RECORDED") {
		t.Fatalf("expected HANDOFF_RECORDED in trace: %s", traceRes.Body)
	}
}

func TestGoalCoordinationFailuresCancellationAndLimits(t *testing.T) {
	startedSlow := make(chan struct{}, 4)
	fp := &coordFakeProvider{
		name: "coord-limits-fake",
		fn: func(ctx context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
			var combined strings.Builder
			for _, m := range req.Messages {
				combined.WriteString(m.Content)
			}
			s := combined.String()
			if strings.Contains(s, "MODE_FAIL") {
				return nil, errors.New("boom specialist failure")
			}
			if strings.Contains(s, "MODE_SLOW") {
				select {
				case startedSlow <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}
			if strings.Contains(s, "MODE_TOKENS") {
				return &providers.GenerateResponse{
					Model:   req.Model,
					Content: `{"ok":true}`,
					Usage:   providers.TokenUsage{PromptTokens: 40, CompletionTokens: 40, TotalTokens: 80},
				}, nil
			}
			return &providers.GenerateResponse{
				Model:   req.Model,
				Content: `{"ok":true}`,
				Usage:   providers.TokenUsage{PromptTokens: 5, CompletionTokens: 5, TotalTokens: 10},
			}, nil
		},
	}
	providers.Register(fp)
	defer providers.Clear()

	server, _ := testServer(t)
	server.apiKey = "owner-key"
	h := server.Routes()

	call := func(key, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}

	seedSpecialistAgent(t, call, "owner-key", "ag-ok", "cap.ok", "MODE_OK", "coord-limits-fake")
	seedSpecialistAgent(t, call, "owner-key", "ag-fail", "cap.fail", "MODE_FAIL", "coord-limits-fake")
	seedSpecialistAgent(t, call, "owner-key", "ag-fail2", "cap.fail2", "MODE_FAIL", "coord-limits-fake")
	seedSpecialistAgent(t, call, "owner-key", "ag-slow", "cap.slow", "MODE_SLOW", "coord-limits-fake")
	seedSpecialistAgent(t, call, "owner-key", "ag-tok1", "cap.tok1", "MODE_TOKENS", "coord-limits-fake")
	seedSpecialistAgent(t, call, "owner-key", "ag-tok2", "cap.tok2", "MODE_TOKENS", "coord-limits-fake")

	start := func(body string) string {
		res := call("owner-key", "POST", "/api/v1/goals", body, 202)
		var out struct {
			RunID string `json:"runId"`
		}
		_ = json.Unmarshal(res.Body.Bytes(), &out)
		return out.RunID
	}

	// 1. Depth limit and MaxTasks limit.
	call("owner-key", "POST", "/api/v1/goals", `{"goal":"too deep","requiredCapabilities":["cap.ok"],"depth":2,"maxDepth":2}`, 400)
	call("owner-key", "POST", "/api/v1/goals", `{"goal":"too wide","requiredCapabilities":["cap.ok","cap.fail"],"maxTasks":1}`, 400)

	// 2. Partial failure (CONTINUE_ON_FAILURE): one ok, one fail, one missing capability.
	partialID := start(`{"goal":"partial","requiredCapabilities":["cap.ok","cap.fail","cap.missing"],"failurePolicy":"CONTINUE_ON_FAILURE"}`)
	partial := waitForGoal(t, call, "owner-key", partialID)
	if partial.Status != store.RunCompleted {
		t.Fatalf("expected COMPLETED on partial failure, got %+v", partial)
	}
	if pf, _ := partial.Result["partialFailure"].(bool); !pf {
		t.Fatalf("expected partialFailure=true, got %+v", partial.Result)
	}
	merged := partial.Result["merged"].(map[string]any)
	if merged["cap.ok"] == nil || merged["cap.fail"] == nil || merged["cap.missing"] == nil {
		t.Fatalf("expected merged entries for ok/fail/missing, got %+v", merged)
	}

	// 3. All delegated specialists fail -> parent FAILED.
	allFailID := start(`{"goal":"allfail","requiredCapabilities":["cap.fail","cap.fail2"],"failurePolicy":"CONTINUE_ON_FAILURE"}`)
	allFail := waitForGoal(t, call, "owner-key", allFailID)
	if allFail.Status != store.RunFailed {
		t.Fatalf("expected FAILED when all specialists fail, got %+v", allFail)
	}

	// 4. FAIL_FAST propagates cancellation to slow sibling and marks parent FAILED (not CANCELED).
	ffID := start(`{"goal":"failfast","requiredCapabilities":["cap.fail","cap.slow"],"failurePolicy":"FAIL_FAST"}`)
	ff := waitForGoal(t, call, "owner-key", ffID)
	if ff.Status != store.RunFailed {
		t.Fatalf("expected FAIL_FAST parent FAILED, got %+v", ff)
	}
	sawFailed, sawCanceled := false, false
	for _, hf := range ff.Handoffs {
		if hf.Capability == "cap.fail" && hf.Status == store.HandoffFailed {
			sawFailed = true
		}
		if hf.Capability == "cap.slow" && hf.Status == store.HandoffCanceled {
			sawCanceled = true
		}
	}
	if !sawFailed || !sawCanceled {
		t.Fatalf("expected cap.fail FAILED and cap.slow CANCELED, got %+v", ff.Handoffs)
	}

	// 5. External cancellation marks parent and running child CANCELED.
	cancelID := start(`{"goal":"cancelme","requiredCapabilities":["cap.slow"],"failurePolicy":"CONTINUE_ON_FAILURE"}`)
	select {
	case <-startedSlow:
	case <-time.After(2 * time.Second):
		t.Fatal("slow specialist never started")
	}
	call("owner-key", "POST", "/api/v1/goals/"+cancelID+"/cancel", "", 202)
	canceled := waitForGoal(t, call, "owner-key", cancelID)
	if canceled.Status != store.RunCanceled || len(canceled.Handoffs) != 1 || canceled.Handoffs[0].Status != store.HandoffCanceled {
		t.Fatalf("expected CANCELED parent and handoff, got %+v", canceled)
	}

	// 6. Timeout limit fails parent with deadline exceeded.
	timeoutID := start(`{"goal":"timeout","requiredCapabilities":["cap.slow"],"timeoutMs":150}`)
	timedOut := waitForGoal(t, call, "owner-key", timeoutID)
	if timedOut.Status != store.RunFailed || !strings.Contains(timedOut.Error, "deadline") {
		t.Fatalf("expected FAILED timeout, got %+v", timedOut)
	}

	// 7. Per-goal token budget enforcement.
	budgetID := start(`{"goal":"budget","requiredCapabilities":["cap.tok1","cap.tok2"],"maxTokens":100,"failurePolicy":"CONTINUE_ON_FAILURE"}`)
	budgeted := waitForGoal(t, call, "owner-key", budgetID)
	sawBudgetErr := false
	for _, hf := range budgeted.Handoffs {
		if hf.Status == store.HandoffFailed && strings.Contains(hf.Error, "budget") {
			sawBudgetErr = true
		}
	}
	if !sawBudgetErr {
		t.Fatalf("expected one child handoff FAILED with budget error, got %+v", budgeted.Handoffs)
	}
}

func TestGoalHTTPExplicitPlannerUnavailable(t *testing.T) {
	srv, s := testServer(t)
	r := httptest.NewRequest("POST", "/api/v1/goals", strings.NewReader(`{"goal":"Triage intake","usePlanner":true}`))
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, r)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "goal planner is unavailable") {
		t.Fatalf("wanted a planner availability error, got status %d and body %s", w.Code, w.Body)
	}
	runs, err := s.ListRuns(t.Context(), "", "", 10)
	if err != nil || len(runs) != 0 {
		t.Fatalf("unavailable planner admitted runs: %v (%v)", runs, err)
	}
}
