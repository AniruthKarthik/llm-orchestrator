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
	defaultCalendarBaseURL = "https://www.googleapis.com"
	calendarReadScope      = "https://www.googleapis.com/auth/calendar.readonly"
	calendarEventsScope    = "https://www.googleapis.com/auth/calendar.events"
	calendarFullScope      = "https://www.googleapis.com/auth/calendar"
	maxCalendarJSONBytes   = 1 << 20
)

func hasCalendarScope(scopes []string, requireWrite bool) bool {
	for _, s := range scopes {
		t := strings.TrimSpace(s)
		if t == calendarFullScope || t == "calendar" || t == calendarEventsScope || t == "calendar.events" {
			return true
		}
		if !requireWrite && (t == calendarReadScope || t == "calendar.readonly") {
			return true
		}
	}
	return false
}

func (e *Executor) resolveCalendarToken(ctx context.Context, execCtx *ExecutionContext, connectorID string, requireWrite bool) (string, store.ConnectorGrant, error) {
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
	if !hasCalendarScope(g.GrantedScopes, requireWrite) {
		return "", g, fmt.Errorf("%w: connector %s lacks required Google Calendar scope", ErrNotApplied, connectorID)
	}
	bundle, err := resolver.ResolveConnectorGrant(ctx, g.CredentialID, g.OwnerMemberID, g.Provider)
	if err != nil {
		return "", g, fmt.Errorf("%w: connector credential unavailable or revoked", ErrNotApplied)
	}
	if !bundle.ExpiresAt.IsZero() && !time.Now().UTC().Before(bundle.ExpiresAt) {
		return "", g, fmt.Errorf("%w: connector token expired", ErrNotApplied)
	}
	if !hasCalendarScope(bundle.Scopes, requireWrite) {
		return "", g, fmt.Errorf("%w: token bundle lacks required Google Calendar scope", ErrNotApplied)
	}
	return bundle.AccessToken, g, nil
}

type calendarParams struct {
	ConnectorID  string
	BaseURL      string
	CalendarID   string
	CalendarIDs  []string
	EventID      string
	Summary      string
	Description  string
	Start        string
	End          string
	TimeMin      string
	TimeMax      string
	TimeZone     string
	Attendees    []string
	SendUpdates  string
	ExpectedETag string
	ProposeOnly  bool
}

func validateCalendarID(id string) bool {
	if id == "" || len(id) > 256 || strings.ContainsAny(id, "/\\\r\n\t\x00 ") {
		return false
	}
	return true
}

