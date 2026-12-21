package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

// ToolSecretResolver resolves workspace-scoped credentials for declarative tool invocations.
type ToolSecretResolver interface {
	ResolveToolSecret(ctx context.Context, credentialID, agentID, toolName string) (string, error)
}

func (e *Executor) SetToolSecretResolver(resolver ToolSecretResolver) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.toolSecretResolver = resolver
}

type governedToolInvoker struct {
	executor *Executor
	execCtx  *ExecutionContext
}

var pathPlaceholder = regexp.MustCompile(`\{([a-zA-Z0-9_.-]+)\}`)

func (inv governedToolInvoker) ToolDefinitions(ctx context.Context, agentID string, names []string) ([]providers.ToolDefinition, error) {
	defs := make([]providers.ToolDefinition, 0, len(names))
	for _, name := range names {
		action, err := inv.executor.store.GetToolAction(ctx, name)
		if err != nil {
			continue
		}
		if !toolPermitted(action, agentID, inv.executor.toolPolicy) {
			continue
		}
		defs = append(defs, providers.ToolDefinition{
			Name:        action.Name,
			Description: action.Description,
			InputSchema: fieldSchemaToJSONSchema(action.InputSchema),
		})
	}
	return defs, nil
}

func fieldSchemaToJSONSchema(schema core.FieldSchema) map[string]any {
	props := make(map[string]any, len(schema))
	required := []string{}
	for name, spec := range schema {
		jtype := spec.Type
		if jtype == "int" {
			jtype = "integer"
		} else if jtype == "map" || jtype == "file" {
			jtype = "object"
		} else if jtype == "bool" {
			jtype = "boolean"
		}
		prop := map[string]any{"type": jtype}
		if spec.Description != "" {
			prop["description"] = spec.Description
		}
		props[name] = prop
		if spec.Required {
			required = append(required, name)
		}
	}
	slices.Sort(required)
	out := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func toolPermitted(action store.ToolAction, agentID string, policy *core.ToolPolicy) bool {
	if policy != nil && policy.IsAllowed(agentID, action.Name) {
		return true
	}
	for _, allowed := range action.AllowedAgents {
		if allowed == "*" || allowed == agentID {
			return true
		}
	}
	return false
}

func hostAllowed(target *url.URL, allowed []string) bool {
	host := strings.ToLower(target.Host)
	hostname := strings.ToLower(target.Hostname())
	for _, entry := range allowed {
		entry = strings.ToLower(entry)
		if host == entry || hostname == entry {
			return true
		}
	}
	return false
}

func (inv governedToolInvoker) Invoke(ctx context.Context, agentID string, task *core.Task, toolName string, args map[string]any) (map[string]any, error) {
	if args == nil {
		args = map[string]any{}
	}
	e := inv.executor
	action, err := e.store.GetToolAction(ctx, toolName)
	if err != nil {
		inv.emit(ctx, events.ToolFailed, task, agentID, toolName, "", err.Error())
		return nil, fmt.Errorf("%w: unknown tool %q", ErrNotApplied, toolName)
	}
	if !toolPermitted(action, agentID, e.toolPolicy) {
		msg := fmt.Sprintf("agent %q is not permitted to invoke tool %q", agentID, toolName)
		inv.emit(ctx, events.ToolFailed, task, agentID, toolName, action.BaseURL, msg)
		return nil, fmt.Errorf("%w: %s", ErrNotApplied, msg)
	}
	if err := action.InputSchema.ValidateValues(args, e.store.WorkspaceID()); err != nil {
		inv.emit(ctx, events.ToolFailed, task, agentID, toolName, action.BaseURL, err.Error())
		return nil, fmt.Errorf("%w: invalid tool arguments: %v", ErrNotApplied, err)
	}

	// Substitute path template placeholders safely using PathEscape.
	usedPathKeys := map[string]bool{}
	path := action.PathTemplate
	var pathErr error
	path = pathPlaceholder.ReplaceAllStringFunc(path, func(tok string) string {
		key := tok[1 : len(tok)-1]
		val, ok := args[key]
		if !ok {
			pathErr = fmt.Errorf("missing path parameter %q", key)
			return ""
		}
		usedPathKeys[key] = true
		return url.PathEscape(fmt.Sprint(val))
	})
	if pathErr != nil {
		inv.emit(ctx, events.ToolFailed, task, agentID, toolName, action.BaseURL, pathErr.Error())
		return nil, fmt.Errorf("%w: %v", ErrNotApplied, pathErr)
	}
	fullURL := action.BaseURL + path
	parsed, err := url.Parse(fullURL)
	if err != nil || parsed.User != nil || !hostAllowed(parsed, action.AllowedHosts) {
		msg := fmt.Sprintf("tool destination %q is not allowed", fullURL)
		inv.emit(ctx, events.ToolFailed, task, agentID, toolName, fullURL, msg)
		return nil, fmt.Errorf("%w: %s", ErrNotApplied, msg)
	}

	// Resolve optional credential separately via workspace Vault.
	secret := ""
	if action.CredentialID != "" {
		e.mu.RLock()
		resolver := e.toolSecretResolver
		e.mu.RUnlock()
		if resolver == nil {
			msg := "credential vault is disabled for tool invocation"
			inv.emit(ctx, events.ToolFailed, task, agentID, toolName, fullURL, msg)
			return nil, fmt.Errorf("%w: %s", ErrNotApplied, msg)
		}
		secret, err = resolver.ResolveToolSecret(ctx, action.CredentialID, agentID, toolName)
		if err != nil {
			msg := "tool credential unavailable or forbidden"
			inv.emit(ctx, events.ToolFailed, task, agentID, toolName, fullURL, msg)
			return nil, fmt.Errorf("%w: %s", ErrNotApplied, msg)
		}
	}

	// Route side-effect tool actions through F06 ActionStore.
	effectKey := ""
	if action.SideEffect && task.RunID != "" {
		rootRunID := task.RunID
		if inv.execCtx != nil && inv.execCtx.rootRunID != "" {
			rootRunID = inv.execCtx.rootRunID
		}
		digest, dErr := computeParamDigest(action.Category, "tool:"+action.Name, fullURL, "tool:"+action.Name, args)
		if dErr != nil {
			return nil, fmt.Errorf("%w: %v", ErrNotApplied, dErr)
		}
		effectKey = fmt.Sprintf("tool-%x", sha256.Sum256([]byte(rootRunID+"\x00"+task.ID+"\x00"+action.Name+"\x00"+digest)))
		requestedBy := ""
		if inv.execCtx != nil {
			requestedBy = inv.execCtx.requestedBy
		}
		existing, proceed, bErr := e.store.BeginActionEffect(ctx, store.ActionEffect{
			IdempotencyKey: effectKey,
			RunID:          task.RunID,
			WorkflowID:     task.WorkflowID,
			TaskID:         task.ID,
			Category:       action.Category,
			Operation:      "tool:" + action.Name,
			Destination:    fullURL,
			Scope:          "workspace:" + e.store.WorkspaceID() + ":tool:" + action.Name,
			ParamDigest:    digest,
			RequestedBy:    requestedBy,
		})
		if bErr != nil {
			inv.emit(ctx, events.ToolFailed, task, agentID, toolName, fullURL, bErr.Error())
			return nil, bErr
		}
		if !proceed {
			inv.emit(ctx, events.ToolInvoked, task, agentID, toolName, fullURL, "reconciled cached result")
			return core.DeepCopyMap(existing.Result), nil
		}
	}

	// Build request payload/query from non-path arguments.
	remaining := make(map[string]any, len(args))
	for k, v := range args {
		if !usedPathKeys[k] {
			remaining[k] = v
		}
	}
	var bodyReader io.Reader
	if action.Method == http.MethodGet || action.Method == http.MethodDelete {
		q := parsed.Query()
		for k, v := range remaining {
			q.Set(k, fmt.Sprint(v))
		}
		parsed.RawQuery = q.Encode()
	} else {
		rawBody, mErr := json.Marshal(remaining)
		if mErr != nil {
			return nil, fmt.Errorf("%w: %v", ErrNotApplied, mErr)
		}
		bodyReader = bytes.NewReader(rawBody)
	}

	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(action.TimeoutMs)*time.Millisecond)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, action.Method, parsed.String(), bodyReader)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotApplied, err)
	}
	if bodyReader != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	if secret != "" {
		if action.AuthScheme == "raw" {
			httpReq.Header.Set(action.AuthHeader, secret)
		} else {
			httpReq.Header.Set(action.AuthHeader, "Bearer "+secret)
		}
	}
	client := &http.Client{
		Timeout: time.Duration(action.TimeoutMs) * time.Millisecond,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			if !hostAllowed(req.URL, action.AllowedHosts) {
				return fmt.Errorf("redirect to disallowed host %q rejected", req.URL.Host)
			}
			return nil
		},
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		msg := redactToolError(err.Error(), secret)
		if effectKey != "" {
			persist, stop := persistenceContext(ctx)
			_, _ = e.store.FinishActionEffect(persist, effectKey, store.EffectUncertain, "", nil, msg)
			stop()
		}
		inv.emit(ctx, events.ToolFailed, task, agentID, toolName, fullURL, msg)
		if effectKey != "" {
			return nil, fmt.Errorf("%w: %s", store.ErrEffectUncertain, msg)
		}
		return nil, errors.New(msg)
	}
	defer resp.Body.Close()

	rawResp, readErr := io.ReadAll(io.LimitReader(resp.Body, int64(action.MaxResponseBytes)+1))
	if readErr != nil || len(rawResp) > action.MaxResponseBytes {
		msg := "tool response read failed or exceeded size limit"
		if effectKey != "" {
			persist, stop := persistenceContext(ctx)
			_, _ = e.store.FinishActionEffect(persist, effectKey, store.EffectUncertain, "", nil, msg)
			stop()
		}
		inv.emit(ctx, events.ToolFailed, task, agentID, toolName, fullURL, msg)
		if effectKey != "" {
			return nil, fmt.Errorf("%w: %s", store.ErrEffectUncertain, msg)
		}
		return nil, errors.New(msg)
	}
	if secret != "" && strings.Contains(string(rawResp), secret) {
		msg := "tool response contained sensitive credential material"
		if effectKey != "" {
			persist, stop := persistenceContext(ctx)
			_, _ = e.store.FinishActionEffect(persist, effectKey, store.EffectUncertain, "", nil, msg)
			stop()
		}
		inv.emit(ctx, events.ToolFailed, task, agentID, toolName, fullURL, msg)
		if effectKey != "" {
			return nil, fmt.Errorf("%w: %s", store.ErrEffectUncertain, msg)
		}
		return nil, errors.New(msg)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := fmt.Sprintf("tool %s returned HTTP %d", toolName, resp.StatusCode)
		if effectKey != "" {
			status := store.EffectUncertain
			if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != 408 {
				status = store.EffectFailed
			}
			persist, stop := persistenceContext(ctx)
			_, _ = e.store.FinishActionEffect(persist, effectKey, status, "", nil, msg)
			stop()
			inv.emit(ctx, events.ToolFailed, task, agentID, toolName, fullURL, msg)
			if status == store.EffectFailed {
				return nil, fmt.Errorf("%w: %s", ErrNotApplied, msg)
			}
			return nil, fmt.Errorf("%w: %s", store.ErrEffectUncertain, msg)
		}
		inv.emit(ctx, events.ToolFailed, task, agentID, toolName, fullURL, msg)
		return nil, errors.New(msg)
	}

	var result map[string]any
	if len(bytes.TrimSpace(rawResp)) == 0 {
		result = map[string]any{"status": resp.StatusCode}
	} else if err := json.Unmarshal(rawResp, &result); err != nil {
		result = map[string]any{"status": resp.StatusCode, "body": string(rawResp)}
	}
	if len(action.OutputSchema) > 0 {
		if err := action.OutputSchema.ValidateValues(result, e.store.WorkspaceID()); err != nil {
			msg := "tool output violated schema: " + err.Error()
			if effectKey != "" {
				persist, stop := persistenceContext(ctx)
				_, _ = e.store.FinishActionEffect(persist, effectKey, store.EffectUncertain, "", nil, msg)
				stop()
				inv.emit(ctx, events.ToolFailed, task, agentID, toolName, fullURL, msg)
				return nil, fmt.Errorf("%w: %s", store.ErrEffectUncertain, msg)
			}
			inv.emit(ctx, events.ToolFailed, task, agentID, toolName, fullURL, msg)
			return nil, errors.New(msg)
		}
	}
	if effectKey != "" {
		persist, stop := persistenceContext(ctx)
		sum := sha256.Sum256(rawResp)
		_, _ = e.store.FinishActionEffect(persist, effectKey, store.EffectSucceeded, "sha256:"+hex.EncodeToString(sum[:8]), result, "")
		stop()
	}
	inv.emit(ctx, events.ToolInvoked, task, agentID, toolName, fullURL, "")
	return result, nil
}

