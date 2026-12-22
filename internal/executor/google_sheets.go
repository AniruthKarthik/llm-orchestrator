package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	defaultSheetsBaseURL = "https://sheets.googleapis.com"
	sheetsReadScope      = "https://www.googleapis.com/auth/spreadsheets.readonly"
	sheetsWriteScope     = "https://www.googleapis.com/auth/spreadsheets"
	maxSheetsRows        = 500
	maxSheetsCells       = 5000
	maxSheetsRespBytes   = 1 << 20
)

var spreadsheetIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// ConnectorTokenResolver decrypts workspace-scoped OAuth token bundles from the vault.
type ConnectorTokenResolver interface {
	ResolveConnectorGrant(ctx context.Context, credentialID, ownerMemberID, provider string) (secrets.OAuthTokenBundle, error)
}

func (e *Executor) SetConnectorTokenResolver(resolver ConnectorTokenResolver) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.connectorTokenResolver = resolver
}

type sheetsParams struct {
	ConnectorID      string
	SpreadsheetID    string
	Range            string
	Values           [][]any
	ValueInputOption string
	HasHeader        bool
	Analyze          bool
	BaseURL          string
}

func parseSheetsParams(input map[string]any, isWrite bool) (sheetsParams, error) {
	var p sheetsParams
	p.ConnectorID, _ = input["connectorId"].(string)
	p.ConnectorID = strings.TrimSpace(p.ConnectorID)
	p.SpreadsheetID, _ = input["spreadsheetId"].(string)
	p.SpreadsheetID = strings.TrimSpace(p.SpreadsheetID)
	p.Range, _ = input["range"].(string)
	p.Range = strings.TrimSpace(p.Range)
	p.HasHeader, _ = input["hasHeader"].(bool)
	p.Analyze, _ = input["analyze"].(bool)
	p.ValueInputOption, _ = input["valueInputOption"].(string)
	if p.ValueInputOption == "" {
		p.ValueInputOption = "USER_ENTERED"
	}
	if p.ValueInputOption != "USER_ENTERED" && p.ValueInputOption != "RAW" {
		return p, fmt.Errorf("%w: valueInputOption must be USER_ENTERED or RAW", ErrNotApplied)
	}
	if p.ConnectorID == "" {
		return p, fmt.Errorf("%w: connectorId is required", ErrNotApplied)
	}
	if !spreadsheetIDPattern.MatchString(p.SpreadsheetID) {
		return p, fmt.Errorf("%w: invalid spreadsheetId", ErrNotApplied)
	}
	if p.Range == "" || len(p.Range) > 256 || strings.ContainsAny(p.Range, "\r\n\t") {
		return p, fmt.Errorf("%w: valid range is required", ErrNotApplied)
	}
	rawBase, _ := input["baseUrl"].(string)
	rawBase = strings.TrimRight(strings.TrimSpace(rawBase), "/")
	if rawBase == "" {
		p.BaseURL = defaultSheetsBaseURL
	} else {
		u, err := url.Parse(rawBase)
		if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
			return p, fmt.Errorf("%w: invalid sheets baseUrl", ErrNotApplied)
		}
		if u.String() != defaultSheetsBaseURL && (u.Scheme != "http" || !isLocalLoopback(u.Hostname())) {
			return p, fmt.Errorf("%w: sheets baseUrl override must be loopback HTTP or %s", ErrNotApplied, defaultSheetsBaseURL)
		}
		p.BaseURL = rawBase
	}
	if isWrite {
		rawVals, ok := input["values"]
		if !ok {
			return p, fmt.Errorf("%w: values matrix is required for sheets writes", ErrNotApplied)
		}
		b, err := json.Marshal(rawVals)
		if err != nil {
			return p, fmt.Errorf("%w: invalid values matrix", ErrNotApplied)
		}
		var matrix [][]any
		if err := json.Unmarshal(b, &matrix); err != nil {
			return p, fmt.Errorf("%w: values must be a 2D array", ErrNotApplied)
		}
		if len(matrix) == 0 || len(matrix) > maxSheetsRows {
			return p, fmt.Errorf("%w: values must contain 1 to %d rows", ErrNotApplied, maxSheetsRows)
		}
		cells := 0
		for _, row := range matrix {
			cells += len(row)
			if cells > maxSheetsCells {
				return p, fmt.Errorf("%w: values exceed max %d cells", ErrNotApplied, maxSheetsCells)
			}
		}
		p.Values = matrix
	}
	return p, nil
}

