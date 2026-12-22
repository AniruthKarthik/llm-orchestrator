package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	defaultDocsBaseURL = "https://docs.googleapis.com"
	docsReadScope      = "https://www.googleapis.com/auth/documents.readonly"
	docsWriteScope     = "https://www.googleapis.com/auth/documents"
	maxDocsJSONBytes   = 2 << 20
)

func hasDocsScope(scopes []string, operation string) bool {
	isWrite := operation == "docs.create" || operation == "docs.edit"
	for _, s := range scopes {
		t := strings.TrimSpace(s)
		if t == docsWriteScope || t == "documents" {
			return true
		}
		if !isWrite && (t == docsReadScope || t == "documents.readonly" || t == driveReadScope || t == "drive.readonly" || t == driveFileScope || t == "drive.file" || t == driveFullScope || t == "drive") {
			return true
		}
	}
	return false
}

func (e *Executor) resolveDocsToken(ctx context.Context, execCtx *ExecutionContext, connectorID, operation string) (string, store.ConnectorGrant, error) {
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
	if !hasDocsScope(g.GrantedScopes, operation) {
		return "", g, fmt.Errorf("%w: connector %s lacks required Google Docs scope for %s", ErrNotApplied, connectorID, operation)
	}
	bundle, err := resolver.ResolveConnectorGrant(ctx, g.CredentialID, g.OwnerMemberID, g.Provider)
	if err != nil {
		return "", g, fmt.Errorf("%w: connector credential unavailable or revoked", ErrNotApplied)
	}
	if !bundle.ExpiresAt.IsZero() && !time.Now().UTC().Before(bundle.ExpiresAt) {
		return "", g, fmt.Errorf("%w: connector token expired", ErrNotApplied)
	}
	if !hasDocsScope(bundle.Scopes, operation) {
		return "", g, fmt.Errorf("%w: token bundle lacks required Google Docs scope for %s", ErrNotApplied, operation)
	}
	return bundle.AccessToken, g, nil
}

type docsParams struct {
	ConnectorID        string
	BaseURL            string
	DriveBaseURL       string
	DocumentID         string
	Title              string
	RequiredRevisionID string
	InsertText         string
	InsertIndex        int
	Requests           []any
	MimeType           string
	Name               string
	TargetFileID       string
	ExpectedVersion    int
}

func parseDocsBaseURL(raw, defaultURL string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return defaultURL, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return "", fmt.Errorf("%w: invalid docs baseUrl", ErrNotApplied)
	}
	if u.String() != defaultURL && (u.Scheme != "http" || !isLocalLoopback(u.Hostname())) {
		return "", fmt.Errorf("%w: docs baseUrl override must be loopback HTTP or %s", ErrNotApplied, defaultURL)
	}
	return raw, nil
}

