package store

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"sync"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

type MemoryStore struct {
	files         map[string][]FileRecord
	revokedFiles  map[string]bool
	effects       map[string]ActionEffect
	budget        BudgetPolicy
	reservations  map[string]UsageReservation
	workers       map[string]ExternalWorker
	assignments   map[string]WorkerAssignment
	skillVersions map[string][]SkillVersion
	skillHeads    map[string]int
	agentVersions map[string][]AgentVersion
	agentHeads    map[string]int
	tools         map[string]ToolAction
	mcpServers    map[string]MCPServer
	handoffs      map[string]HandoffRecord
	modelConns    map[string]ModelConnection
	connectors        map[string]ConnectorGrant
	channelIdentities map[string]ChannelIdentity
	channelDeliveries map[string]string
	voiceSessions     map[string]VoiceSession
	domainMemories     map[string]core.MemoryRecord
	schedules          map[string]ScheduleRecord
	scheduleDeliveries map[string]ScheduleDelivery
	eventTriggers      map[string]EventTrigger
	triggerDeliveries  map[string]TriggerDelivery
	knowledgeDocs      map[string]KnowledgeDocument
	knowledgeChunks    map[string][]KnowledgeChunk
	templateVersions   map[string][]TemplateVersion
	templateHeads      map[string]TemplateHead
	templateInstances  map[string]TemplateInstance
	publishedApps      map[string]PublishedApp
	appReleases        map[string][]AppRelease
	appRuns            map[string]AppRun
	credentials        map[string][]byte
	members       map[string]Member
	workspace     string
	eventSequence int64
	tokenTotals   map[string]TokenTotals
	eventIDs      map[string]struct{}
	runs          map[string]*memoryRun
	workflows     map[string]WorkflowRecord
	tasks         map[string]map[string]TaskRecord
	checkpoints   map[string][]CheckpointRecord
	agents        map[string]AgentRecord
	artifacts     map[string]ArtifactRecord
	events        []EventRecord

	mutex sync.RWMutex
}

func copyWorkflow(workflow WorkflowRecord) WorkflowRecord {
	workflow.StartedAt = copyTime(workflow.StartedAt)
	workflow.FinishedAt = copyTime(workflow.FinishedAt)
	return workflow
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		files: make(map[string][]FileRecord), revokedFiles: make(map[string]bool),
		effects:      make(map[string]ActionEffect),
		reservations: make(map[string]UsageReservation),
		workers:       make(map[string]ExternalWorker),
		assignments:   make(map[string]WorkerAssignment),
		skillVersions: make(map[string][]SkillVersion),
		skillHeads:    make(map[string]int),
		agentVersions: make(map[string][]AgentVersion),
		agentHeads:    make(map[string]int),
		tools:         make(map[string]ToolAction),
		mcpServers:    make(map[string]MCPServer),
		handoffs:      make(map[string]HandoffRecord),
		modelConns:    make(map[string]ModelConnection),
		connectors:        make(map[string]ConnectorGrant),
		channelIdentities: make(map[string]ChannelIdentity),
		channelDeliveries: make(map[string]string),
		voiceSessions:     make(map[string]VoiceSession),
		domainMemories:     make(map[string]core.MemoryRecord),
		schedules:          make(map[string]ScheduleRecord),
		scheduleDeliveries: make(map[string]ScheduleDelivery),
		eventTriggers:      make(map[string]EventTrigger),
		triggerDeliveries:  make(map[string]TriggerDelivery),
		knowledgeDocs:      make(map[string]KnowledgeDocument),
		knowledgeChunks:    make(map[string][]KnowledgeChunk),
		templateVersions:   make(map[string][]TemplateVersion),
		templateHeads:      make(map[string]TemplateHead),
		templateInstances:  make(map[string]TemplateInstance),
		publishedApps:      make(map[string]PublishedApp),
		appReleases:        make(map[string][]AppRelease),
		appRuns:            make(map[string]AppRun),
		credentials:        make(map[string][]byte),
		members:     make(map[string]Member),
		workspace:   DefaultWorkspace,
		tokenTotals: make(map[string]TokenTotals),
		eventIDs:    make(map[string]struct{}),
		runs:        make(map[string]*memoryRun),
		workflows:   make(map[string]WorkflowRecord),
		tasks:       make(map[string]map[string]TaskRecord),
		checkpoints: make(map[string][]CheckpointRecord),
		agents:      make(map[string]AgentRecord),
		artifacts:   make(map[string]ArtifactRecord),
		events:      make([]EventRecord, 0),
	}
}

