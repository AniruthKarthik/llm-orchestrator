package executor

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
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
	if err := vault.Put(ctx, "mcp-cred", secrets.Scope{AgentID: "m1", Provider: "mcp:echo", Action: "tool.invoke"}, secret, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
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
	if err := vault.Put(ctx, "a2a-cred", secrets.Scope{AgentID: "a1", Provider: "a2a:peer-wf", Action: "tool.invoke"}, secret, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := (a2aWorker{executor: exec}).Execute(ctx, execCtx, core.NewTask("a1", "wf", "a2a.invoke", "", map[string]any{
		"endpoint": authFailSrv.URL, "workflowId": "peer-wf", "credentialId": "a2a-cred",
	}, nil)); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("expected sanitized A2A 403 error, got %v", err)
	}
}
