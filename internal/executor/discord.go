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
	"unicode/utf8"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	defaultDiscordBaseURL  = "https://discord.com"
	discordBotScope        = "bot"
	maxDiscordRespBytes    = 1 << 20
	maxDiscordContentRunes = 2000
)

func hasDiscordBotScope(scopes []string) bool {
	for _, s := range scopes {
		if strings.TrimSpace(s) == discordBotScope {
			return true
		}
	}
	return false
}

func validDiscordID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlphaNum := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if !isAlphaNum && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func truncateRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	if max == 1 {
		return "…"
	}
	return string(r[:max-1]) + "…"
}

func (e *Executor) resolveDiscordToken(ctx context.Context, execCtx *ExecutionContext, connectorID string) (string, store.ConnectorGrant, error) {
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
	if g.Provider != "discord" {
		return "", g, fmt.Errorf("%w: connector %s is not a discord grant", ErrNotApplied, connectorID)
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
	if !hasDiscordBotScope(g.GrantedScopes) {
		return "", g, fmt.Errorf("%w: connector %s lacks %s scope", ErrNotApplied, connectorID, discordBotScope)
	}
	bundle, err := resolver.ResolveConnectorGrant(ctx, g.CredentialID, g.OwnerMemberID, g.Provider)
	if err != nil {
		return "", g, fmt.Errorf("%w: connector credential unavailable or revoked", ErrNotApplied)
	}
	if !bundle.ExpiresAt.IsZero() && !time.Now().UTC().Before(bundle.ExpiresAt) {
		return "", g, fmt.Errorf("%w: connector token expired", ErrNotApplied)
	}
	if !hasDiscordBotScope(bundle.Scopes) {
		return "", g, fmt.Errorf("%w: token bundle lacks %s scope", ErrNotApplied, discordBotScope)
	}
	if strings.TrimSpace(bundle.AccessToken) == "" {
		return "", g, fmt.Errorf("%w: connector token is empty", ErrNotApplied)
	}
	return bundle.AccessToken, g, nil
}

type discordParams struct {
	ConnectorID      string
	BaseURL          string
	GuildID          string
	AllowedGuilds    []string
	ChannelID        string
	AllowedChannels  []string
	Content          string
	ReplyToMessageID string
	ApprovalID       string
}

func parseDiscordParams(input map[string]any, operation string) (discordParams, error) {
	var p discordParams
	p.ConnectorID, _ = input["connectorId"].(string)
	p.ConnectorID = strings.TrimSpace(p.ConnectorID)
	if p.ConnectorID == "" {
		return p, fmt.Errorf("%w: connectorId is required", ErrNotApplied)
	}
	rawBase, _ := input["baseUrl"].(string)
	base, err := parseDocsBaseURL(rawBase, defaultDiscordBaseURL)
	if err != nil {
		return p, err
	}
	p.BaseURL = base
	p.GuildID, _ = input["guildId"].(string)
	p.GuildID = strings.TrimSpace(p.GuildID)
	p.ChannelID, _ = input["channelId"].(string)
	p.ChannelID = strings.TrimSpace(p.ChannelID)
	p.Content, _ = input["content"].(string)
	p.ReplyToMessageID, _ = input["replyToMessageId"].(string)
	p.ReplyToMessageID = strings.TrimSpace(p.ReplyToMessageID)
	p.ApprovalID, _ = input["approvalId"].(string)
	p.ApprovalID = strings.TrimSpace(p.ApprovalID)

	if !validDiscordID(p.ChannelID) {
		return p, fmt.Errorf("%w: valid discord channelId is required", ErrNotApplied)
	}
	if p.GuildID != "" && !validDiscordID(p.GuildID) {
		return p, fmt.Errorf("%w: invalid discord guildId", ErrNotApplied)
	}
	if p.ReplyToMessageID != "" && !validDiscordID(p.ReplyToMessageID) {
		return p, fmt.Errorf("%w: invalid discord replyToMessageId", ErrNotApplied)
	}
	if rawGuilds, ok := input["allowedGuilds"].([]any); ok {
		for _, item := range rawGuilds {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				p.AllowedGuilds = append(p.AllowedGuilds, strings.TrimSpace(s))
			}
		}
	}
	if len(p.AllowedGuilds) > 0 && (p.GuildID == "" || !slices.Contains(p.AllowedGuilds, p.GuildID)) {
		return p, fmt.Errorf("%w: guild %q is not in allowedGuilds", ErrNotApplied, p.GuildID)
	}
	if rawAllowed, ok := input["allowedChannels"].([]any); ok {
		for _, item := range rawAllowed {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				p.AllowedChannels = append(p.AllowedChannels, strings.TrimSpace(s))
			}
		}
	}
	if len(p.AllowedChannels) > 0 && !slices.Contains(p.AllowedChannels, p.ChannelID) {
		return p, fmt.Errorf("%w: channel %q is not in allowedChannels", ErrNotApplied, p.ChannelID)
	}
	if utf8.RuneCountInString(p.Content) > maxDiscordContentRunes {
		return p, fmt.Errorf("%w: discord content exceeds max %d characters", ErrNotApplied, maxDiscordContentRunes)
	}
	switch operation {
	case "discord.post":
		if strings.TrimSpace(p.Content) == "" {
			return p, fmt.Errorf("%w: discord message content is required", ErrNotApplied)
		}
	case "discord.notify_approval":
		if p.ApprovalID == "" {
			return p, fmt.Errorf("%w: approvalId is required for discord.notify_approval", ErrNotApplied)
		}
	}
	return p, nil
}

