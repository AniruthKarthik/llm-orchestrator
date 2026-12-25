package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	DecisionOutcomeDecided   = "DECIDED"
	DecisionOutcomeAbstain   = "ABSTAIN"
	DecisionOutcomeReview    = "REVIEW"
	DecisionOutcomeInvalid   = "INVALID"
	DecisionOutcomeDisagreed = "DISAGREED"

	maxDecisionFixtureItems = 200
)

type DecisionVote struct {
	Reviewer     string  `json:"reviewer"`
	Provider     string  `json:"provider,omitempty"`
	Model        string  `json:"model,omitempty"`
	Version      string  `json:"version,omitempty"`
	ConnectionID string  `json:"connectionId,omitempty"`
	Outcome      string  `json:"outcome"`
	Decision     any     `json:"decision,omitempty"`
	Confidence   float64 `json:"confidence,omitempty"`
	Rationale    string  `json:"rationale,omitempty"`
	Error        string  `json:"error,omitempty"`
}

type DecisionResult struct {
	Outcome      string         `json:"outcome"`
	Decision     any            `json:"decision"`
	Confidence   float64        `json:"confidence"`
	Abstained    bool           `json:"abstained"`
	NeedsReview  bool           `json:"needsReview"`
	Disagreed    bool           `json:"disagreed"`
	Consensus    bool           `json:"consensus"`
	Invalid      bool           `json:"invalid"`
	Provider     string         `json:"provider,omitempty"`
	Model        string         `json:"model,omitempty"`
	Version      string         `json:"version,omitempty"`
	ConnectionID string         `json:"connectionId,omitempty"`
	Rationale    string         `json:"rationale,omitempty"`
	Error        string         `json:"error,omitempty"`
	Votes        []DecisionVote `json:"votes,omitempty"`
}

type LabeledExample struct {
	ID       string         `json:"id"`
	Input    map[string]any `json:"input"`
	Expected any            `json:"expected"`
}

type FixtureItemResult struct {
	ID         string  `json:"id"`
	Expected   any     `json:"expected"`
	Predicted  any     `json:"predicted"`
	Outcome    string  `json:"outcome"`
	Match      bool    `json:"match"`
	Confidence float64 `json:"confidence,omitempty"`
	Error      string  `json:"error,omitempty"`
}

type EvaluationReport struct {
	Provider        string              `json:"provider,omitempty"`
	Model           string              `json:"model,omitempty"`
	Version         string              `json:"version,omitempty"`
	ConnectionID    string              `json:"connectionId,omitempty"`
	Total           int                 `json:"total"`
	Correct         int                 `json:"correct"`
	Incorrect       int                 `json:"incorrect"`
	Abstained       int                 `json:"abstained"`
	Invalid         int                 `json:"invalid"`
	NeedsReview     int                 `json:"needsReview"`
	Accuracy        float64             `json:"accuracy"`
	DecidedAccuracy float64             `json:"decidedAccuracy"`
	Results         []FixtureItemResult `json:"results"`
}

type decisionTarget struct {
	provider     providers.Provider
	providerName string
	model        string
	version      string
	connectionID string
	agentID      string
	systemPrompt string
}

type decisionWorker struct {
	executor *Executor
}

func (w decisionWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	spec, err := extractDecisionSpec(task)
	if err != nil {
		return nil, err
	}
	res, err := w.executor.ExecuteDecision(ctx, execCtx, task, spec, task.Input)
	out := resultToMap(res)
	if errors.Is(err, store.ErrBudgetExhausted) && len(res.Votes) == 1 {
		err = errors.Join(ErrNotApplied, err)
	}
	return out, err
}

type decisionEvalWorker struct {
	executor *Executor
}

func (w decisionEvalWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	spec, err := extractDecisionSpec(task)
	if err != nil {
		return nil, err
	}
	rawFixture, ok := task.Input["fixture"]
	if !ok {
		return nil, fmt.Errorf("%w: decision.evaluate requires input.fixture", store.ErrInvalid)
	}
	rawBytes, err := json.Marshal(rawFixture)
	if err != nil {
		return nil, err
	}
	var fixture []LabeledExample
	if err := json.Unmarshal(rawBytes, &fixture); err != nil {
		return nil, fmt.Errorf("%w: invalid fixture: %v", store.ErrInvalid, err)
	}
	report, err := w.executor.EvaluateDecisionFixture(ctx, execCtx, task, spec, fixture)
	if err != nil {
		return nil, err
	}
	rawReport, _ := json.Marshal(report)
	var out map[string]any
	_ = json.Unmarshal(rawReport, &out)
	return out, nil
}