func (m *MemoryStore) SaveWorkflow(
	ctx context.Context,
	workflow WorkflowRecord,
) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	m.workflows[workflow.ID] = copyWorkflow(workflow)

	if _, exists := m.tasks[workflow.ID]; !exists {
		m.tasks[workflow.ID] = make(map[string]TaskRecord)
	}

	return nil
}

func (m *MemoryStore) UpdateWorkflow(
	ctx context.Context,
	workflow WorkflowRecord,
) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	if _, exists := m.workflows[workflow.ID]; !exists {
		return fmt.Errorf(
			"%w: workflow %s", ErrNotFound, workflow.ID,
		)
	}

	m.workflows[workflow.ID] = copyWorkflow(workflow)

	return nil
}

func (m *MemoryStore) GetWorkflow(
	ctx context.Context,
	workflowID string,
) (WorkflowRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return WorkflowRecord{}, err
	}

	workflow, exists := m.workflows[workflowID]
	if !exists {
		return WorkflowRecord{}, fmt.Errorf(
			"%w: workflow %s",
			ErrNotFound, workflowID,
		)
	}

	return copyWorkflow(workflow), nil
}

func (m *MemoryStore) SaveTask(
	ctx context.Context,
	task TaskRecord,
) error {
	if _, err := encodeJSONFields(task); err != nil {
		return err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	if _, exists := m.workflows[task.WorkflowID]; !exists {
		return fmt.Errorf(
			"%w: workflow %s", ErrNotFound, task.WorkflowID,
		)
	}

	if _, exists := m.tasks[task.WorkflowID]; !exists {
		m.tasks[task.WorkflowID] = make(map[string]TaskRecord)
	}

	m.tasks[task.WorkflowID][task.ID] = deepCopyTask(task)

	return nil
}

func (m *MemoryStore) updateTaskProjection(
	ctx context.Context,
	task TaskRecord,
) error {
	if _, err := encodeJSONFields(task); err != nil {
		return err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	workflowTasks, exists := m.tasks[task.WorkflowID]
	if !exists {
		return fmt.Errorf(
			"%w: workflow tasks %s", ErrNotFound, task.WorkflowID,
		)
	}

	if _, exists := workflowTasks[task.ID]; !exists {
		return fmt.Errorf(
			"%w: task %s", ErrNotFound, task.ID,
		)
	}

	workflowTasks[task.ID] = deepCopyTask(task)

	return nil
}

func (m *MemoryStore) GetTask(
	ctx context.Context,
	workflowID string,
	taskID string,
) (TaskRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return TaskRecord{}, err
	}

	workflowTasks, exists := m.tasks[workflowID]
	if !exists {
		return TaskRecord{}, fmt.Errorf(
			"%w: workflow tasks %s", ErrNotFound, workflowID,
		)
	}

	task, exists := workflowTasks[taskID]
	if !exists {
		return TaskRecord{}, fmt.Errorf(
			"%w: task %s", ErrNotFound, taskID,
		)
	}

	return deepCopyTask(task), nil
}

func (m *MemoryStore) GetWorkflowTasks(
	ctx context.Context,
	workflowID string,
) ([]TaskRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	workflowTasks, exists := m.tasks[workflowID]
	if !exists {
		// Workflow exists but has no tasks yet — return empty slice, not error
		return []TaskRecord{}, nil
	}

	tasks := make([]TaskRecord, 0, len(workflowTasks))

	for _, task := range workflowTasks {
		tasks = append(tasks, deepCopyTask(task))
	}

	return tasks, nil
}

func (m *MemoryStore) ListTasksByStatus(ctx context.Context, statuses ...string) ([]TaskRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	list := make([]TaskRecord, 0)
	for _, workflowTasks := range m.tasks {
		for _, task := range workflowTasks {
			if slices.Contains(statuses, task.Status) {
				list = append(list, deepCopyTask(task))
			}
		}
	}

	return list, nil
}

func (m *MemoryStore) DeleteTask(ctx context.Context, workflowID string, taskID string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	workflowTasks, exists := m.tasks[workflowID]
	if !exists {
		return fmt.Errorf("%w: workflow tasks %s", ErrNotFound, workflowID)
	}

	if _, exists := workflowTasks[taskID]; !exists {
		return fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}

	delete(workflowTasks, taskID)
	return nil
}

func deepCopyTask(t TaskRecord) TaskRecord {
	cp := t
	cp.Options = t.Options.Clone()
	if t.Iteration != nil {
		value := *t.Iteration
		cp.Iteration = &value
	}
	cp.StartedAt, cp.FinishedAt = copyTime(t.StartedAt), copyTime(t.FinishedAt)
	cp.Input = core.DeepCopyMap(t.Input)
	cp.Output = core.DeepCopyMap(t.Output)
	cp.Dependencies = core.DeepCopyStringSlice(t.Dependencies)
	cp.OutputSchema = core.DeepCopyStringMap(t.OutputSchema)
	if t.RetryPolicy != nil {
		policy := *t.RetryPolicy
		cp.RetryPolicy = &policy
	}
	return cp
}

func (m *MemoryStore) SaveAgent(ctx context.Context, agent AgentRecord) error {
	if _, err := encodeJSONFields(agent.Config); err != nil {
		return err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	cp := agent
	cp.Tools = core.DeepCopyStringSlice(agent.Tools)
	cp.Config = core.DeepCopyMap(agent.Config)

	m.agents[agent.ID] = cp
	return nil
}

func (m *MemoryStore) GetAgent(ctx context.Context, agentID string) (AgentRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return AgentRecord{}, err
	}

	agent, exists := m.agents[agentID]
	if !exists {
		return AgentRecord{}, fmt.Errorf("%w: agent %s", ErrNotFound, agentID)
	}

	cp := agent
	cp.Tools = core.DeepCopyStringSlice(agent.Tools)
	cp.Config = core.DeepCopyMap(agent.Config)

	return cp, nil
}

func (m *MemoryStore) ListAgents(ctx context.Context) ([]AgentRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	list := make([]AgentRecord, 0, len(m.agents))
	for _, agent := range m.agents {
		cp := agent
		cp.Tools = core.DeepCopyStringSlice(agent.Tools)
		cp.Config = core.DeepCopyMap(agent.Config)
		list = append(list, cp)
	}

	return list, nil
}

func (m *MemoryStore) SaveArtifact(ctx context.Context, artifact ArtifactRecord) error {
	if _, err := encodeJSONFields(artifact.Data, artifact.Metadata); err != nil {
		return err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	cp := artifact
	cp.Data = core.DeepCopyValue(artifact.Data)
	cp.Metadata = core.DeepCopyMap(artifact.Metadata)

	m.artifacts[artifact.ID] = cp
	return nil
}

func (m *MemoryStore) GetArtifact(ctx context.Context, artifactID string) (ArtifactRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return ArtifactRecord{}, err
	}

	artifact, exists := m.artifacts[artifactID]
	if !exists {
		return ArtifactRecord{}, fmt.Errorf("%w: artifact %s", ErrNotFound, artifactID)
	}

	cp := artifact
	cp.Data = core.DeepCopyValue(artifact.Data)
	cp.Metadata = core.DeepCopyMap(artifact.Metadata)

	return cp, nil
}

func (m *MemoryStore) ListArtifactsByWorkflow(ctx context.Context, workflowID string) ([]ArtifactRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	list := make([]ArtifactRecord, 0)
	for _, artifact := range m.artifacts {
		if artifact.WorkflowID == workflowID {
			cp := artifact
			cp.Data = core.DeepCopyValue(artifact.Data)
			cp.Metadata = core.DeepCopyMap(artifact.Metadata)
			list = append(list, cp)
		}
	}

	return list, nil
}

func (m *MemoryStore) SaveCheckpoint(ctx context.Context, checkpoint CheckpointRecord) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	cp := checkpoint
	if checkpoint.StateData != nil {
		cp.StateData = make([]byte, len(checkpoint.StateData))
		copy(cp.StateData, checkpoint.StateData)
	}

	if checkpoint.RunID != "" {
		run := m.runs[checkpoint.RunID]
		if run == nil || run.record.WorkflowID != checkpoint.WorkflowID || run.record.Status != RunRunning {
			return ErrConflict
		}
		run.checkpoints = append(run.checkpoints, cp)
		if !run.record.Projected {
			return nil
		}
	}
	m.checkpoints[checkpoint.WorkflowID] = append(m.checkpoints[checkpoint.WorkflowID], cp)
	return nil
}

