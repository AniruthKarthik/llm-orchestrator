package executor

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	defaultGmailBaseURL = "https://gmail.googleapis.com"
	gmailReadScope      = "https://www.googleapis.com/auth/gmail.readonly"
	gmailComposeScope   = "https://www.googleapis.com/auth/gmail.compose"
	gmailSendScope      = "https://www.googleapis.com/auth/gmail.send"
	gmailModifyScope    = "https://www.googleapis.com/auth/gmail.modify"
	gmailFullScope      = "https://mail.google.com/"
	maxGmailRespBytes   = 2 << 20
	maxGmailBodyBytes   = 256 << 10
)

func hasGmailScope(scopes []string, operation string) bool {
	for _, s := range scopes {
		t := strings.TrimSpace(s)
		if t == gmailFullScope || t == gmailModifyScope || t == "gmail.modify" {
			return true
		}
		switch operation {
		case "gmail.search", "gmail.fetch":
			if t == gmailReadScope || t == "gmail.readonly" {
				return true
			}
		case "gmail.draft":
			if t == gmailComposeScope || t == "gmail.compose" {
				return true
			}
		case "gmail.send":
			if t == gmailSendScope || t == "gmail.send" {
				return true
			}
		}
	}
	return false
}

func (e *Executor) resolveGmailToken(ctx context.Context, execCtx *ExecutionContext, connectorID, operation string) (string, store.ConnectorGrant, error) {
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
	if g.Provider != "google_workspace" {
		return "", g, fmt.Errorf("%w: connector %s is not a google_workspace grant", ErrNotApplied, connectorID)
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
	if !hasGmailScope(g.GrantedScopes, operation) {
		return "", g, fmt.Errorf("%w: connector %s lacks required scope for %s", ErrNotApplied, connectorID, operation)
	}
	bundle, err := resolver.ResolveConnectorGrant(ctx, g.CredentialID, g.OwnerMemberID, g.Provider)
	if err != nil {
		return "", g, fmt.Errorf("%w: connector credential unavailable or revoked", ErrNotApplied)
	}
	if !bundle.ExpiresAt.IsZero() && !time.Now().UTC().Before(bundle.ExpiresAt) {
		return "", g, fmt.Errorf("%w: connector token expired", ErrNotApplied)
	}
	if !hasGmailScope(bundle.Scopes, operation) {
		return "", g, fmt.Errorf("%w: token bundle lacks required scope for %s", ErrNotApplied, operation)
	}
	return bundle.AccessToken, g, nil
}

type gmailParams struct {
	ConnectorID     string
	BaseURL         string
	Query           string
	MaxResults      int
	ThreadID        string
	DraftID         string
	SaveAttachments bool
	To              []string
	CC              []string
	BCC             []string
	Subject         string
	Body            string
}

func parseEmailList(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	var items []string
	switch v := raw.(type) {
	case []string:
		items = v
	case []any:
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%w: recipient must be a string email address", ErrNotApplied)
			}
			items = append(items, s)
		}
	case string:
		for _, part := range strings.Split(v, ",") {
			if strings.TrimSpace(part) != "" {
				items = append(items, part)
			}
		}
	default:
		return nil, fmt.Errorf("%w: invalid recipient list", ErrNotApplied)
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		addr := strings.TrimSpace(item)
		if addr == "" || strings.ContainsAny(addr, "\r\n\x00") {
			return nil, fmt.Errorf("%w: invalid recipient address", ErrNotApplied)
		}
		parsed, err := mail.ParseAddress(addr)
		if err != nil || parsed.Address == "" {
			return nil, fmt.Errorf("%w: invalid email address %q", ErrNotApplied, addr)
		}
		out = append(out, parsed.Address)
	}
	return out, nil
}

func parseGmailBaseURL(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return defaultGmailBaseURL, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return "", fmt.Errorf("%w: invalid gmail baseUrl", ErrNotApplied)
	}
	if u.String() != defaultGmailBaseURL && !(u.Scheme == "http" && isLocalLoopback(u.Hostname())) {
		return "", fmt.Errorf("%w: gmail baseUrl override must be loopback HTTP or %s", ErrNotApplied, defaultGmailBaseURL)
	}
	return raw, nil
}

