package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestWorkflowPageStatusFilterAndTotal(t *testing.T) {
	srv := newTestServer(t, store.NewMemoryStore())
	handler := srv.Routes()

	for i := 1; i <= 52; i++ {
		id := fmt.Sprintf("wf-%03d", i)
		wf := store.WorkflowRecord{ID: id, Name: fmt.Sprintf("Flow %03d", i), Status: "PENDING"}
		if i == 52 {
			wf.Status = "COMPLETED"
		}
		if err := srv.store.SaveDefinition(t.Context(), store.Definition{Workflow: wf}, false); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workflows?limit=10&status=COMPLETED", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var page struct {
		Items []store.WorkflowRecord `json:"items"`
		Total int                    `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != "wf-052" {
		t.Fatalf("expected wf-052 with total=1, got total=%d items=%v", page.Total, page.Items)
	}

	badReq := httptest.NewRequest(http.MethodGet, "/api/v1/workflows?status=BOGUS", nil)
	badRec := httptest.NewRecorder()
	handler.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid status, got %d", badRec.Code)
	}
}

func TestMetricsIncludesPublishedCatalogAgentCount(t *testing.T) {
	srv := newTestServer(t, store.NewMemoryStore())
	handler := srv.Routes()

	spec := core.AgentSpec{ID: "cat-one", Name: "Catalog One", Role: "EXECUTOR", Provider: "test", Model: "m1"}
	v, err := srv.store.SaveAgentVersion(t.Context(), spec, "owner")
	if err != nil {
		t.Fatalf("save agent version: %v", err)
	}
	if _, err := srv.store.PublishAgentVersion(t.Context(), spec.ID, v.Version); err != nil {
		t.Fatalf("publish agent version: %v", err)
	}
	// Draft agent must NOT be counted as published.
	if _, err := srv.store.SaveAgentVersion(t.Context(), core.AgentSpec{ID: "draft-two", Name: "Draft Two", Role: "EXECUTOR", Provider: "test", Model: "m1"}, "owner"); err != nil {
		t.Fatalf("save draft: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/metrics", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := payload["catalogAgents"]; got != float64(1) {
		t.Fatalf("expected catalogAgents=1, got %v", got)
	}
}

func TestDeleteSessionClearsCookieAndRequiresCSRF(t *testing.T) {
	t.Setenv("API_KEY", "test-owner-secret-key-1234567890")
	srv := newTestServer(t, store.NewMemoryStore())
	handler := srv.Routes()

	loginBody, _ := json.Marshal(map[string]string{"apiKey": "test-owner-secret-key-1234567890"})
	loginReq := httptest.NewRequest(http.MethodPost, "http://example.test/api/v1/session", bytes.NewReader(loginBody))
	loginReq.Header.Set("Origin", "http://example.test")
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	cookies := loginRec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("expected session cookie")
	}
	var session struct {
		CSRFToken string `json:"csrfToken"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &session)

	// Missing CSRF token must be rejected.
	noCSRF := httptest.NewRequest(http.MethodDelete, "http://example.test/api/v1/session", nil)
	noCSRF.Header.Set("Origin", "http://example.test")
	noCSRF.AddCookie(cookies[0])
	noCSRFRec := httptest.NewRecorder()
	handler.ServeHTTP(noCSRFRec, noCSRF)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF, got %d", noCSRFRec.Code)
	}

	// Valid CSRF clears cookie and returns authenticated=false.
	logout := httptest.NewRequest(http.MethodDelete, "http://example.test/api/v1/session", nil)
	logout.Header.Set("Origin", "http://example.test")
	logout.Header.Set("X-CSRF-Token", session.CSRFToken)
	logout.AddCookie(cookies[0])
	logoutRec := httptest.NewRecorder()
	handler.ServeHTTP(logoutRec, logout)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("logout failed: %d %s", logoutRec.Code, logoutRec.Body.String())
	}
	var expired bool
	for _, c := range logoutRec.Result().Cookies() {
		if c.Name == sessionCookie && c.MaxAge < 0 {
			expired = true
		}
	}
	if !expired {
		t.Fatal("expected session cookie to be expired on DELETE /api/v1/session")
	}
}
