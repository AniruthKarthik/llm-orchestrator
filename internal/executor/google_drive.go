package executor

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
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
	defaultDriveBaseURL = "https://www.googleapis.com"
	driveReadScope      = "https://www.googleapis.com/auth/drive.readonly"
	driveFileScope      = "https://www.googleapis.com/auth/drive.file"
	driveFullScope      = "https://www.googleapis.com/auth/drive"
	driveFolderMIME     = "application/vnd.google-apps.folder"
	maxDriveJSONBytes   = 1 << 20
)

func hasDriveScope(scopes []string, requireWrite bool) bool {
	for _, s := range scopes {
		trimmed := strings.TrimSpace(s)
		if trimmed == driveFullScope || trimmed == "drive" || trimmed == driveFileScope || trimmed == "drive.file" {
			return true
		}
		if !requireWrite && (trimmed == driveReadScope || trimmed == "drive.readonly") {
			return true
		}
	}
	return false
}

func (e *Executor) resolveDriveToken(ctx context.Context, execCtx *ExecutionContext, connectorID string, requireWrite bool) (string, store.ConnectorGrant, error) {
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
	if !hasDriveScope(g.GrantedScopes, requireWrite) {
		return "", g, fmt.Errorf("%w: connector %s lacks required Google Drive scope", ErrNotApplied, connectorID)
	}
	bundle, err := resolver.ResolveConnectorGrant(ctx, g.CredentialID, g.OwnerMemberID, g.Provider)
	if err != nil {
		return "", g, fmt.Errorf("%w: connector credential unavailable or revoked", ErrNotApplied)
	}
	if !bundle.ExpiresAt.IsZero() && !time.Now().UTC().Before(bundle.ExpiresAt) {
		return "", g, fmt.Errorf("%w: connector token expired", ErrNotApplied)
	}
	if !hasDriveScope(bundle.Scopes, requireWrite) {
		return "", g, fmt.Errorf("%w: token bundle lacks required Google Drive scope", ErrNotApplied)
	}
	return bundle.AccessToken, g, nil
}

type driveParams struct {
	ConnectorID     string
	BaseURL         string
	Query           string
	PageSize        int
	PageToken       string
	Name            string
	ParentID        string
	DriveFileID     string
	ExpectedETag    string
	FileHandle      core.FileHandle
	TargetFileID    string
	ExpectedVersion int
}

func parseDriveBaseURL(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return defaultDriveBaseURL, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return "", fmt.Errorf("%w: invalid drive baseUrl", ErrNotApplied)
	}
	if u.String() != defaultDriveBaseURL && (u.Scheme != "http" || !isLocalLoopback(u.Hostname())) {
		return "", fmt.Errorf("%w: drive baseUrl override must be loopback HTTP or %s", ErrNotApplied, defaultDriveBaseURL)
	}
	return raw, nil
}

