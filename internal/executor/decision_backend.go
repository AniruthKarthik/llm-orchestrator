package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	defaultDecisionBackendTimeout = 10 * time.Second
	defaultDecisionBackendName    = "http-classifier"
)

var (
	piiEmailPattern = regexp.MustCompile(`(?i)\b[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}\b`)
	piiSSNPattern   = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	piiCardPattern  = regexp.MustCompile(`\b(?:\d[ -]*?){13,16}\b`)
)

// DecisionBackendRequest is sent to pluggable non-generative decision classifiers.
type DecisionBackendRequest struct {
	Spec    core.DecisionSpec `json:"spec"`
	Payload map[string]any    `json:"payload"`
	Model   string            `json:"model,omitempty"`
}

// DecisionBackendResponse represents a classifier verdict before policy checks.
type DecisionBackendResponse struct {
	Decision   any     `json:"decision,omitempty"`
	Confidence float64 `json:"confidence"`
	Abstain    bool    `json:"abstain,omitempty"`
	Rationale  string  `json:"rationale,omitempty"`
	Model      string  `json:"model,omitempty"`
	Provider   string  `json:"provider,omitempty"`
	Version    string  `json:"version,omitempty"`
}

// DecisionBackend defines a pluggable non-generative binary/enum classifier.
type DecisionBackend interface {
	Name() string
	IsLocal() bool
	Classify(ctx context.Context, req DecisionBackendRequest) (DecisionBackendResponse, error)
}

type decisionFallbackCapable interface {
	AllowsLLMFallback() bool
}

// HTTPDecisionBackendConfig configures an external or local HTTP JSON classifier.
type HTTPDecisionBackendConfig struct {
	Name          string
	Endpoint      string
	AllowedHosts  []string
	Timeout       time.Duration
	CredentialID  string
	Model         string
	LocalOnly     bool
	FallbackToLLM bool
	Headers       map[string]string
	Resolver      ModelSecretResolver
}

// HTTPDecisionBackend calls an external or loopback HTTP classifier endpoint with
// SSRF allowlists, local_only enforcement, vault credential resolution, and PII/secret redaction.
type HTTPDecisionBackend struct {
	cfg      HTTPDecisionBackendConfig
	endpoint *url.URL
	hosts    []string
	client   *http.Client
	isLocal  bool
}

// ValidateClassifierEndpoint enforces HTTPS (except loopback/local_only private hosts),
// rejects embedded credentials/fragments, and checks the SSRF host allowlist.
func ValidateClassifierEndpoint(raw string, allowedHosts []string, localOnly bool) (*url.URL, []string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return nil, nil, fmt.Errorf("%w: invalid decision classifier endpoint URL", store.ErrInvalid)
	}
	host := u.Hostname()
	isLocal := store.IsLocalHost(host)
	if localOnly && !isLocal {
		return nil, nil, fmt.Errorf("%w: local_only decision backend host %q is not loopback or private", ErrPrivacyViolation, host)
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLocal) {
		return nil, nil, fmt.Errorf("%w: non-local decision classifier endpoints must use HTTPS", ErrNotApplied)
	}
	hosts := make([]string, 0, len(allowedHosts))
	for _, h := range allowedHosts {
		trimmed := strings.ToLower(strings.TrimSpace(h))
		if trimmed != "" {
			hosts = append(hosts, trimmed)
		}
	}
	if len(hosts) == 0 {
		hosts = []string{strings.ToLower(u.Host)}
	}
	if !hostAllowed(u, hosts) {
		return nil, nil, fmt.Errorf("%w: decision classifier host %q is not in allowlist", ErrNotApplied, u.Host)
	}
	return u, hosts, nil
}

// NewHTTPDecisionBackend validates configuration and constructs a hardened HTTP classifier backend.
func NewHTTPDecisionBackend(cfg HTTPDecisionBackendConfig) (*HTTPDecisionBackend, error) {
	if strings.TrimSpace(cfg.Name) == "" {
		cfg.Name = defaultDecisionBackendName
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultDecisionBackendTimeout
	}
	u, hosts, err := ValidateClassifierEndpoint(cfg.Endpoint, cfg.AllowedHosts, cfg.LocalOnly)
	if err != nil {
		return nil, err
	}
	credentialed := strings.TrimSpace(cfg.CredentialID) != ""
	client := interopCredentialHTTPClient(cfg.Timeout, hosts, credentialed)
	return &HTTPDecisionBackend{
		cfg:      cfg,
		endpoint: u,
		hosts:    hosts,
		client:   client,
		isLocal:  store.IsLocalHost(u.Hostname()),
	}, nil
}

