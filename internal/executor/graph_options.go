package executor

import (
	"context"
	"fmt"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

func taskGate(workflow *core.Workflow, task *core.Task) (string, error) {
	options := task.Options
	completed, conditional := 0, 0
	for _, id := range task.Dependencies {
		parent, err := workflow.GetTask(id)
		if err != nil {
			return "", err
		}
		switch {
		case parent.GetStatus() == core.TaskCompleted:
			completed++
		case parent.GetStatus() == core.TaskSkipped && parent.SkipReason == core.SkipCondition:
			conditional++
		default:
			return core.SkipDependency, fmt.Errorf("dependency %s did not complete", id)
		}
	}
	if conditional > 0 && (options == nil || options.Join != "any" || completed == 0) {
		return core.SkipCondition, fmt.Errorf("a dependency was skipped by a branch condition")
	}
	if options == nil {
		return "", nil
	}
	if options.When != nil {
		parent, err := workflow.GetTask(options.When.Source.TaskID)
		if err != nil {
			return "", err
		}
		if parent.GetStatus() != core.TaskCompleted {
			return core.SkipCondition, fmt.Errorf("branch source %s was skipped", parent.ID)
		}
		matched, err := options.When.Matches(parent.GetOutput())
		if err != nil {
			return "", fmt.Errorf("evaluate branch condition: %w", err)
		}
		if !matched {
			return core.SkipCondition, fmt.Errorf("branch condition did not match")
		}
	}
	if options.ForEach != nil {
		parent, err := workflow.GetTask(options.ForEach.Source.TaskID)
		if err != nil {
			return "", err
		}
		if parent.GetStatus() != core.TaskCompleted {
			return core.SkipCondition, fmt.Errorf("iteration source %s was skipped", parent.ID)
		}
	}
	return "", nil
}

func (e *Executor) executeTaskBody(ctx context.Context, ec *ExecutionContext, workflow *core.Workflow, task *core.Task, handler TaskHandler, inputs map[string]any) (map[string]any, error) {
	if task.Options == nil || task.Options.ForEach == nil {
		return e.executeGovernedItem(ctx, ec, workflow, task, handler, inputs, nil, nil)
	}
	each := task.Options.ForEach
	source, err := workflow.GetTask(each.Source.TaskID)
	if err != nil {
		return nil, err
	}
	items, err := each.Items(source.GetOutput())
	if err != nil {
		return nil, err
	}
	results := make([]any, 0, len(items))
	for index, item := range items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		inputs["iteration_item"], inputs["iteration_index"] = item, index
		result, err := e.executeGovernedItem(ctx, ec, workflow, task, handler, inputs, &index, nil)
		if err != nil {
			return nil, fmt.Errorf("iteration %d: %w", index, err)
		}
		results = append(results, core.DeepCopyMap(result))
	}
	return map[string]any{"items": results}, nil
}