func parseCalendarParams(input map[string]any, operation string) (calendarParams, error) {
	var p calendarParams
	p.ConnectorID, _ = input["connectorId"].(string)
	p.ConnectorID = strings.TrimSpace(p.ConnectorID)
	if p.ConnectorID == "" {
		return p, fmt.Errorf("%w: connectorId is required", ErrNotApplied)
	}
	rawBase, _ := input["baseUrl"].(string)
	base, err := parseDocsBaseURL(rawBase, defaultCalendarBaseURL)
	if err != nil {
		return p, err
	}
	p.BaseURL = base
	p.CalendarID, _ = input["calendarId"].(string)
	p.CalendarID = strings.TrimSpace(p.CalendarID)
	if p.CalendarID == "" {
		p.CalendarID = "primary"
	}
	if !validateCalendarID(p.CalendarID) {
		return p, fmt.Errorf("%w: invalid calendarId", ErrNotApplied)
	}
	p.EventID, _ = input["eventId"].(string)
	p.EventID = strings.TrimSpace(p.EventID)
	p.Summary, _ = input["summary"].(string)
	p.Summary = strings.TrimSpace(p.Summary)
	p.Description, _ = input["description"].(string)
	p.Start, _ = input["start"].(string)
	p.End, _ = input["end"].(string)
	p.TimeMin, _ = input["timeMin"].(string)
	p.TimeMax, _ = input["timeMax"].(string)
	p.TimeZone, _ = input["timeZone"].(string)
	p.TimeZone = strings.TrimSpace(p.TimeZone)
	if raw, exists := input["expectedEtag"]; exists && raw != nil {
		etag, ok := raw.(string)
		if !ok || strings.ContainsAny(etag, "\r\n\x00") {
			return p, fmt.Errorf("%w: invalid calendar expectedEtag", ErrNotApplied)
		}
		p.ExpectedETag = strings.TrimSpace(etag)
	}
	p.ProposeOnly, _ = input["proposeOnly"].(bool)
	p.SendUpdates, _ = input["sendUpdates"].(string)
	if p.SendUpdates == "" {
		p.SendUpdates = "none"
	}
	switch p.SendUpdates {
	case "none", "all", "externalOnly":
	default:
		return p, fmt.Errorf("%w: sendUpdates must be none, all, or externalOnly", ErrNotApplied)
	}
	if p.TimeZone != "" {
		if _, err := time.LoadLocation(p.TimeZone); err != nil {
			return p, fmt.Errorf("%w: invalid IANA timeZone %q", ErrNotApplied, p.TimeZone)
		}
	}
	if rawIDs, ok := input["calendarIds"].([]any); ok {
		for _, item := range rawIDs {
			s, ok := item.(string)
			if !ok || !validateCalendarID(strings.TrimSpace(s)) {
				return p, fmt.Errorf("%w: invalid calendarIds entry", ErrNotApplied)
			}
			p.CalendarIDs = append(p.CalendarIDs, strings.TrimSpace(s))
		}
	}
	if len(p.CalendarIDs) == 0 {
		p.CalendarIDs = []string{p.CalendarID}
	}
	if p.Attendees, err = parseEmailList(input["attendees"]); err != nil {
		return p, err
	}

	switch operation {
	case "calendar.freebusy":
		tMin, err1 := time.Parse(time.RFC3339, p.TimeMin)
		tMax, err2 := time.Parse(time.RFC3339, p.TimeMax)
		if err1 != nil || err2 != nil || !tMax.After(tMin) {
			return p, fmt.Errorf("%w: timeMin and timeMax must be valid RFC3339 timestamps with timeMax > timeMin", ErrNotApplied)
		}
	case "calendar.create":
		if p.Summary == "" || len(p.Summary) > 512 || strings.ContainsAny(p.Summary, "\r\n\x00") {
			return p, fmt.Errorf("%w: valid event summary is required", ErrNotApplied)
		}
		if p.TimeZone == "" {
			p.TimeZone = "UTC"
		}
		tStart, err1 := time.Parse(time.RFC3339, p.Start)
		tEnd, err2 := time.Parse(time.RFC3339, p.End)
		if err1 != nil || err2 != nil || !tEnd.After(tStart) {
			return p, fmt.Errorf("%w: start and end must be valid RFC3339 timestamps with end > start", ErrNotApplied)
		}
	case "calendar.update":
		if !spreadsheetIDPattern.MatchString(p.EventID) {
			return p, fmt.Errorf("%w: valid eventId is required", ErrNotApplied)
		}
		if p.Start != "" || p.End != "" {
			tStart, err1 := time.Parse(time.RFC3339, p.Start)
			tEnd, err2 := time.Parse(time.RFC3339, p.End)
			if err1 != nil || err2 != nil || !tEnd.After(tStart) {
				return p, fmt.Errorf("%w: start and end must be valid RFC3339 timestamps with end > start", ErrNotApplied)
			}
		}
	case "calendar.cancel":
		if !spreadsheetIDPattern.MatchString(p.EventID) {
			return p, fmt.Errorf("%w: valid eventId is required", ErrNotApplied)
		}
	}
	return p, nil
}

type calendarWorker struct {
	executor  *Executor
	operation string // calendar.list, calendar.freebusy, calendar.create, calendar.update, calendar.cancel
}