func extractDecisionSpec(task *core.Task) (core.DecisionSpec, error) {
	if task.Options != nil && task.Options.Decision != nil {
		spec := *task.Options.Decision
		if err := spec.Validate(); err != nil {
			return core.DecisionSpec{}, fmt.Errorf("%w: %v", store.ErrInvalid, err)
		}
		return spec, nil
	}
	if raw, ok := task.Input["decision"]; ok {
		b, err := json.Marshal(raw)
		if err != nil {
			return core.DecisionSpec{}, err
		}
		var spec core.DecisionSpec
		if err := json.Unmarshal(b, &spec); err != nil {
			return core.DecisionSpec{}, fmt.Errorf("%w: invalid decision spec: %v", store.ErrInvalid, err)
		}
		if err := spec.Validate(); err != nil {
			return core.DecisionSpec{}, fmt.Errorf("%w: %v", store.ErrInvalid, err)
		}
		return spec, nil
	}
	return core.DecisionSpec{}, fmt.Errorf("%w: missing decision spec", store.ErrInvalid)
}

func resultToMap(r DecisionResult) map[string]any {
	raw, _ := json.Marshal(r)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	// Keep explicit null decision key so branch lookups never mistake missing for false/zero.
	if out != nil && r.Outcome != DecisionOutcomeDecided {
		out["decision"] = nil
	}
	return out
}

func buildDecisionPrompt(spec core.DecisionSpec, payload map[string]any) (string, string) {
	var sys strings.Builder
	sys.WriteString("You are a strict classifier. Respond with a single JSON object only and no extra prose.\n")
	if spec.Kind == "bool" {
		sys.WriteString(`Allowed schema: {"decision": true|false, "confidence": 0.0-1.0, "abstain": boolean, "rationale": "short reason"}`)
	} else {
		sys.WriteString(`Allowed labels: `)
		rawLabels, _ := json.Marshal(spec.Labels)
		sys.Write(rawLabels)
		sys.WriteString("\n")
		sys.WriteString(`Allowed schema: {"decision": "<one allowed label>", "confidence": 0.0-1.0, "abstain": boolean, "rationale": "short reason"}`)
	}
	if spec.AllowAbstain {
		sys.WriteString("\nIf uncertain or insufficient evidence, set \"abstain\": true and \"decision\": null.")
	}
	filtered := make(map[string]any, len(payload))
	for k, v := range payload {
		if k == "decision" || k == "reviewers" || k == "fixture" {
			continue
		}
		filtered[k] = v
	}
	rawIn, _ := json.Marshal(filtered)
	var user strings.Builder
	if spec.Question != "" {
		user.WriteString("Question: ")
		user.WriteString(spec.Question)
		user.WriteString("\n")
	}
	user.WriteString("Input JSON:\n")
	user.Write(rawIn)
	return sys.String(), user.String()
}

func stripJSONFence(s string) string {
	trimmed := strings.TrimSpace(s)
	if strings.HasPrefix(trimmed, "```") {
		lines := strings.Split(trimmed, "\n")
		if len(lines) >= 2 && strings.HasPrefix(strings.TrimSpace(lines[len(lines)-1]), "```") {
			trimmed = strings.TrimSpace(strings.Join(lines[1:len(lines)-1], "\n"))
		}
	}
	return trimmed
}

type parsedDecision struct {
	decision   any
	confidence float64
	abstain    bool
	rationale  string
}

