package executor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	MaxGoalDepth   = 5
	MaxGoalTasks   = 64
	MaxGoalTimeout = 300_000 // 5 min
)

var (
	ErrGoalLimitExceeded = fmt.Errorf("%w: goal exceeded configured coordination limit", store.ErrInvalid)
	errGoalCanceled      = errors.New("goal canceled")
	errGoalFailFast      = errors.New("goal failed fast")
	errGoalTimeout       = errors.New("goal timed out")
)

type GoalRequest struct {
	Goal                 string             `json:"goal"`
	RequiredCapabilities []string           `json:"requiredCapabilities,omitempty"`
	Input                *core.RunInput     `json:"input,omitempty"`
	MaxDepth             int                `json:"maxDepth,omitempty"`
	MaxTasks             int                `json:"maxTasks,omitempty"`
	TimeoutMs            int64              `json:"timeoutMs,omitempty"`
	MaxTokens            int64              `json:"maxTokens,omitempty"`
	FailurePolicy        core.FailurePolicy `json:"failurePolicy,omitempty"`
	Depth                int                `json:"depth,omitempty"`
	ParentRunID          string             `json:"parentRunId,omitempty"`
	UsePlanner           bool               `json:"usePlanner,omitempty"`
	PlannerProvider      string             `json:"plannerProvider,omitempty"`
	PlannerModel         string             `json:"plannerModel,omitempty"`
	Privacy              string             `json:"privacy,omitempty"`
}

type SpecialistSelection = store.GoalSelection

type goalSpecialistSnapshot struct {
	agent  store.AgentRecord
	skills []store.SkillVersion
}

type GoalPlan struct {
	RunID       string                `json:"runId"`
	WorkflowID  string                `json:"workflowId"`
	Status      string                `json:"status"`
	Planner     string                `json:"planner,omitempty"`
	Selections  []SpecialistSelection `json:"selections"`
	MissingCaps []string              `json:"missingCapabilities,omitempty"`
}

type GoalResult struct {
	RunID          string                `json:"runId"`
	WorkflowID     string                `json:"workflowId"`
	Status         string                `json:"status"`
	PartialFailure bool                  `json:"partialFailure"`
	Merged         map[string]any        `json:"merged"`
	Handoffs       []store.HandoffRecord `json:"handoffs"`
	Error          string                `json:"error,omitempty"`
}

func (g *GoalRequest) normalize(workspaceID string) error {
	g.Goal = strings.TrimSpace(g.Goal)
	if g.Goal == "" || len(g.Goal) > core.MaxRunGoalBytes {
		return fmt.Errorf("%w: goal must be 1-%d bytes", store.ErrInvalid, core.MaxRunGoalBytes)
	}
	if g.MaxDepth == 0 {
		g.MaxDepth = 2
	}
	if g.MaxDepth < 1 || g.MaxDepth > MaxGoalDepth {
		return fmt.Errorf("%w: maxDepth must be between 1 and %d", ErrGoalLimitExceeded, MaxGoalDepth)
	}
	if g.Depth < 0 {
		return fmt.Errorf("%w: invalid depth", store.ErrInvalid)
	}
	if g.Depth >= g.MaxDepth {
		return fmt.Errorf("%w: delegation depth %d reached maxDepth %d", ErrGoalLimitExceeded, g.Depth, g.MaxDepth)
	}
	if g.MaxTasks == 0 {
		g.MaxTasks = 10
	}
	if g.MaxTasks < 1 || g.MaxTasks > MaxGoalTasks {
		return fmt.Errorf("%w: maxTasks must be between 1 and %d", ErrGoalLimitExceeded, MaxGoalTasks)
	}
	if g.TimeoutMs == 0 {
		g.TimeoutMs = 60_000
	}
	if g.TimeoutMs < 100 || g.TimeoutMs > MaxGoalTimeout {
		return fmt.Errorf("%w: timeoutMs must be between 100 and %d", ErrGoalLimitExceeded, MaxGoalTimeout)
	}
	if g.MaxTokens < 0 {
		return fmt.Errorf("%w: maxTokens must be non-negative", store.ErrInvalid)
	}
	if g.FailurePolicy == "" {
		g.FailurePolicy = core.FailurePolicyContinueOnFailure
	}
	if g.FailurePolicy != core.FailurePolicyContinueOnFailure && g.FailurePolicy != core.FailurePolicyFailFast {
		return fmt.Errorf("%w: invalid failurePolicy", store.ErrInvalid)
	}
	if g.Input != nil {
		if err := g.Input.Validate(workspaceID); err != nil {
			return fmt.Errorf("%w: %v", store.ErrInvalid, err)
		}
	}
	g.PlannerProvider = strings.ToLower(strings.TrimSpace(g.PlannerProvider))
	g.PlannerModel = strings.TrimSpace(g.PlannerModel)
	if err := (&core.ModelRoutingPolicy{Privacy: g.Privacy}).Validate(); err != nil {
		return fmt.Errorf("%w: %v", store.ErrInvalid, err)
	}
	if len(g.RequiredCapabilities) > g.MaxTasks {
		return fmt.Errorf("%w: requested %d capabilities exceeding maxTasks %d", ErrGoalLimitExceeded, len(g.RequiredCapabilities), g.MaxTasks)
	}
	return nil
}

