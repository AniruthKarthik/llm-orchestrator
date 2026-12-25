package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

var ErrGoalPlannerUnavailable = errors.New("goal planner is unavailable")

// GoalPlanStep is a single planned delegation step returned by a GoalPlanner.
type GoalPlanStep struct {
	ID               string   `json:"id"`
	AgentID          string   `json:"agentId"`
	Capability       string   `json:"capability,omitempty"`
	Prompt           string   `json:"prompt"`
	DependsOn        []string `json:"dependsOn,omitempty"`
	RequiresApproval bool     `json:"requiresApproval,omitempty"`
	Reason           string   `json:"reason,omitempty"`
}

// GoalPlannerRequest describes the goal and authorized specialist catalog for planning.
type GoalPlannerRequest struct {
	Goal        string
	MaxTasks    int
	Specialists []store.AgentVersion
	Input       *core.RunInput
	Budget      *goalTokenBudget
	Provider    string
	Model       string
	Privacy     string
	runID       string
	workflowID  string
}

// GoalPlanner decomposes a high-level goal into a validated DAG of delegation steps.
type GoalPlanner interface {
	Plan(ctx context.Context, req GoalPlannerRequest) ([]GoalPlanStep, error)
}

type workspaceGoalPlanner struct {
	executor *Executor
	pool     *ModelPool
	resolver ModelSecretResolver
	provider string
	model    string
}

// WorkspaceGoalPlanner resolves the planner through this workspace's model connections and vault.
func (e *Executor) WorkspaceGoalPlanner(provider, model string) GoalPlanner {
	return workspaceGoalPlanner{
		executor: e, pool: e.modelPool, resolver: e.modelSecretResolver, provider: provider, model: model,
	}
}

func (p workspaceGoalPlanner) Plan(ctx context.Context, req GoalPlannerRequest) ([]GoalPlanStep, error) {
	provider, model := p.provider, p.model
	if req.Provider != "" {
		provider = req.Provider
	}
	if req.Model != "" {
		model = req.Model
	}
	if model == "" {
		return nil, fmt.Errorf("%w: configure GOAL_PLANNER_MODEL or provide plannerModel", ErrGoalPlannerUnavailable)
	}

	decision, err := p.pool.routeForProviderModel(ctx, &core.ModelRoutingPolicy{Privacy: req.Privacy}, provider, model)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, ErrMissingCapability) || errors.Is(err, ErrProviderOutage) {
			return nil, fmt.Errorf("%w: %w", ErrGoalPlannerUnavailable, err)
		}
		return nil, err
	}
	conn := decision.Chain[0]
	if !p.pool.Acquire(conn) {
		return nil, fmt.Errorf("%w: planner connection %s is rate limited", ErrGoalPlannerUnavailable, conn.ID)
	}
	prov, err := p.pool.ResolveProvider(ctx, conn, "goal-planner", p.resolver)
	if err != nil {
		return nil, fmt.Errorf("%w: could not resolve planner connection %s", ErrGoalPlannerUnavailable, conn.ID)
	}
	planner := LLMGoalPlanner{
		Provider:   prov,
		Model:      model,
		budgetHook: executorBudgetHook{executor: p.executor, actor: ActorFrom(ctx), goal: req.Budget, preAdmission: true},
		recordAttempt: func(latency time.Duration, err error) {
			p.pool.recordModelSample(conn.ID, latency, err)
			p.pool.RecordOutcome(conn.ID, err)
		},
	}
	return planner.Plan(ctx, req)
}

// LLMGoalPlanner uses a configured LLM provider to decompose goals across published specialists.
type LLMGoalPlanner struct {
	Provider      providers.Provider
	Model         string
	recordAttempt func(time.Duration, error)
	budgetHook    agents.UsageBudgetHook
}

