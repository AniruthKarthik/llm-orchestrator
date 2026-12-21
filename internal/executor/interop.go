package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	supportedMCPProtocol = "2025-03-26"
	supportedA2AProtocol = "0.2.0"
	maxInteropRespBytes  = 1 << 20
)

func validateInteropEndpoint(raw string, allowedHosts []string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return nil, fmt.Errorf("%w: invalid interop endpoint URL", ErrNotApplied)
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && isLocalLoopback(u.Hostname())) {
		return nil, fmt.Errorf("%w: non-loopback interop endpoints must use HTTPS", ErrNotApplied)
	}
	if len(allowedHosts) == 0 {
		allowedHosts = []string{strings.ToLower(u.Host)}
	}
	if !hostAllowed(u, allowedHosts) {
		return nil, fmt.Errorf("%w: endpoint host %q is not permitted", ErrNotApplied, u.Host)
	}
	return u, nil
}

func isLocalLoopback(host string) bool {
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func interopHTTPClient(timeout time.Duration, allowedHosts []string) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 || !hostAllowed(req.URL, allowedHosts) {
				return errors.New("redirect rejected by host policy")
			}
			return nil
		},
	}
}

func (e *Executor) resolveInteropSecret(ctx context.Context, credID, agentID, target string) (string, error) {
	if credID == "" {
		return "", nil
	}
	e.mu.RLock()
	resolver := e.toolSecretResolver
	e.mu.RUnlock()
	if resolver == nil {
		return "", fmt.Errorf("%w: credential vault is disabled", ErrNotApplied)
	}
	secret, err := resolver.ResolveToolSecret(ctx, credID, agentID, target)
	if err != nil {
		return "", fmt.Errorf("%w: credential denied or unavailable", ErrNotApplied)
	}
	return secret, nil
}

func (e *Executor) emitInteropEvent(ctx context.Context, execCtx *ExecutionContext, kind events.EventType, task *core.Task, protocol, dest, remoteID, errMsg string) {
	payload := map[string]any{
		"workspace_id": e.store.WorkspaceID(),
		"protocol":     protocol,
		"destination":  dest,
		"attempt":      task.Attempt,
	}
	if execCtx != nil && execCtx.requestedBy != "" {
		payload["actor"] = execCtx.requestedBy
	}
	if remoteID != "" {
		payload["remote_run_id"] = remoteID
	}
	if errMsg != "" {
		payload["error"] = observer.RedactString(errMsg)
	}
	ev := events.NewEvent(kind, task.WorkflowID, task.ID, payload)
	ev.ID, ev.RunID = core.NewID(), task.RunID
	e.publishEvent(ctx, ev)
}

type mcpWorker struct{ executor *Executor }

