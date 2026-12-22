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
	defaultWhatsAppBaseURL = "https://graph.facebook.com"
	whatsAppAPIVersion     = "v21.0"
	whatsAppScope          = "whatsapp_business_messaging"
	maxWhatsAppRespBytes   = 1 << 20
	maxWhatsAppTextRunes   = 4096
	whatsAppSessionWindow  = 24 * time.Hour
)

func hasWhatsAppScope(scopes []string) bool {
	for _, s := range scopes {
		if strings.TrimSpace(s) == whatsAppScope {
			return true
		}
	}
	return false
}

// normalizeWhatsAppPhone accepts E.164 digits with an optional leading '+'.
// Returns digits-only form as expected by Meta's Cloud API "to" field.
func normalizeWhatsAppPhone(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "+")
	if len(s) < 7 || len(s) > 15 {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return "", false
		}
	}
	return s, true
}

func validWhatsAppID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '-' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

func validWhatsAppTemplateName(name string) bool {
	if name == "" || len(name) > 512 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		ok := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

func validWhatsAppLangCode(code string) bool {
	if len(code) < 2 || len(code) > 16 {
		return false
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

func (e *Executor) resolveWhatsAppToken(ctx context.Context, execCtx *ExecutionContext, connectorID string) (string, store.ConnectorGrant, error) {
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
	if g.Provider != "whatsapp" {
		return "", g, fmt.Errorf("%w: connector %s is not a whatsapp grant", ErrNotApplied, connectorID)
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
	if !hasWhatsAppScope(g.GrantedScopes) {
		return "", g, fmt.Errorf("%w: connector %s lacks %s scope", ErrNotApplied, connectorID, whatsAppScope)
	}
	bundle, err := resolver.ResolveConnectorGrant(ctx, g.CredentialID, g.OwnerMemberID, g.Provider)
	if err != nil {
		return "", g, fmt.Errorf("%w: connector credential unavailable or revoked", ErrNotApplied)
	}
	if !bundle.ExpiresAt.IsZero() && !time.Now().UTC().Before(bundle.ExpiresAt) {
		return "", g, fmt.Errorf("%w: connector token expired", ErrNotApplied)
	}
	if !hasWhatsAppScope(bundle.Scopes) {
		return "", g, fmt.Errorf("%w: token bundle lacks %s scope", ErrNotApplied, whatsAppScope)
	}
	if strings.TrimSpace(bundle.AccessToken) == "" {
		return "", g, fmt.Errorf("%w: connector token is empty", ErrNotApplied)
	}
	return bundle.AccessToken, g, nil
}

type whatsAppParams struct {
	ConnectorID           string
	BaseURL               string
	PhoneNumberID         string
	AllowedPhoneNumberIDs []string
	To                    string
	AllowedRecipients     []string
	ReplyToMessageID      string
	Body                  string
	LastInboundAt         string
	RequireSessionWindow  bool
	TemplateName          string
	AllowedTemplates      []string
	LanguageCode          string
	BodyParams            []string
}

func parseWhatsAppParams(input map[string]any, operation string) (whatsAppParams, error) {
	var p whatsAppParams
	p.ConnectorID, _ = input["connectorId"].(string)
	p.ConnectorID = strings.TrimSpace(p.ConnectorID)
	if p.ConnectorID == "" {
		return p, fmt.Errorf("%w: connectorId is required", ErrNotApplied)
	}
	rawBase, _ := input["baseUrl"].(string)
	base, err := parseDocsBaseURL(rawBase, defaultWhatsAppBaseURL)
	if err != nil {
		return p, err
	}
	p.BaseURL = base
	p.PhoneNumberID, _ = input["phoneNumberId"].(string)
	p.PhoneNumberID = strings.TrimSpace(p.PhoneNumberID)
	if !validWhatsAppID(p.PhoneNumberID) {
		return p, fmt.Errorf("%w: valid phoneNumberId is required", ErrNotApplied)
	}
	if rawAllowedPN, ok := input["allowedPhoneNumberIds"].([]any); ok {
		for _, item := range rawAllowedPN {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				p.AllowedPhoneNumberIDs = append(p.AllowedPhoneNumberIDs, strings.TrimSpace(s))
			}
		}
	}
	if len(p.AllowedPhoneNumberIDs) > 0 && !slices.Contains(p.AllowedPhoneNumberIDs, p.PhoneNumberID) {
		return p, fmt.Errorf("%w: phoneNumberId %q is not in allowedPhoneNumberIds", ErrNotApplied, p.PhoneNumberID)
	}

	rawTo, _ := input["to"].(string)
	to, ok := normalizeWhatsAppPhone(rawTo)
	if !ok {
		return p, fmt.Errorf("%w: valid E.164 recipient phone number is required", ErrNotApplied)
	}
	p.To = to
	if rawAllowedTo, ok := input["allowedRecipients"].([]any); ok {
		for _, item := range rawAllowedTo {
			if s, ok := item.(string); ok {
				if norm, ok := normalizeWhatsAppPhone(s); ok {
					p.AllowedRecipients = append(p.AllowedRecipients, norm)
				}
			}
		}
	}
	if len(p.AllowedRecipients) > 0 && !slices.Contains(p.AllowedRecipients, p.To) {
		return p, fmt.Errorf("%w: recipient %q is not in allowedRecipients", ErrNotApplied, p.To)
	}

	p.ReplyToMessageID, _ = input["replyToMessageId"].(string)
	p.ReplyToMessageID = strings.TrimSpace(p.ReplyToMessageID)
	if p.ReplyToMessageID != "" && !validWhatsAppID(p.ReplyToMessageID) {
		return p, fmt.Errorf("%w: invalid replyToMessageId", ErrNotApplied)
	}

	switch operation {
	case "whatsapp.send_text":
		p.Body, _ = input["body"].(string)
		if strings.TrimSpace(p.Body) == "" {
			return p, fmt.Errorf("%w: whatsapp message body is required", ErrNotApplied)
		}
		if utf8.RuneCountInString(p.Body) > maxWhatsAppTextRunes {
			return p, fmt.Errorf("%w: whatsapp body exceeds max %d characters", ErrNotApplied, maxWhatsAppTextRunes)
		}
		p.LastInboundAt, _ = input["lastInboundAt"].(string)
		p.LastInboundAt = strings.TrimSpace(p.LastInboundAt)
		p.RequireSessionWindow, _ = input["requireSessionWindow"].(bool)
		if p.RequireSessionWindow && p.LastInboundAt == "" {
			return p, fmt.Errorf("%w: whatsapp 24-hour session window requires lastInboundAt; use whatsapp.send_template for outbound initiation", ErrNotApplied)
		}
		if p.LastInboundAt != "" {
			last, err := time.Parse(time.RFC3339, p.LastInboundAt)
			if err != nil {
				return p, fmt.Errorf("%w: lastInboundAt must be RFC 3339 timestamp", ErrNotApplied)
			}
			if time.Since(last) > whatsAppSessionWindow {
				return p, fmt.Errorf("%w: whatsapp restriction: 24-hour customer service window expired; use whatsapp.send_template", ErrNotApplied)
			}
		}
	case "whatsapp.send_template":
		p.TemplateName, _ = input["templateName"].(string)
		p.TemplateName = strings.TrimSpace(p.TemplateName)
		if !validWhatsAppTemplateName(p.TemplateName) {
			return p, fmt.Errorf("%w: valid lowercase templateName ([a-z0-9_]+) is required", ErrNotApplied)
		}
		if rawAllowedTpl, ok := input["allowedTemplates"].([]any); ok {
			for _, item := range rawAllowedTpl {
				if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
					p.AllowedTemplates = append(p.AllowedTemplates, strings.TrimSpace(s))
				}
			}
		}
		if len(p.AllowedTemplates) > 0 && !slices.Contains(p.AllowedTemplates, p.TemplateName) {
			return p, fmt.Errorf("%w: template %q is not in allowedTemplates", ErrNotApplied, p.TemplateName)
		}
		p.LanguageCode, _ = input["languageCode"].(string)
		p.LanguageCode = strings.TrimSpace(p.LanguageCode)
		if p.LanguageCode == "" {
			p.LanguageCode = "en_US"
		}
		if !validWhatsAppLangCode(p.LanguageCode) {
			return p, fmt.Errorf("%w: invalid template languageCode", ErrNotApplied)
		}
		if rawParams, ok := input["bodyParams"].([]any); ok {
			if len(rawParams) > 32 {
				return p, fmt.Errorf("%w: too many template bodyParams (max 32)", ErrNotApplied)
			}
			for _, item := range rawParams {
				s, ok := item.(string)
				if !ok {
					return p, fmt.Errorf("%w: template bodyParams entries must be strings", ErrNotApplied)
				}
				p.BodyParams = append(p.BodyParams, s)
			}
		}
	}
	return p, nil
}

func classifyWhatsAppError(statusCode int, code int, msg string) error {
	clean := observer.RedactString(msg)
	if len(clean) > 200 {
		clean = clean[:200] + "…"
	}
	switch code {
	case 130429, 80007, 4, 2:
		return fmt.Errorf("%w: whatsapp rate limit or transient error (%d): %s", ErrOutcomeUncertain, code, clean)
	case 131047:
		return fmt.Errorf("%w: whatsapp restriction (131047): 24-hour customer service window expired; use whatsapp.send_template", ErrNotApplied)
	case 131026:
		return fmt.Errorf("%w: whatsapp restriction (131026): recipient undeliverable or not opted in", ErrNotApplied)
	case 132000, 132001, 132005, 132012, 132015, 132016:
		return fmt.Errorf("%w: whatsapp template restriction (%d): %s", ErrNotApplied, code, clean)
	case 190:
		return fmt.Errorf("%w: whatsapp auth error (190): token invalid or expired", ErrNotApplied)
	case 10, 200:
		return fmt.Errorf("%w: whatsapp permission restriction (%d): %s", ErrNotApplied, code, clean)
	}
	if statusCode >= 500 || statusCode == http.StatusRequestTimeout || statusCode == http.StatusTooManyRequests {
		return fmt.Errorf("%w: whatsapp returned HTTP %d", ErrOutcomeUncertain, statusCode)
	}
	if statusCode == http.StatusForbidden {
		return fmt.Errorf("%w: whatsapp access denied (HTTP 403): policy or account restriction", ErrNotApplied)
	}
	return fmt.Errorf("%w: whatsapp returned HTTP %d", ErrNotApplied, statusCode)
}

type whatsAppWorker struct {
	executor  *Executor
	operation string // whatsapp.send_text, whatsapp.send_template
}

func (w whatsAppWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	params, err := parseWhatsAppParams(task.Input, w.operation)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "whatsapp", w.operation, "", observer.RedactString(err.Error()))
		return nil, err
	}
	token, _, err := w.executor.resolveWhatsAppToken(ctx, execCtx, params.ConnectorID)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "whatsapp", params.To, "", observer.RedactString(err.Error()))
		return nil, err
	}

	payload := map[string]any{
		"messaging_product": "whatsapp",
		"recipient_type":    "individual",
		"to":                params.To,
	}
	if params.ReplyToMessageID != "" {
		payload["context"] = map[string]any{"message_id": params.ReplyToMessageID}
	}
	if w.operation == "whatsapp.send_text" {
		payload["type"] = "text"
		payload["text"] = map[string]any{
			"preview_url": false,
			"body":        observer.RedactString(params.Body),
		}
	} else {
		tpl := map[string]any{
			"name":     params.TemplateName,
			"language": map[string]any{"code": params.LanguageCode},
		}
		if len(params.BodyParams) > 0 {
			comps := make([]map[string]any, 0, len(params.BodyParams))
			for _, bp := range params.BodyParams {
				comps = append(comps, map[string]any{
					"type": "text",
					"text": observer.RedactString(bp),
				})
			}
			tpl["components"] = []map[string]any{{
				"type":       "body",
				"parameters": comps,
			}}
		}
		payload["type"] = "template"
		payload["template"] = tpl
	}

	body, _ := json.Marshal(payload)
	baseURL, _ := url.Parse(params.BaseURL)
	client := interopHTTPClient(15*time.Second, []string{strings.ToLower(baseURL.Host)})
	dest := "whatsapp:" + params.PhoneNumberID + "/" + params.To
	endpoint := params.BaseURL + "/" + whatsAppAPIVersion + "/" + url.PathEscape(params.PhoneNumberID) + "/messages"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		msg := strings.ReplaceAll(observer.RedactString(err.Error()), token, "[REDACTED]")
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "whatsapp", dest, "", msg)
		return nil, fmt.Errorf("%w: whatsapp transport failure: %s", ErrOutcomeUncertain, msg)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxWhatsAppRespBytes+1))
	if err != nil || len(raw) > maxWhatsAppRespBytes {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "whatsapp", dest, "", "invalid or oversized whatsapp response")
		return nil, fmt.Errorf("%w: invalid or oversized whatsapp response", ErrOutcomeUncertain)
	}
	if token != "" && bytes.Contains(raw, []byte(token)) {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "whatsapp", dest, "", "response echoed credential")
		return nil, fmt.Errorf("%w: whatsapp response echoed credential", ErrOutcomeUncertain)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errEnv struct {
			Error struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &errEnv)
		classified := classifyWhatsAppError(resp.StatusCode, errEnv.Error.Code, strings.ReplaceAll(errEnv.Error.Message, token, "[REDACTED]"))
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "whatsapp", dest, "", observer.RedactString(classified.Error()))
		return nil, classified
	}
	var env struct {
		Messages []struct {
			ID            string `json:"id"`
			MessageStatus string `json:"message_status"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("%w: malformed JSON from whatsapp API", ErrOutcomeUncertain)
	}
	msgID := ""
	msgStatus := "accepted"
	if len(env.Messages) > 0 {
		msgID = env.Messages[0].ID
		if env.Messages[0].MessageStatus != "" {
			msgStatus = env.Messages[0].MessageStatus
		}
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "whatsapp", dest, msgID, "")
	return map[string]any{
		"connectorId":   params.ConnectorID,
		"phoneNumberId": params.PhoneNumberID,
		"to":            params.To,
		"messageId":     msgID,
		"messageStatus": msgStatus,
		"templateName":  params.TemplateName,
		"operation":     w.operation,
	}, nil
}
