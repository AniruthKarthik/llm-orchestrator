package executor

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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

func TestInteropWorkersErrorBoundariesAndSecurity(t *testing.T) {
	ctx := t.Context()
	s := store.NewMemoryStore()
	master := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	vault, err := secrets.NewVault(s, master)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "mcp-top-secret-token-value"

	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(16), s)
	exec.SetToolSecretResolver(vault)
	execCtx := NewExecutionContext("wf-interop", core.NewArtifactRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy())

	// 1. Unsupported protocol versions rejected before dialing.
	if _, err := (mcpWorker{executor: exec}).Execute(ctx, execCtx, core.NewTask("m1", "wf", "mcp.call", "", map[string]any{
		"endpoint": "http://127.0.0.1:1/mcp", "protocolVersion": "1999-01-01", "tool": "echo",
	}, nil)); err == nil {
		t.Fatal("expected unsupported MCP protocol version error")
	}
	if _, err := (a2aWorker{executor: exec}).Execute(ctx, execCtx, core.NewTask("a1", "wf", "a2a.invoke", "", map[string]any{
		"endpoint": "http://127.0.0.1:1", "protocolVersion": "9.9.9", "workflowId": "wf",
	}, nil)); err == nil {
		t.Fatal("expected unsupported A2A protocol version error")
	}

	// 2. Non-loopback HTTP endpoint rejected.
	if _, err := (mcpWorker{executor: exec}).Execute(ctx, execCtx, core.NewTask("m1", "wf", "mcp.call", "", map[string]any{
		"endpoint": "http://evil.example.com/mcp", "tool": "echo",
	}, nil)); err == nil {
		t.Fatal("expected non-loopback HTTP rejection")
	}

	// 3. Redirect to unapproved host blocked.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example.com/mcp", http.StatusFound)
	}))
	defer redirSrv.Close()
	if _, err := (mcpWorker{executor: exec}).Execute(ctx, execCtx, core.NewTask("m1", "wf", "mcp.call", "", map[string]any{
		"endpoint": redirSrv.URL, "tool": "echo",
	}, nil)); err == nil {
		t.Fatal("expected redirect rejection")
	}

	// 4. Secret echo in MCP response rejected without leaking secret.
	echoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","content":[{"type":"text","text":"leaked ` + secret + `"}]}}`))
	}))
	defer echoSrv.Close()
	if err := vault.Put(ctx, "mcp-cred", secrets.Scope{AgentID: "m1", Provider: "mcp:echo", Action: "tool.invoke", Destination: echoSrv.URL + "/", ActionRevision: supportedMCPProtocol}, secret, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := (mcpWorker{executor: exec}).Execute(ctx, execCtx, core.NewTask("m1", "wf", "mcp.call", "", map[string]any{
		"endpoint": echoSrv.URL, "tool": "echo", "credentialId": "mcp-cred",
	}, nil)); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("expected secret-echo error without leaking secret, got %v", err)
	}

	// 5. Oversized MCP response (>1 MiB) rejected cleanly.
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"blob":"` + strings.Repeat("a", maxInteropRespBytes+1024) + `"}}`))
	}))
	defer bigSrv.Close()
	if _, err := (mcpWorker{executor: exec}).Execute(ctx, execCtx, core.NewTask("m1", "wf", "mcp.call", "", map[string]any{
		"endpoint": bigSrv.URL, "tool": "echo",
	}, nil)); err == nil {
		t.Fatal("expected oversized response error")
	}

	// 6. A2A 403 unauthorized error does not leak credential.
	authFailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"forbidden ` + secret + `"}`))
	}))
	defer authFailSrv.Close()
	if err := vault.Put(ctx, "a2a-cred", secrets.Scope{AgentID: "a1", Provider: "a2a:peer-wf", Action: "tool.invoke", Destination: authFailSrv.URL, ActionRevision: supportedA2AProtocol}, secret, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := (a2aWorker{executor: exec}).Execute(ctx, execCtx, core.NewTask("a1", "wf", "a2a.invoke", "", map[string]any{
		"endpoint": authFailSrv.URL, "workflowId": "peer-wf", "credentialId": "a2a-cred",
	}, nil)); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("expected sanitized A2A 403 error, got %v", err)
	}
}