func parseDocsParams(input map[string]any, operation string) (docsParams, error) {
	var p docsParams
	p.ConnectorID, _ = input["connectorId"].(string)
	p.ConnectorID = strings.TrimSpace(p.ConnectorID)
	if p.ConnectorID == "" {
		return p, fmt.Errorf("%w: connectorId is required", ErrNotApplied)
	}
	rawBase, _ := input["baseUrl"].(string)
	base, err := parseDocsBaseURL(rawBase, defaultDocsBaseURL)
	if err != nil {
		return p, err
	}
	p.BaseURL = base
	rawDrive, _ := input["driveBaseUrl"].(string)
	driveBase, err := parseDocsBaseURL(rawDrive, defaultDriveBaseURL)
	if err != nil {
		return p, err
	}
	p.DriveBaseURL = driveBase
	p.DocumentID, _ = input["documentId"].(string)
	p.DocumentID = strings.TrimSpace(p.DocumentID)
	p.Title, _ = input["title"].(string)
	p.Title = strings.TrimSpace(p.Title)
	p.RequiredRevisionID, _ = input["requiredRevisionId"].(string)
	p.RequiredRevisionID = strings.TrimSpace(p.RequiredRevisionID)
	p.InsertText, _ = input["insertText"].(string)
	p.MimeType, _ = input["mimeType"].(string)
	p.MimeType = strings.TrimSpace(p.MimeType)
	if p.MimeType == "" {
		p.MimeType = "text/plain"
	}
	p.Name, _ = input["name"].(string)
	p.Name = strings.TrimSpace(p.Name)
	p.TargetFileID, _ = input["targetFileId"].(string)
	p.TargetFileID = strings.TrimSpace(p.TargetFileID)
	if idx, ok := input["insertIndex"].(float64); ok && idx >= 1 {
		p.InsertIndex = int(idx)
	} else if idx, ok := input["insertIndex"].(int); ok && idx >= 1 {
		p.InsertIndex = idx
	} else {
		p.InsertIndex = 1
	}
	if ev, ok := input["expectedVersion"].(float64); ok {
		p.ExpectedVersion = int(ev)
	} else if ev, ok := input["expectedVersion"].(int); ok {
		p.ExpectedVersion = ev
	}
	if reqs, ok := input["requests"].([]any); ok {
		p.Requests = reqs
	}

	switch operation {
	case "docs.create":
		if p.Title == "" || len(p.Title) > 255 || strings.ContainsAny(p.Title, "\r\n\x00") {
			return p, fmt.Errorf("%w: valid document title is required", ErrNotApplied)
		}
	case "docs.read":
		if !spreadsheetIDPattern.MatchString(p.DocumentID) {
			return p, fmt.Errorf("%w: valid documentId is required", ErrNotApplied)
		}
	case "docs.edit":
		if !spreadsheetIDPattern.MatchString(p.DocumentID) {
			return p, fmt.Errorf("%w: valid documentId is required", ErrNotApplied)
		}
		if len(p.Requests) == 0 && p.InsertText == "" {
			return p, fmt.Errorf("%w: docs.edit requires requests or insertText", ErrNotApplied)
		}
		if len(p.Requests) > 100 {
			return p, fmt.Errorf("%w: at most 100 batchUpdate requests supported", ErrNotApplied)
		}
	case "docs.export":
		if !spreadsheetIDPattern.MatchString(p.DocumentID) {
			return p, fmt.Errorf("%w: valid documentId is required", ErrNotApplied)
		}
		switch p.MimeType {
		case "text/plain", "text/markdown", "text/html", "application/pdf":
		default:
			return p, fmt.Errorf("%w: unsupported export mimeType %q", ErrNotApplied, p.MimeType)
		}
	}
	return p, nil
}

func extractDocText(parsed map[string]any) string {
	body, _ := parsed["body"].(map[string]any)
	content, _ := body["content"].([]any)
	var b strings.Builder
	for _, item := range content {
		se, ok := item.(map[string]any)
		if !ok {
			continue
		}
		para, ok := se["paragraph"].(map[string]any)
		if !ok {
			continue
		}
		elems, _ := para["elements"].([]any)
		for _, el := range elems {
			em, ok := el.(map[string]any)
			if !ok {
				continue
			}
			if tr, ok := em["textRun"].(map[string]any); ok {
				if txt, ok := tr["content"].(string); ok {
					b.WriteString(txt)
				}
			}
		}
	}
	return b.String()
}

func docsHTTPError(status int, body []byte, isWrite bool) error {
	lower := strings.ToLower(string(body))
	if status == http.StatusConflict || status == http.StatusPreconditionFailed ||
		(status == http.StatusBadRequest && (strings.Contains(lower, "failed_precondition") || strings.Contains(lower, "requiredrevisionid") || strings.Contains(lower, "revision"))) {
		return fmt.Errorf("%w: %w: google docs conflict (HTTP %d): document was modified concurrently", ErrNotApplied, store.ErrConflict, status)
	}
	if status == http.StatusForbidden {
		return fmt.Errorf("%w: google docs access denied (HTTP 403): insufficient scope or permission removed", ErrNotApplied)
	}
	if isWrite && (status >= 500 || status == http.StatusRequestTimeout) {
		return fmt.Errorf("%w: google docs returned HTTP %d", ErrOutcomeUncertain, status)
	}
	return fmt.Errorf("%w: google docs returned HTTP %d", ErrNotApplied, status)
}

type docsWorker struct {
	executor  *Executor
	operation string // docs.create, docs.read, docs.edit, docs.export
}

