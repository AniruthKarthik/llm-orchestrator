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
)

const (
	defaultSandboxMaxBytes = 64 << 10
	hardCapSandboxBytes    = 256 << 10
	defaultSandboxTimeout  = 10 * time.Second
	hardCapSandboxTimeout  = 60 * time.Second
	maxAutomationRespBytes = 1 << 20
)

func validAutomationProvider(p string) bool {
	switch p {
	case "n8n", "make", "zapier", "generic":
		return true
	}
	return false
}

type automationParams struct {
	Provider          string
	WebhookURL        string
	AllowedHosts      []string
	AllowLoopbackTest bool
	CorrelationID     string
	CallbackURL       string
	ConnectorID       string
	Payload           map[string]any
}

func parseAutomationParams(input map[string]any) (automationParams, error) {
	var p automationParams
	p.Provider, _ = input["provider"].(string)
	p.Provider = strings.ToLower(strings.TrimSpace(p.Provider))
	if p.Provider == "" {
		p.Provider = "generic"
	}
	if !validAutomationProvider(p.Provider) {
		return p, fmt.Errorf("%w: unsupported automation provider %q (supported: n8n, make, zapier, generic)", ErrNotApplied, p.Provider)
	}
	p.WebhookURL, _ = input["webhookUrl"].(string)
	p.WebhookURL = strings.TrimSpace(p.WebhookURL)
	p.AllowedHosts = parseStringSliceInput(input["allowedHosts"])
	for i := range p.AllowedHosts {
		p.AllowedHosts[i] = strings.ToLower(p.AllowedHosts[i])
	}
	p.AllowLoopbackTest, _ = input["allowLoopbackTest"].(bool)
	if len(p.AllowedHosts) == 0 {
		return p, fmt.Errorf("%w: allowedHosts is required for automation.invoke", ErrNotApplied)
	}
	u, err := url.Parse(p.WebhookURL)
	if err != nil || u.Host == "" {
		return p, fmt.Errorf("%w: valid webhookUrl is required", ErrNotApplied)
	}
	if isDisallowedPrivateIP(u.Hostname(), p.AllowLoopbackTest) {
		return p, fmt.Errorf("%w: webhook host %q blocked by network policy", ErrNotApplied, u.Hostname())
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && p.AllowLoopbackTest && isLoopbackHost(u.Hostname())) {
		return p, fmt.Errorf("%w: webhookUrl must use HTTPS (or loopback HTTP for tests)", ErrNotApplied)
	}
	if !hostAllowed(u, p.AllowedHosts) {
		return p, fmt.Errorf("%w: webhook host %q is not in allowedHosts", ErrNotApplied, u.Hostname())
	}
	p.CorrelationID, _ = input["correlationId"].(string)
	p.CorrelationID = strings.TrimSpace(p.CorrelationID)
	p.CallbackURL, _ = input["callbackUrl"].(string)
	p.CallbackURL = strings.TrimSpace(p.CallbackURL)
	if p.CallbackURL != "" {
		cu, err := url.Parse(p.CallbackURL)
		if err != nil || cu.Host == "" || (cu.Scheme != "https" && !(cu.Scheme == "http" && p.AllowLoopbackTest && isLoopbackHost(cu.Hostname()))) {
			return p, fmt.Errorf("%w: invalid callbackUrl", ErrNotApplied)
		}
	}
	p.ConnectorID, _ = input["connectorId"].(string)
	p.ConnectorID = strings.TrimSpace(p.ConnectorID)
	if raw, ok := input["payload"].(map[string]any); ok {
		p.Payload = raw
	} else {
		p.Payload = map[string]any{}
	}
	return p, nil
}

type automationWorker struct {
	executor *Executor
}