func hasSheetsScope(scopes []string, requireWrite bool) bool {
	for _, s := range scopes {
		trimmed := strings.TrimSpace(s)
		if trimmed == sheetsWriteScope || trimmed == "spreadsheets" {
			return true
		}
		if !requireWrite && (trimmed == sheetsReadScope || trimmed == "spreadsheets.readonly") {
			return true
		}
	}
	return false
}

func (e *Executor) resolveSheetsToken(ctx context.Context, execCtx *ExecutionContext, connectorID string, requireWrite bool) (string, store.ConnectorGrant, error) {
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
	if !hasSheetsScope(g.GrantedScopes, requireWrite) {
		return "", g, fmt.Errorf("%w: connector %s lacks required Google Sheets scope", ErrNotApplied, connectorID)
	}
	bundle, err := resolver.ResolveConnectorGrant(ctx, g.CredentialID, g.OwnerMemberID, g.Provider)
	if err != nil {
		return "", g, fmt.Errorf("%w: connector credential unavailable or revoked", ErrNotApplied)
	}
	if !bundle.ExpiresAt.IsZero() && !time.Now().UTC().Before(bundle.ExpiresAt) {
		return "", g, fmt.Errorf("%w: connector token expired", ErrNotApplied)
	}
	if !hasSheetsScope(bundle.Scopes, requireWrite) {
		return "", g, fmt.Errorf("%w: token bundle lacks required Google Sheets scope", ErrNotApplied)
	}
	return bundle.AccessToken, g, nil
}

func analyzeSheetValues(values [][]any, hasHeader bool) (columns []string, rows []map[string]any, analysis map[string]any) {
	if len(values) == 0 {
		return nil, []map[string]any{}, map[string]any{"rowCount": 0, "columnCount": 0}
	}
	dataRows := values
	maxCols := 0
	for _, r := range values {
		if len(r) > maxCols {
			maxCols = len(r)
		}
	}
	if hasHeader {
		header := values[0]
		columns = make([]string, len(header))
		for i, c := range header {
			name := strings.TrimSpace(fmt.Sprint(c))
			if name == "" {
				name = fmt.Sprintf("col_%d", i+1)
			}
			columns[i] = name
		}
		dataRows = values[1:]
		rows = make([]map[string]any, 0, len(dataRows))
		for _, r := range dataRows {
			obj := make(map[string]any, len(columns))
			for i, col := range columns {
				if i < len(r) {
					obj[col] = r[i]
				} else {
					obj[col] = nil
				}
			}
			rows = append(rows, obj)
		}
	}
	type colStat struct {
		count int
		sum   float64
		min   float64
		max   float64
	}
	stats := map[string]*colStat{}
	for _, r := range dataRows {
		for i, cell := range r {
			num, ok := cell.(float64)
			if !ok || math.IsNaN(num) || math.IsInf(num, 0) {
				continue
			}
			key := fmt.Sprintf("col_%d", i+1)
			if i < len(columns) {
				key = columns[i]
			}
			st, exists := stats[key]
			if !exists {
				stats[key] = &colStat{count: 1, sum: num, min: num, max: num}
			} else {
				st.count++
				st.sum += num
				if num < st.min {
					st.min = num
				}
				if num > st.max {
					st.max = num
				}
			}
		}
	}
	numeric := map[string]any{}
	keys := make([]string, 0, len(stats))
	for k := range stats {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		st := stats[k]
		numeric[k] = map[string]any{
			"count": st.count,
			"sum":   st.sum,
			"min":   st.min,
			"max":   st.max,
			"avg":   st.sum / float64(st.count),
		}
	}
	analysis = map[string]any{
		"rowCount":    len(dataRows),
		"columnCount": maxCols,
		"numeric":     numeric,
	}
	return columns, rows, analysis
}

type sheetsWorker struct {
	executor  *Executor
	operation string // sheets.read, sheets.update, sheets.append
}

