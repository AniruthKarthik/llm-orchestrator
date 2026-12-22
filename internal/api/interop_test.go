package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestInboundMCPAndA2ALeastPrivilegeAndVersions(t *testing.T) {
	server, storage := testServer(t)
	server.apiKey = "owner-key"
	triggerKeys, err := ParseWorkflowTriggerKeys(`{"wf-1":"trigger-secret-value-00000000000000"}`, server.apiKey)
	if err != nil {
		t.Fatal(err)
	}
	server.SetWorkflowTriggerKeys(triggerKeys)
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

	call("owner-key", "POST", "/api/v1/workflows", `{"id":"wf-1","name":"One","tasks":[{"id":"f","name":"file.create","input":{"name":"a.txt","mediaType":"text/plain","content":"hi"}}]}`, 201)
	call("owner-key", "POST", "/api/v1/workflows", `{"id":"wf-2","name":"Two","tasks":[{"id":"f","name":"file.create","input":{"name":"b.txt","mediaType":"text/plain","content":"hi"}}]}`, 201)

	// 1. Public well-known card reveals NO tenant workflow names.
	wk := call("", "GET", "/.well-known/agent.json", "", 200)
	if strings.Contains(wk.Body.String(), "wf-1") || !strings.Contains(wk.Body.String(), `"0.2.0"`) {
		t.Fatalf("well-known card leaked data or bad version: %s", wk.Body)
	}

	// 2. MCP initialize negotiates supported versions and rejects unknown ones.
	okInit := call(rdGrant.Key, "POST", "/api/v1/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`, 200)
	if !strings.Contains(okInit.Body.String(), `"2025-03-26"`) {
		t.Fatalf("MCP initialize failed: %s", okInit.Body)
	}
	badInit := call(rdGrant.Key, "POST", "/api/v1/mcp", `{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`, 200)
	if !strings.Contains(badInit.Body.String(), `"error"`) {
		t.Fatalf("MCP accepted unsupported version: %s", badInit.Body)
	}

	// 3. Scoped trigger key sees ONLY wf-1 in tools/list and cannot invoke wf-2.
	trigList := call("trigger-secret-value-00000000000000", "POST", "/api/v1/mcp", `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`, 200)
	if !strings.Contains(trigList.Body.String(), "workflow:wf-1") || strings.Contains(trigList.Body.String(), "workflow:wf-2") {
		t.Fatalf("trigger MCP list wrong scope: %s", trigList.Body)
	}
	deniedCall := call("trigger-secret-value-00000000000000", "POST", "/api/v1/mcp", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"workflow:wf-2","arguments":{"idempotencyKey":"k1"}}}`, 200)
	if !strings.Contains(deniedCall.Body.String(), `-32003`) {
		t.Fatalf("trigger invoked forbidden workflow: %s", deniedCall.Body)
	}
	readerDenied := call(rdGrant.Key, "POST", "/api/v1/mcp", `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"workflow:wf-1","arguments":{}}}`, 200)
	if !strings.Contains(readerDenied.Body.String(), `-32003`) {
		t.Fatalf("reader invoked workflow via MCP: %s", readerDenied.Body)
	}
	// Operator invokes via MCP and monitors status by handle.
	inv := call(opGrant.Key, "POST", "/api/v1/mcp", `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"workflow:wf-1","arguments":{"idempotencyKey":"mcp-1","input":{"goal":"MCP_GOAL"}}}}`, 200)
	var invEnv struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(inv.Body.Bytes(), &invEnv); err != nil || len(invEnv.Result.Content) == 0 {
		t.Fatalf("bad MCP call response: %s", inv.Body)
	}
	var handle struct{ RunID string }
	_ = json.Unmarshal([]byte(invEnv.Result.Content[0].Text), &handle)
	if handle.RunID == "" {
		t.Fatalf("missing runId in MCP handle: %s", invEnv.Result.Content[0].Text)
	}
	if err := server.executor.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	stRes := call(rdGrant.Key, "POST", "/api/v1/mcp", `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"execution.status","arguments":{"runId":"`+handle.RunID+`"}}}`, 200)
	if !strings.Contains(stRes.Body.String(), "COMPLETED") {
		t.Fatalf("MCP execution.status unexpected: %s", stRes.Body)
	}

	// 4. A2A discovery, version validation, least privilege, invoke, monitor, and resume.
	card := call(rdGrant.Key, "GET", "/api/v1/a2a/agent", "", 200)
	if !strings.Contains(card.Body.String(), "wf-1") {
		t.Fatalf("A2A card missing skills: %s", card.Body)
	}
	call(rdGrant.Key, "POST", "/api/v1/a2a/tasks", `{"workflowId":"wf-1"}`, 403)
	call(opGrant.Key, "POST", "/api/v1/a2a/tasks", `{"protocolVersion":"9.9.9","workflowId":"wf-1"}`, 400)
	a2aStart := call(opGrant.Key, "POST", "/api/v1/a2a/tasks", `{"protocolVersion":"0.2.0","workflowId":"wf-1","idempotencyKey":"a2a-1"}`, 202)
	var a2aRun struct{ ID string }
	_ = json.Unmarshal(a2aStart.Body.Bytes(), &a2aRun)
	if err := server.executor.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	a2aGet := call(rdGrant.Key, "GET", "/api/v1/a2a/tasks/"+a2aRun.ID, "", 200)
	if !strings.Contains(a2aGet.Body.String(), `"COMPLETED"`) {
		t.Fatalf("A2A task status: %s", a2aGet.Body)
	}
	// Verify historical run pinned MCP_GOAL.
	detail, err := storage.GetRun(t.Context(), handle.RunID)
	if err != nil || detail.Definition.RunInput == nil || detail.Definition.RunInput.Goal != "MCP_GOAL" {
		t.Fatalf("MCP RunInput not pinned: %+v (%v)", detail.Definition.RunInput, err)
	}
}

func TestOutboundMCPAndA2ABidirectionalWorkflow(t *testing.T) {
	// Peer A: real second orchestrator instance exposing A2A over httptest.
	peer, _ := testServer(t)
	peer.apiKey = "peer-owner-key"
	peerSrv := httptest.NewServer(peer.Routes())
	defer peerSrv.Close()
	peerReq, _ := http.NewRequest("POST", peerSrv.URL+"/api/v1/workflows", strings.NewReader(`{"id":"peer-wf","name":"Peer","tasks":[{"id":"p1","name":"file.create","input":{"name":"peer.txt","mediaType":"text/plain","content":"from-peer"}}]}`))
	peerReq.Header.Set("Authorization", "Bearer peer-owner-key")
	resp, err := http.DefaultClient.Do(peerReq)
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("seed peer workflow failed: %v", err)
	}
	_ = resp.Body.Close()

	// Peer B: external MCP JSON-RPC server.
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer mcp-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var rpc jsonRPCRequest
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		w.Header().Set("Content-Type", "application/json")
		if rpc.Method == "initialize" {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"mcp-ok"}]}}`))
	}))
	defer mcpSrv.Close()

	// Local orchestrator consumes both peer A2A and peer MCP with vault-scoped credentials!
	local, localStore := testServer(t)
	local.apiKey = "local-owner-key"
	if err := local.EnableVault("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	h := local.Routes()
	post := func(method, path, body string, want int) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer local-owner-key")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}
	enroll := func(id, secret string, scope secrets.Scope, want int) {
		t.Helper()
		payload, err := json.Marshal(map[string]any{"scope": scope, "secret": secret, "expiresAt": time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		post(http.MethodPut, "/api/v1/credentials/"+id, string(payload), want)
	}
	enroll("mcp-cred", "mcp-secret", secrets.Scope{AgentID: "step-mcp", Provider: "mcp:ext.ping", Action: "tool.invoke"}, 400)
	enroll("mcp-cred", "mcp-secret", secrets.Scope{
		AgentID: "step-mcp", Provider: "mcp:ext.ping", Action: "tool.invoke", Destination: mcpSrv.URL, ActionRevision: "2025-03-26",
	}, 204)
	enroll("a2a-cred", "peer-owner-key", secrets.Scope{
		AgentID: "step-a2a", Provider: "a2a:peer-wf", Action: "tool.invoke", Destination: peerSrv.URL, ActionRevision: "0.2.0",
	}, 204)
	post("POST", "/api/v1/workflows", `{
		"id":"interop-wf","name":"Interop",
		"tasks":[
			{"id":"step-mcp","name":"mcp.call","input":{"endpoint":"`+mcpSrv.URL+`","tool":"ext.ping","credentialId":"mcp-cred"}},
			{"id":"step-a2a","name":"a2a.invoke","dependencies":["step-mcp"],"input":{"endpoint":"`+peerSrv.URL+`","workflowId":"peer-wf","credentialId":"a2a-cred","idempotencyKey":"bidir-1"}}
		]
	}`, 201)
	execRes := post("POST", "/api/v1/workflows/interop-wf/execute", "", 202)
	var accepted struct{ RunID string }
	_ = json.Unmarshal(execRes.Body.Bytes(), &accepted)
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := local.executor.Wait(waitCtx); err != nil {
		t.Fatal(err)
	}
	detail, err := localStore.GetRun(ctx, accepted.RunID)
	if err != nil || detail.Status != store.RunCompleted {
		t.Fatalf("interop run failed: %+v (%v)", detail, err)
	}
	evts, _ := localStore.ListRunEvents(ctx, accepted.RunID, 50)
	sawMCP, sawA2A := false, false
	for _, ev := range evts {
		if ev.Type == "TOOL_INVOKED" && ev.Payload["protocol"] == "mcp" {
			sawMCP = true
		}
		if ev.Type == "TOOL_INVOKED" && ev.Payload["protocol"] == "a2a" && ev.Payload["remote_run_id"] != "" {
			sawA2A = true
		}
	}
	if !sawMCP || !sawA2A {
		t.Fatalf("missing correlated interop events: mcp=%v a2a=%v evts=%+v", sawMCP, sawA2A, evts)
	}

	// Auth failure on outbound MCP fails cleanly without leaking secret.
	post("POST", "/api/v1/workflows", `{
		"id":"interop-bad-auth","name":"BadAuth",
		"tasks":[{"id":"step-mcp","name":"mcp.call","input":{"endpoint":"`+mcpSrv.URL+`","tool":"ext.ping"}}]
	}`, 201)
	badRes := post("POST", "/api/v1/workflows/interop-bad-auth/execute", "", 202)
	var badRun struct{ RunID string }
	_ = json.Unmarshal(badRes.Body.Bytes(), &badRun)
	_ = local.executor.Wait(waitCtx)
	badDetail, _ := localStore.GetRun(ctx, badRun.RunID)
	if badDetail.Status != store.RunFailed || !strings.Contains(badDetail.Error, "authorization failed") || strings.Contains(badDetail.Error, "mcp-secret") {
		t.Fatalf("unexpected MCP auth failure outcome: %+v", badDetail)
	}

	// Also verify outbound a2a.invoke propagates cancellation to remote A2A peer.
	var remoteCanceled atomic.Bool
	cancelPeer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/a2a/tasks" {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"remote-slow-1"}`))
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancel") {
			remoteCanceled.Store(true)
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"status":"canceling"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"remote-slow-1","status":"RUNNING"}`))
	}))
	defer cancelPeer.Close()
	post("POST", "/api/v1/workflows", `{
		"id":"interop-cancel","name":"Cancel",
		"tasks":[{"id":"step-a2a","name":"a2a.invoke","input":{"endpoint":"`+cancelPeer.URL+`","workflowId":"slow"}}]
	}`, 201)
	cRes := post("POST", "/api/v1/workflows/interop-cancel/execute", "", 202)
	var cRun struct{ RunID string }
	_ = json.Unmarshal(cRes.Body.Bytes(), &cRun)
	time.Sleep(40 * time.Millisecond)
	post("POST", "/api/v1/executions/"+cRun.RunID+"/cancel", "", 202)
	_ = local.executor.Wait(waitCtx)
	cDetail, _ := localStore.GetRun(ctx, cRun.RunID)
	if !remoteCanceled.Load() || (cDetail.Status != store.RunCanceled && cDetail.Status != store.RunFailed) {
		t.Fatalf("expected remote cancel propagation, remoteCanceled=%v status=%s", remoteCanceled.Load(), cDetail.Status)
	}
}