func parseDecisionOutput(raw string, spec core.DecisionSpec) (parsedDecision, error) {
	cleaned := stripJSONFence(raw)
	if cleaned == "" || cleaned[0] != '{' {
		return parsedDecision{}, fmt.Errorf("decision output is not a JSON object")
	}
	var env map[string]json.RawMessage
	if err := json.Unmarshal([]byte(cleaned), &env); err != nil {
		return parsedDecision{}, fmt.Errorf("invalid decision JSON: %w", err)
	}
	var out parsedDecision
	if cRaw, ok := env["confidence"]; ok && string(cRaw) != "null" {
		if err := json.Unmarshal(cRaw, &out.confidence); err != nil || math.IsNaN(out.confidence) || math.IsInf(out.confidence, 0) || out.confidence < 0 || out.confidence > 1 {
			return parsedDecision{}, fmt.Errorf("invalid decision confidence")
		}
	} else {
		out.confidence = 1.0
	}
	if rRaw, ok := env["rationale"]; ok && string(rRaw) != "null" {
		_ = json.Unmarshal(rRaw, &out.rationale)
	}
	if aRaw, ok := env["abstain"]; ok && string(aRaw) != "null" {
		if err := json.Unmarshal(aRaw, &out.abstain); err != nil {
			return parsedDecision{}, fmt.Errorf("invalid abstain flag")
		}
	}
	if out.abstain {
		return out, nil
	}
	dRaw, ok := env["decision"]
	if !ok || len(dRaw) == 0 || string(dRaw) == "null" {
		return parsedDecision{}, fmt.Errorf("missing decision field")
	}
	if spec.Kind == "bool" {
		var b bool
		if err := json.Unmarshal(dRaw, &b); err != nil {
			return parsedDecision{}, fmt.Errorf("bool decision expected boolean value")
		}
		out.decision = b
		return out, nil
	}
	var label string
	if err := json.Unmarshal(dRaw, &label); err != nil {
		return parsedDecision{}, fmt.Errorf("enum decision expected string label")
	}
	if spec.AllowAbstain && strings.EqualFold(label, "ABSTAIN") {
		out.abstain = true
		return out, nil
	}
	for _, allowed := range spec.Labels {
		if label == allowed {
			out.decision = label
			return out, nil
		}
	}
	return parsedDecision{}, fmt.Errorf("label %q is not in closed set", label)
}

func decisionValuesEqual(a, b any) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(ja) == string(jb)
}