func parseDriveParams(input map[string]any, operation, workspace string) (driveParams, error) {
	var p driveParams
	p.ConnectorID, _ = input["connectorId"].(string)
	p.ConnectorID = strings.TrimSpace(p.ConnectorID)
	if p.ConnectorID == "" {
		return p, fmt.Errorf("%w: connectorId is required", ErrNotApplied)
	}
	rawBase, _ := input["baseUrl"].(string)
	base, err := parseDriveBaseURL(rawBase)
	if err != nil {
		return p, err
	}
	p.BaseURL = base
	p.Query, _ = input["query"].(string)
	p.Name, _ = input["name"].(string)
	p.Name = strings.TrimSpace(p.Name)
	p.ParentID, _ = input["parentId"].(string)
	p.ParentID = strings.TrimSpace(p.ParentID)
	p.DriveFileID, _ = input["driveFileId"].(string)
	p.DriveFileID = strings.TrimSpace(p.DriveFileID)
	p.ExpectedETag, _ = input["expectedEtag"].(string)
	p.ExpectedETag = strings.TrimSpace(p.ExpectedETag)
	p.TargetFileID, _ = input["targetFileId"].(string)
	p.TargetFileID = strings.TrimSpace(p.TargetFileID)
	if ps, ok := input["pageSize"].(float64); ok && ps > 0 {
		p.PageSize = min(100, int(ps))
	} else if ps, ok := input["pageSize"].(int); ok && ps > 0 {
		p.PageSize = min(100, ps)
	} else {
		p.PageSize = 25
	}
	if ev, ok := input["expectedVersion"].(float64); ok {
		p.ExpectedVersion = int(ev)
	} else if ev, ok := input["expectedVersion"].(int); ok {
		p.ExpectedVersion = ev
	}

	switch operation {
	case "drive.search":
		if raw, exists := input["pageToken"]; exists && raw != nil {
			token, ok := raw.(string)
			if !ok || len(token) > 4096 || strings.ContainsAny(token, "\r\n\x00") {
				return p, fmt.Errorf("%w: invalid drive pageToken", ErrNotApplied)
			}
			p.PageToken = token
		}
	case "drive.mkdir":
		if p.Name == "" || len(p.Name) > 255 || strings.ContainsAny(p.Name, "\\/\r\n\x00") {
			return p, fmt.Errorf("%w: valid folder name is required", ErrNotApplied)
		}
		if p.ParentID != "" && !spreadsheetIDPattern.MatchString(p.ParentID) {
			return p, fmt.Errorf("%w: invalid parentId", ErrNotApplied)
		}
	case "drive.upload":
		rawFile, ok := input["file"]
		if !ok {
			return p, fmt.Errorf("%w: file handle is required for drive.upload", ErrNotApplied)
		}
		b, err := json.Marshal(rawFile)
		if err != nil {
			return p, fmt.Errorf("%w: invalid file handle", ErrNotApplied)
		}
		if err := json.Unmarshal(b, &p.FileHandle); err != nil {
			return p, fmt.Errorf("%w: invalid file handle", ErrNotApplied)
		}
		if p.FileHandle.ID == "" || p.FileHandle.Version < 1 || p.FileHandle.WorkspaceID != workspace {
			return p, fmt.Errorf("%w: file handle must belong to workspace %q with valid id and version", ErrNotApplied, workspace)
		}
		if p.DriveFileID != "" && !spreadsheetIDPattern.MatchString(p.DriveFileID) {
			return p, fmt.Errorf("%w: invalid driveFileId", ErrNotApplied)
		}
		if p.ParentID != "" && !spreadsheetIDPattern.MatchString(p.ParentID) {
			return p, fmt.Errorf("%w: invalid parentId", ErrNotApplied)
		}
	case "drive.download", "drive.delete":
		if !spreadsheetIDPattern.MatchString(p.DriveFileID) {
			return p, fmt.Errorf("%w: valid driveFileId is required", ErrNotApplied)
		}
	}
	return p, nil
}

func driveHTTPError(status int, isWrite bool) error {
	if status == http.StatusForbidden {
		return fmt.Errorf("%w: google drive access denied (HTTP 403): permission may have been removed", ErrNotApplied)
	}
	if status == http.StatusConflict || status == http.StatusPreconditionFailed {
		return fmt.Errorf("%w: %w: google drive conflict (HTTP %d): file modified concurrently", ErrNotApplied, store.ErrConflict, status)
	}
	if isWrite && (status >= 500 || status == http.StatusRequestTimeout) {
		return fmt.Errorf("%w: google drive returned HTTP %d", ErrOutcomeUncertain, status)
	}
	return fmt.Errorf("%w: google drive returned HTTP %d", ErrNotApplied, status)
}

type driveWorker struct {
	executor  *Executor
	operation string // drive.search, drive.mkdir, drive.upload, drive.download, drive.delete
}

func (w driveWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	isWrite := w.operation == "drive.mkdir" || w.operation == "drive.upload" || w.operation == "drive.delete"
	params, err := parseDriveParams(task.Input, w.operation, w.executor.store.WorkspaceID())
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_drive", w.operation, "", observer.RedactString(err.Error()))
		return nil, err
	}
	token, _, err := w.executor.resolveDriveToken(ctx, execCtx, params.ConnectorID, isWrite)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_drive", w.operation, "", observer.RedactString(err.Error()))
		return nil, err
	}
	baseURL, _ := url.Parse(params.BaseURL)
	client := interopHTTPClient(20*time.Second, []string{strings.ToLower(baseURL.Host)})

	switch w.operation {
	case "drive.search":
		return w.execSearch(ctx, execCtx, task, client, token, params)
	case "drive.mkdir":
		return w.execMkdir(ctx, execCtx, task, client, token, params)
	case "drive.upload":
		return w.execUpload(ctx, execCtx, task, client, token, params)
	case "drive.download":
		return w.execDownload(ctx, execCtx, task, client, token, params)
	case "drive.delete":
		return w.execDelete(ctx, execCtx, task, client, token, params)
	default:
		return nil, fmt.Errorf("%w: unsupported drive operation %q", ErrNotApplied, w.operation)
	}
}

