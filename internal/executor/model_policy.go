package executor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/elevenlabs"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/openai"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const modelOutageCooldown = 30 * time.Second

var (
	ErrMissingCapability = fmt.Errorf("%w: no model connection satisfies required capabilities", store.ErrNotFound)
	ErrPrivacyViolation  = fmt.Errorf("%w: privacy policy blocks available model connections", store.ErrInvalid)
	ErrRateLimited       = fmt.Errorf("model connection rate limit exceeded")
	ErrProviderOutage    = fmt.Errorf("all eligible model connections are unavailable")
)

// ModelSecretResolver fetches workspace-scoped generation secrets from the vault.
type ModelSecretResolver interface {
	ResolveModelSecret(ctx context.Context, id, agentID, provider string) (string, error)
}

type RouteRejection struct {
	ConnectionID string `json:"connectionId"`
	Reason       string `json:"reason"`
}

type RouteDecision struct {
	Selected string                  `json:"selected"`
	Chain    []store.ModelConnection `json:"chain"`
	Rejected []RouteRejection        `json:"rejected,omitempty"`
}

type limiterEntry struct {
	limiter *TokenBucketLimiter
	rps     float64
	burst   int
}

type healthEntry struct {
	failures      int
	cooldownUntil time.Time
}

// ModelPool routes tasks across workspace-scoped ModelConnections with per-connection
// rate limiting, outage cooldowns, privacy ceilings, and explicit fallback chains.
type ModelPool struct {
	store             store.ModelConnectionStore
	mu                sync.Mutex
	limiters          map[string]limiterEntry
	health            map[string]healthEntry
	telemetry         map[string]*modelAttemptHistory
	telemetrySequence uint64
	nowFn             func() time.Time
}

func NewModelPool(s store.ModelConnectionStore) *ModelPool {
	return &ModelPool{
		store:     s,
		limiters:  make(map[string]limiterEntry),
		health:    make(map[string]healthEntry),
		telemetry: make(map[string]*modelAttemptHistory),
		nowFn:     time.Now,
	}
}

func (p *ModelPool) now() time.Time {
	if p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now()
}

func (p *ModelPool) isHealthy(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	h, ok := p.health[id]
	if !ok {
		return true
	}
	if !h.cooldownUntil.IsZero() && p.now().Before(h.cooldownUntil) {
		return false
	}
	return true
}

// RecordOutcome updates connection health after a generation attempt.
func (p *ModelPool) RecordOutcome(connID string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err == nil {
		delete(p.health, connID)
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, ErrOutcomeUncertain) || errors.Is(err, core.ErrToolApprovalBlocked) {
		return
	}
	if providers.CanRetry(err) || providers.CanFallback(err) {
		h := p.health[connID]
		h.failures++
		if !errors.Is(err, ErrRateLimited) {
			h.cooldownUntil = p.now().Add(modelOutageCooldown)
		}
		p.health[connID] = h
	}
}

// ResetHealth clears any cooldown state for a connection (e.g. after successful verification).
func (p *ModelPool) ResetHealth(connID string) {
	p.mu.Lock()
	delete(p.health, connID)
	p.mu.Unlock()
}

// Acquire checks the connection's token bucket limiter if configured.
func (p *ModelPool) Acquire(conn store.ModelConnection) bool {
	if conn.RateLimitRPS <= 0 {
		return true
	}
	burst := max(1, conn.RateLimitBurst)
	p.mu.Lock()
	entry, ok := p.limiters[conn.ID]
	if !ok || entry.rps != conn.RateLimitRPS || entry.burst != burst {
		entry = limiterEntry{
			limiter: NewTokenBucketLimiter(conn.RateLimitRPS, float64(burst)),
			rps:     conn.RateLimitRPS,
			burst:   burst,
		}
		p.limiters[conn.ID] = entry
	}
	p.mu.Unlock()
	return entry.limiter.Allow()
}

func policyRequestsSpeechSynthesis(policy *core.ModelRoutingPolicy) bool {
	if policy == nil {
		return false
	}
	for _, reqCap := range policy.RequiredCapabilities {
		if strings.EqualFold(strings.TrimSpace(reqCap), "speech_synthesis") {
			return true
		}
	}
	return false
}