func (w calendarWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	isWrite := w.operation == "calendar.create" || w.operation == "calendar.update" || w.operation == "calendar.cancel"
	params, err := parseCalendarParams(task.Input, w.operation)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_calendar", w.operation, "", observer.RedactString(err.Error()))
		return nil, err
	}
	if w.operation == "calendar.create" && params.ProposeOnly {
		return map[string]any{
			"proposed":    true,
			"connectorId": params.ConnectorID,
			"calendarId":  params.CalendarID,
			"summary":     params.Summary,
			"start":       params.Start,
			"end":         params.End,
			"timeZone":    params.TimeZone,
			"attendees":   params.Attendees,
			"sendUpdates": params.SendUpdates,
		}, nil
	}
	token, _, err := w.executor.resolveCalendarToken(ctx, execCtx, params.ConnectorID, isWrite)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_calendar", w.operation, "", observer.RedactString(err.Error()))
		return nil, err
	}
	baseURL, _ := url.Parse(params.BaseURL)
	client := interopHTTPClient(20*time.Second, []string{strings.ToLower(baseURL.Host)})

	switch w.operation {
	case "calendar.list":
		return w.execList(ctx, execCtx, task, client, token, params)
	case "calendar.freebusy":
		return w.execFreeBusy(ctx, execCtx, task, client, token, params)
	case "calendar.create":
		return w.execCreate(ctx, execCtx, task, client, token, params)
	case "calendar.update":
		return w.execUpdate(ctx, execCtx, task, client, token, params)
	case "calendar.cancel":
		return w.execCancel(ctx, execCtx, task, client, token, params)
	default:
		return nil, fmt.Errorf("%w: unsupported calendar operation %q", ErrNotApplied, w.operation)
	}
}

