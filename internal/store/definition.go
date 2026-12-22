package store

import (
	"errors"
	"fmt"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

var (
	ErrUnavailable = errors.New("storage unavailable")
	ErrNotFound    = errors.New("record not found")
	ErrInvalid     = errors.New("invalid record")
	ErrConflict    = errors.New("record already exists or is in use")
)

type GoalSelection struct {
	StepID           string   `json:"stepId,omitempty"`
	DependsOn        []string `json:"dependsOn,omitempty"`
	Capability       string   `json:"capability"`
	AgentID          string   `json:"agentId"`
	Version          int      `json:"version"`
	Prompt           string   `json:"prompt,omitempty"`
	RequiresApproval bool     `json:"requiresApproval,omitempty"`
	Reason           string   `json:"reason"`
}

type GoalPlanSnapshot struct {
	Planner              string             `json:"planner,omitempty"`
	Selections           []GoalSelection    `json:"selections"`
	PlanSteps            []GoalSelection    `json:"planSteps,omitempty"`
	RequiredCapabilities []string           `json:"requiredCapabilities,omitempty"`
	MissingCapabilities  []string           `json:"missingCapabilities,omitempty"`
	MaxDepth             int                `json:"maxDepth"`
	MaxTasks             int                `json:"maxTasks"`
	TimeoutMs            int64              `json:"timeoutMs"`
	MaxTokens            int64              `json:"maxTokens"`
	Depth                int                `json:"depth"`
	ParentRunID          string             `json:"parentRunId,omitempty"`
	FailurePolicy        core.FailurePolicy `json:"failurePolicy"`
}

type Definition struct {
	GoalPlan        *GoalPlanSnapshot `json:"goalPlan,omitempty"`
	RequestedBy     string            `json:"requestedBy,omitempty"`
	RunInput        *core.RunInput    `json:"runInput,omitempty"`
	Skills          []SkillVersion    `json:"skills,omitempty"`
	RoutingAgentIDs []string          `json:"routingAgentIds,omitempty"`
	Workflow        WorkflowRecord    `json:"workflow"`
	Tasks           []TaskRecord      `json:"tasks"`
	Agents          []AgentRecord     `json:"agents,omitempty"`
}

func (def Definition) validate() error {
	seen := make(map[string]bool, len(def.Tasks))
	for _, task := range def.Tasks {
		if task.ID == "" || task.WorkflowID != def.Workflow.ID || seen[task.ID] {
			return fmt.Errorf("%w: invalid or duplicate task %q in workflow %q", ErrInvalid, task.ID, def.Workflow.ID)
		}
		seen[task.ID] = true
		if _, err := encodeJSONFields(task); err != nil {
			return fmt.Errorf("encode task %q: %w", task.ID, err)
		}
	}
	for _, agent := range def.Agents {
		if agent.ID == "" {
			return fmt.Errorf("%w: agent ID is required", ErrInvalid)
		}
		if _, err := encodeJSONFields(agent); err != nil {
			return fmt.Errorf("encode agent %q: %w", agent.ID, err)
		}
	}
	return nil
}
