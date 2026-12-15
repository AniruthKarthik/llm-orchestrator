package core

import (
	"errors"
	"sync"
	"time"
)

type WorkflowStatus string

const (
	WorkflowPending   WorkflowStatus = "PENDING"
	WorkflowRunning   WorkflowStatus = "RUNNING"
	WorkflowCompleted WorkflowStatus = "COMPLETED"
	WorkflowFailed    WorkflowStatus = "FAILED"
)

type Workflow struct {
	RunID       string
	ID          string
	Name        string
	Description string

	Tasks  map[string]*Task
	Status WorkflowStatus

	CreatedAt  time.Time
	StartedAt  *time.Time
	FinishedAt *time.Time

	FailurePolicy FailurePolicy
	Timeout       time.Duration

	mu sync.RWMutex
}

func NewWorkflow(
	id string,
	name string,
	description string,
) *Workflow {
	newWorkflow := &Workflow{
		ID:            id,
		Name:          name,
		Description:   description,
		Status:        WorkflowPending,
		CreatedAt:     time.Now(),
		Tasks:         map[string]*Task{},
		FailurePolicy: FailurePolicyFailFast,
	}

	return newWorkflow
}

func (w *Workflow) WithFailurePolicy(p FailurePolicy) *Workflow {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.FailurePolicy = p
	return w
}

func (w *Workflow) GetFailurePolicy() FailurePolicy {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.FailurePolicy
}

func (w *Workflow) AddTask(task *Task) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if task == nil {
		return errors.New("task is nil")
	}

	if _, exists := w.Tasks[task.ID]; exists {
		return errors.New("task already exists")
	}

	w.Tasks[task.ID] = task

	return nil
}

func (w *Workflow) GetTask(id string) (*Task, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()

	task, exists := w.Tasks[id]
	if !exists {
		return nil, errors.New("task not found")
	}

	return task, nil
}

func (w *Workflow) Start() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.Status != WorkflowPending {
		return errors.New("cannot start workflow that is not pending")
	}

	w.Status = WorkflowRunning
	t := time.Now()
	w.StartedAt = &t
	return nil
}

func (w *Workflow) Complete() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.Status != WorkflowRunning {
		return errors.New("cannot complete workflow that is not running")
	}

	w.Status = WorkflowCompleted
	t := time.Now()
	w.FinishedAt = &t
	return nil
}

func (w *Workflow) Fail() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.Status == WorkflowCompleted || w.Status == WorkflowFailed {
		return errors.New("cannot fail workflow that is already finished")
	}

	w.Status = WorkflowFailed
	t := time.Now()
	w.FinishedAt = &t
	return nil
}

func (w *Workflow) ReadyTasks() []*Task {
	w.mu.RLock()
	defer w.mu.RUnlock()

	var ready []*Task

	completed := make(map[string]bool)

	for _, task := range w.Tasks {
		if task.GetStatus() == TaskCompleted {
			completed[task.ID] = true
		}
	}

	for _, task := range w.Tasks {
		if task.GetStatus() != TaskPending {
			continue
		}

		if task.CanRun(completed) {
			ready = append(ready, task)
		}
	}

	return ready
}

func (w *Workflow) AllTasksFinished() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()

	for _, task := range w.Tasks {
		if !task.IsFinished() {
			return false
		}
	}

	return true
}

func (w *Workflow) HasFailures() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()

	for _, task := range w.Tasks {
		if task.GetStatus() == TaskFailed {
			return true
		}
	}

	return false
}

func (w *Workflow) GetTasks() map[string]*Task {
	w.mu.RLock()
	defer w.mu.RUnlock()

	tasks := make(map[string]*Task, len(w.Tasks))
	for k, v := range w.Tasks {
		tasks[k] = v
	}

	return tasks
}

// ResetForRun initializes a fresh run or retains completed tasks for explicit resume.
func (w *Workflow) ResetForRun(resume bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.Status, w.StartedAt, w.FinishedAt = WorkflowPending, nil, nil
	w.RunID = ""
	for _, task := range w.Tasks {
		task.mu.Lock()
		task.RunID = ""
		if !resume || task.Status != TaskCompleted {
			task.Status, task.StartedAt, task.FinishedAt = TaskPending, nil, nil
			task.Output, task.Error, task.Attempt, task.SkipReason = nil, "", 0, ""
		}
		// Older executions persisted injected dependency outputs in the definition.
		delete(task.Input, "dep_outputs")
		task.mu.Unlock()
	}
}

// SnapshotMetadata copies workflow state without pulling in task outputs.
func (w *Workflow) SnapshotMetadata() *Workflow {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return &Workflow{
		ID: w.ID, RunID: w.RunID, Name: w.Name, Description: w.Description, Status: w.Status,
		CreatedAt: w.CreatedAt, StartedAt: cloneTime(w.StartedAt), FinishedAt: cloneTime(w.FinishedAt),
		Timeout: w.Timeout, FailurePolicy: w.FailurePolicy,
	}
}