func (e *Executor) resolveDecisionTarget(ctx context.Context, execCtx *ExecutionContext, task *core.Task, override *core.DecisionReviewer) (decisionTarget, error) {
	// Reviewer override path.
	if override != nil {
		if override.ConnectionID != "" {
			policy := &core.ModelRoutingPolicy{ConnectionID: override.ConnectionID}
			if task.Options != nil && task.Options.ModelPolicy != nil && task.Options.ModelPolicy.Privacy != "" {
				policy.Privacy = task.Options.ModelPolicy.Privacy
			}
			decision, err := e.modelPool.Route(ctx, policy)
			if err != nil {
				return decisionTarget{}, err
			}
			conn := decision.Chain[0]
			if !e.modelPool.Acquire(conn) {
				return decisionTarget{}, fmt.Errorf("%w: connection %s", ErrRateLimited, conn.ID)
			}
			agentID := override.AgentID
			if agentID == "" {
				agentID = task.ID
			}
			prov, err := e.modelPool.ResolveProvider(ctx, conn, agentID, e.modelSecretResolver)
			if err != nil {
				return decisionTarget{}, err
			}
			model := override.Model
			if model == "" && len(conn.Models) > 0 {
				model = conn.Models[0]
			}
			return decisionTarget{
				provider: prov, providerName: conn.Provider, model: model,
				version: override.Version, connectionID: conn.ID, agentID: agentID,
			}, nil
		}
		requiredPrivacy := ""
		if task.Options != nil && task.Options.ModelPolicy != nil {
			requiredPrivacy = task.Options.ModelPolicy.Privacy
		}
		if override.AgentID != "" {
			target, err := e.resolveAgentDecisionTarget(ctx, execCtx, task, override.AgentID, override.Version)
			if err != nil {
				return decisionTarget{}, err
			}
			if requiredPrivacy == store.PrivacyLocalOnly && target.providerName != "local" {
				return decisionTarget{}, fmt.Errorf("%w: reviewer agent %q uses cloud provider %q under local_only policy", ErrPrivacyViolation, override.AgentID, target.providerName)
			}
			return target, nil
		}
		if override.Provider != "" && override.Model != "" {
			if requiredPrivacy == store.PrivacyLocalOnly && override.Provider != "local" {
				return decisionTarget{}, fmt.Errorf("%w: reviewer provider %q violates local_only policy", ErrPrivacyViolation, override.Provider)
			}
			if requiredPrivacy == store.PrivacyEnterpriseZeroRetention {
				return decisionTarget{}, fmt.Errorf("%w: reviewer under enterprise_zero_retention must reference an approved connectionId", ErrPrivacyViolation)
			}
			var prov providers.Provider
			var err error
			if e.managedProviders {
				return decisionTarget{}, fmt.Errorf("workspace requires a scoped credential or model connection for reviewer %s", override.Provider)
			}
			prov, err = providers.Get(override.Provider)
			if err != nil {
				return decisionTarget{}, err
			}
			return decisionTarget{
				provider: prov, providerName: override.Provider, model: override.Model,
				version: override.Version, agentID: task.ID,
			}, nil
		}
	}

	// Primary target resolution: ModelPolicy -> AgentID -> Provider/Model.
	if task.Options != nil && task.Options.ModelPolicy != nil {
		decision, err := e.modelPool.Route(ctx, task.Options.ModelPolicy)
		if err != nil {
			return decisionTarget{}, err
		}
		agentID := task.AgentID
		if agentID == "" {
			agentID = task.ID
		}
		var lastErr error
		for _, conn := range decision.Chain {
			if !e.modelPool.Acquire(conn) {
				lastErr = fmt.Errorf("%w: connection %s", ErrRateLimited, conn.ID)
				e.modelPool.RecordOutcome(conn.ID, ErrRateLimited)
				continue
			}
			prov, err := e.modelPool.ResolveProvider(ctx, conn, agentID, e.modelSecretResolver)
			if err != nil {
				lastErr = err
				if conn.Provider == "local" || conn.Privacy == store.PrivacyLocalOnly || !task.Options.ModelPolicy.AllowFallback {
					break
				}
				continue
			}
			model := task.Model
			if model == "" && len(conn.Models) > 0 {
				model = conn.Models[0]
			}
			return decisionTarget{
				provider: prov, providerName: conn.Provider, model: model,
				connectionID: conn.ID, agentID: agentID,
			}, nil
		}
		return decisionTarget{}, fmt.Errorf("no usable model connection: %w", lastErr)
	}
	if task.AgentID != "" {
		return e.resolveAgentDecisionTarget(ctx, execCtx, task, task.AgentID, "")
	}
	if task.Provider != "" {
		var prov providers.Provider
		var err error
		if task.Options != nil && task.Options.Credential != "" {
			if e.providerResolver == nil {
				return decisionTarget{}, fmt.Errorf("credential vault is disabled")
			}
			prov, err = e.providerResolver.Provider(ctx, task.Options.Credential, task.ID, task.Provider)
		} else if e.managedProviders {
			return decisionTarget{}, fmt.Errorf("workspace requires a scoped provider credential")
		} else {
			prov, err = providers.Get(task.Provider)
		}
		if err != nil {
			return decisionTarget{}, err
		}
		return decisionTarget{
			provider: prov, providerName: task.Provider, model: task.Model, agentID: task.ID,
		}, nil
	}
	return decisionTarget{}, fmt.Errorf("%w: decision task requires modelPolicy, agentId, or provider+model", store.ErrInvalid)
}

func (e *Executor) resolveAgentDecisionTarget(ctx context.Context, execCtx *ExecutionContext, task *core.Task, agentID, fallbackVersion string) (decisionTarget, error) {
	var ag *agents.Agent
	if execCtx != nil {
		if sel, ok := execCtx.configuredAgents[agentID]; ok && sel.registry != nil {
			ag, _ = sel.registry.Get(agentID)
		}
	}
	if ag == nil {
		rec, err := e.store.GetAgent(ctx, agentID)
		if err != nil {
			return decisionTarget{}, err
		}
		ag = store.RecordToAgent(rec)
	}
	version := fallbackVersion
	if version == "" {
		if v, ok := ag.Config["version"]; ok {
			version = fmt.Sprint(v)
		}
	}
	var prov providers.Provider
	var err error
	credID := ""
	if task.Options != nil && task.Options.Credential != "" {
		credID = task.Options.Credential
	} else if scope, ok := ag.Config["credentialScope"].(string); ok && scope != "" {
		credID = scope
	}
	if credID != "" {
		if e.providerResolver == nil {
			return decisionTarget{}, fmt.Errorf("credential vault is disabled")
		}
		prov, err = e.providerResolver.Provider(ctx, credID, ag.ID, ag.Provider)
	} else if e.managedProviders {
		return decisionTarget{}, fmt.Errorf("workspace requires a scoped provider credential for agent %s", ag.ID)
	} else {
		prov, err = providers.Get(ag.Provider)
	}
	if err != nil {
		return decisionTarget{}, err
	}
	model := ag.Model
	if model == "" {
		model = task.Model
	}
	return decisionTarget{
		provider: prov, providerName: ag.Provider, model: model,
		version: version, agentID: ag.ID, systemPrompt: ag.SystemPrompt,
	}, nil
}

