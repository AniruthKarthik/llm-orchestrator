package store

import (
	"errors"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

func TestDomainMemoryScopesConflictsRetentionAndTwoTenantIsolation(t *testing.T) {
	ctx := t.Context()
	tenantA := NewMemoryStore()
	tenantA.workspace = "acme"
	tenantB := NewMemoryStore()
	tenantB.workspace = "globex"

	// 1. Write workspace-shared research record with provenance into tenant A.
	ttl := time.Now().UTC().Add(time.Hour)
	saved, err := tenantA.PutMemory(ctx, core.MemoryRecord{
		Scope: core.MemoryScopeWorkspace,
		Kind:  core.MemoryKindResearch,
		Key:   "prospect:contoso",
		Data:  map[string]any{"company": "Contoso", "score": 88, "stage": "qualified"},
		Tags:  []string{"saas", "priority", "saas"},
		Provenance: core.MemoryProvenance{
			RunID: "run-1", WorkflowID: "wf-res", TaskID: "t1", Actor: "builder-1", SourceURL: "https://contoso.example/about",
		},
		ExpiresAt: &ttl,
	}, 0)
	if err != nil {
		t.Fatalf("PutMemory failed: %v", err)
	}
	if saved.Version != 1 || saved.WorkspaceID != "acme" || len(saved.Tags) != 2 || saved.DedupeHash == "" {
		t.Fatalf("unexpected saved record: %+v", saved)
	}

	// 2. Duplicate create returns ErrConflict.
	if _, err := tenantA.PutMemory(ctx, core.MemoryRecord{
		Scope: core.MemoryScopeWorkspace, Kind: core.MemoryKindResearch, Key: "prospect:contoso",
		Data: map[string]any{"company": "Contoso"},
	}, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate create, got %v", err)
	}

	// 3. Optimistic concurrency update succeeds with matching version, fails with stale version.
	updated, err := tenantA.PutMemory(ctx, core.MemoryRecord{
		Scope: core.MemoryScopeWorkspace, Kind: core.MemoryKindResearch, Key: "prospect:contoso",
		Data:       map[string]any{"company": "Contoso", "score": 95, "stage": "proposal"},
		Provenance: core.MemoryProvenance{RunID: "run-2", Actor: "specialist"},
	}, 1)
	if err != nil || updated.Version != 2 || updated.ID != saved.ID {
		t.Fatalf("expected version 2 update preserving ID, got %+v err=%v", updated, err)
	}
	if _, err := tenantA.PutMemory(ctx, core.MemoryRecord{
		Scope: core.MemoryScopeWorkspace, Kind: core.MemoryKindResearch, Key: "prospect:contoso",
		Data: map[string]any{"company": "Contoso", "score": 10},
	}, 1); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on stale expectedVersion, got %v", err)
	}

	// 4. Agent-private vs workspace-shared scope isolation.
	if _, err := tenantA.PutMemory(ctx, core.MemoryRecord{
		Scope: core.MemoryScopeAgent, ScopeID: "agent-a", Kind: core.MemoryKindNote, Key: "scratch",
		Data: map[string]any{"draft": "private note"},
	}, 0); err != nil {
		t.Fatal(err)
	}
	listB, err := tenantA.ListMemories(ctx, core.MemoryQuery{CallerAgentID: "agent-b"})
	if err != nil || len(listB) != 1 || listB[0].Scope != core.MemoryScopeWorkspace {
		t.Fatalf("agent-b must only see workspace memory, got %+v err=%v", listB, err)
	}
	listA, err := tenantA.ListMemories(ctx, core.MemoryQuery{CallerAgentID: "agent-a"})
	if err != nil || len(listA) != 2 {
		t.Fatalf("agent-a should see workspace + own private memory, got %+v err=%v", listA, err)
	}
	privOther, err := tenantA.ListMemories(ctx, core.MemoryQuery{Scope: core.MemoryScopeAgent, ScopeID: "agent-a", CallerAgentID: "agent-b"})
	if err != nil || len(privOther) != 0 {
		t.Fatalf("agent-b must not read agent-a private scope, got %+v err=%v", privOther, err)
	}

	// 5. Two-tenant isolation: tenant B sees nothing from tenant A.
	listTenantB, err := tenantB.ListMemories(ctx, core.MemoryQuery{IncludePrivate: true})
	if err != nil || len(listTenantB) != 0 {
		t.Fatalf("tenant B must be isolated from tenant A, got %+v err=%v", listTenantB, err)
	}

	// 6. Retention & pruning.
	soon := time.Now().UTC().Add(20 * time.Millisecond)
	expRec, err := tenantA.PutMemory(ctx, core.MemoryRecord{
		Scope: core.MemoryScopeWorkspace, Kind: core.MemoryKindContact, Key: "temp:lead",
		Data: map[string]any{"email": "temp@example.test"}, ExpiresAt: &soon,
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(35 * time.Millisecond)
	if _, err := tenantA.GetMemory(ctx, expRec.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired record should be hidden from GetMemory, got %v", err)
	}
	pruned, err := tenantA.PruneExpiredMemories(ctx, time.Now().UTC())
	if err != nil || pruned != 1 {
		t.Fatalf("expected 1 pruned expired record, got %d err=%v", pruned, err)
	}

	// 7. Deletion.
	if err := tenantA.DeleteMemory(ctx, saved.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tenantA.GetMemory(ctx, saved.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted record must return ErrNotFound, got %v", err)
	}
}