func parseGmailParams(input map[string]any, operation string) (gmailParams, error) {
	var p gmailParams
	p.ConnectorID, _ = input["connectorId"].(string)
	p.ConnectorID = strings.TrimSpace(p.ConnectorID)
	if p.ConnectorID == "" {
		return p, fmt.Errorf("%w: connectorId is required", ErrNotApplied)
	}
	rawBase, _ := input["baseUrl"].(string)
	base, err := parseGmailBaseURL(rawBase)
	if err != nil {
		return p, err
	}
	p.BaseURL = base
	p.Query, _ = input["query"].(string)
	p.ThreadID, _ = input["threadId"].(string)
	p.ThreadID = strings.TrimSpace(p.ThreadID)
	p.DraftID, _ = input["draftId"].(string)
	p.DraftID = strings.TrimSpace(p.DraftID)
	p.SaveAttachments, _ = input["saveAttachments"].(bool)
	p.Subject, _ = input["subject"].(string)
	p.Body, _ = input["body"].(string)
	if mr, ok := input["maxResults"].(float64); ok && mr > 0 {
		p.MaxResults = min(100, int(mr))
	} else if mr, ok := input["maxResults"].(int); ok && mr > 0 {
		p.MaxResults = min(100, mr)
	} else {
		p.MaxResults = 20
	}

	switch operation {
	case "gmail.fetch":
		if !spreadsheetIDPattern.MatchString(p.ThreadID) {
			return p, fmt.Errorf("%w: valid threadId is required", ErrNotApplied)
		}
	case "gmail.draft", "gmail.send":
		if strings.ContainsAny(p.Subject, "\r\n\x00") || len(p.Subject) > 512 {
			return p, fmt.Errorf("%w: invalid email subject", ErrNotApplied)
		}
		if len(p.Body) > maxGmailBodyBytes {
			return p, fmt.Errorf("%w: email body exceeds max %d bytes", ErrNotApplied, maxGmailBodyBytes)
		}
		if p.To, err = parseEmailList(input["to"]); err != nil {
			return p, err
		}
		if p.CC, err = parseEmailList(input["cc"]); err != nil {
			return p, err
		}
		if p.BCC, err = parseEmailList(input["bcc"]); err != nil {
			return p, err
		}
		if p.DraftID == "" && len(p.To) == 0 {
			return p, fmt.Errorf("%w: at least one valid 'to' recipient is required", ErrNotApplied)
		}
		if p.DraftID != "" && !spreadsheetIDPattern.MatchString(p.DraftID) {
			return p, fmt.Errorf("%w: invalid draftId", ErrNotApplied)
		}
		if p.ThreadID != "" && !spreadsheetIDPattern.MatchString(p.ThreadID) {
			return p, fmt.Errorf("%w: invalid threadId", ErrNotApplied)
		}
	}
	return p, nil
}

func encodeRFC2822(p gmailParams) string {
	var b strings.Builder
	if len(p.To) > 0 {
		fmt.Fprintf(&b, "To: %s\r\n", strings.Join(p.To, ", "))
	}
	if len(p.CC) > 0 {
		fmt.Fprintf(&b, "Cc: %s\r\n", strings.Join(p.CC, ", "))
	}
	if len(p.BCC) > 0 {
		fmt.Fprintf(&b, "Bcc: %s\r\n", strings.Join(p.BCC, ", "))
	}
	fmt.Fprintf(&b, "Subject: %s\r\n", p.Subject)
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n")
	b.WriteString(p.Body)
	return base64.RawURLEncoding.EncodeToString([]byte(b.String()))
}

type gmailWorker struct {
	executor  *Executor
	operation string // gmail.search, gmail.fetch, gmail.draft, gmail.send
}

func (w gmailWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	params, err := parseGmailParams(task.Input, w.operation)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "gmail", w.operation, "", observer.RedactString(err.Error()))
		return nil, err
	}
	token, _, err := w.executor.resolveGmailToken(ctx, execCtx, params.ConnectorID, w.operation)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "gmail", w.operation, "", observer.RedactString(err.Error()))
		return nil, err
	}
	baseURL, _ := url.Parse(params.BaseURL)
	client := interopHTTPClient(20*time.Second, []string{strings.ToLower(baseURL.Host)})

	switch w.operation {
	case "gmail.search":
		return w.execSearch(ctx, execCtx, task, client, token, params)
	case "gmail.fetch":
		return w.execFetch(ctx, execCtx, task, client, token, params)
	case "gmail.draft":
		return w.execDraft(ctx, execCtx, task, client, token, params)
	case "gmail.send":
		return w.execSend(ctx, execCtx, task, client, token, params)
	default:
		return nil, fmt.Errorf("%w: unsupported gmail operation %q", ErrNotApplied, w.operation)
	}
}