func (p *ModelPool) checkEligibility(c store.ModelConnection, policy *core.ModelRoutingPolicy, requiredPrivacy int) string {
	if !c.Enabled {
		return "connection disabled"
	}
	switch c.EntitlementStatus {
	case store.EntitlementDenied:
		return "account entitlement denied"
	case store.EntitlementUnsupported:
		return "unsupported account type"
	}
	if store.PrivacyRank(c.Privacy) < requiredPrivacy {
		return fmt.Sprintf("privacy tier %q below required ceiling", c.Privacy)
	}
	if c.Provider == elevenlabs.Name && !policyRequestsSpeechSynthesis(policy) {
		return `missing capability "speech_synthesis"`
	}
	if policy != nil {
		for _, reqCap := range policy.RequiredCapabilities {
			if !c.Capabilities.Has(reqCap) {
				return fmt.Sprintf("missing capability %q", reqCap)
			}
		}
		if policy.MaxLatencyMs > 0 && c.MaxLatencyMs > policy.MaxLatencyMs {
			return fmt.Sprintf("latency %dms exceeds policy max %dms", c.MaxLatencyMs, policy.MaxLatencyMs)
		}
		if policy.MaxCostPer1kUSD > 0 && c.CostPer1kUSD > policy.MaxCostPer1kUSD {
			return fmt.Sprintf("cost %.6f exceeds policy max %.6f", c.CostPer1kUSD, policy.MaxCostPer1kUSD)
		}
	}
	if !p.isHealthy(c.ID) {
		return "connection in outage cooldown"
	}
	return ""
}

// Route evaluates workspace model connections against policy and returns the ordered fallback chain.
func (p *ModelPool) Route(ctx context.Context, policy *core.ModelRoutingPolicy) (RouteDecision, error) {
	return p.routeForModel(ctx, policy, "")
}

func (p *ModelPool) routeForModel(ctx context.Context, policy *core.ModelRoutingPolicy, model string) (RouteDecision, error) {
	return p.routeForProviderModel(ctx, policy, "", model)
}