func (e *Executor) runSingleDecision(ctx context.Context, task *core.Task, actor string, target decisionTarget, spec core.DecisionSpec, payload map[string]any, reviewerLabel string) (DecisionVote, error) {
	sysPrompt, userPrompt := buildDecisionPrompt(spec, payload)
	if target.systemPrompt != "" {
		sysPrompt = target.systemPrompt + "\n\n" + sysPrompt
	}
	req := providers.GenerateRequest{
		Model: target.model,
		Messages: []providers.Message{
			{Role: "system", Content: sysPrompt},
			{Role: "user", Content: userPrompt},
		},
		Temperature: 0,
		MaxTokens:   512,
	}
	vote := DecisionVote{
		Reviewer:     reviewerLabel,
		Provider:     target.providerName,
		Model:        target.model,
		Version:      target.version,
		ConnectionID: target.connectionID,
	}
	hook := executorBudgetHook{executor: e, actor: actor}
	rate, priced := e.textModelRate(target.providerName, target.model)
	reservation, err := hook.reserveText(ctx, task, target.providerName, req, rate, priced)
	if err != nil {
		vote.Outcome, vote.Error = DecisionOutcomeInvalid, observer.RedactString(err.Error())
		return vote, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.Join(errModelUsageAccounting, err)}
	}
	started := time.Now()
	resp, err := target.provider.Generate(ctx, req)
	latency := time.Since(started)
	if err == nil && resp == nil {
		err = &providers.GenerationFailure{Kind: providers.FailureResponse, Err: errors.New("decision provider returned no result")}
	}
	if target.connectionID != "" {
		e.modelPool.recordModelSample(target.connectionID, latency, err)
		e.modelPool.RecordOutcome(target.connectionID, err)
	}
	var input, output, total int64
	micros := reservation.ReservedUSDMicros
	if resp != nil && err == nil {
		input, output, total = usageTokens(resp.Usage)
		if priced && total > 0 && input+output == total {
			micros = computeMicros(input, output, rate)
		}
	}
	if settleErr := hook.finishProviderUsage(ctx, reservation, total, micros, err); settleErr != nil {
		err = &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.Join(errModelUsageAccounting, settleErr, err)}
	}
	if err != nil {
		vote.Outcome = DecisionOutcomeInvalid
		vote.Error = observer.RedactString(err.Error())
		return vote, err
	}
	if total > 0 && task.RunID != "" {
		ev := events.NewEvent(events.TaskTokenUsage, task.WorkflowID, task.ID, map[string]any{
			"provider": target.providerName, "model": target.model, "connection_id": target.connectionID,
			"prompt_tokens": int(input), "completion_tokens": int(output), "total_tokens": int(total),
			"latency_ms": float64(latency) / float64(time.Millisecond), "actor": actor, "attempt": task.Attempt,
		})
		ev.RunID = task.RunID
		e.publishEvent(ctx, ev)
	}
	if resp.Model != "" {
		vote.Model = resp.Model
	}
	parsed, err := parseDecisionOutput(resp.Content, spec)
	if err != nil {
		vote.Outcome = DecisionOutcomeInvalid
		vote.Error = err.Error()
		return vote, nil
	}
	vote.Confidence = parsed.confidence
	vote.Rationale = parsed.rationale
	if parsed.abstain {
		if spec.AllowAbstain {
			vote.Outcome = DecisionOutcomeAbstain
		} else {
			vote.Outcome = DecisionOutcomeReview
		}
		return vote, nil
	}
	if spec.MinConfidence > 0 && parsed.confidence < spec.MinConfidence {
		if spec.AllowAbstain {
			vote.Outcome = DecisionOutcomeAbstain
		} else {
			vote.Outcome = DecisionOutcomeReview
		}
		return vote, nil
	}
	vote.Outcome = DecisionOutcomeDecided
	vote.Decision = parsed.decision
	return vote, nil
}

