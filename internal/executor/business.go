package executor

import (
	"bytes"
	"context"
	"encoding/json"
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
	crmReadScope     = "crm.read"
	crmWriteScope    = "crm.write"
	maxBusinessResp  = 1 << 20
	maxReportSources = 10
)

func hasCRMScope(scopes []string, requireWrite bool) bool {
	for _, s := range scopes {
		t := strings.TrimSpace(s)
		if t == crmWriteScope {
			return true
		}
		if !requireWrite && t == crmReadScope {
			return true
		}
	}
	return false
}

func (e *Executor) resolveCRMToken(ctx context.Context, execCtx *ExecutionContext, connectorID string, requireWrite bool) (string, store.ConnectorGrant, error) {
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
	if g.Provider != "generic_oauth" {
		return "", g, fmt.Errorf("%w: connector %s is not a CRM generic_oauth grant", ErrNotApplied, connectorID)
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
	if !hasCRMScope(g.GrantedScopes, requireWrite) {
		return "", g, fmt.Errorf("%w: connector %s lacks required CRM scope", ErrNotApplied, connectorID)
	}
	bundle, err := resolver.ResolveConnectorGrant(ctx, g.CredentialID, g.OwnerMemberID, g.Provider)
	if err != nil {
		return "", g, fmt.Errorf("%w: connector credential unavailable or revoked", ErrNotApplied)
	}
	if !bundle.ExpiresAt.IsZero() && !time.Now().UTC().Before(bundle.ExpiresAt) {
		return "", g, fmt.Errorf("%w: connector token expired", ErrNotApplied)
	}
	if !hasCRMScope(bundle.Scopes, requireWrite) {
		return "", g, fmt.Errorf("%w: token bundle lacks required CRM scope", ErrNotApplied)
	}
	return bundle.AccessToken, g, nil
}

type crmParams struct {
	ConnectorID  string
	BaseURL      string
	ContactID    string
	Email        string
	ExpectedETag string
	Fields       map[string]any
}

func parseCRMParams(input map[string]any, operation string) (crmParams, error) {
	var p crmParams
	p.ConnectorID, _ = input["connectorId"].(string)
	p.ConnectorID = strings.TrimSpace(p.ConnectorID)
	if p.ConnectorID == "" {
		return p, fmt.Errorf("%w: connectorId is required", ErrNotApplied)
	}
	rawBase, _ := input["baseUrl"].(string)
	rawBase = strings.TrimRight(strings.TrimSpace(rawBase), "/")
	if rawBase == "" {
		return p, fmt.Errorf("%w: crm baseUrl is required", ErrNotApplied)
	}
	u, err := url.Parse(rawBase)
	if err != nil || u.Host == "" {
		return p, fmt.Errorf("%w: invalid crm baseUrl", ErrNotApplied)
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopbackHost(u.Hostname())) {
		return p, fmt.Errorf("%w: crm baseUrl must use HTTPS (or loopback HTTP for tests)", ErrNotApplied)
	}
	if isDisallowedPrivateIP(u.Hostname(), true) {
		return p, fmt.Errorf("%w: crm baseUrl host blocked by network policy", ErrNotApplied)
	}
	p.BaseURL = rawBase
	p.ContactID, _ = input["contactId"].(string)
	p.ContactID = strings.TrimSpace(p.ContactID)
	p.Email, _ = input["email"].(string)
	p.Email = strings.ToLower(strings.TrimSpace(p.Email))
	p.ExpectedETag, _ = input["expectedEtag"].(string)
	p.ExpectedETag = strings.TrimSpace(p.ExpectedETag)
	if f, ok := input["fields"].(map[string]any); ok {
		p.Fields = f
	}
	if operation == "crm.lookup" && p.ContactID == "" && p.Email == "" {
		return p, fmt.Errorf("%w: contactId or email is required for crm.lookup", ErrNotApplied)
	}
	if operation == "crm.upsert" && p.Email == "" && p.ContactID == "" {
		return p, fmt.Errorf("%w: email or contactId is required for crm.upsert", ErrNotApplied)
	}
	if p.ContactID != "" && (strings.ContainsAny(p.ContactID, "/\\?#\r\n\x00") || len(p.ContactID) > 128) {
		return p, fmt.Errorf("%w: invalid contactId", ErrNotApplied)
	}
	return p, nil
}

type crmWorker struct {
	executor  *Executor
	operation string // crm.lookup, crm.upsert
}

func (w crmWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	requireWrite := w.operation == "crm.upsert"
	params, err := parseCRMParams(task.Input, w.operation)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "crm", w.operation, "", observer.RedactString(err.Error()))
		return nil, err
	}
	token, _, err := w.executor.resolveCRMToken(ctx, execCtx, params.ConnectorID, requireWrite)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "crm", w.operation, "", observer.RedactString(err.Error()))
		return nil, err
	}
	baseURL, _ := url.Parse(params.BaseURL)
	client := interopHTTPClient(15*time.Second, []string{strings.ToLower(baseURL.Host)})

	var req *http.Request
	dest := "crm:contact/" + params.Email
	if params.ContactID != "" {
		dest = "crm:contact/" + params.ContactID
	}
	if w.operation == "crm.lookup" {
		endpoint := params.BaseURL + "/contacts?email=" + url.QueryEscape(params.Email)
		if params.ContactID != "" {
			endpoint = params.BaseURL + "/contacts/" + url.PathEscape(params.ContactID)
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	} else {
		payload := map[string]any{}
		for k, v := range params.Fields {
			payload[k] = v
		}
		if params.Email != "" {
			payload["email"] = params.Email
		}
		if params.ContactID != "" {
			payload["id"] = params.ContactID
		}
		body, _ := json.Marshal(payload)
		endpoint := params.BaseURL + "/contacts"
		method := http.MethodPost
		if params.ContactID != "" {
			endpoint = params.BaseURL + "/contacts/" + url.PathEscape(params.ContactID)
			method = http.MethodPut
		}
		req, err = http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			if params.ExpectedETag != "" {
				req.Header.Set("If-Match", params.ExpectedETag)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		msg := scrubSecret(err.Error(), token)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "crm", dest, "", msg)
		if requireWrite {
			return nil, fmt.Errorf("%w: crm transport failure: %s", ErrOutcomeUncertain, msg)
		}
		return nil, fmt.Errorf("%w: crm lookup failed: %s", ErrNotApplied, msg)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	raw, rErr := io.ReadAll(io.LimitReader(resp.Body, maxBusinessResp+1))
	if rErr != nil || len(raw) > maxBusinessResp {
		if requireWrite {
			return nil, fmt.Errorf("%w: invalid or oversized crm response", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("%w: invalid or oversized crm response", ErrNotApplied)
	}
	if token != "" && bytes.Contains(raw, []byte(token)) {
		return nil, fmt.Errorf("%w: crm response echoed credential", ErrOutcomeUncertain)
	}
	if resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusPreconditionFailed {
		return nil, fmt.Errorf("%w: %w: crm contact write conflict (HTTP %d): expectedEtag did not match current record", ErrNotApplied, store.ErrConflict, resp.StatusCode)
	}
	if resp.StatusCode == http.StatusNotFound && !requireWrite {
		return map[string]any{"connectorId": params.ConnectorID, "found": false, "retrievedAt": time.Now().UTC().Format(time.RFC3339)}, nil
	}
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests {
		if requireWrite {
			return nil, fmt.Errorf("%w: crm returned HTTP %d", ErrOutcomeUncertain, resp.StatusCode)
		}
		return nil, fmt.Errorf("%w: crm returned HTTP %d", ErrNotApplied, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w: crm returned HTTP %d", ErrNotApplied, resp.StatusCode)
	}
	var contact map[string]any
	if err := json.Unmarshal(raw, &contact); err != nil {
		if requireWrite {
			return nil, fmt.Errorf("%w: malformed JSON from crm", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("%w: malformed JSON from crm", ErrNotApplied)
	}
	clean, _ := redactMemoryValue(contact).(map[string]any)
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "crm", dest, resp.Header.Get("ETag"), "")
	return map[string]any{
		"connectorId": params.ConnectorID,
		"found":       true,
		"contact":     clean,
		"etag":        resp.Header.Get("ETag"),
		"retrievedAt": time.Now().UTC().Format(time.RFC3339),
	}, nil
}

func inferJSONType(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case float64, int, int64:
		return "number"
	case bool:
		return "bool"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return "unknown"
	}
}

func inferRowsSchema(rows []map[string]any) map[string]string {
	schema := map[string]string{}
	for _, row := range rows {
		for k, v := range row {
			t := inferJSONType(v)
			if prev, exists := schema[k]; !exists || prev == "null" {
				schema[k] = t
			}
		}
	}
	return schema
}

func diffSchema(expected, actual map[string]string) []map[string]any {
	var changes []map[string]any
	for field, wantType := range expected {
		gotType, ok := actual[field]
		if !ok {
			changes = append(changes, map[string]any{"field": field, "change": "missing", "expected": wantType})
		} else if gotType != wantType && gotType != "null" {
			changes = append(changes, map[string]any{"field": field, "change": "type_changed", "expected": wantType, "actual": gotType})
		}
	}
	for field, gotType := range actual {
		if _, ok := expected[field]; !ok {
			changes = append(changes, map[string]any{"field": field, "change": "added", "actual": gotType})
		}
	}
	return changes
}

func reportSourceFreshness(asOf string, maxAgeSeconds int, now time.Time) string {
	timestamp, err := time.Parse(time.RFC3339, strings.TrimSpace(asOf))
	if err != nil || timestamp.After(now) || maxAgeSeconds <= 0 {
		return "unknown"
	}
	if now.Sub(timestamp).Seconds() > float64(maxAgeSeconds) {
		return "stale"
	}
	return "fresh"
}

type reportWorker struct {
	executor *Executor
}

func (w reportWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	rawSources, ok := task.Input["sources"].([]any)
	if !ok || len(rawSources) == 0 {
		return nil, fmt.Errorf("%w: report.combine requires at least one source", ErrNotApplied)
	}
	if len(rawSources) > maxReportSources {
		return nil, fmt.Errorf("%w: report.combine supports at most %d sources", ErrNotApplied, maxReportSources)
	}
	allowedHosts := parseStringSliceInput(task.Input["allowedHosts"])
	for i := range allowedHosts {
		allowedHosts[i] = strings.ToLower(allowedHosts[i])
	}
	allowLoopback, _ := task.Input["allowLoopbackTest"].(bool)
	requireAll, _ := task.Input["requireAllSources"].(bool)
	exportFormat, _ := task.Input["exportFormat"].(string)
	exportFormat = strings.ToLower(strings.TrimSpace(exportFormat))
	title, _ := task.Input["title"].(string)
	if strings.TrimSpace(title) == "" {
		title = "Combined Business Report"
	}

	sourceResults := make([]map[string]any, 0, len(rawSources))
	healthyCount, failedCount := 0, 0
	hasDrift, hasStale := false, false

	for _, item := range rawSources {
		sm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := sm["name"].(string)
		kind, _ := sm["kind"].(string)
		srcURL, _ := sm["url"].(string)
		asOf, _ := sm["asOf"].(string)
		maxAgeSec := 0
		switch v := sm["maxAgeSeconds"].(type) {
		case float64:
			maxAgeSec = int(v)
		case int:
			maxAgeSec = v
		}
		expectedSchema := map[string]string{}
		if es, ok := sm["expectedSchema"].(map[string]any); ok {
			for k, v := range es {
				if sv, ok := v.(string); ok {
					expectedSchema[k] = sv
				}
			}
		}

		entry := map[string]any{
			"name":      name,
			"kind":      kind,
			"sourceUrl": srcURL,
			"freshness": "unknown",
		}

		var rows []map[string]any
		var fetchErr error
		if srcURL != "" {
			u, uErr := url.Parse(srcURL)
			if uErr != nil || u.Host == "" {
				fetchErr = fmt.Errorf("invalid source URL")
			} else if isDisallowedPrivateIP(u.Hostname(), allowLoopback) {
				fetchErr = fmt.Errorf("destination host blocked by network policy")
			} else if u.Scheme != "https" && (u.Scheme != "http" || !allowLoopback || !isLoopbackHost(u.Hostname())) {
				fetchErr = fmt.Errorf("source URL must use HTTPS")
			} else if len(allowedHosts) > 0 && !hostAllowed(u, allowedHosts) {
				fetchErr = fmt.Errorf("source host not in allowedHosts")
			} else {
				hosts := allowedHosts
				if len(hosts) == 0 {
					hosts = []string{strings.ToLower(u.Host)}
				}
				client := interopHTTPClient(10*time.Second, hosts)
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srcURL, nil)
				resp, dErr := client.Do(req)
				if dErr != nil {
					fetchErr = fmt.Errorf("source unreachable: %s", observer.RedactString(dErr.Error()))
				} else {
					raw, rErr := io.ReadAll(io.LimitReader(resp.Body, maxBusinessResp+1))
					_ = resp.Body.Close()
					if rErr != nil || len(raw) > maxBusinessResp {
						fetchErr = fmt.Errorf("oversized or unreadable source response")
					} else if resp.StatusCode < 200 || resp.StatusCode >= 300 {
						fetchErr = fmt.Errorf("source returned HTTP %d", resp.StatusCode)
					} else {
						var parsed struct {
							AsOf json.RawMessage  `json:"asOf"`
							Rows []map[string]any `json:"rows"`
						}
						if err := json.Unmarshal(raw, &parsed); err != nil {
							var arr []map[string]any
							if aErr := json.Unmarshal(raw, &arr); aErr != nil {
								fetchErr = fmt.Errorf("invalid JSON source payload")
							} else {
								rows = arr
							}
						} else {
							rows = parsed.Rows
							if len(parsed.AsOf) != 0 {
								asOf = ""
								_ = json.Unmarshal(parsed.AsOf, &asOf)
							}
						}
					}
				}
			}
		} else if rawRows, ok := sm["rows"].([]any); ok {
			for _, rr := range rawRows {
				if rm, ok := rr.(map[string]any); ok {
					rows = append(rows, rm)
				}
			}
		} else {
			fetchErr = fmt.Errorf("source requires url or inline rows")
		}

		receivedAt := time.Now().UTC()
		entry["retrievedAt"] = receivedAt.Format(time.RFC3339)
		if fetchErr != nil {
			failedCount++
			entry["status"] = "error"
			entry["error"] = observer.RedactString(fetchErr.Error())
			sourceResults = append(sourceResults, entry)
			if requireAll {
				return nil, fmt.Errorf("%w: report source %q failed: %v", ErrNotApplied, name, fetchErr)
			}
			continue
		}

		healthyCount++
		cleanRows := make([]map[string]any, len(rows))
		for i, r := range rows {
			cleanRows[i], _ = redactMemoryValue(r).(map[string]any)
		}
		schema := inferRowsSchema(cleanRows)
		var schemaChanges []map[string]any
		if len(expectedSchema) > 0 {
			schemaChanges = diffSchema(expectedSchema, schema)
			if len(schemaChanges) > 0 {
				hasDrift = true
			}
		}
		freshness := reportSourceFreshness(asOf, maxAgeSec, receivedAt)
		stale := freshness == "stale"
		hasStale = hasStale || stale
		entry["status"] = "ok"
		entry["asOf"] = asOf
		entry["freshness"] = freshness
		entry["stale"] = stale
		entry["rowCount"] = len(cleanRows)
		entry["rows"] = cleanRows
		entry["schema"] = schema
		entry["schemaChanges"] = schemaChanges
		sourceResults = append(sourceResults, entry)
	}

	now := time.Now().UTC()
	report := map[string]any{
		"title":              title,
		"generatedAt":        now.Format(time.RFC3339),
		"sources":            sourceResults,
		"healthySourceCount": healthyCount,
		"failedSourceCount":  failedCount,
		"partialOutage":      failedCount > 0 && healthyCount > 0,
		"hasSchemaDrift":     hasDrift,
		"hasStaleSources":    hasStale,
	}

	if exportFormat == "json" {
		actor := ActorFrom(ctx)
		if actor == "" && execCtx != nil {
			actor = execCtx.requestedBy
		}
		if actor == "" {
			actor = "system"
		}
		data, _ := json.MarshalIndent(report, "", "  ")
		saved, err := w.executor.store.PutFile(ctx, store.FileRecord{
			Handle:    core.FileHandle{WorkspaceID: w.executor.store.WorkspaceID(), ID: core.NewID()},
			Name:      "report-" + task.ID + ".json",
			MediaType: "application/json",
			CreatedBy: actor,
			RunID:     task.RunID,
			TaskID:    task.ID,
			ExpiresAt: now.Add(30 * 24 * time.Hour),
			Data:      data,
		}, 0)
		if err != nil {
			return nil, err
		}
		report["fileHandle"] = saved.Handle
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "report", title, fmt.Sprintf("%d/%d", healthyCount, len(rawSources)), "")
	return report, nil
}