func (e *Executor) discoverSpecialists(ctx context.Context, req GoalRequest) ([]SpecialistSelection, []string, error) {
	published, err := e.store.ListAgentVersions(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(published, func(i, j int) bool { return published[i].ID < published[j].ID })

	caps := req.RequiredCapabilities
	if len(caps) == 0 {
		lowerGoal := strings.ToLower(req.Goal)
		seen := map[string]bool{}
		for _, av := range published {
			for _, capName := range av.Spec.Capabilities {
				if !seen[capName] && strings.Contains(lowerGoal, strings.ToLower(capName)) {
					seen[capName] = true
					caps = append(caps, capName)
				}
			}
		}
		sort.Strings(caps)
		if len(caps) > req.MaxTasks {
			return nil, nil, fmt.Errorf("%w: discovered %d capabilities exceeding maxTasks %d", ErrGoalLimitExceeded, len(caps), req.MaxTasks)
		}
		if len(caps) == 0 {
			return nil, nil, fmt.Errorf("%w: no published specialists match goal capabilities", store.ErrNotFound)
		}
	}

	var selections []SpecialistSelection
	var missing []string
	for _, want := range caps {
		var chosen *store.AgentVersion
		for i := range published {
			av := &published[i]
			for _, c := range av.Spec.Capabilities {
				if c == want {
					chosen = av
					break
				}
			}
			if chosen != nil {
				break
			}
		}
		if chosen == nil {
			missing = append(missing, want)
			continue
		}
		selections = append(selections, SpecialistSelection{
			Capability: want,
			AgentID:    chosen.ID,
			Version:    chosen.Version,
			Reason:     fmt.Sprintf("matched published capability %q (catalog size %d)", want, len(published)),
		})
	}
	return selections, missing, nil
}

func (e *Executor) pinGoalSpecialists(ctx context.Context, selections []SpecialistSelection, definition *store.Definition) (map[string]goalSpecialistSnapshot, error) {
	specialists := make(map[string]goalSpecialistSnapshot, len(selections))
	resolved := make(map[core.SkillRef]store.SkillVersion)
	pinned := make(map[core.SkillRef]bool)
	for _, sel := range selections {
		if _, exists := specialists[sel.AgentID]; exists {
			continue
		}
		version, err := e.store.GetAgentVersion(ctx, sel.AgentID, sel.Version)
		if err != nil {
			return nil, fmt.Errorf("pin goal specialist %s: %w", sel.AgentID, err)
		}
		snapshot := goalSpecialistSnapshot{}
		refs := append([]core.SkillRef(nil), version.Spec.SkillRefs...)
		for i, ref := range refs {
			skill, ok := resolved[ref]
			if !ok {
				skill, err = e.store.GetSkillVersion(ctx, ref.ID, ref.Version)
				if err != nil {
					return nil, fmt.Errorf("pin goal skill %s: %w", ref.ID, err)
				}
				resolved[ref] = skill
			}
			refs[i].Version = skill.Version
			snapshot.skills = append(snapshot.skills, skill)
			if !pinned[refs[i]] {
				pinned[refs[i]] = true
				definition.Skills = append(definition.Skills, skill)
			}
		}
		snapshot.agent = store.AgentRecord{
			ID: version.Spec.ID, Name: version.Spec.Name, Description: version.Spec.Description,
			Role: version.Spec.Role, SystemPrompt: version.Spec.SystemPrompt,
			Model: version.Spec.Model, Provider: version.Spec.Provider,
			Config: map[string]any{
				"version":         version.Version,
				"capabilities":    version.Spec.Capabilities,
				"credentialScope": version.Spec.CredentialScope,
				"skillRefs":       refs,
			},
		}
		definition.Agents = append(definition.Agents, snapshot.agent)
		specialists[sel.AgentID] = snapshot
	}
	return specialists, nil
}

// StartGoal validates bounds, discovers authorized specialists by capability,
// persists the durable parent run, and launches parallel child runs.
func (e *Executor) StartGoal(ctx context.Context, req GoalRequest) (GoalPlan, error) {
	return e.startGoal(ctx, req, store.RunAdmission{})
}

// StartVoiceGoal admits the signed delivery, call link, and goal together.
func (e *Executor) StartVoiceGoal(ctx context.Context, req GoalRequest, transition store.VoiceTransition) (GoalPlan, error) {
	return e.startGoal(ctx, req, store.RunAdmission{Voice: &transition})
}

// StartChannelGoal enrolls a signed chat delivery and the goal run together.
func (e *Executor) StartChannelGoal(ctx context.Context, goal string, delivery store.ChannelGoalAdmission) (GoalPlan, error) {
	return e.startGoal(ctx, GoalRequest{Goal: goal}, store.RunAdmission{ChannelGoal: &delivery})
}

func (e *Executor) startGoal(ctx context.Context, req GoalRequest, admission store.RunAdmission) (GoalPlan, error) {
	voice := admission.Voice
	e.mu.RLock()
	stopping := e.stopping
	e.mu.RUnlock()
	if stopping {
		return GoalPlan{}, ErrShuttingDown
	}
	if err := req.normalize(e.store.WorkspaceID()); err != nil {
		return GoalPlan{}, err
	}
	if req.Input != nil {
		for _, handle := range req.Input.Files {
			if _, err := e.store.ReadFile(ctx, handle); err != nil {
				return GoalPlan{}, fmt.Errorf("%w: input file %s@v%d unavailable", store.ErrInvalid, handle.ID, handle.Version)
			}
		}
	}
	if channel := admission.ChannelGoal; channel != nil {
		_, err := e.store.GetRunSummary(ctx, channel.RunID())
		if err == nil {
			return GoalPlan{}, store.ErrChannelGoalDuplicate
		}
		if !errors.Is(err, store.ErrNotFound) {
			return GoalPlan{}, err
		}
	}
	if err := e.store.CheckRunQuota(ctx); err != nil {
		return GoalPlan{}, err
	}
	if req.MaxTokens > 0 {
		summary, err := e.store.GetBudgetSummary(ctx, time.Now().UTC())
		if err != nil {
			return GoalPlan{}, err
		}
		if summary.Policy.MaxTokensPerDay > 0 && req.MaxTokens > summary.Policy.MaxTokensPerDay {
			return GoalPlan{}, fmt.Errorf("%w: goal maxTokens exceeds workspace daily limit", store.ErrBudgetExhausted)
		}
	}

	parentRunID := core.NewID()
	if voice != nil {
		parentRunID = fmt.Sprintf("voice-%x", sha256.Sum256([]byte(voice.Session.CallID+"\x00"+voice.DeliveryID)))
	} else if channel := admission.ChannelGoal; channel != nil {
		parentRunID = channel.RunID()
	}
	wfID := "goal-" + parentRunID
	actor := ActorFrom(ctx)

	var goalBudget *goalTokenBudget
	if req.MaxTokens > 0 {
		goalBudget = &goalTokenBudget{limit: req.MaxTokens}
	}

	var (
		plannerName string
		selections  []SpecialistSelection
		waves       [][]int
		missing     []string
		err         error
	)
	if req.UsePlanner || req.PlannerProvider != "" || req.PlannerModel != "" {
		planner := e.activeGoalPlanner()
		if planner == nil {
			if req.PlannerModel == "" {
				return GoalPlan{}, fmt.Errorf("%w: configure GOAL_PLANNER_MODEL or provide plannerModel", ErrGoalPlannerUnavailable)
			}
			planner = e.WorkspaceGoalPlanner("", "")
		}
		published, lErr := e.store.ListAgentVersions(ctx, "")
		if lErr != nil {
			return GoalPlan{}, lErr
		}
		if len(published) == 0 {
			return GoalPlan{}, fmt.Errorf("%w: no published specialists available for planner", store.ErrNotFound)
		}
		sort.Slice(published, func(i, j int) bool { return published[i].ID < published[j].ID })
		steps, pErr := planner.Plan(ctx, GoalPlannerRequest{
			Goal:        req.Goal,
			MaxTasks:    req.MaxTasks,
			Specialists: published,
			Input:       req.Input,
			Budget:      goalBudget,
			Provider:    req.PlannerProvider,
			Model:       req.PlannerModel,
			Privacy:     req.Privacy,
			runID:       parentRunID,
			workflowID:  wfID,
		})
		if pErr != nil {
			return GoalPlan{}, pErr
		}
		selections, waves, err = ValidateAndWaveGoalPlan(steps, published, req.MaxTasks)
		if err != nil {
			return GoalPlan{}, err
		}
		plannerName = "llm"
	} else {
		selections, missing, err = e.discoverSpecialists(ctx, req)
		if err != nil {
			return GoalPlan{}, err
		}
		plannerName = "capability"
		if len(selections) > 0 {
			wave := make([]int, len(selections))
			for i := range selections {
				wave[i] = i
			}
			waves = [][]int{wave}
		}
	}
	if len(selections) == 0 {
		return GoalPlan{}, fmt.Errorf("%w: no authorized specialist available for %s", store.ErrNotFound, strings.Join(missing, ", "))
	}
	if req.FailurePolicy == core.FailurePolicyFailFast && len(missing) > 0 {
		return GoalPlan{}, fmt.Errorf("%w: missing specialists for capabilities: %s", store.ErrNotFound, strings.Join(missing, ", "))
	}

	now := time.Now().UTC()
	runInput := &core.RunInput{Goal: req.Goal}
	if req.Input != nil {
		runInput.Event = core.DeepCopyMap(req.Input.Event)
		runInput.Params = core.DeepCopyMap(req.Input.Params)
		runInput.Files = append([]core.FileHandle(nil), req.Input.Files...)
	}

	parentWf := store.WorkflowRecord{ID: wfID, Name: "Goal Coordinator", Status: "RUNNING", RunID: parentRunID, CreatedAt: now, StartedAt: &now}
	parentTask := store.TaskRecord{ID: "coordinator", WorkflowID: wfID, RunID: parentRunID, Name: "coordinator", Status: "RUNNING", CreatedAt: now, StartedAt: &now}
	parentDef := store.Definition{
		RequestedBy: actor,
		RunInput:    runInput,
		Workflow:    parentWf,
		Tasks:       []store.TaskRecord{parentTask},
	}
	parentDef.GoalPlan = &store.GoalPlanSnapshot{
		Planner: plannerName, Selections: selections, PlanSteps: append([]SpecialistSelection(nil), selections...),
		RequiredCapabilities: req.RequiredCapabilities, MissingCapabilities: missing,
		MaxDepth: req.MaxDepth, MaxTasks: req.MaxTasks, TimeoutMs: req.TimeoutMs, MaxTokens: req.MaxTokens,
		Depth: req.Depth, ParentRunID: req.ParentRunID, FailurePolicy: req.FailurePolicy,
	}
	specialists, err := e.pinGoalSpecialists(ctx, selections, &parentDef)
	if err != nil {
		return GoalPlan{}, err
	}
	if err := e.store.CreateRun(ctx, store.RunRecord{
		ID: parentRunID, WorkflowID: wfID, Status: store.RunQueued, CreatedAt: now, Definition: parentDef,
		Admission: admission,
	}, []store.TaskRecord{parentTask}, nil); err != nil {
		return GoalPlan{}, err
	}
	plan := GoalPlan{
		RunID:       parentRunID,
		WorkflowID:  wfID,
		Status:      store.RunRunning,
		Planner:     plannerName,
		Selections:  append([]SpecialistSelection(nil), selections...),
		MissingCaps: append([]string(nil), missing...),
	}
	if finalized, err := e.claimRun(ctx, parentWf, []store.TaskRecord{parentTask}, actor); err != nil {
		if !finalized {
			err = e.finishCoordinatedRun(ctx, parentWf, err)
		}
		return plan, err
	}

	baseCtx, cancel := context.WithCancelCause(context.Background())
	goalCtx, stopTimer := context.WithTimeoutCause(baseCtx, time.Duration(req.TimeoutMs)*time.Millisecond, errGoalTimeout)
	e.mu.Lock()
	if e.stopping {
		e.mu.Unlock()
		stopTimer()
		cancel(errGoalCanceled)
		return plan, e.finishCoordinatedRun(ctx, parentWf, errors.Join(ErrShuttingDown, context.Canceled))
	}
	if e.goalCancels == nil {
		e.goalCancels = make(map[string]context.CancelCauseFunc)
	}
	if e.goalCount == 0 {
		e.goalsDone = make(chan struct{})
	}
	e.goalCount++
	e.goalCancels[parentRunID] = cancel
	e.mu.Unlock()

	if voice != nil {
		// A terminal event may have committed before the goal became cancellable.
		persist, release := persistenceContext(ctx)
		active := e.voiceGoalAuthorized(persist, voice.Session.CallID, parentRunID, actor)
		release()
		if !active {
			cancel(errGoalCanceled)
		}
	}

	go func() {
		defer func() {
			stopTimer()
			cancel(nil)
			e.mu.Lock()
			delete(e.goalCancels, parentRunID)
			e.goalCount--
			if e.goalCount == 0 && e.goalsDone != nil {
				close(e.goalsDone)
				e.goalsDone = nil
			}
			e.mu.Unlock()
		}()
		e.runGoal(goalCtx, cancel, parentRunID, wfID, actor, now, req, runInput, selections, waves, goalBudget, specialists, missing)
	}()

	return plan, nil
}

func (e *Executor) voiceGoalAuthorized(ctx context.Context, callID, runID, actor string) bool {
	session, err := e.store.GetVoiceSession(ctx, callID)
	if err != nil || session.Terminal() || session.GoalRunID != runID || session.MemberID != actor || !session.ConsentGranted {
		return false
	}
	identity, err := e.store.GetChannelIdentity(ctx, "voice", session.ExternalUserID)
	if err != nil || !identity.Enabled || identity.MemberID != actor || !identity.AllowsRoom(session.RoomID) {
		return false
	}
	if actor == "owner" {
		return true
	}
	member, err := e.store.MemberByID(ctx, actor)
	return err == nil && member.Role == "operator"
}

func (e *Executor) CancelGoal(runID string) bool {
	e.mu.Lock()
	cancel, ok := e.goalCancels[runID]
	e.mu.Unlock()
	if ok {
		cancel(errGoalCanceled)
		return true
	}
	return false
}

func (e *Executor) runGoal(
	ctx context.Context, cancel context.CancelCauseFunc,
	parentRunID, wfID, actor string, parentStartedAt time.Time,
	req GoalRequest, runInput *core.RunInput,
	selections []SpecialistSelection, waves [][]int, goalBudget *goalTokenBudget,
	specialists map[string]goalSpecialistSnapshot, missing []string,
) {
	defer cancel(nil)

	type childOutcome struct {
		key             string
		stepID          string
		capName         string
		output          map[string]any
		waitingApproval bool
		err             error
	}
	outcomes := make([]childOutcome, len(selections))
	var partialFail bool
	var firstErr error
	var stepMu sync.Mutex
	stepOutputs := make(map[string]map[string]any, len(selections))
	stepBlocked := make(map[string]string, len(selections))

	for _, wave := range waves {
		var wg sync.WaitGroup
		for _, idx := range wave {
			sel := selections[idx]
			wg.Add(1)
			go func(idx int, sel SpecialistSelection) {
				defer wg.Done()
				resultKey := sel.Capability
				if sel.StepID != "" {
					resultKey = sel.StepID
				}
				childRunID := core.NewID()
				now := time.Now().UTC()

				// Collect context handoff from upstream completed steps.
				priorOutputs := make(map[string]any)
				var blockedReason string
				stepMu.Lock()
				for _, depID := range sel.DependsOn {
					if r, isBlocked := stepBlocked[depID]; isBlocked {
						blockedReason = fmt.Sprintf("upstream step %q %s", depID, r)
						break
					}
					if out, ok := stepOutputs[depID]; ok {
						priorOutputs[depID] = out
					}
				}
				stepMu.Unlock()

				stepPrompt := req.Goal
				if sel.Prompt != "" {
					stepPrompt = sel.Prompt
				}
				if len(priorOutputs) > 0 {
					rawPrior, _ := json.Marshal(priorOutputs)
					stepPrompt = fmt.Sprintf("%s\n\nUpstream context:\n%s", stepPrompt, string(rawPrior))
				}

				handoff := store.HandoffRecord{
					ID:                   core.NewID(),
					ParentRunID:          parentRunID,
					ChildRunID:           childRunID,
					Depth:                req.Depth + 1,
					Capability:           sel.Capability,
					SelectedAgentID:      sel.AgentID,
					SelectedAgentVersion: sel.Version,
					Goal:                 stepPrompt,
					Reason:               sel.Reason,
					Status:               store.HandoffDelegated,
					CreatedAt:            now,
				}
				persist, stop := persistenceContext(ctx)
				hRecErr := e.store.RecordHandoff(persist, handoff)
				stop()
				if hRecErr != nil {
					slog.Error("record coordination handoff", "parent_run_id", parentRunID, "child_run_id", childRunID, "error", hRecErr)
					if req.FailurePolicy == core.FailurePolicyFailFast {
						cancel(errGoalFailFast)
					}
					stepMu.Lock()
					if sel.StepID != "" {
						stepBlocked[sel.StepID] = "failed"
					}
					stepMu.Unlock()
					outcomes[idx] = childOutcome{key: resultKey, stepID: sel.StepID, capName: sel.Capability, err: hRecErr}
					return
				}

				if blockedReason != "" {
					pCtx, pStop := persistenceContext(ctx)
					_ = e.store.UpdateHandoff(pCtx, handoff.ID, store.HandoffCanceled, nil, blockedReason)
					pStop()
					stepMu.Lock()
					if sel.StepID != "" {
						stepBlocked[sel.StepID] = "skipped (" + blockedReason + ")"
					}
					stepMu.Unlock()
					outcomes[idx] = childOutcome{key: resultKey, stepID: sel.StepID, capName: sel.Capability, err: errors.New(blockedReason)}
					return
				}

				// Approval-gated step pauses cleanly without canceling unrelated siblings.
				if sel.RequiresApproval {
					ev := events.NewEvent(events.TaskWaitingForApproval, wfID, "task", map[string]any{
						"workspace_id":           e.store.WorkspaceID(),
						"actor":                  actor,
						"parent_run_id":          parentRunID,
						"child_run_id":           childRunID,
						"step_id":                sel.StepID,
						"capability":             sel.Capability,
						"selected_agent_id":      sel.AgentID,
						"selected_agent_version": sel.Version,
					})
					ev.ID, ev.RunID = core.NewID(), parentRunID
					e.publishEvent(ctx, ev)
					stepMu.Lock()
					if sel.StepID != "" {
						stepBlocked[sel.StepID] = "waiting for approval"
					}
					stepMu.Unlock()
					outcomes[idx] = childOutcome{
						key:             resultKey,
						stepID:          sel.StepID,
						capName:         sel.Capability,
						waitingApproval: true,
						output:          map[string]any{"status": string(core.TaskWaitingForApproval), "childRunId": childRunID},
					}
					return
				}

				ev := events.NewEvent(events.HandoffRecorded, wfID, "", map[string]any{
					"workspace_id":           e.store.WorkspaceID(),
					"actor":                  actor,
					"parent_run_id":          parentRunID,
					"child_run_id":           childRunID,
					"capability":             sel.Capability,
					"selected_agent_id":      sel.AgentID,
					"selected_agent_version": sel.Version,
					"depth":                  req.Depth + 1,
				})
				ev.ID, ev.RunID = core.NewID(), parentRunID
				e.publishEvent(ctx, ev)

				specialist := specialists[sel.AgentID]
				agent, pinnedSkills := specialist.agent, specialist.skills
				var out map[string]any
				var err error
				childWfRec := store.WorkflowRecord{ID: wfID, Name: agent.Name, Status: "RUNNING", RunID: childRunID, CreatedAt: now, StartedAt: &now}
				taskInput := map[string]any{"prompt": stepPrompt, "capability": sel.Capability}
				if len(priorOutputs) > 0 {
					taskInput["priorOutputs"] = priorOutputs
				}
				childTask := core.NewTask("task", wfID, agent.Name, agent.Description, taskInput, nil).WithAgentID(agent.ID)
				childTask.RunID = childRunID
				if req.Privacy != "" {
					childTask.Options = &core.ExecutionOptions{
						ModelPolicy: &core.ModelRoutingPolicy{Privacy: req.Privacy},
					}
				}
				childTaskRec := store.TaskToRecord(wfID, childTask)
				childDef := store.Definition{
					RequestedBy: actor,
					RunInput:    runInput,
					Skills:      pinnedSkills,
					Workflow:    childWfRec,
					Tasks:       []store.TaskRecord{childTaskRec},
					Agents:      []store.AgentRecord{agent},
				}
				if cErr := e.store.CreateRun(ctx, store.RunRecord{
					ID: childRunID, WorkflowID: wfID, ParentID: parentRunID, Status: store.RunQueued, CreatedAt: now, Definition: childDef,
				}, []store.TaskRecord{childTaskRec}, nil); cErr != nil {
					err = cErr
				} else if finalized, claimErr := e.claimRun(ctx, childWfRec, []store.TaskRecord{childTaskRec}, actor); claimErr != nil {
					err = claimErr
					if !finalized {
						err = e.finishCoordinatedRun(ctx, childWfRec, claimErr)
					}
				} else {
					childExecCtx := NewExecutionContext(wfID, core.NewArtifactRegistry(), e.memoryRegistry, e.toolRegistry, e.toolPolicy)
					childExecCtx.requestedBy = actor
					childExecCtx.rootRunID = parentRunID
					childExecCtx.runInput = runInput
					childExecCtx.goalBudget = goalBudget
					if len(pinnedSkills) > 0 {
						childExecCtx.pinnedSkills = make(map[string]store.SkillVersion, len(pinnedSkills))
						for _, sv := range pinnedSkills {
							childExecCtx.pinnedSkills[fmt.Sprintf("%s@%d", sv.ID, sv.Version)] = sv
							if _, exists := childExecCtx.pinnedSkills[sv.ID]; !exists {
								childExecCtx.pinnedSkills[sv.ID] = sv
							}
						}
					}
					if err = configureRunAgents(childExecCtx, childDef); err == nil {
						childWf := store.RecordToWorkflow(childWfRec, []store.TaskRecord{childTaskRec})
						childWf.RunID = childRunID
						loadedTask, _ := childWf.GetTask("task")
						loadedTask.RunID = childRunID
						err = e.runTask(ctx, childExecCtx, childExecCtx.Artifacts.View(wfID, childRunID), childWf, loadedTask)
						if err == nil {
							out = loadedTask.GetOutput()
						}
					}
					err = e.finishCoordinatedRun(ctx, childWfRec, err)
				}

				hStatus, hErr := store.HandoffCompleted, ""
				if err != nil {
					hErr = observer.RedactString(err.Error())
					if errors.Is(err, context.Canceled) {
						hStatus = store.HandoffCanceled
					} else {
						hStatus = store.HandoffFailed
					}
					stepMu.Lock()
					if sel.StepID != "" {
						stepBlocked[sel.StepID] = "failed"
					}
					stepMu.Unlock()
					if req.FailurePolicy == core.FailurePolicyFailFast {
						cancel(errGoalFailFast)
					}
				} else {
					stepMu.Lock()
					if sel.StepID != "" {
						stepOutputs[sel.StepID] = out
					}
					stepMu.Unlock()
				}
				pCtx, pStop := persistenceContext(ctx)
				if uErr := e.store.UpdateHandoff(pCtx, handoff.ID, hStatus, out, hErr); uErr != nil {
					slog.Error("update coordination handoff", "handoff_id", handoff.ID, "error", uErr)
					err = errors.Join(err, fmt.Errorf("persist coordination handoff: %w", uErr))
					if req.FailurePolicy == core.FailurePolicyFailFast {
						cancel(errGoalFailFast)
					}
				}
				pStop()
				outcomes[idx] = childOutcome{key: resultKey, stepID: sel.StepID, capName: sel.Capability, output: out, err: err}
			}(idx, sel)
		}
		wg.Wait()
	}

	merged := make(map[string]any, len(outcomes))
	var pendingApprovals []string
	successCount := 0
	for _, o := range outcomes {
		if o.waitingApproval {
			pendingApprovals = append(pendingApprovals, o.key)
			merged[o.key] = o.output
			continue
		}
		if o.err == nil {
			merged[o.key] = o.output
			successCount++
		} else {
			partialFail = true
			if firstErr == nil {
				firstErr = o.err
			}
			merged[o.key] = map[string]any{"error": observer.RedactString(o.err.Error())}
		}
	}
	if len(missing) > 0 {
		partialFail = true
		for _, m := range missing {
			merged[m] = map[string]any{"error": "no published specialist found"}
		}
	}

	finAt := time.Now().UTC()
	parentStatus, parentMsg := store.RunCompleted, ""
	wfStatus := "COMPLETED"
	cause := context.Cause(ctx)
	if ctx.Err() != nil && firstErr == nil {
		firstErr = ctx.Err()
	}
	switch {
	case errors.Is(cause, errGoalCanceled):
		parentStatus, wfStatus, parentMsg = store.RunCanceled, "FAILED", context.Canceled.Error()
	case errors.Is(cause, errGoalTimeout):
		parentStatus, wfStatus, parentMsg = store.RunFailed, "FAILED", context.DeadlineExceeded.Error()
	case firstErr != nil && req.FailurePolicy == core.FailurePolicyFailFast:
		parentStatus, wfStatus, parentMsg = store.RunFailed, "FAILED", observer.RedactString(firstErr.Error())
	case len(pendingApprovals) > 0 && successCount == 0 && firstErr == nil:
		parentStatus, wfStatus = store.RunCompleted, "COMPLETED"
	case successCount == 0 && len(pendingApprovals) == 0:
		parentStatus, wfStatus, parentMsg = store.RunFailed, "FAILED", "all delegated specialists failed"
		if firstErr != nil {
			parentMsg += ": " + observer.RedactString(firstErr.Error())
		}
	}

	rawMerged, _ := json.Marshal(map[string]any{
		"merged":              merged,
		"partialFailure":      partialFail,
		"missingCapabilities": missing,
		"pendingApprovals":    pendingApprovals,
	})
	var artifactData map[string]any
	_ = json.Unmarshal(rawMerged, &artifactData)
	pCtx, pStop := persistenceContext(ctx)
	defer pStop()
	coordTask := store.TaskRecord{
		ID: "coordinator", WorkflowID: wfID, RunID: parentRunID, Name: "coordinator",
		Status: string(core.TaskCompleted), Output: artifactData,
		CreatedAt: parentStartedAt, StartedAt: &parentStartedAt, FinishedAt: &finAt,
	}
	if parentStatus != store.RunCompleted {
		coordTask.Status = string(core.TaskFailed)
		coordTask.Error = parentMsg
	} else {
		if cErr := e.store.CompleteTask(pCtx, coordTask, store.ArtifactRecord{
			ID: core.NewID(), RunID: parentRunID, WorkflowID: wfID, TaskID: "coordinator",
			Name: "Merged Goal Result", Type: string(core.ArtifactTypeJSON), Data: artifactData, CreatedAt: finAt,
		}); cErr != nil {
			slog.Error("complete coordinator task", "parent_run_id", parentRunID, "error", cErr)
		}
	}
	parentWf := store.WorkflowRecord{ID: wfID, Name: "Goal Coordinator", RunID: parentRunID, Status: wfStatus, FinishedAt: &finAt}
	if fErr := e.store.FinishRun(pCtx, parentWf, parentStatus, parentMsg); fErr != nil {
		slog.Error("finish coordinator run", "parent_run_id", parentRunID, "error", fErr)
	}
}

func (e *Executor) finishCoordinatedRun(ctx context.Context, workflow store.WorkflowRecord, outcome error) error {
	finished := time.Now().UTC()
	workflow.FinishedAt = &finished
	workflow.Status = "COMPLETED"
	status, message := store.RunCompleted, ""
	if outcome != nil {
		workflow.Status = "FAILED"
		status, message = store.RunFailed, observer.RedactString(outcome.Error())
		if errors.Is(outcome, context.Canceled) {
			status = store.RunCanceled
		}
	}
	persist, stop := persistenceContext(ctx)
	defer stop()
	if err := e.store.FinishRun(persist, workflow, status, message); err != nil {
		return errors.Join(outcome, fmt.Errorf("finish coordinated run %s: %w", workflow.RunID, err))
	}
	return outcome
}
