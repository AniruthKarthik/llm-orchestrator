package core

import (
	"fmt"
	"math"
	"sync"
	"time"
)

type TaskStatus string

const (
	TaskPending            TaskStatus = "PENDING"
	TaskSkipped            TaskStatus = "SKIPPED"
	TaskCanceled           TaskStatus = "CANCELED"
	TaskRunning            TaskStatus = "RUNNING"
	TaskCompleted          TaskStatus = "COMPLETED"
	TaskFailed             TaskStatus = "FAILED"
	TaskWaitingForApproval TaskStatus = "WAITING_FOR_APPROVAL"
)

type Task struct {
	Options     *ExecutionOptions
	SkipReason  string
	RunID       string
	ID          string
	WorkflowID  string
	Name        string
	Description string
	Input       map[string]any
	Output      map[string]any
	Status      TaskStatus
	Error       string
	CreatedAt   time.Time
	StartedAt   *time.Time
	FinishedAt  *time.Time

	Dependencies []string

	RetryPolicy   *RetryPolicy
	FailurePolicy FailurePolicy
	Attempt       int

	Timeout      time.Duration
	OutputSchema map[string]string // Key: field name, Value: expected type (e.g., "string", "int", "bool")
	AgentID      string            // Optional: ID of the agent assigned to this task
	Provider     string            // Optional: Explicitly assigned provider
	Model        string            // Optional: Explicitly assigned model

	RequiresApproval bool // If true, task will wait for human approval before finishing or starting

	mu sync.RWMutex
}

func (t *Task) WithAgentID(id string) *Task {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.AgentID = id
	return t
}

func NewTask(
	id string,
	workflowID string,
	name string,
	desc string,
	input map[string]any,
	dependencies []string,
) *Task {
	return &Task{
		ID:           id,
		WorkflowID:   workflowID,
		Name:         name,
		Description:  desc,
		Input:        DeepCopyMap(input),
		Dependencies: DeepCopyStringSlice(dependencies),
		Status:       TaskPending,
		Error:        "",
		CreatedAt:    time.Now(),
		Output:       make(map[string]any),
	}
}

func (t *Task) WithRetryPolicy(p RetryPolicy) *Task {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.RetryPolicy = &p
	return t
}

func (t *Task) WithFailurePolicy(p FailurePolicy) *Task {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.FailurePolicy = p
	return t
}

func (t *Task) GetFailurePolicy() FailurePolicy {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.FailurePolicy
}

func (t *Task) WithOutputSchema(schema map[string]string) *Task {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.OutputSchema = DeepCopyStringMap(schema)
	return t
}

func (t *Task) SetAttempt(attempt int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.Attempt = attempt
}

func (t *Task) ValidateOutput(output map[string]any) error {
	t.mu.RLock()
	defer t.mu.RUnlock()

	if t.OutputSchema == nil {
		return nil
	}

	for field, expectedType := range t.OutputSchema {
		val, exists := output[field]
		if !exists {
			return fmt.Errorf("missing required output field: %s", field)
		}

		switch expectedType {
		case "string":
			if _, ok := val.(string); !ok {
				return fmt.Errorf("field %s: expected string, got %T", field, val)
			}
		case "int":
			// Handle different int types that might come from JSON unmarshaling or direct assignment
			switch n := val.(type) {
			case int, int32, int64:
			case float64:
				if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n {
					return fmt.Errorf("field %s: expected a finite integer", field)
				}
				// float64 is common if the output came from JSON
			default:
				return fmt.Errorf("field %s: expected int, got %T", field, val)
			}
		case "bool":
			if _, ok := val.(bool); !ok {
				return fmt.Errorf("field %s: expected bool, got %T", field, val)
			}
		case "map":
			if _, ok := val.(map[string]any); !ok {
				return fmt.Errorf("field %s: expected map, got %T", field, val)
			}
		default:
			return fmt.Errorf("field %s: unsupported output type %q", field, expectedType)
		}
	}

	return nil
}