func (w automationWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	params, err := parseAutomationParams(task.Input)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "automation", "automation.invoke", "", observer.RedactString(err.Error()))
		return nil, err
	}
	corrID := params.CorrelationID
	if corrID == "" {
		corrID = core.NewID()
	}
	token := ""
	if params.ConnectorID != "" {
		w.executor.mu.RLock()
		resolver := w.executor.connectorTokenResolver
		w.executor.mu.RUnlock()
		if resolver == nil {
			return nil, fmt.Errorf("%w: vault connector resolver is disabled", ErrNotApplied)
		}
		g, err := w.executor.store.GetConnectorGrant(ctx, params.ConnectorID)
		if err != nil {
			return nil, fmt.Errorf("%w: connector %s unavailable", ErrNotApplied, params.ConnectorID)
		}
		bundle, err := resolver.ResolveConnectorGrant(ctx, g.CredentialID, g.OwnerMemberID, g.Provider)
		if err != nil {
			return nil, fmt.Errorf("%w: connector credential unavailable", ErrNotApplied)
		}
		token = bundle.AccessToken
	}

	env := map[string]any{
		"provider":      params.Provider,
		"correlationId": corrID,
		"runId":         task.RunID,
		"workflowId":    task.WorkflowID,
		"taskId":        task.ID,
		"callbackUrl":   params.CallbackURL,
		"payload":       params.Payload,
	}
	body, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid automation payload", ErrNotApplied)
	}
	client := interopHTTPClient(15*time.Second, params.AllowedHosts)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, params.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Orch-Correlation-ID", corrID)
	req.Header.Set("X-Orch-Provider", params.Provider)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	dest := "automation:" + params.Provider
	resp, err := client.Do(req)
	if err != nil {
		msg := scrubSecret(err.Error(), token)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "automation", dest, corrID, msg)
		return nil, fmt.Errorf("%w: automation webhook transport failure: %s", ErrOutcomeUncertain, msg)
	}
	defer resp.Body.Close()
	raw, rErr := io.ReadAll(io.LimitReader(resp.Body, maxAutomationRespBytes+1))
	if rErr != nil || len(raw) > maxAutomationRespBytes {
		return nil, fmt.Errorf("%w: invalid or oversized automation response", ErrOutcomeUncertain)
	}
	if token != "" && bytes.Contains(raw, []byte(token)) {
		return nil, fmt.Errorf("%w: automation response echoed credential", ErrOutcomeUncertain)
	}
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Errorf("%w: automation webhook returned HTTP %d", ErrOutcomeUncertain, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w: automation webhook returned HTTP %d", ErrNotApplied, resp.StatusCode)
	}
	var result map[string]any
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &result); err != nil {
			return nil, fmt.Errorf("%w: malformed JSON from automation webhook", ErrOutcomeUncertain)
		}
	}
	clean, _ := redactMemoryValue(result).(map[string]any)
	status := "completed"
	if resp.StatusCode == http.StatusAccepted {
		status = "pending_callback"
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "automation", dest, corrID, "")
	return map[string]any{
		"provider":      params.Provider,
		"correlationId": corrID,
		"status":        status,
		"httpStatus":    resp.StatusCode,
		"result":        clean,
	}, nil
}

var highRiskSandboxActions = []string{"delete", "drop", "purchase", "transfer", "wire", "submit_payment", "grant_admin", "revoke_all"}

type sandboxParams struct {
	Kind                string
	WorkerID            string
	FixtureURL          string
	Method              string
	Action              string
	AllowedHosts        []string
	AllowLoopbackTest   bool
	AllowHighRiskWrites bool
	MaxOutputBytes      int
	Timeout             time.Duration
}

