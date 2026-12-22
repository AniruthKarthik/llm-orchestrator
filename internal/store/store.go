package store

import (
	"context"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

type Store interface {
	FileStore
	WorkspaceID() string
	RunStore
	ActionStore
	BudgetStore
	WorkerStore
	CatalogStore
	ToolStore
	MCPServerStore
	HandoffStore
	ModelConnectionStore
	ConnectorStore
	ChannelStore
	VoiceStore
	DomainMemoryStore
	ScheduleStore
	EventTriggerStore
	KnowledgeStore
	TemplateStore
	AppStore
	MemberStore
	CredentialStore
	ReadMetrics(context.Context) (Metrics, error)
	ReadTokenTotals(context.Context) ([]TokenTotals, error)
	ListOverdueWorkflows(context.Context, time.Time) ([]OverdueWorkflow, error)
	SaveDefinition(ctx context.Context, definition Definition, replace bool) error
	PrepareExecution(ctx context.Context, workflow WorkflowRecord, tasks []TaskRecord, resume bool) error
	CompleteTask(ctx context.Context, task TaskRecord, artifact ArtifactRecord) error
	SaveWorkflow(ctx context.Context, workflow WorkflowRecord) error
	UpdateWorkflow(ctx context.Context, workflow WorkflowRecord) error
	GetWorkflow(ctx context.Context, workflowID string) (WorkflowRecord, error)
	SaveTask(ctx context.Context, task TaskRecord) error
	UpdateTask(ctx context.Context, task TaskRecord) error
	GetTask(ctx context.Context, workflowID string, taskID string) (TaskRecord, error)
	GetWorkflowTasks(ctx context.Context, workflowID string) ([]TaskRecord, error)

	ListTasksByStatus(ctx context.Context, statuses ...string) ([]TaskRecord, error)

	DeleteTask(ctx context.Context, workflowID string, taskID string) error
	SaveCheckpoint(ctx context.Context, checkpoint CheckpointRecord) error
	GetLatestCheckpoint(ctx context.Context, workflowID string) (CheckpointRecord, error)

	ListWorkflows(ctx context.Context) ([]WorkflowRecord, error)
	ListWorkflowPage(ctx context.Context, after, search string, limit int) ([]WorkflowRecord, error)
	ListQueuePage(ctx context.Context, after QueueCursor, search string, limit int) ([]QueueEntry, error)

	SaveAgent(ctx context.Context, agent AgentRecord) error
	GetAgent(ctx context.Context, agentID string) (AgentRecord, error)
	ListAgents(ctx context.Context) ([]AgentRecord, error)

	SaveArtifact(ctx context.Context, artifact ArtifactRecord) error
	GetArtifact(ctx context.Context, artifactID string) (ArtifactRecord, error)
	ListArtifactsByWorkflow(ctx context.Context, workflowID string) ([]ArtifactRecord, error)
	ListAllArtifacts(ctx context.Context) ([]ArtifactRecord, error)

	SaveEvent(ctx context.Context, event EventRecord) error
	ListEvents(ctx context.Context, workflowID string, limit int) ([]EventRecord, error)
	ReadEventPage(ctx context.Context, workflowID string, after *int64, limit int) (EventPage, error)

	DeleteWorkflow(ctx context.Context, workflowID string) error
}

func WorkflowToRecord(
	workflow *core.Workflow,
) WorkflowRecord {
	if workflow == nil {
		return WorkflowRecord{}
	}

	workflow = workflow.SnapshotMetadata()
	return WorkflowRecord{
		ID:            workflow.ID,
		RunID:         workflow.RunID,
		Name:          workflow.Name,
		Description:   workflow.Description,
		Status:        string(workflow.Status),
		FailurePolicy: workflow.FailurePolicy,
		CreatedAt:     workflow.CreatedAt,
		FinishedAt:    workflow.FinishedAt,
		StartedAt:     workflow.StartedAt,
		Timeout:       workflow.Timeout,
	}
}

func TaskToRecord(workflowID string, task *core.Task) TaskRecord {
	task = task.Snapshot()
	return TaskRecord{
		Options: task.Options, SkipReason: task.SkipReason,
		ID:               task.ID,
		WorkflowID:       workflowID,
		RunID:            task.RunID,
		Name:             task.Name,
		Description:      task.Description,
		Status:           string(task.Status),
		FailurePolicy:    task.FailurePolicy,
		Error:            task.Error,
		Input:            task.Input,
		Output:           task.Output,
		Dependencies:     task.Dependencies,
		CreatedAt:        task.CreatedAt,
		StartedAt:        task.StartedAt,
		FinishedAt:       task.FinishedAt,
		Timeout:          task.Timeout,
		OutputSchema:     task.OutputSchema,
		RetryPolicy:      task.RetryPolicy,
		Attempt:          task.Attempt,
		AgentID:          task.AgentID,
		Provider:         task.Provider,
		Model:            task.Model,
		RequiresApproval: task.RequiresApproval,
	}
}

func RecordToWorkflow(workflow WorkflowRecord, tasks []TaskRecord) *core.Workflow {
	workflow = copyWorkflow(workflow)
	runtimeTasks := make(map[string]*core.Task)

	for _, task := range tasks {
		task.WorkflowID = workflow.ID
		runtimeTasks[task.ID] = RecordToTask(task)
	}

	return &core.Workflow{
		ID:            workflow.ID,
		RunID:         workflow.RunID,
		Name:          workflow.Name,
		Description:   workflow.Description,
		Status:        core.WorkflowStatus(workflow.Status),
		FailurePolicy: workflow.FailurePolicy,
		Tasks:         runtimeTasks,
		CreatedAt:     workflow.CreatedAt,
		StartedAt:     workflow.StartedAt,
		FinishedAt:    workflow.FinishedAt,
		Timeout:       workflow.Timeout,
	}
}

func RecordToTask(task TaskRecord) *core.Task {
	task = deepCopyTask(task)
	return &core.Task{
		Options: task.Options, SkipReason: task.SkipReason,
		ID:               task.ID,
		WorkflowID:       task.WorkflowID,
		RunID:            task.RunID,
		FailurePolicy:    task.FailurePolicy,
		Name:             task.Name,
		Description:      task.Description,
		Status:           core.TaskStatus(task.Status),
		Error:            task.Error,
		Input:            task.Input,
		Output:           task.Output,
		Dependencies:     task.Dependencies,
		CreatedAt:        task.CreatedAt,
		StartedAt:        task.StartedAt,
		FinishedAt:       task.FinishedAt,
		Timeout:          task.Timeout,
		OutputSchema:     task.OutputSchema,
		RetryPolicy:      task.RetryPolicy,
		Attempt:          task.Attempt,
		AgentID:          task.AgentID,
		Provider:         task.Provider,
		Model:            task.Model,
		RequiresApproval: task.RequiresApproval,
	}
}

func AgentToRecord(agent *agents.Agent) AgentRecord {
	return AgentRecord{
		ID:           agent.ID,
		Name:         agent.Name,
		Description:  agent.Description,
		Role:         string(agent.Role),
		SystemPrompt: agent.SystemPrompt,
		Model:        agent.Model,
		Provider:     agent.Provider,
		Tools:        core.DeepCopyStringSlice(agent.Tools),
		Config:       core.DeepCopyMap(agent.Config),
	}
}

func RecordToAgent(record AgentRecord) *agents.Agent {
	return &agents.Agent{
		ID: record.ID, Name: record.Name, Description: record.Description, Role: agents.AgentRole(record.Role),
		SystemPrompt: record.SystemPrompt, Model: record.Model, Provider: record.Provider,
		Tools: core.DeepCopyStringSlice(record.Tools), Config: core.DeepCopyMap(record.Config),
	}
}

func ArtifactToRecord(artifact *core.Artifact) ArtifactRecord {
	return ArtifactRecord{
		ID:         artifact.ID,
		WorkflowID: artifact.WorkflowID,
		RunID:      artifact.RunID,
		TaskID:     artifact.TaskID,
		Name:       artifact.Name,
		Type:       string(artifact.Type),
		Data:       core.DeepCopyValue(artifact.Data),
		Metadata:   core.DeepCopyMap(artifact.Metadata),
		CreatedAt:  artifact.CreatedAt,
	}
}

func RecordToArtifact(a ArtifactRecord) *core.Artifact {
	return &core.Artifact{
		ID: a.ID, WorkflowID: a.WorkflowID, RunID: a.RunID, TaskID: a.TaskID, Name: a.Name,
		Type: core.ArtifactType(a.Type), Data: core.DeepCopyValue(a.Data),
		Metadata: core.DeepCopyMap(a.Metadata), CreatedAt: a.CreatedAt,
	}
}
