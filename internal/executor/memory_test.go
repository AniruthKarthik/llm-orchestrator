package executor

import (
	"errors"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestMemoryWorkersProvenanceDedupConflictsAndScopeIsolation(t *testing.T) {
	ctx := t.Context()
	s := store.NewMemoryStore()
	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)

	// 1. Write workspace decision with provenance & automatic secret redaction.
	w1 := core.NewTask("mw1", "wf-mem-1", "memory.write", "", map[string]any{
		"scope": "workspace", "kind": "decision", "key": "vendor:contoso",
		"data":      map[string]any{"approved": true, "note": "Bearer leaked-mem-secret", "api_key": "raw-k"},
		"tags":      []any{"vendor"},
		"sourceUrl": "https://vendor.example/contract",
	}, nil)
	if err := exec.Execute(WithActor(ctx, "analyst"), testWorkflow(t, "wf-mem-1", w1)); err != nil {
		t.Fatalf("memory.write failed: %v", err)
	}
	rec := w1.Output["record"].(core.MemoryRecord)
	if rec.Version != 1 || rec.Provenance.Actor != "analyst" || rec.Data["api_key"] != "[REDACTED]" || strings.Contains(rec.Data["note"].(string), "leaked-mem-secret") {
		t.Fatalf("unexpected memory record: %+v", rec)
	}

	// 2. Content deduplication skips creating a duplicate entry under a new key.
	wDup := core.NewTask("mwdup", "wf-mem-dup", "memory.write", "", map[string]any{
		"scope": "workspace", "kind": "decision", "key": "vendor:contoso-copy",
		"deduplicateByContent": true,
		"data":                 map[string]any{"approved": true, "note": "Bearer leaked-mem-secret", "api_key": "raw-k"},
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-mem-dup", wDup)); err != nil {
		t.Fatal(err)
	}
	if wDup.Output["duplicate"] != true {
		t.Fatalf("expected content deduplication hit, got %#v", wDup.Output)
	}

	// 3. Stale update fails with ErrConflict; matching expectedVersion increments to v2.
	if err := exec.Execute(ctx, testWorkflow(t, "wf-mem-stale", core.NewTask("u1", "wf-mem-stale", "memory.write", "", map[string]any{
		"scope": "workspace", "kind": "decision", "key": "vendor:contoso", "expectedVersion": 5,
		"data": map[string]any{"approved": false},
	}, nil))); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
	u2 := core.NewTask("u2", "wf-mem-upd", "memory.write", "", map[string]any{
		"scope": "workspace", "kind": "decision", "key": "vendor:contoso", "expectedVersion": 1,
		"data": map[string]any{"approved": true, "tier": "enterprise"},
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-mem-upd", u2)); err != nil {
		t.Fatal(err)
	}
	if u2.Output["record"].(core.MemoryRecord).Version != 2 {
		t.Fatalf("expected version 2, got %+v", u2.Output["record"])
	}

	// 4. Agent-private isolation across write, read, and delete.
	if err := exec.Execute(ctx, testWorkflow(t, "wf-mem-p1", core.NewTask("p1", "wf-mem-p1", "memory.write", "", map[string]any{
		"scope": "agent", "scopeId": "agent-a", "callerAgentId": "agent-a", "kind": "note", "key": "k1",
		"data": map[string]any{"msg": "secret-a"},
	}, nil))); err != nil {
		t.Fatal(err)
	}
	if err := exec.Execute(ctx, testWorkflow(t, "wf-mem-px", core.NewTask("px", "wf-mem-px", "memory.read", "", map[string]any{
		"scope": "agent", "scopeId": "agent-a", "callerAgentId": "agent-b",
	}, nil))); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected cross-agent read denied, got %v", err)
	}
	if err := exec.Execute(ctx, testWorkflow(t, "wf-mem-pd", core.NewTask("pd", "wf-mem-pd", "memory.write", "", map[string]any{
		"scope": "agent", "scopeId": "agent-a", "callerAgentId": "agent-b", "kind": "note", "key": "k2",
		"data": map[string]any{"msg": "poison"},
	}, nil))); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected cross-agent write denied, got %v", err)
	}
	rShared := core.NewTask("rs", "wf-mem-rs", "memory.read", "", map[string]any{
		"callerAgentId": "agent-b", "tag": "vendor",
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-mem-rs", rShared)); err != nil {
		t.Fatal(err)
	}
	if rShared.Output["count"] != 0 {
		// Updating v2 cleared tags above; reading without tag returns the 1 shared workspace record.
		t.Fatalf("expected 0 tagged after overwrite, got %#v", rShared.Output)
	}
	rAll := core.NewTask("ra", "wf-mem-ra", "memory.read", "", map[string]any{"callerAgentId": "agent-b"}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-mem-ra", rAll)); err != nil {
		t.Fatal(err)
	}
	if rAll.Output["count"] != 1 {
		t.Fatalf("agent-b should only read the 1 shared workspace record, got %#v", rAll.Output)
	}

	// 5. Bound agent task cannot spoof callerAgentId to read or write another agent's private memory.
	spoofWrite := core.NewTask("spw", "wf-mem-spw", "memory.write", "", map[string]any{
		"scope": "agent", "scopeId": "agent-a", "callerAgentId": "agent-a", "kind": "note", "key": "k-spoof",
		"data": map[string]any{"msg": "spoofed"},
	}, nil)
	spoofWrite.AgentID = "agent-b"
	if err := exec.Execute(ctx, testWorkflow(t, "wf-mem-spw", spoofWrite)); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("bound agent spoofed callerAgentId on memory.write: %v", err)
	}
	spoofRead := core.NewTask("spr", "wf-mem-spr", "memory.read", "", map[string]any{
		"scope": "agent", "scopeId": "agent-a", "callerAgentId": "agent-a",
	}, nil)
	spoofRead.AgentID = "agent-b"
	if err := exec.Execute(ctx, testWorkflow(t, "wf-mem-spr", spoofRead)); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("bound agent spoofed callerAgentId on memory.read: %v", err)
	}

	// 5. Delete works for workspace owner/authorized caller.
	del := core.NewTask("d", "wf-mem-del", "memory.delete", "", map[string]any{"id": rec.ID}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-mem-del", del)); err != nil {
		t.Fatal(err)
	}
	if del.Output["deleted"] != true {
		t.Fatalf("expected deleted=true, got %#v", del.Output)
	}
}

