package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestExecutionHistoryReplayCancelAndResume(t *testing.T) {
	providers.Register(fakeWorkflowProvider{})
	defer providers.Clear()
	server, storage := testServer(t)
	handler := server.Routes()
	const workflows = "/api/v1/workflows"
	const workflow = workflows + "/durable"
	const executions = "/api/v1/executions/"
	const def = `{"id":"durable","name":"Original","tasks":[
		{"id":"root","name":"Root","provider":"r1-fake","model":"fake-model","systemPrompt":"original root"},
		{"id":"child","name":"Child","provider":"r1-fake","model":"fake-model","systemPrompt":"original child","dependencies":["root"],"requiresApproval":true,"timeoutMs":6000}
	]}`
	sendRequest(t, handler, "POST", workflows, def, 201)
	start := func(handler http.Handler, path, key string) string {
		t.Helper()
		response := httptest.NewRecorder()
		req := httptest.NewRequest("POST", path, nil)
		req.Header.Set("Idempotency-Key", key)
		handler.ServeHTTP(response, req)
		if response.Code != 202 {
			t.Fatalf("execute %s: %d: %s", path, response.Code, response.Body.String())
		}
		var accepted struct{ RunID string }
		if err := json.Unmarshal(response.Body.Bytes(), &accepted); err != nil || accepted.RunID == "" {
			t.Fatalf("invalid execution response: %s (%v)", response.Body, err)
		}
		return accepted.RunID
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runID := start(handler, workflow+"/execute", "first")
	if replay := start(handler, workflow+"/execute", "first"); replay != runID {
		t.Fatal("duplicate request created a new run")
	}
	approval := awaitRunApproval(t, server.executor, runID)
	sendRequest(t, handler, "POST", executions+runID+"/cancel", "", 202)
	if err := server.executor.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	parent, err := storage.GetRun(ctx, runID)
	if err != nil || parent.Status != store.RunCanceled || len(parent.Artifacts) != 1 ||
		len(parent.Approvals) != 1 || parent.Approvals[0].ID != approval.ID || parent.Approvals[0].Status != store.ApprovalExpired {
		t.Fatalf("parent run: %+v (%v)", parent, err)
	}
	checkpoint, err := storage.GetRunCheckpoint(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	var progress struct {
		Version int             `json:"version"`
		Stage   *int            `json:"stage"`
		Tasks   json.RawMessage `json:"tasks"`
	}
	if err := json.Unmarshal(checkpoint.StateData, &progress); err != nil ||
		progress.Version != 2 || progress.Stage == nil || len(progress.Tasks) != 0 {
		t.Fatalf("expected compact run checkpoint: %s (%v)", checkpoint.StateData, err)
	}

	// Replay a delivered request after recreating the server, then edit the current workflow.
	restarted := newTestServer(t, storage)
	handler = restarted.Routes()
	if replay := start(handler, workflow+"/execute", "first"); replay != runID {
		t.Fatal("replay after restart created a run")
	}
	edited := strings.ReplaceAll(strings.ReplaceAll(def, "Original", "Edited"), "original ", "edited ")
	sendRequest(t, handler, "PUT", workflow, edited, 200)

	nextID := start(handler, executions+runID+"/resume", "continue")
	if nextID == runID {
		t.Fatal("continuation overwrote its parent")
	}
	nextApproval := awaitRunApproval(t, restarted.executor, nextID)
	sendRequest(t, handler, "POST", workflow+"/tasks/child/approve", `{"approvalId":"`+approval.ID+`"}`, 409)
	sendRequest(t, handler, "POST", workflow+"/tasks/child/approve", `{"approvalId":"`+nextApproval.ID+`"}`, 200)
	if err := restarted.executor.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	child, err := storage.GetRun(ctx, nextID)
	if err != nil || child.Status != store.RunCompleted || child.Definition.Workflow.Name != "Original" ||
		child.ParentID != runID || len(child.Artifacts) != 2 || len(child.Attempts) != 1 || child.Attempts[0].ID != "child" {
		t.Fatalf("resumed run: %+v (%v)", child, err)
	}
	record, err := storage.GetWorkflow(t.Context(), "durable")
	if err != nil || record.Name != "Edited" || record.RunID != "" || record.Status != "PENDING" {
		t.Fatalf("historical resume replaced the edited workflow: %+v (%v)", record, err)
	}
	parent, err = storage.GetRun(ctx, runID)
	if err != nil || parent.Status != store.RunCanceled || len(parent.Artifacts) != 1 {
		t.Fatalf("parent mutated: %+v (%v)", parent, err)
	}

	runs, err := storage.ListRuns(ctx, "durable", "", 1)
	if err != nil || len(runs) != 1 || runs[0].ID != nextID {
		t.Fatalf("latest runs: %+v (%v)", runs, err)
	}
	previous, err := storage.ListRuns(ctx, "durable", nextID, 1)
	if err != nil || len(previous) != 1 || previous[0].ID != runID {
		t.Fatalf("older runs: %+v (%v)", previous, err)
	}
	entries, err := storage.ListRunEvents(ctx, nextID, 100)
	if err != nil || len(entries) == 0 {
		t.Fatalf("no durable events: %v", err)
	}
	counts := make(map[string]int)
	for _, event := range entries {
		if event.RunID != nextID {
			t.Fatal("event from a different run")
		}
		counts[event.Type]++
	}
	if counts["WORKFLOW_STARTED"] != 1 || counts["WORKFLOW_COMPLETED"] != 1 || counts["TASK_COMPLETED"] != 1 {
		t.Fatalf("unexpected event delivery: %+v", counts)
	}
	sendRequest(t, handler, "GET", executions+nextID, "", 200)
	sendRequest(t, handler, "GET", executions+nextID+"/events", "", 200)
	sendRequest(t, handler, "GET", "/api/v1/artifacts?runId="+runID, "", 200)
}

func awaitRunApproval(t *testing.T, e *executor.Executor, runID string) executor.Approval {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, approval := range e.PendingApprovals() {
			if approval.RunID == runID {
				return approval
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("run %s did not request an approval", runID)
	return executor.Approval{}
}
