package store

import (
	"context"
	"fmt"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

func (m *MemoryStore) SaveDefinition(ctx context.Context, def Definition, replace bool) error {
	if err := def.validate(); err != nil {
		return err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.saveDefinitionLocked(def, replace)
}

func (m *MemoryStore) saveDefinitionLocked(def Definition, replace bool) error {
	id := def.Workflow.ID
	old, exists := m.workflows[id]
	switch {
	case exists && !replace:
		return fmt.Errorf("%w: workflow %s", ErrConflict, id)
	case !exists && replace:
		return fmt.Errorf("%w: workflow %s", ErrNotFound, id)
	case exists:
		def.Workflow.CreatedAt = old.CreatedAt
	}
	for _, agent := range def.Agents {
		agent.Tools = core.DeepCopyStringSlice(agent.Tools)
		agent.Config = core.DeepCopyMap(agent.Config)
		m.agents[agent.ID] = agent
	}
	m.setExecutionLocked(def.Workflow, def.Tasks, false)
	return nil
}

func (m *MemoryStore) PrepareExecution(ctx context.Context, workflow WorkflowRecord, tasks []TaskRecord, resume bool) error {
	if err := (Definition{Workflow: workflow, Tasks: tasks}).validate(); err != nil {
		return err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	m.setExecutionLocked(workflow, tasks, resume)
	return nil
}

func (m *MemoryStore) setExecutionLocked(workflow WorkflowRecord, tasks []TaskRecord, resume bool) {
	if !resume {
		m.clearExecutionLocked(workflow.ID)
	}
	m.workflows[workflow.ID] = copyWorkflow(workflow)
	next := make(map[string]TaskRecord, len(tasks))
	for _, task := range tasks {
		next[task.ID] = deepCopyTask(task)
	}
	m.tasks[workflow.ID] = next
}

func (m *MemoryStore) clearExecutionLocked(workflowID string) {
	for id, artifact := range m.artifacts {
		if artifact.WorkflowID == workflowID {
			delete(m.artifacts, id)
		}
	}
	delete(m.checkpoints, workflowID)
}

func (m *MemoryStore) CompleteTask(ctx context.Context, task TaskRecord, artifact ArtifactRecord) error {
	if task.ID != artifact.TaskID || task.WorkflowID != artifact.WorkflowID {
		return fmt.Errorf("%w: artifact owner does not match task", ErrInvalid)
	}
	if _, err := encodeJSONFields(task); err != nil {
		return err
	}
	if _, err := encodeJSONFields(artifact); err != nil {
		return err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if task.RunID != "" {
		if artifact.RunID != task.RunID {
			return ErrConflict
		}
		r, err := m.runTaskLocked(task)
		if err != nil {
			return err
		}
		if _, exists := r.artifacts[artifact.ID]; exists {
			return ErrConflict
		}
		m.setRunTaskLocked(r, task)
		r.artifacts[artifact.ID] = cloneArtifact(artifact)
		if r.record.Projected && m.workflows[task.WorkflowID].RunID == task.RunID {
			m.artifacts[artifact.ID] = cloneArtifact(artifact)
		}
		return nil
	}
	workflowTasks := m.tasks[task.WorkflowID]
	if _, exists := workflowTasks[task.ID]; !exists {
		return fmt.Errorf("%w: task %s", ErrNotFound, task.ID)
	}
	workflowTasks[task.ID] = deepCopyTask(task)
	artifact.Data = core.DeepCopyValue(artifact.Data)
	artifact.Metadata = core.DeepCopyMap(artifact.Metadata)
	m.artifacts[artifact.ID] = artifact
	return nil
}

func (m *MemoryStore) UpdateTask(ctx context.Context, record TaskRecord) error {
	if _, err := encodeJSONFields(record); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if record.RunID == "" {
		return m.updateTaskProjection(ctx, record)
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	r, err := m.runTaskLocked(record)
	if err != nil {
		return err
	}
	m.setRunTaskLocked(r, record)
	return nil
}
