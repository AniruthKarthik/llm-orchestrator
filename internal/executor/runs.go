package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/dag"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

// PrepareRun saves a queued run and its immutable definition before a caller acknowledges it.
func (r *Reservation) PrepareRun(ctx context.Context, id string, workflow *core.Workflow) (store.RunRecord, error) {
	if err := dag.ValidateDefinition(workflow); err != nil {
		return store.RunRecord{}, err
	}
	if len(workflow.Tasks) == 0 {
		return store.RunRecord{}, errors.New("workflow has no tasks")
	}
	definition, err := r.executor.snapshotDefinition(ctx, workflow)
	if err != nil {
		return store.RunRecord{}, err
	}
	return r.prepare(ctx, id, "", workflow, definition, true, nil)
}

// PrepareResume creates a continuation from a terminal run. The parent and its results remain immutable.
func (r *Reservation) PrepareResume(ctx context.Context, id string, parent store.RunDetail) (*core.Workflow, store.RunRecord, error) {
	workflow := store.RecordToWorkflow(parent.Definition.Workflow, parent.Tasks)
	switch parent.Status {
	case store.RunFailed, store.RunInterrupted, store.RunCanceled:
	default:
		return nil, store.RunRecord{}, fmt.Errorf("%w: execution cannot resume from %s", store.ErrConflict, parent.Status)
	}
	if parent.WorkflowID != r.id {
		return nil, store.RunRecord{}, store.ErrConflict
	}
	checkpoint, err := r.executor.store.GetRunCheckpoint(ctx, parent.ID)
	if err == nil {
		if err := workflow.ValidateCheckpoint(checkpoint.StateData); err != nil {
			return nil, store.RunRecord{}, err
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, store.RunRecord{}, err
	}
	workflow.ResetForRun(true)
	var artifacts []store.ArtifactRecord
	for _, artifact := range parent.Artifacts {
		if task, err := workflow.GetTask(artifact.TaskID); err == nil && task.GetStatus() == core.TaskCompleted {
			artifacts = append(artifacts, artifact)
		}
	}
	current, err := r.executor.store.GetWorkflow(ctx, r.id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, store.RunRecord{}, err
	}
	// Older runs and runs from deleted definitions can continue without replacing today's definition.
	projected := err == nil && current.RunID == parent.ID
	run, err := r.prepare(ctx, id, parent.ID, workflow, parent.Definition, projected, artifacts)
	return workflow, run, err
}

type actorKey struct{}

// WithActor associates an authenticated initiator with this submission only.
func WithActor(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, actorKey{}, id)
}

// ActorFrom returns the authenticated actor associated with ctx, if any.
func ActorFrom(ctx context.Context) string {
	actor, _ := ctx.Value(actorKey{}).(string)
	return actor
}

type runInputKey struct{}

// WithRunInput attaches validated per-run goal, event, file, and parameter inputs to a submission.
func WithRunInput(ctx context.Context, input *core.RunInput) context.Context {
	if input == nil {
		return ctx
	}
	return context.WithValue(ctx, runInputKey{}, input)
}

// RunInputFrom returns the per-run input attached to ctx, if any.
func RunInputFrom(ctx context.Context) *core.RunInput {
	input, _ := ctx.Value(runInputKey{}).(*core.RunInput)
	return input
}

