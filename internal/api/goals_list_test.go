package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type goalsListFakeProvider struct{}

func (goalsListFakeProvider) Name() string                         { return "goals-list-fake" }
func (goalsListFakeProvider) Capabilities() providers.Capabilities { return providers.Capabilities{} }
func (goalsListFakeProvider) ListModels(context.Context) ([]string, error) {
	return []string{"g-1"}, nil
}
func (goalsListFakeProvider) GenerateStream(context.Context, providers.GenerateRequest) (<-chan providers.StreamChunk, error) {
	return nil, nil
}
func (goalsListFakeProvider) Generate(_ context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	return &providers.GenerateResponse{Model: req.Model, Content: "done"}, nil
}

func TestGoalsListFilterPaginationAndRBAC(t *testing.T) {
	providers.Register(goalsListFakeProvider{})
	defer providers.Clear()

	srv, s := testServer(t)
	srv.apiKey = "owner-key"
	h := srv.Routes()

	spec := core.AgentSpec{
		ID: "ag-goals", Name: "Goals Agent", Role: "EXECUTOR", SystemPrompt: "ok",
		Model: "g-1", Provider: "goals-list-fake", Capabilities: []string{"triage"},
	}
	if _, err := s.SaveAgentVersion(t.Context(), spec, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PublishAgentVersion(t.Context(), "ag-goals", 1); err != nil {
		t.Fatal(err)
	}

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

	rdRes := call("owner-key", "POST", "/api/v1/members", `{"id":"rd-goals","role":"reader","kind":"user"}`, 201)
	var rdGrant struct{ Key string }
	_ = json.Unmarshal(rdRes.Body.Bytes(), &rdGrant)

	call(rdGrant.Key, "POST", "/api/v1/goals", `{"goal":"Run triage"}`, 403)
	res1 := call("owner-key", "POST", "/api/v1/goals", `{"goal":"Run triage one","requiredCapabilities":["triage"]}`, 202)
	var plan1 struct {
		RunID string `json:"runId"`
	}
	_ = json.Unmarshal(res1.Body.Bytes(), &plan1)
	time.Sleep(120 * time.Millisecond)

	call("owner-key", "POST", "/api/v1/goals", `{"goal":"Run triage two","requiredCapabilities":["triage"]}`, 202)
	time.Sleep(120 * time.Millisecond)

	listRes := call(rdGrant.Key, "GET", "/api/v1/goals?limit=1", "", 200)
	var page struct {
		Goals      []map[string]any `json:"goals"`
		NextCursor string           `json:"nextCursor"`
		HasMore    bool             `json:"hasMore"`
	}
	if err := json.Unmarshal(listRes.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Goals) != 1 || !page.HasMore || page.NextCursor == "" {
		t.Fatalf("unexpected goals pagination: %+v", page)
	}

	detailRes := call(rdGrant.Key, "GET", "/api/v1/goals/"+plan1.RunID, "", 200)
	var detail struct {
		Goal string                  `json:"goal"`
		Plan *store.GoalPlanSnapshot `json:"plan"`
	}
	if err := json.Unmarshal(detailRes.Body.Bytes(), &detail); err != nil || detail.Goal != "Run triage one" || detail.Plan == nil {
		t.Fatalf("unexpected goal detail: %+v err=%v", detail, err)
	}

	fltRes := call(rdGrant.Key, "GET", "/api/v1/goals?status=FAILED", "", 200)
	var flt struct {
		Goals []map[string]any `json:"goals"`
	}
	_ = json.Unmarshal(fltRes.Body.Bytes(), &flt)
	if len(flt.Goals) != 0 {
		t.Fatalf("expected 0 FAILED goals, got %+v", flt.Goals)
	}
}
