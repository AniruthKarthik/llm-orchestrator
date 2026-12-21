package executor

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestResearchCollectAllowlistRatePolicyDedupMemoryAndCSVExport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/leads.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"name":"Ada Lovelace","company":"Acme","email":"ADA@ACME.TEST","summary":"CTO Bearer leaked-research-secret"},
				{"name":"Ada Lovelace","company":"Acme","email":"ada@acme.test","summary":"Duplicate row"}
			]`))
		case "/profile.html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><title>Beta Corp</title><script>alert(1)</script></head><body><h1>Cloud Platform</h1><p>Enterprise automation vendor.</p></body></html>`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	host := u.Host

	ctx := t.Context()
	s := store.NewMemoryStore()
	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)

	// 1. Denied destinations, rate limit, data-use policy, and outbound contact bypass rejected pre-HTTP.
	for name, input := range map[string]any{
		"missing allowedHosts": map[string]any{"sources": []any{srv.URL + "/leads.json"}, "allowLoopbackTest": true},
		"unlisted host":        map[string]any{"sources": []any{srv.URL + "/leads.json"}, "allowedHosts": []any{"allowed.example"}, "allowLoopbackTest": true},
		"metadata IP blocked":  map[string]any{"sources": []any{"https://169.254.169.254/latest"}, "allowedHosts": []any{"169.254.169.254"}},
		"non-loopback http":    map[string]any{"sources": []any{"http://example.com/leads"}, "allowedHosts": []any{"example.com"}},
		"prohibited dataUse":   map[string]any{"records": []any{map[string]any{"company": "X"}}, "dataUse": "resale"},
		"rate limit exceeded":  map[string]any{"sources": []any{srv.URL + "/a", srv.URL + "/b"}, "allowedHosts": []any{host}, "allowLoopbackTest": true, "maxRequestsPerRun": 1},
		"outbound bypass":      map[string]any{"records": []any{map[string]any{"company": "X"}}, "sendEmail": true},
	} {
		if err := exec.Execute(ctx, testWorkflow(t, "wf-res-bad", core.NewTask("r", "wf-res-bad", "research.collect", "", input.(map[string]any), nil))); err == nil {
			t.Fatalf("%s: expected error", name)
		}
	}

	// 2. Collect mixed JSON + HTML, deduplicate, redact secrets, store in shared memory, and export CSV file handle.
	task := core.NewTask("r1", "wf-res-ok", "research.collect", "", map[string]any{
		"sources": []any{
			map[string]any{"url": srv.URL + "/leads.json", "label": "Leads"},
			map[string]any{"url": srv.URL + "/profile.html", "label": "Beta Corp"},
		},
		"allowedHosts":      []any{host},
		"allowLoopbackTest": true,
		"dataUse":           "lead_research",
		"minIntervalMs":     10,
		"storeInMemory":     true,
		"exportFormat":      "csv",
		"exportName":        "leads.csv",
	}, nil)
	if err := exec.Execute(WithActor(ctx, "analyst"), testWorkflow(t, "wf-res-ok", task)); err != nil {
		t.Fatalf("research.collect failed: %v", err)
	}
	if task.Output["count"] != 2 || task.Output["skippedDuplicates"] != 1 {
		t.Fatalf("expected 2 unique records and 1 skipped duplicate, got %#v", task.Output)
	}

	// Verify stored in K01 shared workspace memory with provenance and redaction.
	mems, err := s.ListMemories(ctx, core.MemoryQuery{Scope: core.MemoryScopeWorkspace, Kind: core.MemoryKindResearch})
	if err != nil || len(mems) != 2 {
		t.Fatalf("expected 2 stored research memories, got %+v err=%v", mems, err)
	}
	for _, m := range mems {
		if m.Provenance.SourceURL == "" || !strings.Contains(m.Provenance.SourceRef, "retrievedAt=") {
			t.Fatalf("missing provenance on stored memory: %+v", m)
		}
		if strings.Contains(m.Data["summary"].(string), "leaked-research-secret") || strings.Contains(m.Data["summary"].(string), "alert(1)") {
			t.Fatalf("secret or script tag leaked into memory: %+v", m.Data)
		}
	}

	// Verify CSV export persisted as F05 FileHandle.
	handle := task.Output["fileHandle"].(core.FileHandle)
	file, err := s.ReadFile(ctx, handle)
	if err != nil || !bytes.Contains(file.Data, []byte("ada@acme.test")) || !bytes.Contains(file.Data, []byte("Beta Corp")) {
		t.Fatalf("unexpected CSV export: err=%v data=%q", err, file.Data)
	}
}