func (e *Executor) emitDecisionEvent(ctx context.Context, workflowID, runID, taskID, actor string, payload map[string]any) {
	if payload == nil {
		payload = map[string]any{}
	}
	payload["workspace_id"] = e.store.WorkspaceID()
	if actor == "" {
		actor = ActorFrom(ctx)
	}
	if actor != "" {
		payload["actor"] = actor
	}
	ev := events.NewEvent(events.DecisionRecorded, workflowID, taskID, payload)
	ev.ID = core.NewID()
	ev.RunID = runID
	e.publishEvent(ctx, ev)
}

func hasLLMDecisionTarget(task *core.Task) bool {
	if task == nil {
		return false
	}
	if task.Options != nil && task.Options.ModelPolicy != nil {
		return true
	}
	return task.AgentID != "" || task.Provider != ""
}

func (e *Executor) runBackendDecision(ctx context.Context, task *core.Task, backend DecisionBackend, spec core.DecisionSpec, payload map[string]any) (DecisionVote, error) {
	vote := DecisionVote{
		Reviewer: "primary",
		Provider: backend.Name(),
		Model:    task.Model,
	}
	requiredPrivacy := ""
	if task.Options != nil && task.Options.ModelPolicy != nil {
		requiredPrivacy = task.Options.ModelPolicy.Privacy
	}
	if requiredPrivacy == store.PrivacyLocalOnly && !backend.IsLocal() {
		err := fmt.Errorf("%w: decision backend %q violates local_only privacy policy", ErrPrivacyViolation, backend.Name())
		vote.Outcome = DecisionOutcomeInvalid
		vote.Error = err.Error()
		return vote, err
	}
	req := DecisionBackendRequest{
		Spec:    spec,
		Payload: payload,
		Model:   task.Model,
	}
	var (
		resp DecisionBackendResponse
		err  error
	)
	if hb, ok := backend.(*HTTPDecisionBackend); ok {
		resp, err = hb.classifyWithResolver(ctx, req, e.modelSecretResolver)
	} else {
		resp, err = backend.Classify(ctx, req)
	}
	if err != nil {
		vote.Outcome = DecisionOutcomeInvalid
		vote.Error = observer.RedactString(err.Error())
		return vote, err
	}
	if resp.Provider != "" {
		vote.Provider = resp.Provider
	}
	if resp.Model != "" {
		vote.Model = resp.Model
	}
	vote.Version = resp.Version
	parsed, err := validateBackendResponse(resp, spec)
	if err != nil {
		vote.Outcome = DecisionOutcomeInvalid
		vote.Error = err.Error()
		return vote, nil
	}
	vote.Confidence = parsed.confidence
	vote.Rationale = parsed.rationale
	if parsed.abstain || (spec.MinConfidence > 0 && parsed.confidence < spec.MinConfidence) {
		if spec.AllowAbstain {
			vote.Outcome = DecisionOutcomeAbstain
		} else {
			vote.Outcome = DecisionOutcomeReview
		}
		return vote, nil
	}
	vote.Outcome = DecisionOutcomeDecided
	vote.Decision = parsed.decision
	return vote, nil
}

