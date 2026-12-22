package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	defaultSlackBaseURL = "https://slack.com"
	slackWriteScope     = "chat:write"
	maxSlackRespBytes   = 1 << 20
	maxSlackTextBytes   = 16 << 10
)

func hasSlackWriteScope(scopes []string) bool {
	for _, s := range scopes {
		if strings.TrimSpace(s) == slackWriteScope {
			return true
		}
	}
	return false
}

func (e *Executor) resolveSlackToken(ctx context.Context, execCtx *ExecutionContext, connectorID string) (string, store.ConnectorGrant, error) {
	e.mu.RLock()
	resolver := e.connectorTokenResolver
	e.mu.RUnlock()
	if resolver == nil {
		return "", store.ConnectorGrant{}, fmt.Errorf("%w: vault connector resolver is disabled", ErrNotApplied)
	}
	g, err := e.store.GetConnectorGrant(ctx, connectorID)
	if err != nil {
		return "", store.ConnectorGrant{}, fmt.Errorf("%w: connector %s unavailable", ErrNotApplied, connectorID)
	}
	if g.Provider != "slack" {
		return "", g, fmt.Errorf("%w: connector %s is not a slack grant", ErrNotApplied, connectorID)
	}
	status := store.ComputeConnectorStatus(g, time.Now().UTC())
	if status == store.ConnectorRevoked || status == store.ConnectorExpired || status == store.ConnectorPending {
		return "", g, fmt.Errorf("%w: connector %s is %s", ErrNotApplied, connectorID, status)
	}
	caller := ""
	if execCtx != nil {
		caller = execCtx.requestedBy
	}
	if g.GrantType == store.GrantDelegatedUser && caller != "" && caller != "owner" && g.OwnerMemberID != caller {
		return "", g, fmt.Errorf("%w: caller cannot use another member's delegated grant", ErrNotApplied)
	}
	if !hasSlackWriteScope(g.GrantedScopes) {
		return "", g, fmt.Errorf("%w: connector %s lacks %s scope", ErrNotApplied, connectorID, slackWriteScope)
	}
	bundle, err := resolver.ResolveConnectorGrant(ctx, g.CredentialID, g.OwnerMemberID, g.Provider)
	if err != nil {
		return "", g, fmt.Errorf("%w: connector credential unavailable or revoked", ErrNotApplied)
	}
	if !bundle.ExpiresAt.IsZero() && !time.Now().UTC().Before(bundle.ExpiresAt) {
		return "", g, fmt.Errorf("%w: connector token expired", ErrNotApplied)
	}
	if !hasSlackWriteScope(bundle.Scopes) {
		return "", g, fmt.Errorf("%w: token bundle lacks %s scope", ErrNotApplied, slackWriteScope)
	}
	return bundle.AccessToken, g, nil
}

type slackParams struct {
	ConnectorID     string
	BaseURL         string
	Channel         string
	AllowedChannels []string
	Text            string
	ThreadTS        string
	ApprovalID      string
}

func parseSlackParams(input map[string]any, operation string) (slackParams, error) {
	var p slackParams
	p.ConnectorID, _ = input["connectorId"].(string)
	p.ConnectorID = strings.TrimSpace(p.ConnectorID)
	if p.ConnectorID == "" {
		return p, fmt.Errorf("%w: connectorId is required", ErrNotApplied)
	}
	rawBase, _ := input["baseUrl"].(string)
	base, err := parseDocsBaseURL(rawBase, defaultSlackBaseURL)
	if err != nil {
		return p, err
	}
	p.BaseURL = base
	p.Channel, _ = input["channel"].(string)
	p.Channel = strings.TrimSpace(p.Channel)
	p.Text, _ = input["text"].(string)
	p.ThreadTS, _ = input["threadTs"].(string)
	p.ThreadTS = strings.TrimSpace(p.ThreadTS)
	p.ApprovalID, _ = input["approvalId"].(string)
	p.ApprovalID = strings.TrimSpace(p.ApprovalID)
	if p.Channel == "" || len(p.Channel) > 128 || strings.ContainsAny(p.Channel, " \r\n\t\x00") {
		return p, fmt.Errorf("%w: valid slack channel is required", ErrNotApplied)
	}
	if rawAllowed, ok := input["allowedChannels"].([]any); ok {
		for _, item := range rawAllowed {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				p.AllowedChannels = append(p.AllowedChannels, strings.TrimSpace(s))
			}
		}
	}
	if len(p.AllowedChannels) > 0 && !slices.Contains(p.AllowedChannels, p.Channel) {
		return p, fmt.Errorf("%w: channel %q is not in allowedChannels", ErrNotApplied, p.Channel)
	}
	if len(p.Text) > maxSlackTextBytes {
		return p, fmt.Errorf("%w: slack message exceeds max %d bytes", ErrNotApplied, maxSlackTextBytes)
	}
	switch operation {
	case "slack.post":
		if strings.TrimSpace(p.Text) == "" {
			return p, fmt.Errorf("%w: slack message text is required", ErrNotApplied)
		}
	case "slack.notify_approval":
		if p.ApprovalID == "" {
			return p, fmt.Errorf("%w: approvalId is required for slack.notify_approval", ErrNotApplied)
		}
	}
	return p, nil
}

