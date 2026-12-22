package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	if u.Scheme != "https" && (u.Scheme != "http" || !isLocalLoopback(u.Hostname())) {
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

// InteropCredentialDestination validates the exact remote endpoint and protocol
// already supported by the MCP and A2A workers.
func InteropCredentialDestination(raw, operation, revision string) (string, error) {
	u, err := validateInteropEndpoint(raw, nil)
	if err != nil {
		return "", err
	}
	u.Host = strings.ToLower(u.Host)
	switch {
	case strings.HasPrefix(operation, "mcp:") && len(operation) > len("mcp:"):
		if revision != supportedMCPProtocol && revision != "2024-11-05" {
			return "", fmt.Errorf("%w: unsupported MCP protocolVersion", ErrNotApplied)
		}
		if u.Path == "" {
			u.Path = "/"
		}
		return u.String(), nil
	case strings.HasPrefix(operation, "a2a:") && len(operation) > len("a2a:"):
		if revision != supportedA2AProtocol || u.RawQuery != "" || u.ForceQuery {
			return "", fmt.Errorf("%w: invalid A2A protocol version or base endpoint", ErrNotApplied)
		}
		return strings.TrimRight(u.String(), "/"), nil
	default:
		return "", fmt.Errorf("%w: unsupported interop credential operation", ErrNotApplied)
	}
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

func interopCredentialHTTPClient(timeout time.Duration, hosts []string, credentialed bool) *http.Client {
	client := interopHTTPClient(timeout, hosts)
	if credentialed {
		client.CheckRedirect = func(*http.Request, []*http.Request) error {
			return errors.New("redirect rejected for credentialed interop request")
		}
	}
	return client
}

func (e *Executor) resolveInteropSecret(ctx context.Context, credID, agentID, target, endpoint, revision string) (string, error) {
	if credID == "" {
		return "", nil
	}
	e.mu.RLock()
	resolver := e.toolSecretResolver
	e.mu.RUnlock()
	if resolver == nil {
		return "", fmt.Errorf("%w: credential vault is disabled", ErrNotApplied)
	}
	destination, err := InteropCredentialDestination(endpoint, target, revision)
	if err != nil {
		return "", err
	}
	secret, err := resolver.ResolveBoundToolSecret(ctx, credID, agentID, target, destination, revision)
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
		ServerID        string         `json:"serverId"`
		Endpoint        string         `json:"endpoint"`
		Tool            string         `json:"tool"`
		Arguments       map[string]any `json:"arguments"`
		AllowedHosts    []string       `json:"allowedHosts"`
		CredentialID    string         `json:"credentialId"`
		ProtocolVersion string         `json:"protocolVersion"`
		TimeoutMs       int            `json:"timeoutMs"`
	}
	raw, err := json.Marshal(task.Input)
	if err != nil || json.Unmarshal(raw, &in) != nil || in.Tool == "" || (in.Endpoint == "" && in.ServerID == "") {
		return nil, fmt.Errorf("%w: tool and either serverId or endpoint are required for mcp.call", ErrNotApplied)
	}
	if in.ServerID != "" {
		server, sErr := w.executor.store.GetMCPServer(ctx, strings.TrimSpace(in.ServerID))
		if sErr != nil {
			w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "mcp", "server:"+in.ServerID, "", sErr.Error())
			return nil, fmt.Errorf("%w: %v", ErrNotApplied, sErr)
		}
		if in.TimeoutMs > 0 && in.TimeoutMs <= store.MaxMCPTimeoutMs {
			server.TimeoutMs = in.TimeoutMs
		}
		secret := ""
		if server.CredentialID != "" {
			secret, err = w.executor.resolveInteropSecret(ctx, server.CredentialID, task.ID, "mcp:"+in.Tool, server.Endpoint, server.ProtocolVersion)
			if err != nil {
				w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "mcp", "server:"+server.ID, "", err.Error())
				return nil, err
			}
		}
		client, cErr := NewMCPClient(ctx, server, secret)
		if cErr != nil {
			w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "mcp", "server:"+server.ID, "", cErr.Error())
			return nil, cErr
		}
		defer func() {
			_ = client.Close()
		}()
		if _, err := client.Initialize(ctx); err != nil {
			w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "mcp", "server:"+server.ID, "", err.Error())
			return nil, err
		}
		if isMCPToolSideEffect(server, in.Tool, nil) && !hasMCPToolApproval(ctx) {
			approved := task.RequiresApproval && task.Status == core.TaskRunning
			if !approved {
				err := fmt.Errorf("%w: MCP write tool %q on server %q requires explicit approval", core.ErrToolApprovalBlocked, in.Tool, server.ID)
				w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "mcp", "server:"+server.ID, "", err.Error())
				return nil, err
			}
		}
		result, err := client.CallTool(ctx, in.Tool, in.Arguments)
		if err != nil {
			w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "mcp", "server:"+server.ID, "", err.Error())
			return nil, err
		}
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "mcp", "server:"+server.ID, "", "")
		return result, nil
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
	secret, err := w.executor.resolveInteropSecret(ctx, in.CredentialID, task.ID, "mcp:"+in.Tool, u.String(), in.ProtocolVersion)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "mcp", u.String(), "", err.Error())
		return nil, err
	}
	timeout := 15 * time.Second
	if in.TimeoutMs > 0 && in.TimeoutMs <= 60_000 {
		timeout = time.Duration(in.TimeoutMs) * time.Millisecond
	}
	client := interopCredentialHTTPClient(timeout, hosts, secret != "")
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
		defer func() {
			_ = resp.Body.Close()
		}()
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
	init, err := rpcCall(1, "initialize", map[string]any{"protocolVersion": in.ProtocolVersion})
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "mcp", u.String(), "", err.Error())
		return nil, err
	}
	if secret != "" {
		selected, _ := init["protocolVersion"].(string)
		if selected != in.ProtocolVersion {
			err := fmt.Errorf("%w: peer selected a different MCP protocolVersion", ErrNotApplied)
			w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "mcp", u.String(), "", err.Error())
			return nil, err
		}
	}
	result, err := rpcCall(2, "tools/call", map[string]any{"name": in.Tool, "arguments": in.Arguments})
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "mcp", u.String(), "", err.Error())
		return nil, err
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "mcp", u.String(), "", "")
	return result, nil
}