func (p LLMGoalPlanner) Plan(ctx context.Context, req GoalPlannerRequest) ([]GoalPlanStep, error) {
	if p.Provider == nil {
		return nil, fmt.Errorf("%w: planner provider is nil", store.ErrInvalid)
	}
	type specialistSummary struct {
		ID           string   `json:"id"`
		Name         string   `json:"name"`
		Capabilities []string `json:"capabilities"`
		Description  string   `json:"description,omitempty"`
	}
	catalog := make([]specialistSummary, 0, len(req.Specialists))
	for _, av := range req.Specialists {
		catalog = append(catalog, specialistSummary{
			ID:           av.ID,
			Name:         av.Spec.Name,
			Capabilities: av.Spec.Capabilities,
			Description:  av.Spec.Description,
		})
	}
	rawCatalog, _ := json.Marshal(catalog)
	sysPrompt := fmt.Sprintf(
		"You are a goal coordinator planner. Decompose the user goal into a DAG of 1 to %d delegation steps using ONLY agent IDs from the provided specialist catalog. "+
			"Respond with JSON only: {\"steps\":[{\"id\":\"step-1\",\"agentId\":\"...\",\"capability\":\"...\",\"prompt\":\"...\",\"dependsOn\":[],\"requiresApproval\":false,\"reason\":\"...\"}]}. "+
			"Use dependsOn for sequential ordering and omit dependsOn for parallel steps. Never invent agent IDs or create cycles.",
		req.MaxTasks,
	)
	userPrompt := fmt.Sprintf("Goal: %s\nSpecialists:\n%s", req.Goal, string(rawCatalog))
	genReq := providers.GenerateRequest{
		Model: p.Model,
		Messages: []providers.Message{
			{Role: "system", Content: sysPrompt},
			{Role: "user", Content: userPrompt},
		},
		Temperature: 0,
		MaxTokens:   1024,
	}
	var finishUsage agents.FinishUsage
	var reserved int64
	var err error
	if p.budgetHook != nil {
		task := &core.Task{ID: "coordinator", RunID: req.runID, WorkflowID: req.workflowID}
		finishUsage, err = p.budgetHook.Reserve(ctx, p.Provider.Name(), p.Model, task, &genReq)
	} else {
		reserved, err = req.Budget.reserve(&genReq)
	}
	if err != nil {
		return nil, err
	}
	started := time.Now()
	resp, err := p.Provider.Generate(ctx, genReq)
	latency := time.Since(started)
	if err == nil && resp == nil {
		err = fmt.Errorf("%w: planner returned empty response", store.ErrInvalid)
	}
	if p.recordAttempt != nil {
		p.recordAttempt(latency, err)
	}
	var usage providers.TokenUsage
	var reported interface{ ReportedUsage() providers.TokenUsage }
	if resp != nil {
		usage = resp.Usage
	} else if errors.As(err, &reported) {
		usage = reported.ReportedUsage()
	}
	if finishUsage != nil {
		err = errors.Join(err, finishUsage(ctx, usage, err))
	} else {
		_, _, charge := usageTokens(usage)
		if charge == 0 && !providerRequestRejected(err) {
			charge = reserved
		}
		err = errors.Join(err, req.Budget.finish(reserved, charge, false))
	}
	if err != nil {
		return nil, err
	}
	cleaned := stripJSONFence(resp.Content)
	var envelope struct {
		Steps []GoalPlanStep `json:"steps"`
	}
	if err := json.Unmarshal([]byte(cleaned), &envelope); err != nil {
		return nil, fmt.Errorf("%w: invalid planner JSON: %v", store.ErrInvalid, err)
	}
	return envelope.Steps, nil
}

