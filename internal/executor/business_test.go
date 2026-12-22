package executor

import (
	"bytes"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestCRMAndCombinedReportSchemaDriftStaleAndPartialOutage(t *testing.T) {
	const token = "crm-secret-token-555"
	var crmMode atomic.Int32
	var gotIfMatch atomic.Value

	crmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		gotIfMatch.Store(r.Header.Get("If-Match"))
		w.Header().Set("Content-Type", "application/json")
		switch crmMode.Load() {
		case 1:
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"etag mismatch"}`))
		case 2:
			w.WriteHeader(http.StatusInternalServerError)
		case 3:
			_, _ = w.Write([]byte(`{"id":"c1","echo":"` + token + `"}`))
		default:
			w.Header().Set("ETag", `"v2"`)
			_, _ = w.Write([]byte(`{"id":"c1","email":"ada@acme.test","name":"Ada"}`))
		}
	}))
	defer crmSrv.Close()

	staleTS := time.Now().UTC().Add(-48 * time.Hour).Format(time.RFC3339)
	repSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/finance":
			_, _ = w.Write([]byte(`{"asOf":"` + time.Now().UTC().Format(time.RFC3339) + `","rows":[{"month":"2026-12","revenue":"100k","secret":"drop-me"}]}`))
		case "/analytics":
			_, _ = w.Write([]byte(`{"asOf":"` + staleTS + `","rows":[{"campaign":"Q4","clicks":420}]}`))
		case "/outage":
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer repSrv.Close()
	repURL, _ := url.Parse(repSrv.URL)

	ctx := t.Context()
	s := store.NewMemoryStore()
	master := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{61}, 32))
	vault, err := secrets.NewVault(s, master)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().UTC().Add(time.Hour)
	seed := func(id string, scopes []string) {
		_ = vault.PutConnectorGrant(ctx, "conn-"+id, "", "generic_oauth", secrets.OAuthTokenBundle{
			AccessToken: token, ExpiresAt: exp, Scopes: scopes,
		})
		_, _ = s.PutConnectorGrant(ctx, store.ConnectorGrant{
			ID: id, Provider: "generic_oauth", GrantType: store.GrantTeam,
			AuthURL: "https://crm.test/auth", TokenURL: "https://crm.test/token",
			ClientID: "cid", CredentialID: "conn-" + id, RequestedScopes: scopes, GrantedScopes: scopes,
			Status: store.ConnectorConnected, ExpiresAt: &exp,
		})
	}
	seed("crm-ro", []string{crmReadScope})
	seed("crm-rw", []string{crmReadScope, crmWriteScope})

	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)
	exec.SetConnectorTokenResolver(vault)

	// 1. CRM lookup succeeds with read scope; upsert blocked with read-only scope.
	lk := core.NewTask("lk", "wf-crm-1", "crm.lookup", "", map[string]any{
		"connectorId": "crm-ro", "baseUrl": crmSrv.URL, "email": "ada@acme.test",
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-crm-1", lk)); err != nil || lk.Output["found"] != true || lk.Output["etag"] != `"v2"` {
		t.Fatalf("crm.lookup failed: err=%v out=%#v", err, lk.Output)
	}
	if err := exec.Execute(ctx, testWorkflow(t, "wf-crm-ro", core.NewTask("u", "wf-crm-ro", "crm.upsert", "", map[string]any{
		"connectorId": "crm-ro", "baseUrl": crmSrv.URL, "email": "ada@acme.test",
	}, nil))); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected read-only crm.upsert blocked, got %v", err)
	}

	// 2. Governed upsert sends If-Match; 409 -> ErrConflict; 500 -> UNCERTAIN; secret echo sanitized.
	up := core.NewTask("u", "wf-crm-up", "crm.upsert", "", map[string]any{
		"connectorId": "crm-rw", "baseUrl": crmSrv.URL, "contactId": "c1", "expectedEtag": `"v1"`,
		"fields": map[string]any{"stage": "proposal"},
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-crm-up", up)); err != nil || gotIfMatch.Load() != `"v1"` {
		t.Fatalf("crm.upsert failed: err=%v ifMatch=%v", err, gotIfMatch.Load())
	}
	crmMode.Store(1)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-crm-409", core.NewTask("u", "wf-crm-409", "crm.upsert", "", map[string]any{
		"connectorId": "crm-rw", "baseUrl": crmSrv.URL, "contactId": "c1", "expectedEtag": `"stale"`,
	}, nil))); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict on 409, got %v", err)
	}
	crmMode.Store(2)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-crm-500", core.NewTask("u", "wf-crm-500", "crm.upsert", "", map[string]any{
		"connectorId": "crm-rw", "baseUrl": crmSrv.URL, "contactId": "c1",
	}, nil))); !errors.Is(err, store.ErrEffectUncertain) && !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("expected UNCERTAIN on 500, got %v", err)
	}
	crmMode.Store(3)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-crm-ec", core.NewTask("u", "wf-crm-ec", "crm.upsert", "", map[string]any{
		"connectorId": "crm-rw", "baseUrl": crmSrv.URL, "contactId": "c1",
	}, nil))); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("expected sanitized secret echo error, got %v", err)
	}

	// 3. report.combine surfaces schema drift, stale source, partial outage, redaction, and F05 export.
	rep := core.NewTask("rep", "wf-rep", "report.combine", "", map[string]any{
		"title":             "Weekly Exec",
		"allowedHosts":      []any{repURL.Host},
		"allowLoopbackTest": true,
		"exportFormat":      "json",
		"sources": []any{
			map[string]any{
				"name": "Finance", "kind": "finance", "url": repSrv.URL + "/finance",
				"expectedSchema": map[string]any{"month": "string", "revenue": "number", "margin": "number"},
			},
			map[string]any{
				"name": "Analytics", "kind": "analytics", "url": repSrv.URL + "/analytics", "maxAgeSeconds": 3600,
			},
			map[string]any{
				"name": "SheetMetrics", "kind": "sheets",
				"rows": []any{map[string]any{"mrr": 12000}},
			},
			map[string]any{
				"name": "Campaigns", "kind": "campaign", "url": repSrv.URL + "/outage",
			},
		},
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-rep", rep)); err != nil {
		t.Fatalf("report.combine failed: %v", err)
	}
	if rep.Output["partialOutage"] != true || rep.Output["hasSchemaDrift"] != true || rep.Output["hasStaleSources"] != true || rep.Output["healthySourceCount"] != 3 || rep.Output["failedSourceCount"] != 1 {
		t.Fatalf("unexpected report flags: %#v", rep.Output)
	}
	fh := rep.Output["fileHandle"].(core.FileHandle)
	saved, err := s.ReadFile(ctx, fh)
	if err != nil || bytes.Contains(saved.Data, []byte("drop-me")) || !bytes.Contains(saved.Data, []byte("type_changed")) {
		t.Fatalf("unexpected exported report: err=%v data=%s", err, saved.Data)
	}
}

func TestReportUnknownFreshness(t *testing.T) {
	ctx := t.Context()
	e := newLifecycleExecutor(store.NewMemoryStore(), nil)
	now := time.Now().UTC()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/malformed" {
			_, _ = w.Write([]byte(`{"asOf":42,"rows":[{"value":1}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"asOf":"` + time.Now().UTC().Format(time.RFC3339Nano) + `","rows":[{"value":1}]}`))
	}))
	defer source.Close()
	rows := []any{map[string]any{"value": 1}}
	task := core.NewTask("report", "report-freshness", "report.combine", "", map[string]any{
		"allowLoopbackTest": true,
		"sources": []any{
			map[string]any{"name": "omitted", "rows": rows, "maxAgeSeconds": 3600},
			map[string]any{"name": "invalid", "rows": rows, "maxAgeSeconds": 3600, "asOf": "not-a-date"},
			map[string]any{"name": "future", "rows": rows, "maxAgeSeconds": 3600, "asOf": now.Add(time.Hour).Format(time.RFC3339)},
			map[string]any{"name": "no policy", "rows": rows, "asOf": now.Format(time.RFC3339)},
			map[string]any{"name": "fresh", "rows": rows, "maxAgeSeconds": 3600, "asOf": now.Add(-time.Minute).Format(time.RFC3339)},
			map[string]any{"name": "stale", "rows": rows, "maxAgeSeconds": 3600, "asOf": now.Add(-2 * time.Hour).Format(time.RFC3339)},
			map[string]any{"name": "failed"},
			map[string]any{"name": "on receipt", "url": source.URL, "maxAgeSeconds": 3600},
			map[string]any{"name": "invalid metadata", "url": source.URL + "/malformed", "maxAgeSeconds": 3600},
		},
	}, nil)
	if err := e.Execute(ctx, testWorkflow(t, task.WorkflowID, task)); err != nil {
		t.Fatal(err)
	}
	results, _ := task.GetOutput()["sources"].([]map[string]any)
	if len(results) != 9 {
		t.Fatalf("unexpected report sources: %+v", task.GetOutput())
	}
	for i, want := range []string{"unknown", "unknown", "unknown", "unknown", "fresh", "stale", "unknown", "fresh", "unknown"} {
		if results[i]["freshness"] != want {
			t.Errorf("source %v freshness = %v, want %v", results[i]["name"], results[i]["freshness"], want)
		}
		if i != 6 && results[i]["stale"] != (want == "stale") {
			t.Errorf("source %v unexpectedly changed stale flag: %v", results[i]["name"], results[i]["stale"])
		}
	}
}
