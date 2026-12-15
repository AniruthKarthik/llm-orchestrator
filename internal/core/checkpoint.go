package core

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"
)

// CheckpointData represents the serialized state of a workflow and its tasks.
type CheckpointData struct {
	Version    int                      `json:"version"`
	Definition string                   `json:"definition"`
	Workflow   *WorkflowSnapshot        `json:"workflow"`
	Tasks      map[string]*TaskSnapshot `json:"tasks,omitempty"`
	Stage      *int                     `json:"stage,omitempty"`
}

// WorkflowSnapshot represents the essential state of a workflow.
type WorkflowSnapshot struct {
	ID         string         `json:"id"`
	Status     WorkflowStatus `json:"status"`
	StartedAt  *time.Time     `json:"started_at"`
	FinishedAt *time.Time     `json:"finished_at"`
}

// TaskSnapshot represents the essential state of a task.
type TaskSnapshot struct {
	SkipReason string         `json:"skip_reason,omitempty"`
	ID         string         `json:"id"`
	Status     TaskStatus     `json:"status"`
	Output     map[string]any `json:"output"`
	Error      string         `json:"error"`
	StartedAt  *time.Time     `json:"started_at"`
	FinishedAt *time.Time     `json:"finished_at"`
	Attempt    int            `json:"attempt"`
}

// CreateCheckpoint generates a snapshot of the current workflow state.
func (w *Workflow) CreateCheckpoint() ([]byte, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()

	signature, err := w.checkpointDefinitionLocked()
	if err != nil {
		return nil, err
	}
	data := CheckpointData{
		Version: 1, Definition: signature,
		Workflow: &WorkflowSnapshot{
			ID:         w.ID,
			Status:     w.Status,
			StartedAt:  w.StartedAt,
			FinishedAt: w.FinishedAt,
		},
		Tasks: make(map[string]*TaskSnapshot),
	}

	for id, task := range w.Tasks {
		task.mu.RLock()
		data.Tasks[id] = &TaskSnapshot{
			ID:         task.ID,
			Status:     task.Status,
			Output:     DeepCopyMap(task.Output),
			Error:      task.Error,
			StartedAt:  task.StartedAt,
			FinishedAt: task.FinishedAt,
			Attempt:    task.Attempt,
			SkipReason: task.SkipReason,
		}
		task.mu.RUnlock()
	}

	return json.Marshal(data)
}

// NewRunCheckpoint builds a progress marker for runs that persist task state and outputs separately.
func (w *Workflow) NewRunCheckpoint() (CheckpointData, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	signature, err := w.checkpointDefinitionLocked()
	if err != nil {
		return CheckpointData{}, err
	}
	return CheckpointData{Version: 2, Definition: signature, Workflow: &WorkflowSnapshot{ID: w.ID, Status: w.Status}}, nil
}

// ValidateCheckpoint binds a snapshot to the current definition before resume.
func (w *Workflow) ValidateCheckpoint(stateData []byte) error {
	_, err := w.decodeCheckpoint(stateData)
	return err
}

func (w *Workflow) decodeCheckpoint(stateData []byte) (CheckpointData, error) {
	var data CheckpointData
	if err := json.Unmarshal(stateData, &data); err != nil {
		return data, fmt.Errorf("decode checkpoint: %w", err)
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	if data.Workflow == nil || data.Workflow.ID != w.ID {
		return data, fmt.Errorf("checkpoint does not match workflow %s", w.ID)
	}
	if data.Version == 2 {
		signature, err := w.checkpointDefinitionLocked()
		if err != nil {
			return data, err
		}
		if data.Stage == nil || *data.Stage < 0 || data.Definition != signature || len(data.Tasks) != 0 {
			return data, fmt.Errorf("invalid progress checkpoint for workflow %s", w.ID)
		}
		return data, nil
	}
	if len(data.Tasks) != len(w.Tasks) {
		return data, fmt.Errorf("checkpoint does not match workflow %s", w.ID)
	}
	for id := range w.Tasks {
		snapshot := data.Tasks[id]
		if snapshot == nil || snapshot.ID != id {
			return data, fmt.Errorf("invalid checkpoint task %s", id)
		}
		switch snapshot.Status {
		case TaskPending, TaskRunning, TaskCompleted, TaskFailed, TaskWaitingForApproval, TaskSkipped, TaskCanceled:
		default:
			return data, fmt.Errorf("invalid checkpoint status for task %s", id)
		}
	}
	switch data.Version {
	case 0:
		if data.Workflow.StartedAt == nil || w.StartedAt == nil || !data.Workflow.StartedAt.Truncate(time.Microsecond).Equal(w.StartedAt.Truncate(time.Microsecond)) {
			return data, fmt.Errorf("legacy checkpoint does not match the current execution")
		}
	case 1:
		signature, err := w.checkpointDefinitionLocked()
		if err != nil {
			return data, err
		}
		if data.Definition != signature {
			return data, fmt.Errorf("checkpoint belongs to a different workflow definition")
		}
	default:
		return data, fmt.Errorf("unsupported checkpoint version %d", data.Version)
	}
	return data, nil
}

// The caller holds the workflow lock. Execution state is omitted from the signature.
func (w *Workflow) checkpointDefinitionLocked() (string, error) {
	type definitionTask struct {
		Name, Description, AgentID, Provider, Model string
		Dependencies                                []string
		Input                                       map[string]any
		Schema                                      map[string]string
		Approval                                    bool
		Policy                                      FailurePolicy
		Retry                                       *RetryPolicy
		Timeout                                     time.Duration
		Options                                     *ExecutionOptions `json:",omitempty"`
	}
	tasks := make(map[string]definitionTask, len(w.Tasks))
	for id, task := range w.Tasks {
		task.mu.RLock()
		input := DeepCopyMap(task.Input)
		delete(input, "dep_outputs")
		dependencies := append([]string{}, task.Dependencies...)
		tasks[id] = definitionTask{
			task.Name, task.Description, task.AgentID, task.Provider, task.Model, dependencies,
			input, task.OutputSchema, task.RequiresApproval, task.FailurePolicy, task.RetryPolicy, task.Timeout, task.Options,
		}
		task.mu.RUnlock()
	}
	raw, err := json.Marshal(struct {
		ID, Name, Description string
		Tasks                 map[string]definitionTask
		Timeout               time.Duration
		Policy                FailurePolicy
	}{w.ID, w.Name, w.Description, tasks, w.Timeout, w.FailurePolicy})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

// RestoreFromCheckpoint restores snapshot state for callers without durable task records.
func (w *Workflow) RestoreFromCheckpoint(stateData []byte) error {
	data, err := w.decodeCheckpoint(stateData)
	if err != nil {
		return err
	}
	if data.Version == 2 {
		return fmt.Errorf("progress checkpoint requires durable task records")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.Status, w.StartedAt, w.FinishedAt = data.Workflow.Status, data.Workflow.StartedAt, data.Workflow.FinishedAt
	for id, snapshot := range data.Tasks {
		task := w.Tasks[id]
		task.mu.Lock()
		task.Status, task.Output, task.Error, task.SkipReason = snapshot.Status, snapshot.Output, snapshot.Error, snapshot.SkipReason
		task.StartedAt, task.FinishedAt, task.Attempt = snapshot.StartedAt, snapshot.FinishedAt, snapshot.Attempt
		if task.Status == TaskRunning {
			task.Status, task.StartedAt = TaskPending, nil
		}
		task.mu.Unlock()
	}
	return nil
}