func (w mcpWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	var in struct {
		Endpoint        string         `json:"endpoint"`
		Tool            string         `json:"tool"`
		Arguments       map[string]any `json:"arguments"`
		AllowedHosts    []string       `json:"allowedHosts"`
		CredentialID    string         `json:"credentialId"`
		ProtocolVersion string         `json:"protocolVersion"`
		TimeoutMs       int            `json:"timeoutMs"`
	}
	raw, err := json.Marshal(task.Input)
	if err != nil || json.Unmarshal(raw, &in) != nil || in.Endpoint == "" || in.Tool == "" {
		return nil, fmt.Errorf("%w: endpoint and tool are required for mcp.call", ErrNotApplied)
	}
	if in.ProtocolVersion == "" {
		in.ProtocolVersion = supportedMCPProtocol
	}
	if in.ProtocolVersion != "2025-03-26" && in.ProtocolVersion != "2024-11-05" {
		return nil, fmt.Errorf("%w: unsupported MCP protocolVersion", ErrNotApplied)
	}
	u, err := validateInteropEndpoint(in.Endpoint, in.AllowedHosts)
	if err != nil {
		return nil, err
	}
	hosts := in.AllowedHosts
	if len(hosts) == 0 {
		hosts = []string{strings.ToLower(u.Host)}
	}
	secret, err := w.executor.resolveInteropSecret(ctx, in.CredentialID, task.ID, "mcp:"+in.Tool)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "mcp", u.String(), "", err.Error())
		return nil, err
	}
	timeout := 15 * time.Second
	if in.TimeoutMs > 0 && in.TimeoutMs <= 60_000 {
		timeout = time.Duration(in.TimeoutMs) * time.Millisecond
	}
	client := interopHTTPClient(timeout, hosts)
	rpcCall := func(id int, method string, params any) (map[string]any, error) {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if secret != "" {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, errors.New(redactToolError(err.Error(), secret))
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxInteropRespBytes+1))
		if err != nil || len(data) > maxInteropRespBytes {
			return nil, errors.New("MCP response unreadable or too large")
		}
		if secret != "" && strings.Contains(string(data), secret) {
			return nil, errors.New("MCP response leaked credential material")
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("MCP authorization failed: HTTP %d", resp.StatusCode)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("MCP HTTP %d", resp.StatusCode)
		}
		var envelope struct {
			Result map[string]any `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(data, &envelope); err != nil {
			return nil, fmt.Errorf("invalid MCP JSON-RPC response")
		}
		if envelope.Error != nil {
			return nil, fmt.Errorf("MCP error %d: %s", envelope.Error.Code, redactToolError(envelope.Error.Message, secret))
		}
		return envelope.Result, nil
	}
	if _, err := rpcCall(1, "initialize", map[string]any{"protocolVersion": in.ProtocolVersion}); err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "mcp", u.String(), "", err.Error())
		return nil, err
	}
	result, err := rpcCall(2, "tools/call", map[string]any{"name": in.Tool, "arguments": in.Arguments})
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "mcp", u.String(), "", err.Error())
		return nil, err
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "mcp", u.String(), "", "")
	return result, nil
}

type a2aWorker struct{ executor *Executor }

func (w a2aWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	var in struct {
		Endpoint        string         `json:"endpoint"`
		WorkflowID      string         `json:"workflowId"`
		Input           *core.RunInput `json:"input"`
		AllowedHosts    []string       `json:"allowedHosts"`
		CredentialID    string         `json:"credentialId"`
		ProtocolVersion string         `json:"protocolVersion"`
		IdempotencyKey  string         `json:"idempotencyKey"`
		TimeoutMs       int            `json:"timeoutMs"`
	}
	raw, err := json.Marshal(task.Input)
	if err != nil || json.Unmarshal(raw, &in) != nil || in.Endpoint == "" || in.WorkflowID == "" {
		return nil, fmt.Errorf("%w: endpoint and workflowId are required for a2a.invoke", ErrNotApplied)
	}
	if in.ProtocolVersion == "" {
		in.ProtocolVersion = supportedA2AProtocol
	}
	if in.ProtocolVersion != supportedA2AProtocol {
		return nil, fmt.Errorf("%w: unsupported A2A protocolVersion", ErrNotApplied)
	}
	base, err := validateInteropEndpoint(in.Endpoint, in.AllowedHosts)
	if err != nil {
		return nil, err
	}
	hosts := in.AllowedHosts
	if len(hosts) == 0 {
		hosts = []string{strings.ToLower(base.Host)}
	}
	secret, err := w.executor.resolveInteropSecret(ctx, in.CredentialID, task.ID, "a2a:"+in.WorkflowID)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "a2a", base.String(), "", err.Error())
		return nil, err
	}
	timeout := 30 * time.Second
	if in.TimeoutMs > 0 && in.TimeoutMs <= 120_000 {
		timeout = time.Duration(in.TimeoutMs) * time.Millisecond
	}
	client := interopHTTPClient(timeout, hosts)
	baseURL := strings.TrimRight(base.String(), "/")
	reqBody, _ := json.Marshal(map[string]any{
		"protocolVersion": in.ProtocolVersion,
		"workflowId":      in.WorkflowID,
		"idempotencyKey":  in.IdempotencyKey,
		"input":           in.Input,
	})
	startReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v1/a2a/tasks", bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	startReq.Header.Set("Content-Type", "application/json")
	if secret != "" {
		startReq.Header.Set("Authorization", "Bearer "+secret)
	}
	startResp, err := client.Do(startReq)
	if err != nil {
		msg := redactToolError(err.Error(), secret)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "a2a", baseURL, "", msg)
		return nil, errors.New(msg)
	}
	defer startResp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(startResp.Body, maxInteropRespBytes))
	if startResp.StatusCode == http.StatusUnauthorized || startResp.StatusCode == http.StatusForbidden {
		msg := fmt.Sprintf("A2A authorization failed: HTTP %d", startResp.StatusCode)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "a2a", baseURL, "", msg)
		return nil, errors.New(msg)
	}
	if startResp.StatusCode != http.StatusAccepted && startResp.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("A2A invoke failed: HTTP %d", startResp.StatusCode)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "a2a", baseURL, "", msg)
		return nil, errors.New(msg)
	}
	var started struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(data, &started); err != nil || started.ID == "" {
		return nil, errors.New("A2A response missing remote task id")
	}

	cancelRemote := func() {
		cCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		cReq, err := http.NewRequestWithContext(cCtx, http.MethodPost, baseURL+"/api/v1/a2a/tasks/"+url.PathEscape(started.ID)+"/cancel", nil)
		if err != nil {
			return
		}
		if secret != "" {
			cReq.Header.Set("Authorization", "Bearer "+secret)
		}
		if resp, err := client.Do(cReq); err == nil {
			_ = resp.Body.Close()
		}
	}

	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			cancelRemote()
			w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "a2a", baseURL, started.ID, ctx.Err().Error())
			return nil, ctx.Err()
		case <-ticker.C:
			gReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v1/a2a/tasks/"+url.PathEscape(started.ID), nil)
			if err != nil {
				return nil, err
			}
			if secret != "" {
				gReq.Header.Set("Authorization", "Bearer "+secret)
			}
			gResp, err := client.Do(gReq)
			if err != nil {
				if ctx.Err() != nil {
					cancelRemote()
					return nil, ctx.Err()
				}
				return nil, errors.New(redactToolError(err.Error(), secret))
			}
			gData, _ := io.ReadAll(io.LimitReader(gResp.Body, maxInteropRespBytes))
			_ = gResp.Body.Close()
			if gResp.StatusCode != http.StatusOK {
				return nil, fmt.Errorf("A2A poll failed: HTTP %d", gResp.StatusCode)
			}
			var state struct {
				Status    string `json:"status"`
				Error     string `json:"error"`
				Artifacts []any  `json:"artifacts"`
			}
			if err := json.Unmarshal(gData, &state); err != nil {
				return nil, errors.New("invalid A2A task status response")
			}
			switch state.Status {
			case store.RunCompleted:
				w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "a2a", baseURL, started.ID, "")
				return map[string]any{"remoteRunId": started.ID, "status": state.Status, "artifacts": state.Artifacts}, nil
			case store.RunFailed, store.RunCanceled, store.RunInterrupted:
				msg := state.Error
				if msg == "" {
					msg = "remote A2A task ended with " + state.Status
				}
				w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "a2a", baseURL, started.ID, msg)
				return nil, errors.New(msg)
			}
		}
	}
}

