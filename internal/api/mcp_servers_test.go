package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestMCPServersCRUDDiscoveryAndRBAC(t *testing.T) {
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2025-03-26"}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{"tools": []map[string]any{{"name": "ping", "description": "pong", "annotations": map[string]any{"readOnlyHint": true}}}},
		})
	}))
	defer mcpSrv.Close()

	srv, _ := testServer(t)
	srv.apiKey = "owner-key"
	h := srv.Routes()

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

	opRes := call("owner-key", "POST", "/api/v1/members", `{"id":"op-mcp","role":"operator","kind":"user"}`, 201)
	rdRes := call("owner-key", "POST", "/api/v1/members", `{"id":"rd-mcp","role":"reader","kind":"user"}`, 201)
	var opGrant, rdGrant struct{ Key string }
	_ = json.Unmarshal(opRes.Body.Bytes(), &opGrant)
	_ = json.Unmarshal(rdRes.Body.Bytes(), &rdGrant)

	body := `{"transport":"http","endpoint":"` + mcpSrv.URL + `","defaultSideEffect":true,"enabled":true}`
	call(rdGrant.Key, "PUT", "/api/v1/mcp/servers/demo", body, 403)
	call(opGrant.Key, "PUT", "/api/v1/mcp/servers/demo", body, 403)
	call("owner-key", "PUT", "/api/v1/mcp/servers/demo", body, 200)

	listRes := call(rdGrant.Key, "GET", "/api/v1/mcp/servers", "", 200)
	var list []store.MCPServer
	if err := json.Unmarshal(listRes.Body.Bytes(), &list); err != nil || len(list) != 1 || list[0].ID != "demo" {
		t.Fatalf("unexpected mcp server list: %+v err=%v", list, err)
	}

	call(rdGrant.Key, "POST", "/api/v1/mcp/servers/demo/tools", "", 403)
	discRes := call(opGrant.Key, "POST", "/api/v1/mcp/servers/demo/tools", "", 200)
	var disc struct {
		Tools []executor.DiscoveredMCPTool `json:"tools"`
	}
	if err := json.Unmarshal(discRes.Body.Bytes(), &disc); err != nil || len(disc.Tools) != 1 || disc.Tools[0].Name != "ping" || disc.Tools[0].SideEffect {
		t.Fatalf("unexpected discovery output: %+v err=%v", disc, err)
	}

	call(rdGrant.Key, "DELETE", "/api/v1/mcp/servers/demo", "", 403)
	call("owner-key", "DELETE", "/api/v1/mcp/servers/demo", "", 204)
	call("owner-key", "GET", "/api/v1/mcp/servers/demo", "", 404)
}