func (w gmailWorker) doJSON(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, req *http.Request, dest string, isWrite bool) (map[string]any, error) {
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		msg := strings.ReplaceAll(observer.RedactString(err.Error()), token, "[REDACTED]")
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "gmail", dest, "", msg)
		if isWrite {
			return nil, fmt.Errorf("%w: gmail transport failure: %s", ErrOutcomeUncertain, msg)
		}
		return nil, fmt.Errorf("gmail transport failure: %s", msg)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxGmailRespBytes+1))
	if err != nil || len(raw) > maxGmailRespBytes {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "gmail", dest, "", "invalid or oversized gmail response")
		if isWrite {
			return nil, fmt.Errorf("%w: invalid or oversized gmail response", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("invalid or oversized gmail response")
	}
	if token != "" && bytes.Contains(raw, []byte(token)) {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "gmail", dest, "", "response echoed credential")
		if isWrite {
			return nil, fmt.Errorf("%w: gmail response echoed credential", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("gmail response echoed credential")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := fmt.Sprintf("gmail returned HTTP %d", resp.StatusCode)
		if resp.StatusCode == http.StatusForbidden {
			msg = "gmail access denied (HTTP 403): insufficient scope or permission removed"
		}
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "gmail", dest, "", msg)
		if isWrite && (resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout) {
			return nil, fmt.Errorf("%w: %s", ErrOutcomeUncertain, msg)
		}
		return nil, fmt.Errorf("%w: %s", ErrNotApplied, msg)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		if isWrite {
			return nil, fmt.Errorf("%w: malformed JSON from gmail API", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("malformed JSON from gmail API")
	}
	return parsed, nil
}

func (w gmailWorker) execSearch(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, p gmailParams) (map[string]any, error) {
	q := url.Values{}
	q.Set("maxResults", strconv.Itoa(p.MaxResults))
	if p.Query != "" {
		q.Set("q", p.Query)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.BaseURL+"/gmail/v1/users/me/threads?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	parsed, err := w.doJSON(ctx, execCtx, task, client, token, req, "gmail:search", false)
	if err != nil {
		return nil, err
	}
	threads, _ := parsed["threads"].([]any)
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "gmail", "gmail:search", "", "")
	return map[string]any{"connectorId": p.ConnectorID, "threads": threads, "count": len(threads)}, nil
}

func headerValue(headers []any, name string) string {
	for _, h := range headers {
		m, ok := h.(map[string]any)
		if !ok {
			continue
		}
		if strings.EqualFold(fmt.Sprint(m["name"]), name) {
			v, _ := m["value"].(string)
			return v
		}
	}
	return ""
}

func decodeBase64URLString(s string) ([]byte, error) {
	if s == "" {
		return nil, nil
	}
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.URLEncoding.DecodeString(s)
}

func (w gmailWorker) execFetch(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, p gmailParams) (map[string]any, error) {
	dest := "gmail:thread/" + p.ThreadID
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.BaseURL+"/gmail/v1/users/me/threads/"+url.PathEscape(p.ThreadID)+"?format=full", nil)
	if err != nil {
		return nil, err
	}
	parsed, err := w.doJSON(ctx, execCtx, task, client, token, req, dest, false)
	if err != nil {
		return nil, err
	}
	rawMsgs, _ := parsed["messages"].([]any)
	messages := make([]map[string]any, 0, len(rawMsgs))
	attachments := []map[string]any{}
	actor := "system"
	if execCtx != nil && execCtx.requestedBy != "" {
		actor = execCtx.requestedBy
	}
	for _, rm := range rawMsgs {
		m, ok := rm.(map[string]any)
		if !ok {
			continue
		}
		msgID, _ := m["id"].(string)
		snippet, _ := m["snippet"].(string)
		payload, _ := m["payload"].(map[string]any)
		headers, _ := payload["headers"].([]any)
		bodyText := ""
		if bodyMap, ok := payload["body"].(map[string]any); ok {
			if enc, _ := bodyMap["data"].(string); enc != "" {
				if decoded, dErr := decodeBase64URLString(enc); dErr == nil {
					bodyText = string(decoded)
				}
			}
		}
		if parts, ok := payload["parts"].([]any); ok {
			for _, rp := range parts {
				pm, ok := rp.(map[string]any)
				if !ok {
					continue
				}
				mimeType, _ := pm["mimeType"].(string)
				filename, _ := pm["filename"].(string)
				pBody, _ := pm["body"].(map[string]any)
				if filename == "" && strings.HasPrefix(mimeType, "text/plain") && bodyText == "" {
					if enc, _ := pBody["data"].(string); enc != "" {
						if decoded, dErr := decodeBase64URLString(enc); dErr == nil {
							bodyText = string(decoded)
						}
					}
					continue
				}
				if p.SaveAttachments && filename != "" {
					attID, _ := pBody["attachmentId"].(string)
					var attData []byte
					if enc, _ := pBody["data"].(string); enc != "" {
						attData, _ = decodeBase64URLString(enc)
					} else if attID != "" && msgID != "" {
						attReq, aErr := http.NewRequestWithContext(ctx, http.MethodGet,
							fmt.Sprintf("%s/gmail/v1/users/me/messages/%s/attachments/%s", p.BaseURL, url.PathEscape(msgID), url.PathEscape(attID)), nil)
						if aErr == nil {
							if attResp, dErr := w.doJSON(ctx, execCtx, task, client, token, attReq, dest+"/att", false); dErr == nil {
								if enc, _ := attResp["data"].(string); enc != "" {
									attData, _ = decodeBase64URLString(enc)
								}
							} else {
								return nil, dErr
							}
						}
					}
					if len(attData) > store.MaxFileBytes {
						return nil, fmt.Errorf("%w: attachment %q exceeds max %d bytes", ErrNotApplied, filename, store.MaxFileBytes)
					}
					if mimeType == "" {
						mimeType = "application/octet-stream"
					}
					attName := path.Base(strings.ReplaceAll(filename, "\\", "/"))
					if attName == "" || attName == "." || attName == ".." || attName == "/" {
						attName = "attachment"
					}
					saved, sErr := w.executor.store.PutFile(ctx, store.FileRecord{
						Handle:    core.FileHandle{WorkspaceID: w.executor.store.WorkspaceID(), ID: core.NewID()},
						Name:      attName,
						MediaType: mimeType,
						CreatedBy: actor,
						RunID:     task.RunID,
						TaskID:    task.ID,
						ExpiresAt: time.Now().UTC().Add(30 * 24 * time.Hour),
						Data:      attData,
					}, 0)
					if sErr != nil {
						return nil, sErr
					}
					attachments = append(attachments, map[string]any{
						"messageId": msgID, "name": saved.Name, "mediaType": saved.MediaType,
						"size": saved.Size, "sha256": saved.SHA256, "handle": saved.Handle,
					})
				}
			}
		}
		messages = append(messages, map[string]any{
			"id":       msgID,
			"threadId": p.ThreadID,
			"from":     headerValue(headers, "From"),
			"to":       headerValue(headers, "To"),
			"subject":  headerValue(headers, "Subject"),
			"snippet":  snippet,
			"body":     bodyText,
		})
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "gmail", dest, p.ThreadID, "")
	return map[string]any{
		"connectorId": p.ConnectorID,
		"threadId":    p.ThreadID,
		"messages":    messages,
		"attachments": attachments,
		"count":       len(messages),
	}, nil
}

func (w gmailWorker) execDraft(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, p gmailParams) (map[string]any, error) {
	msgObj := map[string]any{"raw": encodeRFC2822(p)}
	if p.ThreadID != "" {
		msgObj["threadId"] = p.ThreadID
	}
	body, _ := json.Marshal(map[string]any{"message": msgObj})
	dest := "gmail:draft/" + strings.Join(p.To, ",")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.BaseURL+"/gmail/v1/users/me/drafts", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	parsed, err := w.doJSON(ctx, execCtx, task, client, token, req, dest, true)
	if err != nil {
		return nil, err
	}
	draftID, _ := parsed["id"].(string)
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "gmail", dest, draftID, "")
	return map[string]any{"connectorId": p.ConnectorID, "draftId": draftID, "to": p.To, "subject": p.Subject}, nil
}

func (w gmailWorker) execSend(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, p gmailParams) (map[string]any, error) {
	dest := "gmail:" + strings.Join(p.To, ",")
	var endpoint string
	var body []byte
	if p.DraftID != "" {
		endpoint = p.BaseURL + "/gmail/v1/users/me/drafts/send"
		body, _ = json.Marshal(map[string]any{"id": p.DraftID})
		if dest == "gmail:" {
			dest = "gmail:draft/" + p.DraftID
		}
	} else {
		endpoint = p.BaseURL + "/gmail/v1/users/me/messages/send"
		msgObj := map[string]any{"raw": encodeRFC2822(p)}
		if p.ThreadID != "" {
			msgObj["threadId"] = p.ThreadID
		}
		body, _ = json.Marshal(msgObj)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	parsed, err := w.doJSON(ctx, execCtx, task, client, token, req, dest, true)
	if err != nil {
		return nil, err
	}
	msgID, _ := parsed["id"].(string)
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "gmail", dest, msgID, "")
	return map[string]any{"connectorId": p.ConnectorID, "messageId": msgID, "draftId": p.DraftID, "to": p.To, "subject": p.Subject}, nil
}