func redactToolError(msg, secret string) string {
	if secret != "" {
		msg = strings.ReplaceAll(msg, secret, "[REDACTED]")
	}
	return observer.RedactString(msg)
}

func (inv governedToolInvoker) emit(ctx context.Context, kind events.EventType, task *core.Task, agentID, toolName, dest, errMsg string) {
	payload := map[string]any{
		"workspace_id": inv.executor.store.WorkspaceID(),
		"agent_id":     agentID,
		"tool":         toolName,
		"attempt":      task.Attempt,
	}
	if inv.execCtx != nil && inv.execCtx.requestedBy != "" {
		payload["actor"] = inv.execCtx.requestedBy
	}
	if dest != "" {
		payload["destination"] = dest
	}
	if errMsg != "" {
		payload["error"] = observer.RedactString(errMsg)
	}
	ev := events.NewEvent(kind, task.WorkflowID, task.ID, payload)
	ev.ID, ev.RunID = core.NewID(), task.RunID
	inv.executor.publishEvent(ctx, ev)
}

type toolStepWorker struct {
	executor *Executor
}

func (w toolStepWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	toolName, _ := task.Input["tool"].(string)
	if toolName == "" {
		return nil, fmt.Errorf("%w: tool name is required", ErrNotApplied)
	}
	args, _ := task.Input["arguments"].(map[string]any)
	inv := governedToolInvoker{executor: w.executor, execCtx: execCtx}
	return inv.Invoke(ctx, task.ID, task, toolName, args)
}

