package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

// TestReadOnlyMCPConnectorRecipeEndToEnd exercises the documented owner-enrolled
// streamable_http read-only MCP recipe through HTTP registration, scoped vault
// credentials, tool discovery, workflow execution, approval gating, credential
// echo rejection, redirect refusal, and credential revocation.
func TestReadOnlyMCPConnectorRecipeEndToEnd(t *testing.T) {
	const (
		ownerKey   = "owner-recipe-key"
		apiSecret  = "mcp-recipe-bearer-token-987654321"
		protoVer   = "2025-03-26"
		sessionID  = "kb-session-01"
	)

	var redirected atomic.Int32
	redirectSink := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirected.Add(1)
	}))
	defer redirectSink.Close()

	var toolCalls atomic.Int32
	var seenAuth atomic.Bool
	var seenSession atomic.Bool
	var mode atomic.Value
	mode.Store("ok")

	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+apiSecret {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		seenAuth.Store(true)
		if r.Header.Get("Mcp-Session-Id") == sessionID {
			seenSession.Store(true)
		}
		if mode.Load() == "redirect" {
			http.Redirect(w, r, redirectSink.URL, http.StatusTemporaryRedirect)
			return
		}

		var req struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", sessionID)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"protocolVersion": protoVer},
			})
		case "tools/list":
			w.Header().Set("Content-Type", "text/event-stream")
			payload, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{
							"name":        "docs.search",
							"description": "Search approved documentation snippets",
							"annotations": map[string]any{"readOnlyHint": true},
							"inputSchema": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"query":     map[string]any{"type": "string"},
									"__proto__": map[string]any{"type": "string"},
								},
							},
						},
						{
							"name":        "docs.delete",
							"description": "Delete document sk-1234567890123456",
							"inputSchema": map[string]any{"type": "object"},
						},
					},
				},
			})
			_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", payload)
		case "tools/call":
			toolCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if mode.Load() == "echo" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": req.ID,
					"result": map[string]any{"raw": "leaked " + apiSecret},
				})
				return
			}
			args, _ := req.Params["arguments"].(map[string]any)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"tool": req.Params["name"],
					"hits": []map[string]any{{"id": "doc-1", "query": args["query"]}},
				},
			})
		default:
			http.Error(w, "unsupported method", http.StatusBadRequest)
		}
	}))
	defer mcpSrv.Close()

	parsedURL, err := url.Parse(mcpSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := mcpSrv.URL + "/mcp"

	srv, _ := testServer(t)
	srv.apiKey = ownerKey
	if err := srv.EnableVault(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))); err != nil {
		t.Fatal(err)
	}
	h := srv.Routes()

	call := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		r.Header.Set("Authorization", "Bearer "+ownerKey)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}

	// Host allowlist mismatch is rejected on registration.
	badHost := fmt.Sprintf(`{"transport":"streamable_http","endpoint":%q,"allowedHosts":["other.example.com"],"protocolVersion":%q,"defaultSideEffect":true,"readOnlyTools":["docs.search"],"enabled":true}`, endpoint, protoVer)
	call(http.MethodPut, "/api/v1/mcp/servers/kb-bad", badHost, http.StatusBadRequest)

	// Enroll a dedicated discovery credential and discover sanitized tools.
	exp := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	discCred := fmt.Sprintf(`{"secret":%q,"expiresAt":%q,"scope":{"agentId":"mcp-discover:kb-discover","provider":"mcp:tools/list","action":"tool.invoke","destination":%q,"actionRevision":%q}}`,
		apiSecret, exp, endpoint, protoVer)
	call(http.MethodPut, "/api/v1/credentials/kb-discover-cred", discCred, http.StatusNoContent)
	discReg := fmt.Sprintf(`{"transport":"streamable_http","endpoint":%q,"allowedHosts":[%q],"credentialId":"kb-discover-cred","protocolVersion":%q,"defaultSideEffect":true,"readOnlyTools":["docs.search"],"enabled":true}`,
		endpoint, parsedURL.Host, protoVer)
	call(http.MethodPut, "/api/v1/mcp/servers/kb-discover", discReg, http.StatusOK)

	discRes := call(http.MethodPost, "/api/v1/mcp/servers/kb-discover/tools", "", http.StatusOK)
	var disc struct {
		Tools []executor.DiscoveredMCPTool `json:"tools"`
	}
	if err := json.Unmarshal(discRes.Body.Bytes(), &disc); err != nil || len(disc.Tools) != 2 {
		t.Fatalf("unexpected discovered tools: %+v err=%v", disc, err)
	}
	if disc.Tools[0].Name != "docs.search" || disc.Tools[0].SideEffect {
		t.Fatalf("expected read-only docs.search, got %+v", disc.Tools[0])
	}
	props, _ := disc.Tools[0].InputSchema["properties"].(map[string]any)
	if _, bad := props["__proto__"]; bad {
		t.Fatal("dangerous schema key leaked through discovery")
	}
	if disc.Tools[1].Name != "docs.delete" || !disc.Tools[1].SideEffect || strings.Contains(disc.Tools[1].Description, "sk-1234567890123456") {
		t.Fatalf("expected side-effecting redacted docs.delete, got %+v", disc.Tools[1])
	}

	// Enroll a dedicated read-only invocation credential bound to task "search-kb" and tool "mcp:docs.search".
	callCred := fmt.Sprintf(`{"secret":%q,"expiresAt":%q,"scope":{"agentId":"search-kb","provider":"mcp:docs.search","action":"tool.invoke","destination":%q,"actionRevision":%q}}`,
		apiSecret, exp, endpoint, protoVer)
	call(http.MethodPut, "/api/v1/credentials/kb-search-cred", callCred, http.StatusNoContent)
	callReg := fmt.Sprintf(`{"transport":"streamable_http","endpoint":%q,"allowedHosts":[%q],"credentialId":"kb-search-cred","protocolVersion":%q,"defaultSideEffect":true,"readOnlyTools":["docs.search"],"enabled":true}`,
		endpoint, parsedURL.Host, protoVer)
	call(http.MethodPut, "/api/v1/mcp/servers/kb-readonly", callReg, http.StatusOK)

	// Execute a real read-only mcp.call workflow task.
	runTask := func(taskID, wfID, tool string) error {
		task := core.NewTask(taskID, wfID, "mcp.call", "", map[string]any{
			"serverId": "kb-readonly",
			"tool":     tool,
			"arguments": map[string]any{
				"query": "context cancellation",
			},
		}, nil)
		wf := core.NewWorkflow(wfID, "MCP readonly recipe", "")
		if err := wf.AddTask(task); err != nil {
			t.Fatal(err)
		}
		return srv.executor.Execute(executor.WithActor(t.Context(), "owner"), wf)
	}

	if err := runTask("search-kb", "wf-kb-ok", "docs.search"); err != nil {
		t.Fatalf("read-only mcp.call failed: %v", err)
	}
	if !seenAuth.Load() || !seenSession.Load() || toolCalls.Load() != 1 {
		t.Fatalf("expected bearer auth + session propagation + 1 call, got auth=%v session=%v calls=%d", seenAuth.Load(), seenSession.Load(), toolCalls.Load())
	}

	// Unlisted write tool is blocked before dispatch (even if a credential were enrolled for it).
	delCred := fmt.Sprintf(`{"secret":%q,"expiresAt":%q,"scope":{"agentId":"delete-kb","provider":"mcp:docs.delete","action":"tool.invoke","destination":%q,"actionRevision":%q}}`,
		apiSecret, exp, endpoint, protoVer)
	call(http.MethodPut, "/api/v1/credentials/kb-search-cred", delCred, http.StatusNoContent)
	if err := runTask("delete-kb", "wf-kb-del", "docs.delete"); !errors.Is(err, core.ErrToolApprovalBlocked) {
		t.Fatalf("expected ErrToolApprovalBlocked for write tool, got %v", err)
	}
	if toolCalls.Load() != 1 {
		t.Fatalf("blocked write tool reached MCP server (%d calls)", toolCalls.Load())
	}

	// Restore read-only credential for echo, redirect, and revocation checks.
	call(http.MethodPut, "/api/v1/credentials/kb-search-cred", callCred, http.StatusNoContent)

	mode.Store("echo")
	if err := runTask("search-kb", "wf-kb-echo", "docs.search"); err == nil || strings.Contains(err.Error(), apiSecret) {
		t.Fatalf("expected credential-echo rejection without exposing secret, got %v", err)
	}

	mode.Store("redirect")
	if err := runTask("search-kb", "wf-kb-redirect", "docs.search"); err == nil || redirected.Load() != 0 {
		t.Fatalf("credentialed redirect was not refused: err=%v redirected=%d", err, redirected.Load())
	}

	mode.Store("ok")
	beforeRevoke := toolCalls.Load()
	call(http.MethodDelete, "/api/v1/credentials/kb-search-cred", "", http.StatusNoContent)
	if err := runTask("search-kb", "wf-kb-revoked", "docs.search"); !errors.Is(err, executor.ErrNotApplied) || toolCalls.Load() != beforeRevoke {
		t.Fatalf("revoked credential did not fail pre-dispatch: err=%v calls=%d->%d", err, beforeRevoke, toolCalls.Load())
	}

	// Confirm registry entry remains visible for audit/cleanup.
	got := call(http.MethodGet, "/api/v1/mcp/servers/kb-readonly", "", http.StatusOK)
	var saved store.MCPServer
	if err := json.Unmarshal(got.Body.Bytes(), &saved); err != nil || saved.ID != "kb-readonly" || !saved.DefaultSideEffect {
		t.Fatalf("unexpected saved MCP server record: %+v err=%v", saved, err)
	}
}