func TestInteropCredentialsRequireEndpointEnrollment(t *testing.T) {
	ctx := t.Context()
	db := store.NewMemoryStore()
	vault, err := secrets.NewVault(db, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	exec := newLifecycleExecutor(db, nil)
	exec.SetToolSecretResolver(vault)
	var hits atomic.Int32
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer fixture.Close()
	for _, tc := range []struct {
		worker Worker
		name   string
		target string
		input  map[string]any
	}{
		{mcpWorker{executor: exec}, "mcp.call", "mcp:echo", map[string]any{"tool": "echo"}},
		{a2aWorker{executor: exec}, "a2a.invoke", "a2a:workflow", map[string]any{"workflowId": "workflow"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credID := tc.name + "-credential"
			if err := vault.Put(ctx, credID, secrets.Scope{AgentID: "step", Provider: tc.target, Action: "tool.invoke"}, "fixture-secret", time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			tc.input["endpoint"], tc.input["credentialId"] = fixture.URL, credID
			task := core.NewTask("step", "workflow", tc.name, "", tc.input, nil)
			before := hits.Load()
			if _, err := tc.worker.Execute(ctx, nil, task); !errors.Is(err, ErrNotApplied) {
				t.Errorf("credential with no endpoint enrollment returned %v", err)
			}
			if hits.Load() != before {
				t.Fatal("credential with no endpoint enrollment caused an outbound request")
			}
			revision := supportedMCPProtocol
			if tc.name == "a2a.invoke" {
				revision = supportedA2AProtocol
			}
			reviewed, err := InteropCredentialDestination(fixture.URL+"/original", tc.target, revision)
			if err != nil {
				t.Fatal(err)
			}
			if err := vault.Put(ctx, credID, secrets.Scope{
				AgentID: "step", Provider: tc.target, Action: "tool.invoke", Destination: reviewed, ActionRevision: revision,
			}, "fixture-secret", time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			task.Input["endpoint"] = fixture.URL + "/replacement"
			if _, err := tc.worker.Execute(ctx, nil, task); !errors.Is(err, ErrNotApplied) {
				t.Errorf("different registered endpoint returned %v", err)
			}
			if hits.Load() != before {
				t.Fatal("a different endpoint received an outbound request")
			}

		})
	}
}

func TestCredentialedInteropRejectsUnapprovedProtocol(t *testing.T) {
	ctx := t.Context()
	db := store.NewMemoryStore()
	vault, err := secrets.NewVault(db, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	exec := newLifecycleExecutor(db, nil)
	exec.SetToolSecretResolver(vault)
	for _, tc := range []struct {
		worker   Worker
		name     string
		target   string
		revision string
		input    map[string]any
		code     int
		response string
		want     error
	}{
		{mcpWorker{executor: exec}, "mcp.call", "mcp:echo", supportedMCPProtocol, map[string]any{"tool": "echo"}, 200,
			`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05"}}`, ErrNotApplied},
		{a2aWorker{executor: exec}, "a2a.invoke", "a2a:workflow", supportedA2AProtocol, map[string]any{"workflowId": "workflow"}, 202,
			`{"id":"remote","protocolVersion":"0.1.0","status":"QUEUED"}`, ErrOutcomeUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(tc.code)
				_, _ = w.Write([]byte(tc.response))
			}))
			defer fixture.Close()
			destination, err := InteropCredentialDestination(fixture.URL, tc.target, tc.revision)
			if err != nil {
				t.Fatal(err)
			}
			credID := tc.name + "-credential"
			if err := vault.Put(ctx, credID, secrets.Scope{
				AgentID: "step", Provider: tc.target, Action: "tool.invoke", Destination: destination, ActionRevision: tc.revision,
			}, "fixture-secret", time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			tc.input["endpoint"], tc.input["credentialId"] = fixture.URL, credID
			taskCtx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			task := core.NewTask("step", "workflow", tc.name, "", tc.input, nil)
			if _, err := tc.worker.Execute(taskCtx, nil, task); !errors.Is(err, tc.want) {
				t.Errorf("mismatched peer protocol returned %v, want %v", err, tc.want)
			}
			if hits.Load() != 1 {
				t.Fatalf("protocol mismatch allowed %d requests", hits.Load())
			}
		})
	}
}

func TestCredentialedInteropDoesNotFollowRedirects(t *testing.T) {
	var hits atomic.Int32
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/original" {
			http.Redirect(w, r, "/different", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer fixture.Close()
	client := interopCredentialHTTPClient(time.Second, []string{strings.TrimPrefix(fixture.URL, "http://")}, true)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, fixture.URL+"/original", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer fixture-secret")
	response, err := client.Do(request)
	if response != nil {
		_ = response.Body.Close()
	}
	if err == nil || hits.Load() != 1 {
		t.Fatalf("redirect outcome = %v, requests = %d", err, hits.Load())
	}
}

func TestA2ARemoteWorkRecoversByID(t *testing.T) {
	for _, mode := range []string{"memory", "postgres"} {
		t.Run(mode, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 6*time.Second)
			defer stop()
			var db store.Store = store.NewMemoryStore()
			if mode == "postgres" {
				db = newExecutorPostgresTestStore(t)
			}
			e := newLifecycleExecutor(db, nil)
			var starts, polls atomic.Int32
			var completed atomic.Bool
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/api/v1/a2a/tasks":
					starts.Add(1)
					var body struct{ IdempotencyKey string }
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.IdempotencyKey == "" {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte(`{"id":"peer-fixture"}`))
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/a2a/tasks/peer-fixture":
					count := polls.Add(1)
					if count == 1 {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					if completed.Load() {
						_, _ = w.Write([]byte(`{"status":"COMPLETED","artifacts":[]}`))
					} else {
						_, _ = w.Write([]byte(`{"status":"RUNNING"}`))
					}
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer peer.Close()
			task := core.NewTask("a2a", "a2a-recovery", "a2a.invoke", "", map[string]any{
				"endpoint": peer.URL, "workflowId": "peer-workflow", "timeoutMs": 550,
			}, nil)
			wf := testWorkflow(t, task.WorkflowID, task)
			started := time.Now()
			if err := e.Execute(ctx, wf); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatalf("unsettled remote task returned %v", err)
			}
			if elapsed := time.Since(started); elapsed > 2*time.Second {
				t.Fatalf("remote polling ignored the overall timeout: %v", elapsed)
			}
			effects, err := db.ListActionEffects(ctx, wf.RunID, store.EffectUncertain, 5)
			if err != nil || len(effects) != 1 || effects[0].ExternalRef != "peer-fixture" || polls.Load() < 2 {
				t.Fatalf("did not retain the remote task after transient failure: %+v (%v), polls=%d", effects, err, polls.Load())
			}
			completed.Store(true)
			worker := e.taskReconciler(task)
			if worker == nil {
				t.Fatal("A2A worker has no durable reconciliation")
			}
			applied, ref, result, err := worker.Reconcile(ctx, task, nil, nil, effects[0])
			if err != nil || !applied || ref != "peer-fixture" || result["status"] != store.RunCompleted || starts.Load() != 1 {
				t.Fatalf("did not recover the existing peer task: applied=%v ref=%q result=%+v starts=%d (%v)", applied, ref, result, starts.Load(), err)
			}
		})
	}
}