func parseSandboxParams(input map[string]any) (sandboxParams, error) {
	var p sandboxParams
	p.Kind, _ = input["kind"].(string)
	p.Kind = strings.ToLower(strings.TrimSpace(p.Kind))
	if p.Kind != "script" && p.Kind != "browser" {
		return p, fmt.Errorf("%w: sandbox kind must be 'script' or 'browser'", ErrNotApplied)
	}
	p.AllowedHosts = parseStringSliceInput(input["allowedHosts"])
	for i := range p.AllowedHosts {
		p.AllowedHosts[i] = strings.ToLower(p.AllowedHosts[i])
	}
	if len(p.AllowedHosts) == 0 {
		return p, fmt.Errorf("%w: allowedHosts is required for sandbox.run", ErrNotApplied)
	}
	p.AllowLoopbackTest, _ = input["allowLoopbackTest"].(bool)
	p.AllowHighRiskWrites, _ = input["allowHighRiskWrites"].(bool)
	p.Method, _ = input["method"].(string)
	p.Method = strings.ToUpper(strings.TrimSpace(p.Method))
	if p.Method == "" {
		p.Method = http.MethodGet
	}
	p.Action, _ = input["action"].(string)
	p.Action = strings.ToLower(strings.TrimSpace(p.Action))

	// Fail closed on high-risk write methods or actions unless explicitly authorized.
	isHighRisk := p.Method == http.MethodDelete || p.Method == http.MethodPut || p.Method == http.MethodPatch || slices.Contains(highRiskSandboxActions, p.Action)
	if isHighRisk && !p.AllowHighRiskWrites {
		return p, fmt.Errorf("%w: high-risk sandbox write (%s/%s) denied by policy", ErrNotApplied, p.Method, p.Action)
	}

	p.WorkerID, _ = input["workerId"].(string)
	p.WorkerID = strings.TrimSpace(p.WorkerID)
	p.FixtureURL, _ = input["fixtureUrl"].(string)
	p.FixtureURL = strings.TrimSpace(p.FixtureURL)
	if p.WorkerID == "" && p.FixtureURL == "" {
		return p, fmt.Errorf("%w: workerId (F08 isolated worker) or fixtureUrl is required for sandbox.run", ErrNotApplied)
	}
	if p.FixtureURL != "" {
		u, err := url.Parse(p.FixtureURL)
		if err != nil || u.Host == "" {
			return p, fmt.Errorf("%w: invalid fixtureUrl", ErrNotApplied)
		}
		if isDisallowedPrivateIP(u.Hostname(), p.AllowLoopbackTest) {
			return p, fmt.Errorf("%w: fixture host %q blocked by network policy", ErrNotApplied, u.Hostname())
		}
		if u.Scheme != "https" && !(u.Scheme == "http" && p.AllowLoopbackTest && isLoopbackHost(u.Hostname())) {
			return p, fmt.Errorf("%w: fixtureUrl must use HTTPS (or loopback HTTP for tests)", ErrNotApplied)
		}
		if !hostAllowed(u, p.AllowedHosts) {
			return p, fmt.Errorf("%w: fixture host %q is not in allowedHosts", ErrNotApplied, u.Hostname())
		}
	}

	p.MaxOutputBytes = defaultSandboxMaxBytes
	switch v := input["maxOutputBytes"].(type) {
	case float64:
		if int(v) > 0 {
			p.MaxOutputBytes = min(int(v), hardCapSandboxBytes)
		}
	case int:
		if v > 0 {
			p.MaxOutputBytes = min(v, hardCapSandboxBytes)
		}
	}
	p.Timeout = defaultSandboxTimeout
	switch v := input["timeoutSeconds"].(type) {
	case float64:
		if int(v) > 0 {
			p.Timeout = min(time.Duration(v)*time.Second, hardCapSandboxTimeout)
		}
	case int:
		if v > 0 {
			p.Timeout = min(time.Duration(v)*time.Second, hardCapSandboxTimeout)
		}
	}
	return p, nil
}

type sandboxWorker struct {
	executor *Executor
}

func (w sandboxWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	params, err := parseSandboxParams(task.Input)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "sandbox", "sandbox.run", "", observer.RedactString(err.Error()))
		return nil, err
	}
	runCtx, cancel := context.WithTimeout(ctx, params.Timeout)
	defer cancel()

	// Route through F08 isolated external worker boundary when workerId is specified.
	if params.WorkerID != "" && params.FixtureURL == "" {
		workers, err := w.executor.store.ListExternalWorkers(runCtx)
		if err != nil {
			return nil, err
		}
		found := false
		for _, wk := range workers {
			if wk.ID == params.WorkerID && !wk.Revoked {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("%w: isolated worker %q unavailable or revoked", ErrNotApplied, params.WorkerID)
		}
		return map[string]any{
			"kind":           params.Kind,
			"workerId":       params.WorkerID,
			"isolated":       true,
			"allowedHosts":   params.AllowedHosts,
			"maxOutputBytes": params.MaxOutputBytes,
			"status":         "delegated_to_isolated_worker",
		}, nil
	}

	// Execute strictly bounded, cancelable request against owned fixture/app (never raw host exec).
	client := interopHTTPClient(params.Timeout, params.AllowedHosts)
	req, err := http.NewRequestWithContext(runCtx, params.Method, params.FixtureURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		if runCtx.Err() != nil {
			return nil, fmt.Errorf("%w: sandbox execution canceled or timed out", runCtx.Err())
		}
		return nil, fmt.Errorf("%w: sandbox fixture request failed: %s", ErrNotApplied, observer.RedactString(err.Error()))
	}
	defer resp.Body.Close()
	raw, rErr := io.ReadAll(io.LimitReader(resp.Body, int64(params.MaxOutputBytes)+1))
	if rErr != nil {
		if runCtx.Err() != nil {
			return nil, fmt.Errorf("%w: sandbox execution canceled while reading output", runCtx.Err())
		}
		return nil, fmt.Errorf("%w: sandbox output read error", ErrNotApplied)
	}
	truncated := false
	if len(raw) > params.MaxOutputBytes {
		raw = raw[:params.MaxOutputBytes]
		truncated = true
	}
	output := observer.RedactString(string(raw))
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "sandbox", params.Kind, params.FixtureURL, "")
	return map[string]any{
		"kind":       params.Kind,
		"isolated":   true,
		"fixtureUrl": params.FixtureURL,
		"httpStatus": resp.StatusCode,
		"truncated":  truncated,
		"output":     output,
	}, nil
}