type discordWorker struct {
	executor  *Executor
	operation string // discord.post, discord.notify_approval
}

func (w discordWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	params, err := parseDiscordParams(task.Input, w.operation)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "discord", w.operation, "", observer.RedactString(err.Error()))
		return nil, err
	}
	token, _, err := w.executor.resolveDiscordToken(ctx, execCtx, params.ConnectorID)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "discord", params.ChannelID, "", observer.RedactString(err.Error()))
		return nil, err
	}

	content := params.Content
	if w.operation == "discord.notify_approval" {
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
		content = truncateRunes(fmt.Sprintf("Approval %s [%s]\nOperation: %s\nDestination: %s\nScope: %s\nPreview: %s",
			found.ID, found.Status, found.Operation, found.Destination, found.Scope, observer.RedactString(found.Preview)), maxDiscordContentRunes)
	}

	payload := map[string]any{
		"content": observer.RedactString(content),
		// Prevent untrusted workflow output from triggering @everyone, @here, or role pings.
		"allowed_mentions": map[string]any{"parse": []string{}},
	}
	if params.ReplyToMessageID != "" {
		payload["message_reference"] = map[string]any{
			"message_id":         params.ReplyToMessageID,
			"fail_if_not_exists": false,
		}
	}
	body, _ := json.Marshal(payload)
	baseURL, _ := url.Parse(params.BaseURL)
	client := interopHTTPClient(15*time.Second, []string{strings.ToLower(baseURL.Host)})
	dest := "discord:" + params.ChannelID
	if params.GuildID != "" {
		dest = "discord:" + params.GuildID + "/" + params.ChannelID
	}
	endpoint := params.BaseURL + "/api/v10/channels/" + url.PathEscape(params.ChannelID) + "/messages"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bot "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		msg := strings.ReplaceAll(observer.RedactString(err.Error()), token, "[REDACTED]")
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "discord", dest, "", msg)
		return nil, fmt.Errorf("%w: discord transport failure: %s", ErrOutcomeUncertain, msg)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDiscordRespBytes+1))
	if err != nil || len(raw) > maxDiscordRespBytes {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "discord", dest, "", "invalid or oversized discord response")
		return nil, fmt.Errorf("%w: invalid or oversized discord response", ErrOutcomeUncertain)
	}
	if token != "" && bytes.Contains(raw, []byte(token)) {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "discord", dest, "", "response echoed credential")
		return nil, fmt.Errorf("%w: discord response echoed credential", ErrOutcomeUncertain)
	}
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests {
		msg := fmt.Sprintf("discord returned HTTP %d", resp.StatusCode)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "discord", dest, "", msg)
		return nil, fmt.Errorf("%w: %s", ErrOutcomeUncertain, msg)
	}
	if resp.StatusCode == http.StatusForbidden {
		msg := "discord access denied (HTTP 403): bot may lack channel permission"
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "discord", dest, "", msg)
		return nil, fmt.Errorf("%w: %s", ErrNotApplied, msg)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := fmt.Sprintf("discord returned HTTP %d", resp.StatusCode)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "discord", dest, "", msg)
		return nil, fmt.Errorf("%w: %s", ErrNotApplied, msg)
	}
	var env struct {
		ID        string `json:"id"`
		ChannelID string `json:"channel_id"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("%w: malformed JSON from discord API", ErrOutcomeUncertain)
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "discord", dest, env.ID, "")
	return map[string]any{
		"connectorId":      params.ConnectorID,
		"guildId":          params.GuildID,
		"channelId":        params.ChannelID,
		"messageId":        env.ID,
		"replyToMessageId": params.ReplyToMessageID,
		"operation":        w.operation,
	}, nil
}