// ExecuteDecision classifies input with a strict typed schema, handles invalid/abstain/review
// outcomes, optionally cross-checks reviewers for disagreement, and records DECISION_RECORDED.
func (e *Executor) ExecuteDecision(ctx context.Context, execCtx *ExecutionContext, task *core.Task, spec core.DecisionSpec, payload map[string]any) (DecisionResult, error) {
	if err := spec.Validate(); err != nil {
		return DecisionResult{}, fmt.Errorf("%w: %v", store.ErrInvalid, err)
	}
	actor := ActorFrom(ctx)
	if execCtx != nil && execCtx.requestedBy != "" {
		actor = execCtx.requestedBy
	}

	var (
		primary      DecisionVote
		err          error
		usedBackend  string
		fallbackUsed bool
	)
	useBackend := spec.Backend != "" && spec.Backend != "llm"
	if !useBackend && spec.Backend == "" && !hasLLMDecisionTarget(task) && e.lookupDecisionBackend("") != nil {
		useBackend = true
	}
	if useBackend {
		backend := e.lookupDecisionBackend(spec.Backend)
		if backend == nil {
			return DecisionResult{}, fmt.Errorf("%w: decision backend %q is not configured", store.ErrInvalid, spec.Backend)
		}
		usedBackend = backend.Name()
		primary, err = e.runBackendDecision(ctx, task, backend, spec, payload)
		if err != nil {
			allowsFallback := false
			if fb, ok := backend.(decisionFallbackCapable); ok {
				allowsFallback = fb.AllowsLLMFallback()
			}
			if allowsFallback && !isDecisionPrivacyError(err) && hasLLMDecisionTarget(task) {
				target, tErr := e.resolveDecisionTarget(ctx, execCtx, task, nil)
				if tErr != nil {
					err = tErr
				} else {
					fallbackUsed = true
					primary, err = e.runSingleDecision(ctx, task, actor, target, spec, payload, "primary")
				}
			}
		}
	} else {
		target, tErr := e.resolveDecisionTarget(ctx, execCtx, task, nil)
		if tErr != nil {
			return DecisionResult{}, tErr
		}
		primary, err = e.runSingleDecision(ctx, task, actor, target, spec, payload, "primary")
	}

	res := DecisionResult{
		Outcome:      primary.Outcome,
		Decision:     primary.Decision,
		Confidence:   primary.Confidence,
		Provider:     primary.Provider,
		Model:        primary.Model,
		Version:      primary.Version,
		ConnectionID: primary.ConnectionID,
		Rationale:    primary.Rationale,
		Error:        primary.Error,
		Votes:        []DecisionVote{primary},
		Consensus:    true,
	}
	if err != nil {
		res.Outcome = DecisionOutcomeInvalid
		res.Invalid = true
		evPayload := map[string]any{
			"provider": res.Provider, "model": res.Model, "version": res.Version,
			"connection_id": res.ConnectionID, "outcome": res.Outcome, "error": res.Error,
		}
		if usedBackend != "" {
			evPayload["backend"] = usedBackend
		}
		if fallbackUsed {
			evPayload["fallback_used"] = true
		}
		e.emitDecisionEvent(ctx, task.WorkflowID, task.RunID, task.ID, actor, evPayload)
		return res, err
	}

	var retErr error
	switch primary.Outcome {
	case DecisionOutcomeInvalid:
		res.Invalid = true
		res.Decision = nil
		res.Consensus = false
		switch spec.OnInvalid {
		case "abstain":
			res.Outcome = DecisionOutcomeAbstain
			res.Abstained = true
		case "review":
			res.Outcome = DecisionOutcomeReview
			res.NeedsReview = true
		default:
			retErr = fmt.Errorf("invalid decision output: %s", primary.Error)
		}
	case DecisionOutcomeAbstain:
		res.Abstained = true
		res.Decision = nil
	case DecisionOutcomeReview:
		res.NeedsReview = true
		res.Decision = nil
	}

	// Cross-check configured reviewers if primary ran without fatal error.
	if retErr == nil && len(spec.Reviewers) > 0 {
		for i, rev := range spec.Reviewers {
			label := rev.ID
			if label == "" {
				label = fmt.Sprintf("reviewer-%d", i+1)
			}
			rTarget, rErr := e.resolveDecisionTarget(ctx, execCtx, task, &rev)
			if rErr != nil {
				vote := DecisionVote{Reviewer: label, Outcome: DecisionOutcomeInvalid, Error: observer.RedactString(rErr.Error())}
				res.Votes = append(res.Votes, vote)
				res.Disagreed = true
				res.Consensus = false
				continue
			}
			vote, callErr := e.runSingleDecision(ctx, task, actor, rTarget, spec, payload, label)
			res.Votes = append(res.Votes, vote)
			if errors.Is(callErr, errModelUsageAccounting) {
				retErr = callErr
				res.Outcome, res.Decision, res.Consensus, res.Invalid, res.Error = DecisionOutcomeInvalid, nil, false, true, vote.Error
				break
			}
			if vote.Outcome != primary.Outcome || !decisionValuesEqual(vote.Decision, primary.Decision) {
				res.Disagreed = true
				res.Consensus = false
			}
		}
		if res.Disagreed && retErr == nil {
			res.Decision = nil
			switch spec.OnDisagree {
			case "abstain":
				res.Outcome = DecisionOutcomeAbstain
				res.Abstained = true
				res.NeedsReview = false
			case "fail":
				res.Outcome = DecisionOutcomeDisagreed
				retErr = errors.New("decision reviewers disagreed")
			default:
				res.Outcome = DecisionOutcomeReview
				res.NeedsReview = true
			}
		}
	}

	evPayload := map[string]any{
		"provider":      res.Provider,
		"model":         res.Model,
		"version":       res.Version,
		"connection_id": res.ConnectionID,
		"outcome":       res.Outcome,
		"decision":      res.Decision,
		"confidence":    res.Confidence,
		"abstained":     res.Abstained,
		"needs_review":  res.NeedsReview,
		"disagreed":     res.Disagreed,
		"invalid":       res.Invalid,
		"error":         res.Error,
	}
	if usedBackend != "" {
		evPayload["backend"] = usedBackend
	}
	if fallbackUsed {
		evPayload["fallback_used"] = true
	}
	e.emitDecisionEvent(ctx, task.WorkflowID, task.RunID, task.ID, actor, evPayload)
	return res, retErr
}