func (b *HTTPDecisionBackend) Name() string            { return b.cfg.Name }
func (b *HTTPDecisionBackend) IsLocal() bool           { return b.isLocal }
func (b *HTTPDecisionBackend) AllowsLLMFallback() bool { return b.cfg.FallbackToLLM }

// SetSecretResolver attaches a vault resolver used to fetch CredentialID at request time.
func (b *HTTPDecisionBackend) SetSecretResolver(r ModelSecretResolver) {
	b.cfg.Resolver = r
}

func redactPIIString(s string) string {
	out := observer.RedactString(s)
	out = piiEmailPattern.ReplaceAllString(out, "[REDACTED_EMAIL]")
	out = piiSSNPattern.ReplaceAllString(out, "[REDACTED_SSN]")
	out = piiCardPattern.ReplaceAllString(out, "[REDACTED_CARD]")
	return out
}

func redactDecisionValue(v any) any {
	switch x := v.(type) {
	case string:
		return redactPIIString(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = redactDecisionValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = redactDecisionValue(val)
		}
		return out
	default:
		return v
	}
}

func redactDecisionPayload(payload map[string]any, localOnly bool) map[string]any {
	filtered := make(map[string]any, len(payload))
	for k, v := range payload {
		if k == "decision" || k == "reviewers" || k == "fixture" {
			continue
		}
		filtered[k] = v
	}
	if localOnly {
		return filtered
	}
	redacted := observer.RedactPayload(filtered)
	for k, v := range redacted {
		redacted[k] = redactDecisionValue(v)
	}
	return redacted
}

func redactClassifierError(raw, secret string) string {
	out := observer.RedactString(raw)
	if secret != "" {
		out = strings.ReplaceAll(out, secret, "[REDACTED]")
	}
	return out
}

func (b *HTTPDecisionBackend) Classify(ctx context.Context, req DecisionBackendRequest) (DecisionBackendResponse, error) {
	return b.classifyWithResolver(ctx, req, b.cfg.Resolver)
}

func (b *HTTPDecisionBackend) classifyWithResolver(ctx context.Context, req DecisionBackendRequest, fallbackResolver ModelSecretResolver) (DecisionBackendResponse, error) {
	if _, _, err := ValidateClassifierEndpoint(b.endpoint.String(), b.hosts, b.cfg.LocalOnly); err != nil {
		return DecisionBackendResponse{}, err
	}
	model := req.Model
	if model == "" {
		model = b.cfg.Model
	}
	wireReq := DecisionBackendRequest{
		Spec:    req.Spec,
		Payload: redactDecisionPayload(req.Payload, b.isLocal),
		Model:   model,
	}
	bodyBytes, err := json.Marshal(wireReq)
	if err != nil {
		return DecisionBackendResponse{}, err
	}

	var secret string
	if credID := strings.TrimSpace(b.cfg.CredentialID); credID != "" {
		resolver := b.cfg.Resolver
		if resolver == nil {
			resolver = fallbackResolver
		}
		if resolver == nil {
			return DecisionBackendResponse{}, fmt.Errorf("credential vault is disabled for decision backend %q", b.cfg.Name)
		}
		resolved, rErr := resolver.ResolveModelSecret(ctx, credID, "decision:"+b.cfg.Name, b.cfg.Name)
		if rErr != nil {
			return DecisionBackendResponse{}, fmt.Errorf("resolve decision backend credential %q: %w", credID, rErr)
		}
		secret = resolved
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, b.endpoint.String(), bytes.NewReader(bodyBytes))
	if err != nil {
		return DecisionBackendResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	for k, v := range b.cfg.Headers {
		if strings.EqualFold(k, "Authorization") || strings.EqualFold(k, "Host") {
			continue
		}
		httpReq.Header.Set(k, v)
	}
	if secret != "" {
		httpReq.Header.Set("Authorization", "Bearer "+secret)
	}

	resp, err := b.client.Do(httpReq)
	if err != nil {
		return DecisionBackendResponse{}, fmt.Errorf("decision backend request failed: %s", redactClassifierError(err.Error(), secret))
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, maxInteropRespBytes+1))
	if err != nil {
		return DecisionBackendResponse{}, fmt.Errorf("read decision backend response: %s", redactClassifierError(err.Error(), secret))
	}
	if len(rawBody) > maxInteropRespBytes {
		return DecisionBackendResponse{}, fmt.Errorf("decision backend response exceeds %d bytes", maxInteropRespBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(rawBody))
		if len(msg) > 256 {
			msg = msg[:256]
		}
		return DecisionBackendResponse{}, fmt.Errorf("decision backend returned HTTP %d: %s", resp.StatusCode, redactClassifierError(msg, secret))
	}
	var out DecisionBackendResponse
	if err := json.Unmarshal(rawBody, &out); err != nil {
		return DecisionBackendResponse{}, fmt.Errorf("invalid decision backend JSON: %w", err)
	}
	if out.Provider == "" {
		out.Provider = b.cfg.Name
	}
	if out.Model == "" {
		out.Model = model
	}
	out.Rationale = redactClassifierError(out.Rationale, secret)
	return out, nil
}