const a2aSubmitting = "a2a:submitting"

type a2aWorker struct{ executor *Executor }

type a2aInput struct {
	Endpoint        string         `json:"endpoint"`
	WorkflowID      string         `json:"workflowId"`
	Input           *core.RunInput `json:"input"`
	AllowedHosts    []string       `json:"allowedHosts"`
	CredentialID    string         `json:"credentialId"`
	ProtocolVersion string         `json:"protocolVersion"`
	IdempotencyKey  string         `json:"idempotencyKey"`
	TimeoutMs       int            `json:"timeoutMs"`
}

func (w a2aWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	effect, _ := ctx.Value(governedActionKey{}).(store.ActionEffect)
	return w.invoke(ctx, execCtx, task, task.Input, effect, false)
}

func (w a2aWorker) Reconcile(ctx context.Context, task *core.Task, input map[string]any, execCtx *ExecutionContext, effect store.ActionEffect) (bool, string, map[string]any, error) {
	if effect.ExternalRef == "" {
		return false, "", nil, fmt.Errorf("%w: no recoverable A2A submission identity", ErrOutcomeUncertain)
	}
	out, err := w.invoke(ctx, execCtx, task, governedTaskInput(task, input), effect, true)
	ref, _ := out["remoteRunId"].(string)
	return err == nil, ref, out, err
}