type slackWorker struct {
	executor  *Executor
	operation string // slack.post, slack.notify_approval
}

func (w slackWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	params, err := parseSlackParams(task.Input, w.operation)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "slack", w.operation, "", observer.RedactString(err.Error()))
		return nil, err
	}
	token, _, err := w.executor.resolveSlackToken(ctx, execCtx, params.ConnectorID)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "slack", params.Channel, "", observer.RedactString(err.Error()))
		return nil, err
	}

	text := params.Text
	if w.operation == "slack.notify_approval" {
		approvals, err := w.executor.store.ListApprovals(ctx, "", 200)
		if err != nil {
			return nil, err
		}
		var found *store.ApprovalRecord
		for i := range approvals {
			if approvals[i].ID == params.ApprovalID {
				found = &approvals[i]
				break
			}
		}
		if found == nil {
			return nil, fmt.Errorf("%w: approval %s not found", ErrNotApplied, params.ApprovalID)
		}
		text = fmt.Sprintf("Approval %s [%s]\nOperation: %s\nDestination: %s\nScope: %s\nPreview: %s",
			found.ID, found.Status, found.Operation, found.Destination, found.Scope, observer.RedactString(found.Preview))
	}

	payload := map[string]any{
		"channel": params.Channel,
		"text":    observer.RedactString(text),
	}
	if params.ThreadTS != "" {
		payload["thread_ts"] = params.ThreadTS
	}
	body, _ := json.Marshal(payload)
	baseURL, _ := url.Parse(params.BaseURL)
	client := interopHTTPClient(15*time.Second, []string{strings.ToLower(baseURL.Host)})
	dest := "slack:" + params.Channel
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, params.BaseURL+"/api/chat.postMessage", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := client.Do(req)
	if err != nil {
		msg := strings.ReplaceAll(observer.RedactString(err.Error()), token, "[REDACTED]")
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "slack", dest, "", msg)
		return nil, fmt.Errorf("%w: slack transport failure: %s", ErrOutcomeUncertain, msg)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSlackRespBytes+1))
	if err != nil || len(raw) > maxSlackRespBytes {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "slack", dest, "", "invalid or oversized slack response")
		return nil, fmt.Errorf("%w: invalid or oversized slack response", ErrOutcomeUncertain)
	}
	if token != "" && bytes.Contains(raw, []byte(token)) {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "slack", dest, "", "response echoed credential")
		return nil, fmt.Errorf("%w: slack response echoed credential", ErrOutcomeUncertain)
	}
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests {
		msg := fmt.Sprintf("slack returned HTTP %d", resp.StatusCode)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "slack", dest, "", msg)
		return nil, fmt.Errorf("%w: %s", ErrOutcomeUncertain, msg)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := fmt.Sprintf("slack returned HTTP %d", resp.StatusCode)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "slack", dest, "", msg)
		return nil, fmt.Errorf("%w: %s", ErrNotApplied, msg)
	}
	var env struct {
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
		Channel string `json:"channel"`
		TS      string `json:"ts"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("%w: malformed JSON from slack API", ErrOutcomeUncertain)
	}
	if !env.OK {
		msg := fmt.Sprintf("slack error: %s", env.Error)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "slack", dest, "", msg)
		switch env.Error {
		case "ratelimited", "internal_error", "service_unavailable", "request_timeout":
			return nil, fmt.Errorf("%w: %s", ErrOutcomeUncertain, msg)
		default:
			return nil, fmt.Errorf("%w: %s", ErrNotApplied, msg)
		}
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "slack", dest, env.TS, "")
	return map[string]any{
		"connectorId": params.ConnectorID,
		"channel":     params.Channel,
		"ts":          env.TS,
		"threadTs":    params.ThreadTS,
		"operation":   w.operation,
	}, nil
}