func (w driveWorker) doJSON(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, req *http.Request, dest string, isWrite bool) (map[string]any, error) {
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		msg := strings.ReplaceAll(observer.RedactString(err.Error()), token, "[REDACTED]")
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_drive", dest, "", msg)
		if isWrite {
			return nil, fmt.Errorf("%w: drive transport failure: %s", ErrOutcomeUncertain, msg)
		}
		return nil, fmt.Errorf("drive transport failure: %s", msg)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDriveJSONBytes+1))
	if err != nil || len(raw) > maxDriveJSONBytes {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_drive", dest, "", "invalid or oversized drive response")
		if isWrite {
			return nil, fmt.Errorf("%w: invalid or oversized drive response", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("invalid or oversized drive response")
	}
	if token != "" && bytes.Contains(raw, []byte(token)) {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_drive", dest, "", "response echoed credential")
		if isWrite {
			return nil, fmt.Errorf("%w: drive response echoed credential", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("drive response echoed credential")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		herr := driveHTTPError(resp.StatusCode, isWrite)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_drive", dest, "", herr.Error())
		return nil, herr
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		if isWrite {
			return nil, fmt.Errorf("%w: malformed JSON from drive API", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("malformed JSON from drive API")
	}
	return parsed, nil
}

func (w driveWorker) execSearch(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, p driveParams) (map[string]any, error) {
	q := url.Values{}
	q.Set("pageSize", strconv.Itoa(p.PageSize))
	q.Set("fields", "nextPageToken,files(id,name,mimeType,parents,size,md5Checksum,modifiedTime,version)")
	if p.PageToken != "" {
		q.Set("pageToken", p.PageToken)
	}
	if p.Query != "" {
		q.Set("q", p.Query)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.BaseURL+"/drive/v3/files?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	parsed, err := w.doJSON(ctx, execCtx, task, client, token, req, "drive:search", false)
	if err != nil {
		return nil, err
	}
	files, _ := parsed["files"].([]any)
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "google_drive", "drive:search", "", "")
	result := map[string]any{"connectorId": p.ConnectorID, "files": files, "count": len(files)}
	if next, ok := parsed["nextPageToken"].(string); ok && next != "" {
		result["nextPageToken"] = next
	}
	return result, nil
}

func (w driveWorker) execMkdir(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, p driveParams) (map[string]any, error) {
	meta := map[string]any{"name": p.Name, "mimeType": driveFolderMIME}
	if p.ParentID != "" {
		meta["parents"] = []string{p.ParentID}
	}
	body, _ := json.Marshal(meta)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.BaseURL+"/drive/v3/files", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	parsed, err := w.doJSON(ctx, execCtx, task, client, token, req, "drive:folder/"+p.Name, true)
	if err != nil {
		return nil, err
	}
	id, _ := parsed["id"].(string)
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "google_drive", "drive:folder/"+p.Name, id, "")
	return map[string]any{"connectorId": p.ConnectorID, "id": id, "name": p.Name, "mimeType": driveFolderMIME}, nil
}

func (w driveWorker) execUpload(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, p driveParams) (map[string]any, error) {
	fileRec, err := w.executor.store.ReadFile(ctx, p.FileHandle)
	if err != nil {
		return nil, fmt.Errorf("%w: workspace file %s@v%d unavailable", ErrNotApplied, p.FileHandle.ID, p.FileHandle.Version)
	}
	name := p.Name
	if name == "" {
		name = fileRec.Name
	}
	meta := map[string]any{"name": name, "mimeType": fileRec.MediaType}
	if p.ParentID != "" && p.DriveFileID == "" {
		meta["parents"] = []string{p.ParentID}
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	metaHeader := make(textproto.MIMEHeader)
	metaHeader.Set("Content-Type", "application/json; charset=UTF-8")
	metaPart, err := mw.CreatePart(metaHeader)
	if err != nil {
		return nil, err
	}
	metaBytes, _ := json.Marshal(meta)
	_, _ = metaPart.Write(metaBytes)

	mediaHeader := make(textproto.MIMEHeader)
	mediaHeader.Set("Content-Type", fileRec.MediaType)
	mediaPart, err := mw.CreatePart(mediaHeader)
	if err != nil {
		return nil, err
	}
	_, _ = mediaPart.Write(fileRec.Data)
	_ = mw.Close()

	method := http.MethodPost
	endpoint := p.BaseURL + "/upload/drive/v3/files?uploadType=multipart&fields=id,name,mimeType,size,md5Checksum,version"
	dest := "drive:upload/" + name
	if p.DriveFileID != "" {
		method = http.MethodPatch
		endpoint = p.BaseURL + "/upload/drive/v3/files/" + url.PathEscape(p.DriveFileID) + "?uploadType=multipart&fields=id,name,mimeType,size,md5Checksum,version"
		dest = "drive:file/" + p.DriveFileID
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, &buf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "multipart/related; boundary="+mw.Boundary())
	if p.ExpectedETag != "" {
		req.Header.Set("If-Match", p.ExpectedETag)
	}
	parsed, err := w.doJSON(ctx, execCtx, task, client, token, req, dest, true)
	if err != nil {
		return nil, err
	}
	driveID, _ := parsed["id"].(string)
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "google_drive", dest, driveID, "")
	return map[string]any{
		"connectorId": p.ConnectorID,
		"driveFileId": driveID,
		"name":        name,
		"mediaType":   fileRec.MediaType,
		"size":        fileRec.Size,
		"sha256":      fileRec.SHA256,
		"handle":      fileRec.Handle,
	}, nil
}

func (w driveWorker) execDownload(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, p driveParams) (map[string]any, error) {
	dest := "drive:file/" + p.DriveFileID
	metaReq, err := http.NewRequestWithContext(ctx, http.MethodGet, p.BaseURL+"/drive/v3/files/"+url.PathEscape(p.DriveFileID)+"?fields=id,name,mimeType,size,md5Checksum,version", nil)
	if err != nil {
		return nil, err
	}
	meta, err := w.doJSON(ctx, execCtx, task, client, token, metaReq, dest, false)
	if err != nil {
		return nil, err
	}
	declaredSize := int64(-1)
	if sStr, ok := meta["size"].(string); ok && sStr != "" {
		if n, parseErr := strconv.ParseInt(sStr, 10, 64); parseErr == nil {
			declaredSize = n
			if n > int64(store.MaxFileBytes()) {
				return nil, fmt.Errorf("%w: drive file exceeds max %d bytes", ErrNotApplied, store.MaxFileBytes())
			}
		}
	}
	expectedMD5, _ := meta["md5Checksum"].(string)
	name := p.Name
	if name == "" {
		name, _ = meta["name"].(string)
	}
	name = path.Base(strings.TrimSpace(name))
	if name == "" || name == "." || name == "/" {
		name = p.DriveFileID
	}
	mediaType, _ := meta["mimeType"].(string)
	if mediaType == "" {
		mediaType = "application/octet-stream"
	}
	if parsedMIME, _, mErr := mime.ParseMediaType(mediaType); mErr == nil {
		mediaType = parsedMIME
	}

	mediaReq, err := http.NewRequestWithContext(ctx, http.MethodGet, p.BaseURL+"/drive/v3/files/"+url.PathEscape(p.DriveFileID)+"?alt=media", nil)
	if err != nil {
		return nil, err
	}
	mediaReq.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(mediaReq)
	if err != nil {
		return nil, fmt.Errorf("drive download transport failure: %s", strings.ReplaceAll(observer.RedactString(err.Error()), token, "[REDACTED]"))
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, driveHTTPError(resp.StatusCode, false)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(store.MaxFileBytes())+1))
	if err != nil {
		return nil, fmt.Errorf("drive partial transfer: %w", err)
	}
	if len(data) > store.MaxFileBytes() {
		return nil, fmt.Errorf("%w: downloaded drive file exceeds max %d bytes", ErrNotApplied, store.MaxFileBytes())
	}
	if resp.ContentLength >= 0 && int64(len(data)) != resp.ContentLength {
		return nil, fmt.Errorf("drive partial transfer: received %d bytes, expected %d", len(data), resp.ContentLength)
	}
	if declaredSize >= 0 && int64(len(data)) != declaredSize {
		return nil, fmt.Errorf("drive partial transfer: received %d bytes, metadata declared %d", len(data), declaredSize)
	}
	if expectedMD5 != "" {
		sum := md5.Sum(data)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), expectedMD5) {
			return nil, fmt.Errorf("drive partial or corrupted transfer: md5 mismatch")
		}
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
		MediaType: mediaType,
		CreatedBy: actor,
		RunID:     task.RunID,
		TaskID:    task.ID,
		ExpiresAt: time.Now().UTC().Add(30 * 24 * time.Hour),
		Data:      data,
	}, p.ExpectedVersion)
	if err != nil {
		return nil, err
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "google_drive", dest, p.DriveFileID, "")
	return map[string]any{
		"connectorId": p.ConnectorID,
		"driveFileId": p.DriveFileID,
		"handle":      saved.Handle,
		"name":        saved.Name,
		"mediaType":   saved.MediaType,
		"size":        saved.Size,
		"sha256":      saved.SHA256,
	}, nil
}

func (w driveWorker) execDelete(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, p driveParams) (map[string]any, error) {
	dest := "drive:file/" + p.DriveFileID
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, p.BaseURL+"/drive/v3/files/"+url.PathEscape(p.DriveFileID), nil)
	if err != nil {
		return nil, err
	}
	if _, err := w.doJSON(ctx, execCtx, task, client, token, req, dest, true); err != nil {
		return nil, err
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "google_drive", dest, p.DriveFileID, "")
	return map[string]any{"connectorId": p.ConnectorID, "driveFileId": p.DriveFileID, "deleted": true}, nil
}