// ValidateAndWaveGoalPlan checks schema validity, agent membership, self-delegation,
// step caps, and dependency cycles, returning validated selections grouped into parallel waves.
func ValidateAndWaveGoalPlan(steps []GoalPlanStep, published []store.AgentVersion, maxTasks int) ([]SpecialistSelection, [][]int, error) {
	if len(steps) == 0 {
		return nil, nil, fmt.Errorf("%w: goal plan must contain at least 1 step", store.ErrInvalid)
	}
	if len(steps) > maxTasks {
		return nil, nil, fmt.Errorf("%w: planned %d steps exceeding maxTasks %d", ErrGoalLimitExceeded, len(steps), maxTasks)
	}
	catalog := make(map[string]store.AgentVersion, len(published))
	for _, av := range published {
		catalog[av.ID] = av
	}
	indexByID := make(map[string]int, len(steps))
	selections := make([]SpecialistSelection, len(steps))

	for i, step := range steps {
		id := strings.TrimSpace(step.ID)
		if id == "" {
			return nil, nil, fmt.Errorf("%w: plan step %d missing id", store.ErrInvalid, i)
		}
		if _, dup := indexByID[id]; dup {
			return nil, nil, fmt.Errorf("%w: duplicate plan step id %q", store.ErrInvalid, id)
		}
		indexByID[id] = i

		agentID := strings.TrimSpace(step.AgentID)
		if agentID == "" || strings.EqualFold(agentID, "coordinator") {
			return nil, nil, fmt.Errorf("%w: invalid or self-delegating agentId %q in step %q", store.ErrInvalid, step.AgentID, id)
		}
		av, ok := catalog[agentID]
		if !ok {
			return nil, nil, fmt.Errorf("%w: plan step %q references unknown specialist %q", store.ErrInvalid, id, agentID)
		}
		capName := strings.TrimSpace(step.Capability)
		if capName == "" && len(av.Spec.Capabilities) > 0 {
			capName = av.Spec.Capabilities[0]
		}
		if capName == "" {
			capName = agentID
		}
		prompt := strings.TrimSpace(step.Prompt)
		reason := strings.TrimSpace(step.Reason)
		if reason == "" {
			reason = fmt.Sprintf("planned step %q delegated to %s@v%d", id, agentID, av.Version)
		}
		selections[i] = SpecialistSelection{
			StepID:           id,
			DependsOn:        append([]string(nil), step.DependsOn...),
			Capability:       capName,
			AgentID:          av.ID,
			Version:          av.Version,
			Prompt:           prompt,
			RequiresApproval: step.RequiresApproval,
			Reason:           reason,
		}
	}

	// Build DAG adjacency and run Kahn's algorithm for cycle detection + wave grouping.
	inDegree := make([]int, len(selections))
	dependents := make([][]int, len(selections))
	for i, sel := range selections {
		seenDep := make(map[string]bool, len(sel.DependsOn))
		for _, depID := range sel.DependsOn {
			if depID == sel.StepID {
				return nil, nil, fmt.Errorf("%w: step %q cannot depend on itself", store.ErrInvalid, sel.StepID)
			}
			depIdx, ok := indexByID[depID]
			if !ok {
				return nil, nil, fmt.Errorf("%w: step %q depends on unknown step %q", store.ErrInvalid, sel.StepID, depID)
			}
			if seenDep[depID] {
				continue
			}
			seenDep[depID] = true
			inDegree[i]++
			dependents[depIdx] = append(dependents[depIdx], i)
		}
	}

	var waves [][]int
	processed := 0
	for processed < len(selections) {
		var wave []int
		for i, deg := range inDegree {
			if deg == 0 {
				wave = append(wave, i)
			}
		}
		if len(wave) == 0 {
			return nil, nil, fmt.Errorf("%w: goal plan contains dependency cycle", store.ErrInvalid)
		}
		sort.Ints(wave)
		waves = append(waves, wave)
		for _, idx := range wave {
			inDegree[idx] = -1
			processed++
			for _, next := range dependents[idx] {
				inDegree[next]--
			}
		}
	}
	return selections, waves, nil
}

// SetGoalPlanner attaches a pluggable boss planner used when decomposing goals.
func (e *Executor) SetGoalPlanner(planner GoalPlanner) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.goalPlanner = planner
}

func (e *Executor) activeGoalPlanner() GoalPlanner {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.goalPlanner
}