func (p *ModelPool) routeForProviderModel(ctx context.Context, policy *core.ModelRoutingPolicy, provider, model string) (RouteDecision, error) {
	if err := policy.Validate(); err != nil {
		return RouteDecision{}, fmt.Errorf("%w: %v", store.ErrInvalid, err)
	}
	conns, err := p.store.ListModelConnections(ctx)
	if err != nil {
		return RouteDecision{}, err
	}
	if len(conns) == 0 {
		return RouteDecision{}, fmt.Errorf("%w: no model connections configured", store.ErrNotFound)
	}
	byID := make(map[string]store.ModelConnection, len(conns))
	for _, c := range conns {
		byID[c.ID] = c
	}

	requiredPrivacy := store.PrivacyRank(store.PrivacyStandard)
	if policy != nil && policy.Privacy != "" {
		requiredPrivacy = store.PrivacyRank(policy.Privacy)
	}
	// If an explicit local_only connection is requested, lock the ceiling to local_only.
	if policy != nil && policy.ConnectionID != "" {
		if explicit, ok := byID[policy.ConnectionID]; ok && explicit.Privacy == store.PrivacyLocalOnly {
			requiredPrivacy = max(requiredPrivacy, store.PrivacyRank(store.PrivacyLocalOnly))
		}
	}

	var decision RouteDecision
	var eligible []store.ModelConnection
	var sawPrivacyBlock, sawCapMiss, sawOutage bool
	checkEligibility := func(conn store.ModelConnection, privacy int) string {
		if provider != "" && conn.Provider != provider {
			return "different provider"
		}
		if model != "" && len(conn.Models) > 0 && !slices.Contains(conn.Models, model) {
			return fmt.Sprintf("missing model %q", model)
		}
		return p.checkEligibility(conn, policy, privacy)
	}

	hasAllCaps := func(c store.ModelConnection) bool {
		if policy == nil {
			return true
		}
		for _, reqCap := range policy.RequiredCapabilities {
			if !c.Capabilities.Has(reqCap) {
				return false
			}
		}
		return true
	}

	if policy != nil && policy.ConnectionID != "" {
		c, ok := byID[policy.ConnectionID]
		if !ok {
			return RouteDecision{}, fmt.Errorf("%w: model connection %q", store.ErrNotFound, policy.ConnectionID)
		}
		if reason := checkEligibility(c, requiredPrivacy); reason != "" {
			decision.Rejected = append(decision.Rejected, RouteRejection{ConnectionID: c.ID, Reason: reason})
			switch {
			case reason == "connection in outage cooldown":
				sawOutage = true
			case len(reason) >= 7 && reason[:7] == "privacy" && hasAllCaps(c):
				sawPrivacyBlock = true
			case len(reason) >= 7 && reason[:7] == "missing":
				sawCapMiss = true
			}
			// Even when explicit primary is in outage, allow checking its permitted fallbacks.
			if policy.AllowFallback && sawOutage {
				for _, fbID := range c.AllowedFallbacks {
					fb, exists := byID[fbID]
					if !exists {
						continue
					}
					if fbReason := checkEligibility(fb, requiredPrivacy); fbReason != "" {
						decision.Rejected = append(decision.Rejected, RouteRejection{ConnectionID: fb.ID, Reason: fbReason})
						continue
					}
					eligible = append(eligible, fb)
				}
			}
		} else {
			eligible = append(eligible, c)
		}
	} else {
		for _, c := range conns {
			if reason := checkEligibility(c, requiredPrivacy); reason != "" {
				decision.Rejected = append(decision.Rejected, RouteRejection{ConnectionID: c.ID, Reason: reason})
				switch {
				case reason == "connection in outage cooldown":
					sawOutage = true
				case len(reason) >= 7 && reason[:7] == "privacy" && hasAllCaps(c):
					sawPrivacyBlock = true
				case len(reason) >= 7 && reason[:7] == "missing":
					sawCapMiss = true
				}
				continue
			}
			eligible = append(eligible, c)
		}
		prefer := ""
		if policy != nil {
			prefer = policy.Prefer
		}
		sort.Slice(eligible, func(i, j int) bool {
			a, b := eligible[i], eligible[j]
			switch prefer {
			case "cost":
				if a.CostPer1kUSD != b.CostPer1kUSD {
					return a.CostPer1kUSD < b.CostPer1kUSD
				}
			case "latency":
				la, lb := a.MaxLatencyMs, b.MaxLatencyMs
				if la == 0 {
					la = 1 << 30
				}
				if lb == 0 {
					lb = 1 << 30
				}
				if la != lb {
					return la < lb
				}
			case "privacy":
				if store.PrivacyRank(a.Privacy) != store.PrivacyRank(b.Privacy) {
					return store.PrivacyRank(a.Privacy) > store.PrivacyRank(b.Privacy)
				}
			}
			return a.ID < b.ID
		})
	}

	if len(eligible) == 0 {
		switch {
		case sawOutage:
			return decision, ErrProviderOutage
		case sawPrivacyBlock:
			return decision, ErrPrivacyViolation
		case sawCapMiss:
			return decision, ErrMissingCapability
		default:
			return decision, fmt.Errorf("%w: no eligible model connections", store.ErrNotFound)
		}
	}

	primary := eligible[0]
	// Never downgrade a local_only primary to a cloud fallback.
	chainCeiling := requiredPrivacy
	if primary.Privacy == store.PrivacyLocalOnly {
		chainCeiling = store.PrivacyRank(store.PrivacyLocalOnly)
	}
	seen := map[string]bool{primary.ID: true}
	decision.Chain = append(decision.Chain, primary)
	decision.Selected = primary.ID

	if policy != nil && policy.AllowFallback {
		for _, fbID := range primary.AllowedFallbacks {
			if seen[fbID] {
				continue
			}
			fb, ok := byID[fbID]
			if !ok {
				decision.Rejected = append(decision.Rejected, RouteRejection{ConnectionID: fbID, Reason: "fallback connection not found"})
				continue
			}
			if reason := checkEligibility(fb, chainCeiling); reason != "" {
				if store.PrivacyRank(fb.Privacy) < chainCeiling {
					reason = "privacy downgrade blocked"
				}
				decision.Rejected = append(decision.Rejected, RouteRejection{ConnectionID: fb.ID, Reason: reason})
				continue
			}
			seen[fb.ID] = true
			decision.Chain = append(decision.Chain, fb)
		}
	}

	return decision, nil
}

