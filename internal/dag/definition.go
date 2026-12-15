package dag

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

const (
	MaxTasks   = 1000
	MaxRetries = 20
	MaxTimeout = 24 * time.Hour
)

func ValidID(id string) bool {
	return id != "" && id != "." && id != ".." && len(id) <= 255 &&
		!strings.ContainsAny(id, "/?#\\") && strings.IndexFunc(id, unicode.IsSpace) < 0 &&
		strings.IndexFunc(id, unicode.IsControl) < 0
}

func ValidateDefinition(workflow *core.Workflow) error {
	if !ValidID(workflow.ID) || strings.TrimSpace(workflow.Name) == "" {
		return fmt.Errorf("valid workflow ID and name are required")
	}
	tasks := workflow.GetTasks()
	if len(tasks) > MaxTasks {
		return fmt.Errorf("workflow may have at most %d tasks", MaxTasks)
	}
	if workflow.Timeout < 0 || workflow.Timeout > MaxTimeout || !validPolicy(workflow.FailurePolicy) {
		return fmt.Errorf("invalid workflow timeout or failure policy")
	}
	totalWork := 0
	for _, id := range slices.Sorted(maps.Keys(tasks)) {
		task := tasks[id]
		if !ValidID(task.ID) || strings.TrimSpace(task.Name) == "" {
			return fmt.Errorf("valid task ID and name are required")
		}
		if !validPolicy(task.FailurePolicy) || task.Timeout < 0 || task.Timeout > MaxTimeout {
			return fmt.Errorf("task %s has invalid timeout or failure policy", task.ID)
		}
		if task.RetryPolicy != nil && (task.RetryPolicy.MaxRetries < 0 || task.RetryPolicy.MaxRetries > MaxRetries) {
			return fmt.Errorf("task %s retries must be between 0 and %d", task.ID, MaxRetries)
		}
		if _, reserved := task.Input["dep_outputs"]; reserved {
			return fmt.Errorf("task %s uses reserved input dep_outputs", task.ID)
		}
		dependencies := make(map[string]bool, len(task.Dependencies))
		for _, id := range task.Dependencies {
			if dependencies[id] {
				return fmt.Errorf("task %s has duplicate dependency %q", task.ID, id)
			}
			dependencies[id] = true
		}
		if _, reserved := task.Input["iteration_item"]; reserved {
			return fmt.Errorf("task %s uses reserved input iteration_item", task.ID)
		}
		if _, reserved := task.Input["iteration_index"]; reserved {
			return fmt.Errorf("task %s uses reserved input iteration_index", task.ID)
		}
		if err := task.Options.Validate(dependencies); err != nil {
			return fmt.Errorf("task %s: %w", task.ID, err)
		}
		units := 1
		if task.Options != nil && task.Options.ForEach != nil {
			units = task.Options.ForEach.Limit
		}
		totalWork += units
		if totalWork > core.MaxWorkflowIterations {
			return fmt.Errorf("workflow exceeds its %d-task iteration budget", core.MaxWorkflowIterations)
		}
		for _, field := range slices.Sorted(maps.Keys(task.OutputSchema)) {
			kind := task.OutputSchema[field]
			switch kind {
			case "string", "int", "bool", "map":
			default:
				return fmt.Errorf("task %s field %s has unsupported type %q", task.ID, field, kind)
			}
		}
	}
	return NewValidator().Validate(workflow)
}

func validPolicy(policy core.FailurePolicy) bool {
	return policy == "" || policy == core.FailurePolicyFailFast || policy == core.FailurePolicyContinueOnFailure
}