// EvaluateDecisionFixture runs repeatable classifications against a labeled fixture and summarizes accuracy.
func (e *Executor) EvaluateDecisionFixture(ctx context.Context, execCtx *ExecutionContext, task *core.Task, spec core.DecisionSpec, fixture []LabeledExample) (EvaluationReport, error) {
	if err := spec.Validate(); err != nil {
		return EvaluationReport{}, fmt.Errorf("%w: %v", store.ErrInvalid, err)
	}
	if len(fixture) == 0 || len(fixture) > maxDecisionFixtureItems {
		return EvaluationReport{}, fmt.Errorf("%w: fixture must contain 1 to %d examples", store.ErrInvalid, maxDecisionFixtureItems)
	}
	report := EvaluationReport{
		Total:   len(fixture),
		Results: make([]FixtureItemResult, 0, len(fixture)),
	}
	for _, ex := range fixture {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		res, err := e.ExecuteDecision(ctx, execCtx, task, spec, ex.Input)
		if errors.Is(err, errModelUsageAccounting) {
			return report, err
		}
		if report.Provider == "" {
			report.Provider, report.Model, report.Version, report.ConnectionID = res.Provider, res.Model, res.Version, res.ConnectionID
		}
		item := FixtureItemResult{
			ID:         ex.ID,
			Expected:   ex.Expected,
			Predicted:  res.Decision,
			Outcome:    res.Outcome,
			Confidence: res.Confidence,
			Error:      res.Error,
		}
		if err != nil && item.Error == "" {
			item.Error = observer.RedactString(err.Error())
		}
		switch res.Outcome {
		case DecisionOutcomeDecided:
			if decisionValuesEqual(res.Decision, ex.Expected) {
				item.Match = true
				report.Correct++
			} else {
				report.Incorrect++
			}
		case DecisionOutcomeAbstain:
			report.Abstained++
		case DecisionOutcomeReview:
			report.NeedsReview++
		default:
			report.Invalid++
		}
		report.Results = append(report.Results, item)
	}
	report.Accuracy = float64(report.Correct) / float64(report.Total)
	if decided := report.Correct + report.Incorrect; decided > 0 {
		report.DecidedAccuracy = float64(report.Correct) / float64(decided)
	}
	actor := ""
	if execCtx != nil {
		actor = execCtx.requestedBy
	}
	e.emitDecisionEvent(ctx, task.WorkflowID, task.RunID, task.ID, actor, map[string]any{
		"evaluation":       true,
		"provider":         report.Provider,
		"model":            report.Model,
		"version":          report.Version,
		"connection_id":    report.ConnectionID,
		"total":            report.Total,
		"correct":          report.Correct,
		"incorrect":        report.Incorrect,
		"abstained":        report.Abstained,
		"needs_review":     report.NeedsReview,
		"invalid":          report.Invalid,
		"accuracy":         report.Accuracy,
		"decided_accuracy": report.DecidedAccuracy,
	})
	return report, nil
}