// ResolveProvider constructs a provider adapter scoped to one ModelConnection and agent.
func (p *ModelPool) ResolveProvider(ctx context.Context, conn store.ModelConnection, agentID string, resolver ModelSecretResolver) (providers.Provider, error) {
	var secret string
	if conn.CredentialID != "" {
		if resolver == nil {
			return nil, fmt.Errorf("credential vault is disabled for connection %s", conn.ID)
		}
		var err error
		secret, err = resolver.ResolveModelSecret(ctx, conn.CredentialID, agentID, conn.Provider)
		if err != nil {
			return nil, err
		}
	}
	caps := providers.Capabilities{
		SupportsTools:              conn.Capabilities.Tools,
		SupportsVision:             conn.Capabilities.Vision,
		SupportsStreaming:          conn.Capabilities.Streaming,
		SupportsImageGeneration:    conn.Capabilities.ImageGeneration,
		SupportsAudioTranscription: conn.Capabilities.AudioTranscription,
		SupportsSpeechSynthesis:    conn.Capabilities.SpeechSynthesis,
	}
	if conn.Provider == elevenlabs.Name {
		if secret == "" {
			return nil, fmt.Errorf("elevenlabs connection %s requires a scoped vault credential", conn.ID)
		}
		prov, err := elevenlabs.NewProvider(secret, conn.Endpoint)
		if err != nil {
			return nil, err
		}
		return secrets.WrapRedacted(prov, secret), nil
	}
	if conn.Provider == "local" || conn.Endpoint != "" {
		localOnly := conn.Provider == "local" || conn.Privacy == store.PrivacyLocalOnly
		prov := openai.NewCompatibleProvider(conn.Provider, conn.Endpoint, secret, caps, localOnly)
		return secrets.WrapRedacted(prov, secret), nil
	}
	if secret != "" {
		prov, err := secrets.Adapter(conn.Provider, secret)
		if err != nil {
			return nil, err
		}
		return secrets.WrapRedacted(prov, secret), nil
	}
	return providers.Get(conn.Provider)
}

// VerifyEntitlement probes a connection's /models endpoint and persists entitlement status.
func (p *ModelPool) VerifyEntitlement(ctx context.Context, id, agentID string, resolver ModelSecretResolver) (store.ModelConnection, error) {
	conn, err := p.store.GetModelConnection(ctx, id)
	if err != nil {
		return store.ModelConnection{}, err
	}
	if conn.AccountType != store.AccountAPIKey && conn.AccountType != store.AccountEnterpriseSSO && conn.AccountType != store.AccountLocal {
		_ = p.store.UpdateModelEntitlement(ctx, id, store.EntitlementUnsupported, "unsupported account type", nil)
		conn.EntitlementStatus = store.EntitlementUnsupported
		return conn, store.ErrUnsupportedModel
	}
	probeAgent := agentID
	if probeAgent == "" {
		probeAgent = "entitlement-check"
	}
	prov, err := p.ResolveProvider(ctx, conn, probeAgent, resolver)
	if err != nil {
		msg := observer.RedactString(err.Error())
		_ = p.store.UpdateModelEntitlement(ctx, id, store.EntitlementDenied, msg, nil)
		return conn, err
	}
	models, err := prov.ListModels(ctx)
	if err != nil {
		msg := observer.RedactString(err.Error())
		status := store.EntitlementUnavailable
		var respErr *providers.ResponseError
		if errors.As(err, &respErr) && (respErr.Status == http.StatusUnauthorized || respErr.Status == http.StatusForbidden) {
			status = store.EntitlementDenied
		}
		_ = p.store.UpdateModelEntitlement(ctx, id, status, msg, nil)
		conn.EntitlementStatus, conn.EntitlementMessage = status, msg
		return conn, err
	}
	persistedModels := models
	if conn.Provider == elevenlabs.Name && len(conn.Models) > 0 {
		for _, configured := range conn.Models {
			if !slices.Contains(models, configured) {
				msg := fmt.Sprintf("configured model %q is not enabled for speech synthesis", configured)
				_ = p.store.UpdateModelEntitlement(ctx, id, store.EntitlementDenied, msg, nil)
				conn.EntitlementStatus, conn.EntitlementMessage = store.EntitlementDenied, msg
				return conn, errors.New(msg)
			}
		}
		persistedModels = nil
	}
	p.ResetHealth(id)
	msg := fmt.Sprintf("verified (%d models)", len(models))
	if err := p.store.UpdateModelEntitlement(ctx, id, store.EntitlementVerified, msg, persistedModels); err != nil {
		return store.ModelConnection{}, err
	}
	return p.store.GetModelConnection(ctx, id)
}