func (r *Reservation) prepare(ctx context.Context, id, parentID string, workflow *core.Workflow, definition store.Definition, projected bool, artifacts []store.ArtifactRecord) (store.RunRecord, error) {
	e := r.executor
	e.mu.Lock()
	if r.used || r.preparing || r.run.ID != "" || !e.ownedLocked(r) || r.id != workflow.ID {
		e.mu.Unlock()
		return store.RunRecord{}, store.ErrConflict
	}
	r.preparing = true
	e.mu.Unlock()
	defer func() { e.mu.Lock(); r.preparing = false; e.mu.Unlock() }()
	if id == "" {
		id = core.NewID()
	}
	definition.RequestedBy, _ = ctx.Value(actorKey{}).(string)
	if runInput := RunInputFrom(ctx); runInput != nil {
		if err := runInput.Validate(e.store.WorkspaceID()); err != nil {
			return store.RunRecord{}, fmt.Errorf("%w: %v", store.ErrInvalid, err)
		}
		for _, handle := range runInput.Files {
			if _, err := e.store.ReadFile(ctx, handle); err != nil {
				return store.RunRecord{}, fmt.Errorf("%w: input file %s@v%d unavailable", store.ErrInvalid, handle.ID, handle.Version)
			}
		}
		definition.RunInput = runInput
	}
	run := store.RunRecord{
		ID: id, WorkflowID: workflow.ID, ParentID: parentID, Status: store.RunQueued,
		CreatedAt: time.Now().UTC(), Definition: definition, Projected: projected,
	}
	tasks := make([]store.TaskRecord, 0, len(workflow.Tasks))
	for _, task := range workflow.GetTasks() {
		record := store.TaskToRecord(workflow.ID, task)
		record.RunID = id
		tasks = append(tasks, record)
	}
	for i := range artifacts {
		artifacts[i].RunID, artifacts[i].ID = id, core.NewID()
	}
	if err := e.store.CreateRun(ctx, run, tasks, artifacts); err != nil {
		return store.RunRecord{}, err
	}
	workflow.RunID = id
	for _, task := range workflow.GetTasks() {
		task.RunID, task.WorkflowID = id, workflow.ID
	}
	e.mu.Lock()
	r.run, r.artifacts = run, artifacts
	e.mu.Unlock()
	return run, nil
}

func (e *Executor) snapshotDefinition(ctx context.Context, wf *core.Workflow) (store.Definition, error) {
	def := store.Definition{Workflow: store.WorkflowToRecord(wf)}
	def.Workflow.Status, def.Workflow.RunID = string(core.WorkflowPending), ""
	def.Workflow.StartedAt, def.Workflow.FinishedAt = nil, nil
	ids := make(map[string]bool)
	for _, task := range wf.GetTasks() {
		record := store.TaskToRecord(wf.ID, task)
		record.Status, record.Error, record.RunID, record.SkipReason = string(core.TaskPending), "", "", ""
		record.StartedAt, record.FinishedAt, record.Output, record.Attempt = nil, nil, nil, 0
		def.Tasks = append(def.Tasks, record)
		if task.AgentID != "" {
			ids[task.AgentID] = true
		}
	}
	sort.Slice(def.Tasks, func(i, j int) bool { return def.Tasks[i].ID < def.Tasks[j].ID })

	records := make(map[string]store.AgentRecord)
	for _, agent := range e.agentRegistry.List() {
		def.RoutingAgentIDs = append(def.RoutingAgentIDs, agent.ID)
		records[agent.ID] = store.AgentToRecord(agent)
	}
	if len(ids) > 0 {
		persisted, err := e.store.ListAgents(ctx)
		if err != nil {
			return def, fmt.Errorf("snapshot agents: %w", err)
		}
		for _, agent := range persisted {
			if ids[agent.ID] {
				records[agent.ID] = agent
			}
		}
	}
	for _, agent := range records {
		def.Agents = append(def.Agents, agent)
	}
	pinnedSkills := make(map[string]store.SkillVersion)
	resolvedSkills := make(map[core.SkillRef]store.SkillVersion)
	for i := range def.Agents {
		agent := &def.Agents[i]
		if refsRaw, ok := agent.Config["skillRefs"]; ok && refsRaw != nil {
			raw, err := json.Marshal(refsRaw)
			if err != nil {
				continue
			}
			var refs []core.SkillRef
			if json.Unmarshal(raw, &refs) != nil {
				continue
			}
			for j, ref := range refs {
				sv, found := resolvedSkills[ref]
				if !found {
					sv, err = e.store.GetSkillVersion(ctx, ref.ID, ref.Version)
					if err != nil {
						return def, fmt.Errorf("pin skill %s: %w", ref.ID, err)
					}
					resolvedSkills[ref] = sv
				}
				refs[j].Version = sv.Version
				key := fmt.Sprintf("%s@%d", sv.ID, sv.Version)
				pinnedSkills[key] = sv
			}
			agent.Config = core.DeepCopyMap(agent.Config)
			agent.Config["skillRefs"] = refs
		}
	}
	for _, sv := range pinnedSkills {
		def.Skills = append(def.Skills, sv)
	}
	sort.Slice(def.Skills, func(i, j int) bool {
		if def.Skills[i].ID == def.Skills[j].ID {
			return def.Skills[i].Version < def.Skills[j].Version
		}
		return def.Skills[i].ID < def.Skills[j].ID
	})
	sort.Strings(def.RoutingAgentIDs)
	sort.Slice(def.Agents, func(i, j int) bool { return def.Agents[i].ID < def.Agents[j].ID })
	return def, nil
}