func validateBackendResponse(resp DecisionBackendResponse, spec core.DecisionSpec) (parsedDecision, error) {
	if math.IsNaN(resp.Confidence) || math.IsInf(resp.Confidence, 0) || resp.Confidence < 0 || resp.Confidence > 1 {
		return parsedDecision{}, fmt.Errorf("invalid decision confidence")
	}
	parsed := parsedDecision{
		confidence: resp.Confidence,
		abstain:    resp.Abstain,
		rationale:  resp.Rationale,
	}
	if parsed.abstain {
		return parsed, nil
	}
	if resp.Decision == nil {
		return parsedDecision{}, fmt.Errorf("missing decision field")
	}
	if spec.Kind == "bool" {
		b, ok := resp.Decision.(bool)
		if !ok {
			return parsedDecision{}, fmt.Errorf("bool decision expected boolean value")
		}
		parsed.decision = b
		return parsed, nil
	}
	label, ok := resp.Decision.(string)
	if !ok {
		return parsedDecision{}, fmt.Errorf("enum decision expected string label")
	}
	if spec.AllowAbstain && strings.EqualFold(label, "ABSTAIN") {
		parsed.abstain = true
		return parsed, nil
	}
	for _, allowed := range spec.Labels {
		if label == allowed {
			parsed.decision = label
			return parsed, nil
		}
	}
	return parsedDecision{}, fmt.Errorf("label %q is not in closed set", label)
}

// SetDecisionBackend installs the default pluggable non-generative classifier backend.
func (e *Executor) SetDecisionBackend(backend DecisionBackend) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if hb, ok := backend.(*HTTPDecisionBackend); ok && hb != nil && hb.cfg.Resolver == nil && e.modelSecretResolver != nil {
		hb.SetSecretResolver(e.modelSecretResolver)
	}
	e.decisionBackendDefault = backend
	if backend != nil {
		if e.decisionBackends == nil {
			e.decisionBackends = make(map[string]DecisionBackend)
		}
		e.decisionBackends[backend.Name()] = backend
	}
}

// RegisterDecisionBackend registers a named pluggable classifier backend.
func (e *Executor) RegisterDecisionBackend(name string, backend DecisionBackend) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if backend == nil || strings.TrimSpace(name) == "" {
		return
	}
	if hb, ok := backend.(*HTTPDecisionBackend); ok && hb.cfg.Resolver == nil && e.modelSecretResolver != nil {
		hb.SetSecretResolver(e.modelSecretResolver)
	}
	if e.decisionBackends == nil {
		e.decisionBackends = make(map[string]DecisionBackend)
	}
	e.decisionBackends[name] = backend
}

func (e *Executor) lookupDecisionBackend(name string) DecisionBackend {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if name == "" || name == "classifier" {
		return e.decisionBackendDefault
	}
	if e.decisionBackends == nil {
		return nil
	}
	return e.decisionBackends[name]
}

func isDecisionPrivacyError(err error) bool {
	return errors.Is(err, ErrPrivacyViolation) || errors.Is(err, ErrNotApplied)
}