type staticProviderResolver struct {
	provider providers.Provider
}

func (r staticProviderResolver) Provider(context.Context, string, string, string) (providers.Provider, error) {
	return r.provider, nil
}

func (e *Executor) executeRoutedAgent(
	ctx context.Context,
	execCtx *ExecutionContext,
	artifacts *core.ArtifactView,
	baseAgent *agents.Agent,
	task *core.Task,
	invoker governedToolInvoker,
) (map[string]any, error) {
	policy := task.Options.ModelPolicy
	if len(task.Options.Images) > 0 {
		if !slices.Contains(policy.RequiredCapabilities, "vision") {
			copy := *policy
			copy.RequiredCapabilities = append(slices.Clone(policy.RequiredCapabilities), "vision")
			policy = &copy
		}
	}
	decision, err := e.modelPool.routeForModel(ctx, policy, baseAgent.Model)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, conn := range decision.Chain {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !e.modelPool.Acquire(conn) {
			lastErr = fmt.Errorf("%w: connection %s", ErrRateLimited, conn.ID)
			e.modelPool.RecordOutcome(conn.ID, ErrRateLimited)
			continue
		}
		prov, err := e.modelPool.ResolveProvider(ctx, conn, baseAgent.ID, e.modelSecretResolver)
		if err != nil {
			lastErr = fmt.Errorf("connection %s: %w", conn.ID, err)
			if conn.Provider == "local" || conn.Privacy == store.PrivacyLocalOnly || !task.Options.ModelPolicy.AllowFallback {
				break
			}
			continue
		}
		cloned := baseAgent.Clone()
		cloned.Provider = conn.Provider
		if cloned.Model == "" && len(conn.Models) > 0 {
			cloned.Model = conn.Models[0]
		}
		localReg := agents.NewAgentRegistry()
		_ = localReg.Register(cloned)

		privacy := policy.Privacy
		if conn.Privacy == store.PrivacyLocalOnly {
			privacy = store.PrivacyLocalOnly
		}
		withRecall, err := e.withAutomaticRecall(ctx, execCtx, task, cloned.ID, privacy)
		if err != nil {
			return nil, err
		}
		taskCopy := withRecall.Snapshot()
		opts := taskCopy.Options.Clone()
		opts.Credential = conn.ID
		taskCopy.Options = opts

		ae := agents.NewAgentExecutor(localReg, nil, e.eventBus).
			WithArtifactView(artifacts).
			WithEventSink(e.publishEvent).
			WithProviderResolver(staticProviderResolver{provider: prov}).
			WithManagedProviders(false).
			WithGenerationObserver(func(latency time.Duration, err error) {
				e.modelPool.recordModelSample(conn.ID, latency, err)
			}).
			WithBudgetHook(executorBudgetHook{executor: e, actor: execCtx.requestedBy, goal: execCtx.goalBudget}).
			WithCorrelation(e.store.WorkspaceID(), execCtx.requestedBy).
			WithToolInvoker(invoker)

		out, err := ae.Execute(ctx, cloned.ID, taskCopy)
		e.modelPool.RecordOutcome(conn.ID, err)
		if err == nil {
			out["connection_id"] = conn.ID
			out["privacy"] = conn.Privacy
			out["provider"] = conn.Provider
			return out, nil
		}
		lastErr = err
		if errors.Is(err, ErrOutcomeUncertain) || errors.Is(err, core.ErrToolApprovalBlocked) || !providers.CanFallback(err) {
			break
		}
	}
	return nil, fmt.Errorf("routed model policy failed: %w", lastErr)
}