func (w sheetsWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	isWrite := w.operation == "sheets.update" || w.operation == "sheets.append"
	params, err := parseSheetsParams(task.Input, isWrite)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_sheets", w.operation, "", observer.RedactString(err.Error()))
		return nil, err
	}
	token, _, err := w.executor.resolveSheetsToken(ctx, execCtx, params.ConnectorID, isWrite)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_sheets", params.SpreadsheetID, "", observer.RedactString(err.Error()))
		return nil, err
	}

	baseURL, _ := url.Parse(params.BaseURL)
	client := interopHTTPClient(15*time.Second, []string{strings.ToLower(baseURL.Host)})
	escapedRange := url.PathEscape(params.Range)

	var req *http.Request
	switch w.operation {
	case "sheets.read":
		endpoint := fmt.Sprintf("%s/v4/spreadsheets/%s/values/%s?valueRenderOption=UNFORMATTED_VALUE", params.BaseURL, url.PathEscape(params.SpreadsheetID), escapedRange)
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	case "sheets.update":
		endpoint := fmt.Sprintf("%s/v4/spreadsheets/%s/values/%s?valueInputOption=%s", params.BaseURL, url.PathEscape(params.SpreadsheetID), escapedRange, url.QueryEscape(params.ValueInputOption))
		body, _ := json.Marshal(map[string]any{"range": params.Range, "values": params.Values})
		req, err = http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	case "sheets.append":
		endpoint := fmt.Sprintf("%s/v4/spreadsheets/%s/values/%s:append?valueInputOption=%s&insertDataOption=INSERT_ROWS", params.BaseURL, url.PathEscape(params.SpreadsheetID), escapedRange, url.QueryEscape(params.ValueInputOption))
		body, _ := json.Marshal(map[string]any{"range": params.Range, "values": params.Values})
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	default:
		return nil, fmt.Errorf("%w: unsupported sheets operation %q", ErrNotApplied, w.operation)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: failed to build sheets request", ErrNotApplied)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	dest := "sheets:" + params.SpreadsheetID + "/" + params.Range
	resp, err := client.Do(req)
	if err != nil {
		msg := strings.ReplaceAll(observer.RedactString(err.Error()), token, "[REDACTED]")
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_sheets", dest, "", msg)
		if isWrite {
			return nil, fmt.Errorf("%w: sheets transport failure: %s", ErrOutcomeUncertain, msg)
		}
		return nil, fmt.Errorf("sheets transport failure: %s", msg)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSheetsRespBytes+1))
	if err != nil || len(raw) > maxSheetsRespBytes {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_sheets", dest, "", "invalid or oversized sheets response")
		if isWrite {
			return nil, fmt.Errorf("%w: invalid or oversized sheets response", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("invalid or oversized sheets response")
	}
	if token != "" && bytes.Contains(raw, []byte(token)) {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_sheets", dest, "", "response echoed credential")
		if isWrite {
			return nil, fmt.Errorf("%w: sheets response echoed credential", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("sheets response echoed credential")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := fmt.Sprintf("google sheets returned HTTP %d", resp.StatusCode)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_sheets", dest, "", msg)
		if isWrite && (resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout) {
			return nil, fmt.Errorf("%w: %s", ErrOutcomeUncertain, msg)
		}
		return nil, fmt.Errorf("%w: %s", ErrNotApplied, msg)
	}

	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		if isWrite {
			return nil, fmt.Errorf("%w: malformed JSON from sheets API", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("malformed JSON from sheets API")
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "google_sheets", dest, params.SpreadsheetID, "")

	out := map[string]any{
		"connectorId":   params.ConnectorID,
		"spreadsheetId": params.SpreadsheetID,
		"range":         params.Range,
		"operation":     w.operation,
	}
	if w.operation == "sheets.read" {
		var matrix [][]any
		if rawVals, ok := parsed["values"]; ok {
			b, _ := json.Marshal(rawVals)
			_ = json.Unmarshal(b, &matrix)
		}
		out["values"] = matrix
		if params.HasHeader || params.Analyze {
			cols, rows, analysis := analyzeSheetValues(matrix, params.HasHeader)
			if len(cols) > 0 {
				out["columns"] = cols
				out["rows"] = rows
			}
			if params.Analyze {
				out["analysis"] = analysis
			}
		}
		return out, nil
	}
	if updatedRange, ok := parsed["updatedRange"].(string); ok {
		out["updatedRange"] = updatedRange
	}
	if updatedRows, ok := parsed["updatedRows"]; ok {
		out["updatedRows"] = updatedRows
	}
	if updates, ok := parsed["updates"].(map[string]any); ok {
		out["updates"] = updates
	}
	out["rowCount"] = len(params.Values)
	return out, nil
}