func (t *Task) WithApproval(required bool) *Task {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.RequiresApproval = required
	return t
}

func (t *Task) WaitForApproval() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.Status != TaskRunning {
		return fmt.Errorf("cannot wait for approval in %s status", t.Status)
	}
	t.Status = TaskWaitingForApproval
	return nil
}

func (t *Task) Approve() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.Status != TaskWaitingForApproval {
		return fmt.Errorf("cannot approve task in %s status", t.Status)
	}
	t.Status = TaskRunning
	return nil
}

func (t *Task) Start() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.Status != TaskPending {
		return fmt.Errorf("cannot start task in %s status", t.Status)
	}
	t.Status = TaskRunning
	now := time.Now()
	t.StartedAt = &now
	return nil
}

func (t *Task) Complete(output map[string]any) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.Status != TaskRunning {
		return fmt.Errorf("cannot complete task in %s status", t.Status)
	}

	t.Output = DeepCopyMap(output)
	t.Status = TaskCompleted
	now := time.Now()
	t.FinishedAt = &now
	return nil
}

func (t *Task) Fail(err error) error {
	return t.EndUnsuccessfully(TaskFailed, err)
}

func (t *Task) EndUnsuccessfully(status TaskStatus, err error) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	switch t.Status {
	case TaskCompleted, TaskFailed, TaskSkipped, TaskCanceled:
		return fmt.Errorf("cannot finish task in %s status", t.Status)
	}
	if err != nil {
		t.Error = err.Error()
	} else {
		t.Error = "unknown error"
	}
	t.Status = status
	now := time.Now()
	t.FinishedAt = &now
	return nil
}

func (t *Task) IsFinished() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.Status == TaskCompleted || t.Status == TaskFailed || t.Status == TaskSkipped || t.Status == TaskCanceled
}

func (t *Task) CanRun(completed map[string]bool) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, depId := range t.Dependencies {
		if !completed[depId] {
			return false
		}
	}

	return true
}

func (t *Task) GetStatus() TaskStatus {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.Status
}

// SetInput sets a value in the task's input map in a thread safe manner.
// The map is lazily initialised if nil
func (t *Task) SetInput(key string, value any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Input == nil {
		t.Input = make(map[string]any)
	}
	t.Input[key] = value
}

func (t *Task) GetOutput() map[string]any {
	t.mu.RLock()
	defer t.mu.RUnlock()

	return DeepCopyMap(t.Output)
}

func (t *Task) GetError() string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.Error
}

func (t *Task) GetStartedAt() *time.Time {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.StartedAt == nil {
		return nil
	}
	cp := *t.StartedAt
	return &cp
}

func (t *Task) GetFinishedAt() *time.Time {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.FinishedAt == nil {
		return nil
	}
	cp := *t.FinishedAt
	return &cp
}

// Snapshot copies mutable task state while holding the task lock.
func (t *Task) Snapshot() *Task {
	t.mu.RLock()
	defer t.mu.RUnlock()
	var retry *RetryPolicy
	if t.RetryPolicy != nil {
		value := *t.RetryPolicy
		retry = &value
	}
	return &Task{
		ID: t.ID, WorkflowID: t.WorkflowID, RunID: t.RunID, Name: t.Name, Description: t.Description,
		Status: t.Status, Error: t.Error, SkipReason: t.SkipReason, CreatedAt: t.CreatedAt,
		StartedAt: cloneTime(t.StartedAt), FinishedAt: cloneTime(t.FinishedAt), Timeout: t.Timeout,
		Input: DeepCopyMap(t.Input), Output: DeepCopyMap(t.Output), Dependencies: DeepCopyStringSlice(t.Dependencies),
		OutputSchema: DeepCopyStringMap(t.OutputSchema), RetryPolicy: retry, Attempt: t.Attempt,
		FailurePolicy: t.FailurePolicy, AgentID: t.AgentID, Provider: t.Provider, Model: t.Model,
		RequiresApproval: t.RequiresApproval, Options: t.Options.Clone(),
	}
}

func cloneTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	result := *value
	return &result
}
