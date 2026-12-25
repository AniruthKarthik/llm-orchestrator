package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/config"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestRuntimeGoalPlanner(t *testing.T) {
	t.Setenv("GOAL_PLANNER_PROVIDER", "openai")
	t.Setenv("GOAL_PLANNER_MODEL", "default-planner")

	const (
		testCredential = "test-goal-planner-fixture-credential"
		validPlan      = `{"steps":[{"id":"by-llm","agentId":"test-specialist","prompt":"Prepare summary"}]}`
		cyclePlan      = `{"steps":[{"id":"a","agentId":"test-specialist","dependsOn":["b"]},{"id":"b","agentId":"test-specialist","dependsOn":["a"]}]}`
		unknownPlan    = `{"steps":[{"id":"a","agentId":"unknown-agent","prompt":"Prepare summary"}]}`
	)
	var cloudCalls atomic.Int32
	var localCalls, specialistCalls atomic.Int32
	modelEndpoint := func(calls *atomic.Int32) string {
		fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Model    string `json:"model"`
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
			}
			if r.Method != http.MethodPost || r.URL.Path != "/chat/completions" || json.NewDecoder(r.Body).Decode(&req) != nil {
				http.Error(w, "unexpected model request", http.StatusBadRequest)
				return
			}
			if req.Model == "default-planner" && r.Header.Get("Authorization") != "Bearer "+testCredential {
				http.Error(w, "planner credential unavailable", http.StatusUnauthorized)
				return
			}
			calls.Add(1)
			content := validPlan
			if len(req.Messages) > 1 {
				switch {
				case strings.Contains(req.Messages[1].Content, "bad-json"):
					content = "{"
				case strings.Contains(req.Messages[1].Content, "cycle-test"):
					content = cyclePlan
				case strings.Contains(req.Messages[1].Content, "unknown-test"):
					content = unknownPlan
				}
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{
				"model":   req.Model,
				"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 10, "total_tokens": 20},
				"choices": []any{map[string]any{"message": map[string]string{"role": "assistant", "content": content}}},
			}); err != nil {
				t.Error(err)
			}
		}))
		t.Cleanup(fixture.Close)
		return fixture.URL
	}
	cloudURL, localURL := modelEndpoint(&cloudCalls), modelEndpoint(&localCalls)
	specialistURL := modelEndpoint(&specialistCalls)

	const key = "runtime-goal-test-owner-key"
	cfg := config.Load()
	cfg.Database.MigrationsPath = "../../migrations"
	spec := config.Workspace{
		ID: store.DefaultWorkspace, Origin: "https://goal-test.example", APIKey: key,
		VaultKey: base64.StdEncoding.EncodeToString(make([]byte, 32)),
	}
	if baseURL := os.Getenv("TEST_DB_URL"); baseURL != "" {
		dsn, cleanup := createIsolatedSchemaURL(t, baseURL)
		t.Cleanup(cleanup)
		spec.DatabaseURL = dsn
	}
	rt, err := openRuntime(cfg, spec, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := rt.close(context.Background()); err != nil {
			t.Error(err)
		}
	})

	call := func(t *testing.T, method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://goal-test.example"+path, strings.NewReader(body))
		req.Header.Set("X-API-Key", key)
		out := httptest.NewRecorder()
		rt.handler.ServeHTTP(out, req)
		if out.Code != status {
			t.Fatalf("%s %s got %d want %d: %s", method, path, out.Code, status, out.Body)
		}
		return out
	}
	expiry := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	call(t, http.MethodPut, "/api/v1/credentials/test-planner",
		fmt.Sprintf(`{"scope":{"agentId":"goal-planner","provider":"openai","action":"generate"},"secret":%q,"expiresAt":%q}`, testCredential, expiry), http.StatusNoContent)
	call(t, http.MethodPut, "/api/v1/models/connections/test-cloud",
		fmt.Sprintf(`{"provider":"openai","enabled":true,"endpoint":%q,"credentialId":"test-planner","models":["default-planner"]}`, cloudURL), http.StatusOK)
	call(t, http.MethodPut, "/api/v1/models/connections/local-planner",
		fmt.Sprintf(`{"provider":"local","enabled":true,"endpoint":%q,"models":["override-planner"]}`, localURL), http.StatusOK)
	call(t, http.MethodPut, "/api/v1/models/connections/local-specialist",
		fmt.Sprintf(`{"provider":"local","enabled":true,"endpoint":%q,"models":["specialist-model"]}`, specialistURL), http.StatusOK)
	call(t, http.MethodPost, "/api/v1/catalog/agents",
		`{"id":"test-specialist","name":"Test specialist","role":"EXECUTOR","provider":"local","model":"specialist-model","systemPrompt":"Help.","capabilities":["triage"]}`, http.StatusCreated)
	call(t, http.MethodPost, "/api/v1/catalog/agents/test-specialist/versions/1/publish", "", http.StatusOK)

	t.Run("workspace quota prevents model contact", func(t *testing.T) {
		before := cloudCalls.Load()
		call(t, http.MethodPut, "/api/v1/budget", `{"maxTokensPerDay":1}`, http.StatusOK)
		defer call(t, http.MethodPut, "/api/v1/budget", `{}`, http.StatusOK)
		call(t, http.MethodPost, "/api/v1/goals", `{"goal":"Triage intake","usePlanner":true}`, http.StatusTooManyRequests)
		if cloudCalls.Load() != before {
			t.Fatal("planner contacted the provider despite the workspace token cap")
		}
	})
	t.Run("rejected plan charges workspace without enrolling a run", func(t *testing.T) {
		call(t, http.MethodPost, "/api/v1/goals", `{"goal":"bad-json","usePlanner":true}`, http.StatusBadRequest)
		var budget store.BudgetSummary
		out := call(t, http.MethodGet, "/api/v1/budget", "", http.StatusOK)
		if err := json.Unmarshal(out.Body.Bytes(), &budget); err != nil {
			t.Fatal(err)
		}
		if budget.UsedTokens != 20 || budget.ReservedTokens != 0 {
			t.Fatalf("unexpected usage for rejected plan: %+v", budget)
		}
		out = call(t, http.MethodGet, "/api/v1/goals", "", http.StatusOK)
		if !strings.Contains(out.Body.String(), `"goals":[]`) {
			t.Fatalf("rejected plan created a run: %s", out.Body)
		}
	})
	t.Run("startup default", func(t *testing.T) {
		before := cloudCalls.Load()
		out := call(t, http.MethodPost, "/api/v1/goals", `{"goal":"Triage intake","usePlanner":true}`, http.StatusAccepted)
		var plan executor.GoalPlan
		if err := json.Unmarshal(out.Body.Bytes(), &plan); err != nil {
			t.Fatal(err)
		}
		if plan.Planner != "llm" || len(plan.Selections) != 1 || plan.Selections[0].StepID != "by-llm" || cloudCalls.Load() != before+1 {
			t.Fatalf("configured model did not plan the goal: %+v, model calls=%d", plan, cloudCalls.Load())
		}
	})
	t.Run("request override", func(t *testing.T) {
		beforeCloud, beforeLocal := cloudCalls.Load(), localCalls.Load()
		beforeSpecialist := specialistCalls.Load()
		out := call(t, http.MethodPost, "/api/v1/goals",
			`{"goal":"Triage intake","usePlanner":true,"plannerProvider":"local","plannerModel":"override-planner","privacy":"local_only"}`, http.StatusAccepted)
		if !strings.Contains(out.Body.String(), `"planner":"llm"`) || localCalls.Load() <= beforeLocal || cloudCalls.Load() != beforeCloud {
			t.Fatalf("request override did not take precedence: %s", out.Body)
		}
		var plan executor.GoalPlan
		if err := json.Unmarshal(out.Body.Bytes(), &plan); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(15 * time.Millisecond) {
			detail := call(t, http.MethodGet, "/api/v1/goals/"+plan.RunID, "", http.StatusOK)
			var state struct {
				Status string `json:"status"`
			}
			if err := json.Unmarshal(detail.Body.Bytes(), &state); err != nil {
				t.Fatal(err)
			}
			switch state.Status {
			case store.RunCompleted:
				if specialistCalls.Load() != beforeSpecialist+1 || localCalls.Load() != beforeLocal+1 {
					t.Fatal("specialist work missed the local connection declaring its model")
				}
				if cloudCalls.Load() != beforeCloud {
					t.Fatal("local-only delegation reached the cloud model")
				}
				return
			case store.RunFailed:
				t.Fatalf("local-only delegation failed: %s", detail.Body)
			}
		}
		t.Fatal("local-only delegation did not complete")
	})
	t.Run("local only rejects a cloud override", func(t *testing.T) {
		before := cloudCalls.Load()
		out := call(t, http.MethodPost, "/api/v1/goals",
			`{"goal":"Triage intake","usePlanner":true,"plannerProvider":"openai","plannerModel":"default-planner","privacy":"local_only"}`, http.StatusBadRequest)
		if !strings.Contains(out.Body.String(), "privacy policy blocks") {
			t.Fatalf("expected privacy rejection: %s", out.Body)
		}
		if cloudCalls.Load() != before {
			t.Fatal("a local-only goal reached the cloud model")
		}
	})
	t.Run("explicit capability matcher", func(t *testing.T) {
		out := call(t, http.MethodPost, "/api/v1/goals", `{"goal":"Triage intake","usePlanner":false}`, http.StatusAccepted)
		if !strings.Contains(out.Body.String(), `"planner":"capability"`) {
			t.Fatalf("expected capability matching: %s", out.Body)
		}
	})
	for _, tc := range []struct{ goal, reason string }{
		{"bad-json", "invalid planner JSON"},
		{"cycle-test", "dependency cycle"},
		{"unknown-test", "unknown specialist"},
	} {
		t.Run(tc.goal, func(t *testing.T) {
			out := call(t, http.MethodPost, "/api/v1/goals", fmt.Sprintf(`{"goal":%q,"usePlanner":true}`, tc.goal), http.StatusBadRequest)
			if !strings.Contains(out.Body.String(), tc.reason) {
				t.Fatalf("expected %q: %s", tc.reason, out.Body)
			}
		})
	}
}