func (w a2aWorker) invoke(ctx context.Context, execCtx *ExecutionContext, task *core.Task, input map[string]any, effect store.ActionEffect, recovering bool) (map[string]any, error) {
	var in a2aInput
	raw, err := json.Marshal(input)
	if err != nil || json.Unmarshal(raw, &in) != nil || in.Endpoint == "" || in.WorkflowID == "" {
		return nil, fmt.Errorf("%w: endpoint and workflowId are required for a2a.invoke", ErrNotApplied)
	}
	if in.ProtocolVersion == "" {
		in.ProtocolVersion = supportedA2AProtocol
	}
	base, err := validateInteropEndpoint(in.Endpoint, in.AllowedHosts)
	if err != nil {
		return nil, err
	}
	baseURL, err := InteropCredentialDestination(base.String(), "a2a:"+in.WorkflowID, in.ProtocolVersion)
	if err != nil {
		return nil, err
	}
	secret, err := w.executor.resolveInteropSecret(ctx, in.CredentialID, task.ID, "a2a:"+in.WorkflowID, baseURL, in.ProtocolVersion)
	if err != nil {
		return nil, err
	}
	timeout := 30 * time.Second
	if in.TimeoutMs > 0 && in.TimeoutMs <= 120_000 {
		timeout = time.Duration(in.TimeoutMs) * time.Millisecond
	}
	runCtx, stop := context.WithTimeout(ctx, timeout)
	defer stop()
	origin := baseURL + "/api/v1/a2a/tasks"
	client := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	remoteID := ""
	reference := effect.ExternalRef
	if recovering && reference != a2aSubmitting {
		if !spreadsheetIDPattern.MatchString(reference) {
			return nil, fmt.Errorf("%w: invalid saved A2A task ID", ErrOutcomeUncertain)
		}
		remoteID = reference
	}
	uncertain := func(message string) error {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "a2a", baseURL, remoteID, message)
		return &uncertainExternalReceipt{reference: reference, message: message}
	}

	if remoteID == "" {
		if effect.IdempotencyKey != "" && !recovering {
			if err := w.executor.store.CheckpointActionReference(runCtx, effect, reference, a2aSubmitting); err != nil {
				return nil, fmt.Errorf("%w: could not record A2A submission: %w", ErrNotApplied, err)
			}
		}
		reference = a2aSubmitting
		if _, iterating := input["iteration_index"]; iterating && task.Options != nil && task.Options.ForEach != nil && effect.IdempotencyKey != "" {
			in.IdempotencyKey = fmt.Sprintf("a2a-%x", sha256.Sum256(fmt.Appendf(nil, "%q:%q", in.IdempotencyKey, effect.IdempotencyKey)))
		} else if in.IdempotencyKey == "" {
			in.IdempotencyKey = core.NewID()
			if effect.IdempotencyKey != "" {
				in.IdempotencyKey = fmt.Sprintf("a2a-%x", sha256.Sum256([]byte(effect.IdempotencyKey)))
			}
		}
		body, err := json.Marshal(map[string]any{
			"protocolVersion": in.ProtocolVersion, "workflowId": in.WorkflowID,
			"idempotencyKey": in.IdempotencyKey, "input": in.Input,
		})
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNotApplied, err)
		}
		code, payload, err := requestA2A(runCtx, client, http.MethodPost, origin, secret, body)
		if err != nil {
			return nil, uncertain(err.Error())
		}
		if code != http.StatusAccepted && code != http.StatusOK {
			if !recovering && code >= 400 && code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests {
				return nil, fmt.Errorf("%w: A2A submission refused (HTTP %d)", ErrNotApplied, code)
			}
			return nil, uncertain(fmt.Sprintf("A2A submission returned HTTP %d", code))
		}
		var started struct {
			ID              string `json:"id"`
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(payload, &started) != nil || !spreadsheetIDPattern.MatchString(started.ID) {
			return nil, uncertain("A2A response missing a valid remote task ID")
		}
		if started.ProtocolVersion != "" && started.ProtocolVersion != in.ProtocolVersion {
			return nil, uncertain("A2A peer reported a different protocolVersion after task admission")
		}
		remoteID, reference = started.ID, started.ID
		if effect.IdempotencyKey != "" {
			if err := w.executor.store.CheckpointActionReference(runCtx, effect, a2aSubmitting, remoteID); err != nil {
				return nil, uncertain("could not checkpoint the admitted A2A task")
			}
		}
	}

	taskURL := origin + "/" + url.PathEscape(remoteID)
	state, err := pollA2A(runCtx, client, taskURL, secret, in.ProtocolVersion)
	if err != nil {
		if ctx.Err() != nil {
			cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			_, _, _ = requestA2A(cancelCtx, client, http.MethodPost, taskURL+"/cancel", secret, nil)
		}
		return nil, uncertain(err.Error())
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "a2a", baseURL, remoteID, "")
	return map[string]any{"remoteRunId": remoteID, "status": state.Status, "artifacts": state.Artifacts}, nil
}

func requestA2A(ctx context.Context, client *http.Client, method, endpoint, secret string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, errors.New(redactToolError(err.Error(), secret))
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxInteropRespBytes+1))
	if err != nil || len(data) > maxInteropRespBytes {
		return resp.StatusCode, nil, errors.New("unreadable or oversized A2A response")
	}
	if secret != "" && bytes.Contains(data, []byte(secret)) {
		return resp.StatusCode, nil, errors.New("A2A response contained sensitive credential material")
	}
	return resp.StatusCode, data, nil
}

type a2aTaskStatus struct {
	Status          string `json:"status"`
	Error           string `json:"error"`
	Artifacts       []any  `json:"artifacts"`
	ProtocolVersion string `json:"protocolVersion"`
}

func pollA2A(ctx context.Context, client *http.Client, endpoint, secret, version string) (a2aTaskStatus, error) {
	backoff := 100 * time.Millisecond
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return a2aTaskStatus{}, ctx.Err()
		case <-timer.C:
		}

		code, data, err := requestA2A(ctx, client, http.MethodGet, endpoint, secret, nil)
		switch {
		case err != nil && code == 0, code >= 500, code == http.StatusTooManyRequests, code == http.StatusRequestTimeout:
			// A transient poll failure cannot start a second remote task.
		case err != nil:
			return a2aTaskStatus{}, err
		case code != http.StatusOK:
			return a2aTaskStatus{}, fmt.Errorf("A2A poll returned HTTP %d", code)
		default:
			var state a2aTaskStatus
			if json.Unmarshal(data, &state) != nil {
				return a2aTaskStatus{}, errors.New("invalid A2A task status response")
			}
			if state.ProtocolVersion != "" && state.ProtocolVersion != version {
				return a2aTaskStatus{}, errors.New("A2A task status reported a different protocolVersion")
			}
			switch state.Status {
			case store.RunCompleted:
				return state, nil
			case store.RunQueued, store.RunRunning:
			case store.RunFailed, store.RunCanceled, store.RunInterrupted:
				return a2aTaskStatus{}, fmt.Errorf("remote A2A task ended with %s: %s", state.Status, redactToolError(state.Error, secret))
			default:
				return a2aTaskStatus{}, errors.New("A2A peer returned an unknown task status")
			}
		}
		timer.Reset(backoff)
		backoff = min(backoff*2, time.Second)
	}
}
