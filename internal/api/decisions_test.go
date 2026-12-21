package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

type evalFakeProvider struct{}

func (evalFakeProvider) Name() string { return "eval-fake" }
func (evalFakeProvider) Capabilities() providers.Capabilities {
	return providers.Capabilities{}
}
func (evalFakeProvider) ListModels(context.Context) ([]string, error) {
	return []string{"eval-lite-1"}, nil
}
func (evalFakeProvider) GenerateStream(context.Context, providers.GenerateRequest) (<-chan providers.StreamChunk, error) {
	return nil, nil
}
func (evalFakeProvider) Generate(_ context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	s := req.Messages[1].Content
	switch {
	case strings.Contains(s, "refund"):
		return &providers.GenerateResponse{Model: req.Model, Content: `{"decision":"billing","confidence":0.9}`}, nil
	case strings.Contains(s, "crash"):
		return &providers.GenerateResponse{Model: req.Model, Content: `{"decision":"technical","confidence":0.92}`}, nil
	case strings.Contains(s, "wrong"):
		return &providers.GenerateResponse{Model: req.Model, Content: `{"decision":"billing","confidence":0.8}`}, nil
	default:
		return &providers.GenerateResponse{Model: req.Model, Content: `{"decision":null,"abstain":true,"confidence":0.2}`}, nil
	}
}

func TestDecisionEvaluateEndpointAndRBAC(t *testing.T) {
	providers.Register(evalFakeProvider{})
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

	opRes := call("owner-key", "POST", "/api/v1/members", `{"id":"op-1","role":"operator","kind":"user"}`, 201)
	rdRes := call("owner-key", "POST", "/api/v1/members", `{"id":"rd-1","role":"reader","kind":"user"}`, 201)
	var opGrant, rdGrant struct{ Key string }
	_ = json.Unmarshal(opRes.Body.Bytes(), &opGrant)
	_ = json.Unmarshal(rdRes.Body.Bytes(), &rdGrant)

	body := `{
		"spec": {"kind":"enum","labels":["billing","technical"],"minConfidence":0.5,"allowAbstain":true},
		"provider": "eval-fake",
		"model": "eval-lite-1",
		"fixture": [
			{"id":"e1","input":{"text":"need a refund"},"expected":"billing"},
			{"id":"e2","input":{"text":"app crash on launch"},"expected":"technical"},
			{"id":"e3","input":{"text":"wrong label fixture"},"expected":"technical"},
			{"id":"e4","input":{"text":"ambiguous note"},"expected":"billing"}
		]
	}`

	call(rdGrant.Key, "POST", "/api/v1/decisions/evaluate", body, 403)
	res := call(opGrant.Key, "POST", "/api/v1/decisions/evaluate", body, 200)
	var report executor.EvaluationReport
	if err := json.Unmarshal(res.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Total != 4 || report.Correct != 2 || report.Incorrect != 1 || report.Abstained != 1 || report.Model != "eval-lite-1" || report.Provider != "eval-fake" {
		t.Fatalf("unexpected eval report: %+v", report)
	}
	if report.Accuracy != 0.5 || report.DecidedAccuracy < 0.66 || report.DecidedAccuracy > 0.67 {
		t.Fatalf("unexpected accuracy metrics: %+v", report)
	}
}