func (w docsWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	params, err := parseDocsParams(task.Input, w.operation)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_docs", w.operation, "", observer.RedactString(err.Error()))
		return nil, err
	}
	token, _, err := w.executor.resolveDocsToken(ctx, execCtx, params.ConnectorID, w.operation)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_docs", w.operation, "", observer.RedactString(err.Error()))
		return nil, err
	}

	switch w.operation {
	case "docs.create":
		return w.execCreate(ctx, execCtx, task, token, params)
	case "docs.read":
		return w.execRead(ctx, execCtx, task, token, params)
	case "docs.edit":
		return w.execEdit(ctx, execCtx, task, token, params)
	case "docs.export":
		return w.execExport(ctx, execCtx, task, token, params)
	default:
		return nil, fmt.Errorf("%w: unsupported docs operation %q", ErrNotApplied, w.operation)
	}
}

func (w docsWorker) doJSON(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, req *http.Request, dest string, isWrite bool) (map[string]any, error) {
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		msg := strings.ReplaceAll(observer.RedactString(err.Error()), token, "[REDACTED]")
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_docs", dest, "", msg)
		if isWrite {
			return nil, fmt.Errorf("%w: docs transport failure: %s", ErrOutcomeUncertain, msg)
		}
		return nil, fmt.Errorf("docs transport failure: %s", msg)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDocsJSONBytes+1))
	if err != nil || len(raw) > maxDocsJSONBytes {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_docs", dest, "", "invalid or oversized docs response")
		if isWrite {
			return nil, fmt.Errorf("%w: invalid or oversized docs response", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("invalid or oversized docs response")
	}
	if token != "" && bytes.Contains(raw, []byte(token)) {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_docs", dest, "", "response echoed credential")
		if isWrite {
			return nil, fmt.Errorf("%w: docs response echoed credential", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("docs response echoed credential")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		herr := docsHTTPError(resp.StatusCode, raw, isWrite)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_docs", dest, "", herr.Error())
		return nil, herr
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		if isWrite {
			return nil, fmt.Errorf("%w: malformed JSON from docs API", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("malformed JSON from docs API")
	}
	return parsed, nil
}

func (w docsWorker) execCreate(ctx context.Context, execCtx *ExecutionContext, task *core.Task, token string, p docsParams) (map[string]any, error) {
	baseURL, _ := url.Parse(p.BaseURL)
	client := interopHTTPClient(20*time.Second, []string{strings.ToLower(baseURL.Host)})
	body, _ := json.Marshal(map[string]any{"title": p.Title})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.BaseURL+"/v1/documents", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	parsed, err := w.doJSON(ctx, execCtx, task, client, token, req, "docs:create/"+p.Title, true)
	if err != nil {
		return nil, err
	}
	docID, _ := parsed["documentId"].(string)
	revID, _ := parsed["revisionId"].(string)
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "google_docs", "docs:create/"+p.Title, docID, "")
	return map[string]any{"connectorId": p.ConnectorID, "documentId": docID, "title": p.Title, "revisionId": revID}, nil
}

func (w docsWorker) execRead(ctx context.Context, execCtx *ExecutionContext, task *core.Task, token string, p docsParams) (map[string]any, error) {
	baseURL, _ := url.Parse(p.BaseURL)
	client := interopHTTPClient(20*time.Second, []string{strings.ToLower(baseURL.Host)})
	dest := "docs:" + p.DocumentID
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.BaseURL+"/v1/documents/"+url.PathEscape(p.DocumentID), nil)
	if err != nil {
		return nil, err
	}
	parsed, err := w.doJSON(ctx, execCtx, task, client, token, req, dest, false)
	if err != nil {
		return nil, err
	}
	title, _ := parsed["title"].(string)
	revID, _ := parsed["revisionId"].(string)
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "google_docs", dest, p.DocumentID, "")
	return map[string]any{
		"connectorId": p.ConnectorID,
		"documentId":  p.DocumentID,
		"title":       title,
		"revisionId":  revID,
		"text":        extractDocText(parsed),
	}, nil
}

func (w docsWorker) execEdit(ctx context.Context, execCtx *ExecutionContext, task *core.Task, token string, p docsParams) (map[string]any, error) {
	baseURL, _ := url.Parse(p.BaseURL)
	client := interopHTTPClient(20*time.Second, []string{strings.ToLower(baseURL.Host)})
	reqs := p.Requests
	if len(reqs) == 0 {
		reqs = []any{
			map[string]any{
				"insertText": map[string]any{
					"location": map[string]any{"index": p.InsertIndex},
					"text":     p.InsertText,
				},
			},
		}
	}
	payload := map[string]any{"requests": reqs}
	if p.RequiredRevisionID != "" {
		payload["writeControl"] = map[string]any{"requiredRevisionId": p.RequiredRevisionID}
	}
	body, _ := json.Marshal(payload)
	dest := "docs:" + p.DocumentID
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.BaseURL+"/v1/documents/"+url.PathEscape(p.DocumentID)+":batchUpdate", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	parsed, err := w.doJSON(ctx, execCtx, task, client, token, req, dest, true)
	if err != nil {
		return nil, err
	}
	newRev := ""
	if wc, ok := parsed["writeControl"].(map[string]any); ok {
		newRev, _ = wc["requiredRevisionId"].(string)
	}
	if newRev == "" {
		newRev, _ = parsed["revisionId"].(string)
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "google_docs", dest, p.DocumentID, "")
	return map[string]any{
		"connectorId":  p.ConnectorID,
		"documentId":   p.DocumentID,
		"revisionId":   newRev,
		"requestCount": len(reqs),
	}, nil
}

func (w docsWorker) execExport(ctx context.Context, execCtx *ExecutionContext, task *core.Task, token string, p docsParams) (map[string]any, error) {
	driveBase, _ := url.Parse(p.DriveBaseURL)
	client := interopHTTPClient(20*time.Second, []string{strings.ToLower(driveBase.Host)})
	dest := "docs:export/" + p.DocumentID
	endpoint := fmt.Sprintf("%s/drive/v3/files/%s/export?mimeType=%s", p.DriveBaseURL, url.PathEscape(p.DocumentID), url.QueryEscape(p.MimeType))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("docs export transport failure: %s", strings.ReplaceAll(observer.RedactString(err.Error()), token, "[REDACTED]"))
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(store.MaxFileBytes())+1))
	if err != nil {
		return nil, fmt.Errorf("docs export partial transfer: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		herr := docsHTTPError(resp.StatusCode, data, false)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_docs", dest, "", herr.Error())
		return nil, herr
	}
	if len(data) > store.MaxFileBytes() {
		return nil, fmt.Errorf("%w: exported document exceeds max %d bytes", ErrNotApplied, store.MaxFileBytes())
	}
	if resp.ContentLength >= 0 && int64(len(data)) != resp.ContentLength {
		return nil, fmt.Errorf("docs export partial transfer: received %d bytes, expected %d", len(data), resp.ContentLength)
	}
	name := p.Name
	if name == "" {
		ext := ".txt"
		switch p.MimeType {
		case "text/markdown":
			ext = ".md"
		case "text/html":
			ext = ".html"
		case "application/pdf":
			ext = ".pdf"
		}
		name = p.DocumentID + ext
	}
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "" || name == "." || name == ".." || name == "/" {
		name = p.DocumentID + ".txt"
	}
	fileID := p.TargetFileID
	if fileID == "" {
		fileID = core.NewID()
	}
	actor := "system"
	if execCtx != nil && execCtx.requestedBy != "" {
		actor = execCtx.requestedBy
	}
	saved, err := w.executor.store.PutFile(ctx, store.FileRecord{
		Handle:    core.FileHandle{WorkspaceID: w.executor.store.WorkspaceID(), ID: fileID},
		Name:      name,
		MediaType: p.MimeType,
		CreatedBy: actor,
		RunID:     task.RunID,
		TaskID:    task.ID,
		ExpiresAt: time.Now().UTC().Add(30 * 24 * time.Hour),
		Data:      data,
	}, p.ExpectedVersion)
	if err != nil {
		return nil, err
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "google_docs", dest, p.DocumentID, "")
	return map[string]any{
		"connectorId": p.ConnectorID,
		"documentId":  p.DocumentID,
		"handle":      saved.Handle,
		"name":        saved.Name,
		"mediaType":   saved.MediaType,
		"size":        saved.Size,
		"sha256":      saved.SHA256,
	}, nil
}