func configureRunAgents(execCtx *ExecutionContext, def store.Definition) error {
	execCtx.routingAgents = agents.NewAgentRegistry()
	execCtx.configuredAgents = make(map[string]agentSelection, len(def.Agents))
	for _, record := range def.Agents {
		registry := agents.NewAgentRegistry()
		if err := registry.Register(store.RecordToAgent(record)); err != nil {
			return err
		}
		execCtx.configuredAgents[record.ID] = agentSelection{registry: registry}
	}
	for _, id := range def.RoutingAgentIDs {
		selected := execCtx.configuredAgents[id]
		if selected.registry == nil {
			continue
		}
		agent, _ := selected.registry.Get(id)
		if err := execCtx.routingAgents.Register(agent); err != nil {
			return err
		}
	}
	return nil
}

func (e *Executor) CancelRun(workflowID, runID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if cancel, ok := e.goalCancels[runID]; ok {
		cancel(errGoalCanceled)
		return nil
	}
	if r := e.reservations[workflowID]; r != nil && r.run.ID == runID {
		r.cancel()
		return nil
	}
	for _, r := range e.waiting[workflowID] {
		if r.run.ID == runID {
			r.cancel()
			return nil
		}
	}
	return store.ErrConflict
}

// RecoverQueued claims admissions that were durably accepted before a restart.
// RUNNING work is reconciled separately and is never automatically retried.

func (e *Executor) RecoverQueued(ctx context.Context) error {
	launch, _, err := e.PrepareQueued(ctx)
	if err != nil {
		return err
	}
	launch()
	return nil
}
func (e *Executor) PrepareQueued(ctx context.Context) (launch func(), discard func(), err error) {
	var reservations []*Reservation
	var workflows []*core.Workflow
	discard = func() {
		for _, r := range reservations {
			r.Release()
		}
	}
	defer func() {
		if err != nil {
			discard()
		}
	}()
	runs, err := e.store.QueuedRuns(ctx)
	if err != nil {
		return nil, discard, err
	}
	if len(runs) > maxWorkflowReservations {
		return nil, discard, ErrAtCapacity
	}
	for _, run := range runs {
		detail, err := e.store.GetRun(ctx, run.ID)
		if err != nil {
			return nil, discard, err
		}
		r, err := e.reserve(ctx, run.WorkflowID, true, true)
		if err != nil {
			return nil, discard, err
		}
		reservations = append(reservations, r)
		workflow := store.RecordToWorkflow(detail.Definition.Workflow, detail.Tasks)
		workflow.RunID = run.ID
		for _, task := range workflow.GetTasks() {
			task.RunID = run.ID
			task.WorkflowID = run.WorkflowID
		}
		e.mu.Lock()
		r.run, r.artifacts = detail.RunRecord, detail.Artifacts
		e.mu.Unlock()
		workflows = append(workflows, workflow)
	}
	launch = func() {
		for i, r := range reservations {
			workflow := workflows[i]
			go func() { defer r.Release(); _ = r.Execute(workflow) }()
		}
	}
	return launch, discard, nil
}