func (m *MemoryStore) GetLatestCheckpoint(ctx context.Context, workflowID string) (CheckpointRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return CheckpointRecord{}, err
	}

	checkpoints, exists := m.checkpoints[workflowID]
	if !exists || len(checkpoints) == 0 {
		return CheckpointRecord{}, fmt.Errorf("%w: checkpoint for workflow %s", ErrNotFound, workflowID)
	}

	cp := checkpoints[len(checkpoints)-1]
	if cp.StateData != nil {
		dataCopy := make([]byte, len(cp.StateData))
		copy(dataCopy, cp.StateData)
		cp.StateData = dataCopy
	}

	return cp, nil
}

func (m *MemoryStore) ListWorkflows(ctx context.Context) ([]WorkflowRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	workflows := make([]WorkflowRecord, 0, len(m.workflows))
	for _, w := range m.workflows {
		w = copyWorkflow(w)
		w.TaskCount = len(m.tasks[w.ID])
		workflows = append(workflows, w)
	}

	return workflows, nil
}

func (m *MemoryStore) ListAllArtifacts(ctx context.Context) ([]ArtifactRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	list := make([]ArtifactRecord, 0, len(m.artifacts))
	for _, artifact := range m.artifacts {
		cp := artifact
		cp.Data = core.DeepCopyValue(artifact.Data)
		cp.Metadata = core.DeepCopyMap(artifact.Metadata)
		list = append(list, cp)
	}
	return list, nil
}

