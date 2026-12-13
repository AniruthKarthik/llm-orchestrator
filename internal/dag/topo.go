package dag

import (
	"sort"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

type TopologicalPlanner struct {
	validator *Validator
}

func NewTopologicalPlanner() *TopologicalPlanner {
	return &TopologicalPlanner{validator: NewValidator()}
}

func (p *TopologicalPlanner) BuildExecutionPlan(workflow *core.Workflow) (*ExecutionPlan, error) {
	if err := p.validator.Validate(workflow); err != nil {
		return nil, err
	}

	tasks := workflow.GetTasks()
	plan := NewExecutionPlan(workflow.ID)
	indegree := make(map[string]int, len(tasks))
	dependents := make(map[string][]string, len(tasks))
	var frontier []string
	for id, task := range tasks {
		indegree[id] = len(task.Dependencies)
		if len(task.Dependencies) == 0 {
			frontier = append(frontier, id)
		}
		for _, dependency := range task.Dependencies {
			dependents[dependency] = append(dependents[dependency], id)
		}
	}

	for level := 0; len(frontier) > 0; level++ {
		sort.Strings(frontier)
		plan.AddStage(ExecutionStage{Level: level, TaskIDs: frontier})
		var next []string
		for _, id := range frontier {
			for _, dependent := range dependents[id] {
				indegree[dependent]--
				if indegree[dependent] == 0 {
					next = append(next, dependent)
				}
			}
		}
		frontier = next
	}
	return plan, nil
}