func (w calendarWorker) doJSON(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, req *http.Request, dest string, isWrite bool) (map[string]any, error) {
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		msg := strings.ReplaceAll(observer.RedactString(err.Error()), token, "[REDACTED]")
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_calendar", dest, "", msg)
		if isWrite {
			return nil, fmt.Errorf("%w: calendar transport failure: %s", ErrOutcomeUncertain, msg)
		}
		return nil, fmt.Errorf("calendar transport failure: %s", msg)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCalendarJSONBytes+1))
	if err != nil || len(raw) > maxCalendarJSONBytes {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_calendar", dest, "", "invalid or oversized calendar response")
		if isWrite {
			return nil, fmt.Errorf("%w: invalid or oversized calendar response", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("invalid or oversized calendar response")
	}
	if token != "" && bytes.Contains(raw, []byte(token)) {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_calendar", dest, "", "response echoed credential")
		if isWrite {
			return nil, fmt.Errorf("%w: calendar response echoed credential", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("calendar response echoed credential")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var herr error
		switch {
		case resp.StatusCode == http.StatusForbidden:
			herr = fmt.Errorf("%w: google calendar access denied (HTTP 403): insufficient scope or permission removed", ErrNotApplied)
		case resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusPreconditionFailed:
			herr = fmt.Errorf("%w: %w: google calendar conflict (HTTP %d): event modified concurrently", ErrNotApplied, store.ErrConflict, resp.StatusCode)
		case isWrite && (resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout):
			herr = fmt.Errorf("%w: google calendar returned HTTP %d", ErrOutcomeUncertain, resp.StatusCode)
		default:
			herr = fmt.Errorf("%w: google calendar returned HTTP %d", ErrNotApplied, resp.StatusCode)
		}
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "google_calendar", dest, "", herr.Error())
		return nil, herr
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		if isWrite {
			return nil, fmt.Errorf("%w: malformed JSON from calendar API", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("malformed JSON from calendar API")
	}
	return parsed, nil
}

func (w calendarWorker) execList(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, p calendarParams) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.BaseURL+"/calendar/v3/users/me/calendarList", nil)
	if err != nil {
		return nil, err
	}
	parsed, err := w.doJSON(ctx, execCtx, task, client, token, req, "calendar:list", false)
	if err != nil {
		return nil, err
	}
	items, _ := parsed["items"].([]any)
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "google_calendar", "calendar:list", "", "")
	return map[string]any{"connectorId": p.ConnectorID, "calendars": items, "count": len(items)}, nil
}

func (w calendarWorker) execFreeBusy(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, p calendarParams) (map[string]any, error) {
	items := make([]map[string]string, len(p.CalendarIDs))
	for i, id := range p.CalendarIDs {
		items[i] = map[string]string{"id": id}
	}
	payload := map[string]any{"timeMin": p.TimeMin, "timeMax": p.TimeMax, "items": items}
	if p.TimeZone != "" {
		payload["timeZone"] = p.TimeZone
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.BaseURL+"/calendar/v3/freeBusy", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	parsed, err := w.doJSON(ctx, execCtx, task, client, token, req, "calendar:freebusy", false)
	if err != nil {
		return nil, err
	}
	cals, _ := parsed["calendars"].(map[string]any)
	available := true
	busy := map[string]any{}
	for id, rawCal := range cals {
		cm, _ := rawCal.(map[string]any)
		bList, _ := cm["busy"].([]any)
		busy[id] = bList
		if len(bList) > 0 {
			available = false
		}
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "google_calendar", "calendar:freebusy", "", "")
	return map[string]any{
		"connectorId": p.ConnectorID,
		"timeMin":     p.TimeMin,
		"timeMax":     p.TimeMax,
		"timeZone":    p.TimeZone,
		"busy":        busy,
		"available":   available,
	}, nil
}

func eventPayload(p calendarParams) map[string]any {
	obj := map[string]any{}
	if p.Summary != "" {
		obj["summary"] = p.Summary
	}
	if p.Description != "" {
		obj["description"] = p.Description
	}
	if p.Start != "" {
		s := map[string]string{"dateTime": p.Start}
		if p.TimeZone != "" {
			s["timeZone"] = p.TimeZone
		}
		obj["start"] = s
	}
	if p.End != "" {
		e := map[string]string{"dateTime": p.End}
		if p.TimeZone != "" {
			e["timeZone"] = p.TimeZone
		}
		obj["end"] = e
	}
	if len(p.Attendees) > 0 {
		att := make([]map[string]string, len(p.Attendees))
		for i, email := range p.Attendees {
			att[i] = map[string]string{"email": email}
		}
		obj["attendees"] = att
	}
	return obj
}

func (w calendarWorker) execCreate(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, p calendarParams) (map[string]any, error) {
	body, _ := json.Marshal(eventPayload(p))
	dest := "calendar:" + p.CalendarID
	endpoint := fmt.Sprintf("%s/calendar/v3/calendars/%s/events?sendUpdates=%s", p.BaseURL, url.PathEscape(p.CalendarID), url.QueryEscape(p.SendUpdates))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	parsed, err := w.doJSON(ctx, execCtx, task, client, token, req, dest, true)
	if err != nil {
		return nil, err
	}
	id, _ := parsed["id"].(string)
	etag, _ := parsed["etag"].(string)
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "google_calendar", dest, id, "")
	return map[string]any{
		"connectorId": p.ConnectorID,
		"calendarId":  p.CalendarID,
		"eventId":     id,
		"etag":        etag,
		"summary":     p.Summary,
		"timeZone":    p.TimeZone,
		"attendees":   p.Attendees,
		"sendUpdates": p.SendUpdates,
	}, nil
}

func (w calendarWorker) execUpdate(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, p calendarParams) (map[string]any, error) {
	body, _ := json.Marshal(eventPayload(p))
	dest := "calendar:" + p.CalendarID + "/events/" + p.EventID
	endpoint := fmt.Sprintf("%s/calendar/v3/calendars/%s/events/%s?sendUpdates=%s", p.BaseURL, url.PathEscape(p.CalendarID), url.PathEscape(p.EventID), url.QueryEscape(p.SendUpdates))
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if p.ExpectedETag != "" {
		req.Header.Set("If-Match", p.ExpectedETag)
	}
	parsed, err := w.doJSON(ctx, execCtx, task, client, token, req, dest, true)
	if err != nil {
		return nil, err
	}
	etag, _ := parsed["etag"].(string)
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "google_calendar", dest, p.EventID, "")
	return map[string]any{"connectorId": p.ConnectorID, "calendarId": p.CalendarID, "eventId": p.EventID, "etag": etag, "sendUpdates": p.SendUpdates}, nil
}

func (w calendarWorker) execCancel(ctx context.Context, execCtx *ExecutionContext, task *core.Task, client *http.Client, token string, p calendarParams) (map[string]any, error) {
	dest := "calendar:" + p.CalendarID + "/events/" + p.EventID
	endpoint := fmt.Sprintf("%s/calendar/v3/calendars/%s/events/%s?sendUpdates=%s", p.BaseURL, url.PathEscape(p.CalendarID), url.PathEscape(p.EventID), url.QueryEscape(p.SendUpdates))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if p.ExpectedETag != "" {
		req.Header.Set("If-Match", p.ExpectedETag)
	}
	if _, err := w.doJSON(ctx, execCtx, task, client, token, req, dest, true); err != nil {
		return nil, err
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "google_calendar", dest, p.EventID, "")
	return map[string]any{"connectorId": p.ConnectorID, "calendarId": p.CalendarID, "eventId": p.EventID, "canceled": true, "sendUpdates": p.SendUpdates}, nil
}