func (m *MemoryStore) DeleteWorkflow(ctx context.Context, workflowID string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	if _, exists := m.workflows[workflowID]; !exists {
		return fmt.Errorf("%w: workflow %s", ErrNotFound, workflowID)
	}

	delete(m.workflows, workflowID)
	delete(m.tasks, workflowID)
	for id, instance := range m.templateInstances {
		if instance.WorkflowID == workflowID {
			delete(m.templateInstances, id)
		}
	}
	m.clearExecutionLocked(workflowID)
	filteredEvents := m.events[:0]
	for _, event := range m.events {
		if event.WorkflowID != workflowID || event.RunID != "" {
			filteredEvents = append(filteredEvents, event)
		}
	}
	m.events = filteredEvents
	return nil
}

func (m *MemoryStore) SaveEvent(ctx context.Context, event EventRecord) error {
	if _, err := encodeJSONFields(event.Payload); err != nil {
		return err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if event.RunID != "" {
		if r := m.runs[event.RunID]; r == nil || r.record.WorkflowID != event.WorkflowID {
			return ErrConflict
		}
	}
	m.appendEventLocked(event)
	return nil
}

func (m *MemoryStore) appendEventLocked(event EventRecord) {
	if _, exists := m.eventIDs[event.ID]; event.ID != "" && exists {
		return
	}
	if event.ID != "" {
		m.eventIDs[event.ID] = struct{}{}
	}
	m.eventSequence++
	event.Sequence = m.eventSequence
	event.Payload = core.DeepCopyMap(event.Payload)
	m.events = append(m.events, event)
	m.countTokensLocked(event)
}

func (m *MemoryStore) ListEvents(ctx context.Context, workflowID string, limit int) ([]EventRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if limit <= 0 {
		limit = 200
	}
	events := make([]EventRecord, 0, limit)
	for i := len(m.events) - 1; i >= 0 && len(events) < limit; i-- {
		event := m.events[i]
		if workflowID != "" && event.WorkflowID != workflowID {
			continue
		}
		cp := event
		cp.Payload = core.DeepCopyMap(event.Payload)
		events = append(events, cp)
	}

	sort.Slice(events, func(i, j int) bool {
		return events[i].Timestamp.Before(events[j].Timestamp)
	})
	return events, nil
}
