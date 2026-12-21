package executor

import (
	"context"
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
	MaxGoalTasks   = 16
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
}

type SpecialistSelection struct {
	Capability string `json:"capability"`
	AgentID    string `json:"agentId"`
	Version    int    `json:"version"`
	Reason     string `json:"reason"`
}

type GoalPlan struct {
	RunID       string                `json:"runId"`
	WorkflowID  string                `json:"workflowId"`
	Status      string                `json:"status"`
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

// StartGoal validates bounds, discovers authorized specialists by capability,
// persists the durable parent run, and launches parallel child runs.
func (e *Executor) StartGoal(ctx context.Context, req GoalRequest) (GoalPlan, error) {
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

	selections, missing, err := e.discoverSpecialists(ctx, req)
	if err != nil {
		return GoalPlan{}, err
	}
	if len(selections) == 0 {
		return GoalPlan{}, fmt.Errorf("%w: no authorized specialist available for %s", store.ErrNotFound, strings.Join(missing, ", "))
	}
	if req.FailurePolicy == core.FailurePolicyFailFast && len(missing) > 0 {
		return GoalPlan{}, fmt.Errorf("%w: missing specialists for capabilities: %s", store.ErrNotFound, strings.Join(missing, ", "))
	}

	now := time.Now().UTC()
	parentRunID := core.NewID()
	wfID := "goal-" + parentRunID
	actor := ActorFrom(ctx)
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
	if err := e.store.CreateRun(ctx, store.RunRecord{
		ID: parentRunID, WorkflowID: wfID, Status: store.RunQueued, CreatedAt: now, Definition: parentDef,
	}, []store.TaskRecord{parentTask}, nil); err != nil {
		return GoalPlan{}, err
	}
	if err := e.claimRun(ctx, parentWf, []store.TaskRecord{parentTask}, actor); err != nil {
		return GoalPlan{}, err
	}

	baseCtx, cancel := context.WithCancelCause(context.Background())
	goalCtx, stopTimer := context.WithTimeoutCause(baseCtx, time.Duration(req.TimeoutMs)*time.Millisecond, errGoalTimeout)
	e.mu.Lock()
	if e.stopping {
		e.mu.Unlock()
		stopTimer()
		cancel(errGoalCanceled)
		now := time.Now().UTC()
		parentWf.Status, parentWf.FinishedAt = store.RunCanceled, &now
		_ = e.store.FinishRun(ctx, parentWf, store.RunCanceled, "executor is shutting down")
		return GoalPlan{}, ErrShuttingDown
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
		e.runGoal(goalCtx, cancel, parentRunID, wfID, actor, now, req, runInput, selections, missing)
	}()

	return GoalPlan{
		RunID:       parentRunID,
		WorkflowID:  wfID,
		Status:      store.RunRunning,
		Selections:  selections,
		MissingCaps: missing,
	}, nil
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
	selections []SpecialistSelection, missing []string,
) {
	defer cancel(nil)

	type childOutcome struct {
		capName string
		output  map[string]any
		err     error
		handoff store.HandoffRecord
	}
	outcomes := make([]childOutcome, len(selections))
	var wg sync.WaitGroup
	var partialFail bool
	var mu sync.Mutex
	var firstErr error
	var totalTokens int64

	for i, sel := range selections {
		wg.Add(1)
		go func(idx int, sel SpecialistSelection) {
			defer wg.Done()
			childRunID := core.NewID()
			now := time.Now().UTC()
			handoff := store.HandoffRecord{
				ID:                   core.NewID(),
				ParentRunID:          parentRunID,
				ChildRunID:           childRunID,
				Depth:                req.Depth + 1,
				Capability:           sel.Capability,
				SelectedAgentID:      sel.AgentID,
				SelectedAgentVersion: sel.Version,
				Goal:                 req.Goal,
				Reason:               sel.Reason,
				Status:               store.HandoffDelegated,
				CreatedAt:            now,
			}
			persist, stop := persistenceContext(ctx)
			hRecErr := e.store.RecordHandoff(persist, handoff)
			stop()
			if hRecErr != nil {
				slog.Error("record coordination handoff", "parent_run_id", parentRunID, "child_run_id", childRunID, "error", hRecErr)
				mu.Lock()
				partialFail = true
				if firstErr == nil {
					firstErr = hRecErr
				}
				mu.Unlock()
				if req.FailurePolicy == core.FailurePolicyFailFast {
					cancel(errGoalFailFast)
				}
				outcomes[idx] = childOutcome{capName: sel.Capability, err: hRecErr, handoff: handoff}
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

			// Snapshot pinned AgentVersion and its SkillVersions into the child run.
			av, err := e.store.GetAgentVersion(ctx, sel.AgentID, sel.Version)
			var out map[string]any
			if err == nil {
				agRec := store.AgentRecord{
					ID: av.Spec.ID, Name: av.Spec.Name, Description: av.Spec.Description,
					Role: av.Spec.Role, SystemPrompt: av.Spec.SystemPrompt,
					Model: av.Spec.Model, Provider: av.Spec.Provider,
					Config: map[string]any{
						"version":         av.Version,
						"capabilities":    av.Spec.Capabilities,
						"credentialScope": av.Spec.CredentialScope,
						"skillRefs":       av.Spec.SkillRefs,
						"tools":           nil,
					},
				}
				var pinnedSkills []store.SkillVersion
				for _, ref := range av.Spec.SkillRefs {
					sv, sErr := e.store.GetSkillVersion(ctx, ref.ID, ref.Version)
					if sErr != nil {
						err = sErr
						break
					}
					pinnedSkills = append(pinnedSkills, sv)
				}
				if err == nil {
					childWfRec := store.WorkflowRecord{ID: wfID, Name: av.Spec.Name, Status: "RUNNING", RunID: childRunID, CreatedAt: now, StartedAt: &now}
					childTask := core.NewTask("task", wfID, av.Spec.Name, av.Spec.Description, map[string]any{"prompt": req.Goal, "capability": sel.Capability}, nil).WithAgentID(av.ID)
					childTask.RunID = childRunID
					childTaskRec := store.TaskToRecord(wfID, childTask)
					childDef := store.Definition{
						RequestedBy: actor,
						RunInput:    runInput,
						Skills:      pinnedSkills,
						Workflow:    childWfRec,
						Tasks:       []store.TaskRecord{childTaskRec},
						Agents:      []store.AgentRecord{agRec},
					}
					if cErr := e.store.CreateRun(ctx, store.RunRecord{
						ID: childRunID, WorkflowID: wfID, ParentID: parentRunID, Status: store.RunQueued, CreatedAt: now, Definition: childDef,
					}, []store.TaskRecord{childTaskRec}, nil); cErr != nil {
						err = cErr
					} else if sErr := e.claimRun(ctx, childWfRec, []store.TaskRecord{childTaskRec}, actor); sErr != nil {
						err = sErr
					} else if req.MaxTokens > 0 && func() bool {
						mu.Lock()
						defer mu.Unlock()
						return totalTokens >= req.MaxTokens
					}() {
						err = store.ErrBudgetExhausted
					} else {
						childExecCtx := NewExecutionContext(wfID, core.NewArtifactRegistry(), e.memoryRegistry, e.toolRegistry, e.toolPolicy)
						childExecCtx.requestedBy = actor
						childExecCtx.rootRunID = parentRunID
						childExecCtx.runInput = runInput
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
						// Enforce optional per-goal MaxTokens cap before finalizing the child run.
						if err == nil && req.MaxTokens > 0 {
							if usageEvents, uErr := e.store.ReadTrace(context.Background(), childRunID, "", 0, true); uErr == nil {
								var used int64
								for _, ue := range usageEvents {
									switch v := ue.Payload["total_tokens"].(type) {
									case float64:
										used += int64(v)
									case int:
										used += int64(v)
									case int64:
										used += v
									}
								}
								mu.Lock()
								totalTokens += used
								over := totalTokens > req.MaxTokens
								mu.Unlock()
								if over {
									err = store.ErrBudgetExhausted
								}
							}
						}
						// Record child run terminal state.
						finAt := time.Now().UTC()
						childWfRec.FinishedAt = &finAt
						childStatus, childMsg := store.RunCompleted, ""
						if err != nil {
							childMsg = observer.RedactString(err.Error())
							if errors.Is(err, context.Canceled) {
								childStatus = store.RunCanceled
							} else {
								childStatus = store.RunFailed
							}
							childWfRec.Status = "FAILED"
						} else {
							childWfRec.Status = "COMPLETED"
						}
						pCtx, pStop := persistenceContext(ctx)
						if fErr := e.store.FinishRun(pCtx, childWfRec, childStatus, childMsg); fErr != nil {
							slog.Error("finish coordination child run", "parent_run_id", parentRunID, "child_run_id", childRunID, "error", fErr)
						}
						pStop()
					}
				}
			}

			hStatus, hErr := store.HandoffCompleted, ""
			if err != nil {
				hErr = observer.RedactString(err.Error())
				if errors.Is(err, context.Canceled) {
					hStatus = store.HandoffCanceled
				} else {
					hStatus = store.HandoffFailed
				}
				mu.Lock()
				partialFail = true
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				if req.FailurePolicy == core.FailurePolicyFailFast {
					cancel(errGoalFailFast)
				}
			}
			pCtx, pStop := persistenceContext(ctx)
			if uErr := e.store.UpdateHandoff(pCtx, handoff.ID, hStatus, out, hErr); uErr != nil {
				slog.Error("update coordination handoff", "handoff_id", handoff.ID, "error", uErr)
			}
			pStop()
			handoff.Status, handoff.Output, handoff.Error = hStatus, out, hErr
			outcomes[idx] = childOutcome{capName: sel.Capability, output: out, err: err, handoff: handoff}
		}(i, sel)
	}
	wg.Wait()

	merged := make(map[string]any, len(outcomes))
	successCount := 0
	for _, o := range outcomes {
		if o.err == nil {
			merged[o.capName] = o.output
			successCount++
		} else {
			merged[o.capName] = map[string]any{"error": observer.RedactString(o.err.Error())}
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
	case successCount == 0:
		parentStatus, wfStatus, parentMsg = store.RunFailed, "FAILED", "all delegated specialists failed"
	}

	rawMerged, _ := json.Marshal(map[string]any{"merged": merged, "partialFailure": partialFail, "missingCapabilities": missing})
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