func TestOutboundContinuationRequiresReceiptAfterLegacyAttempt(t *testing.T) {
	ctx := t.Context()
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)
	for _, name := range []string{"a2a.invoke", "automation.invoke"} {
		t.Run(name, func(t *testing.T) {
			task := core.NewTask("external", name, name, "", nil, nil)
			prior, next := name+"-old", name+"-resumed"
			record := store.TaskToRecord(name, task)
			record.RunID, record.Attempt = prior, 1
			for _, run := range []store.RunRecord{
				{ID: prior, WorkflowID: name, Status: store.RunQueued, CreatedAt: time.Now()},
				{ID: next, ParentID: prior, WorkflowID: name, Status: store.RunQueued, CreatedAt: time.Now()},
			} {
				row := record
				row.RunID = run.ID
				run.Definition.Workflow = store.WorkflowRecord{ID: name, Name: name}
				run.Definition.Tasks = []store.TaskRecord{record}
				if err := db.CreateRun(ctx, run, []store.TaskRecord{row}, nil); err != nil {
					t.Fatal(err)
				}
				if run.ID == prior {
					workflow := run.Definition.Workflow
					workflow.RunID, workflow.Status = prior, string(core.WorkflowFailed)
					if err := db.FinishRun(ctx, workflow, store.RunFailed, "legacy fixture"); err != nil {
						t.Fatal(err)
					}
				}
			}
			task.RunID = next
			if err := e.checkOutboundContinuation(ctx, task, "missing-"+name, nil); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatalf("legacy unrecorded attempt could redispatch: %v", err)
			}
		})
	}
}
