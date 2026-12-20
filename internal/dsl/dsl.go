package dsl

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/dag"
	"gopkg.in/yaml.v3"
)

// WorkflowDefinition represents the declarative structure of a workflow.
type WorkflowDefinition struct {
	ID            string             `json:"id" yaml:"id"`
	Name          string             `json:"name" yaml:"name"`
	Description   string             `json:"description" yaml:"description,omitempty"`
	InputSchema   core.FieldSchema   `json:"input_schema,omitempty" yaml:"input_schema,omitempty"`
	TimeoutMs     int64              `json:"timeout_ms" yaml:"timeout_ms,omitempty"`
	FailurePolicy core.FailurePolicy `json:"failure_policy" yaml:"failure_policy,omitempty"`
	Tasks         []TaskDefinition   `json:"tasks" yaml:"tasks"`
}

// TaskDefinition represents the declarative structure of a task.
type TaskDefinition struct {
	Options          *core.ExecutionOptions `json:"options,omitempty" yaml:"options,omitempty"`
	ID               string                 `json:"id" yaml:"id"`
	Name             string                 `json:"name" yaml:"name"`
	Description      string                 `json:"description" yaml:"description,omitempty"`
	Input            map[string]any         `json:"input" yaml:"input,omitempty"`
	Dependencies     []string               `json:"dependencies" yaml:"dependencies,omitempty"`
	AgentID          string                 `json:"agent_id" yaml:"agent_id,omitempty"`
	OutputSchema     map[string]string      `json:"output_schema" yaml:"output_schema,omitempty"`
	Provider         string                 `json:"provider" yaml:"provider,omitempty"`
	Model            string                 `json:"model" yaml:"model,omitempty"`
	TimeoutMs        int64                  `json:"timeout_ms" yaml:"timeout_ms,omitempty"`
	MaxRetries       int                    `json:"max_retries" yaml:"max_retries,omitempty"`
	FailurePolicy    core.FailurePolicy     `json:"failure_policy" yaml:"failure_policy,omitempty"`
	RequiresApproval bool                   `json:"requires_approval" yaml:"requires_approval,omitempty"`
}

// Parser defines the interface for parsing workflow definitions.
type Parser interface {
	Parse(data []byte) (*WorkflowDefinition, error)
}

// JSONParser implements the Parser interface for JSON.
type JSONParser struct{}

func (p *JSONParser) Parse(data []byte) (*WorkflowDefinition, error) {
	var def WorkflowDefinition
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&def); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("expected a single workflow document")
	}
	return &def, nil
}

// YAMLParser implements the Parser interface for YAML.
type YAMLParser struct{}

func (p *YAMLParser) Parse(data []byte) (*WorkflowDefinition, error) {
	var def WorkflowDefinition
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&def); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("expected a single workflow document")
	}
	return &def, nil
}

// Compiler converts a WorkflowDefinition into a runtime Workflow.
type Compiler struct{}

func (c *Compiler) Validate(def *WorkflowDefinition) error {
	_, err := c.Compile(def)
	return err
}

func (c *Compiler) Compile(def *WorkflowDefinition) (*core.Workflow, error) {
	if def == nil || len(def.Tasks) == 0 || len(def.Tasks) > dag.MaxTasks {
		return nil, fmt.Errorf("workflow must define between 1 and %d tasks", dag.MaxTasks)
	}
	if def.TimeoutMs < 0 || def.TimeoutMs > dag.MaxTimeout.Milliseconds() {
		return nil, fmt.Errorf("workflow exceeds timeout limits")
	}
	workflow := core.NewWorkflow(def.ID, def.Name, def.Description)
	if def.FailurePolicy != "" {
		workflow.WithFailurePolicy(def.FailurePolicy)
	}
	workflow.Timeout = time.Duration(def.TimeoutMs) * time.Millisecond

	for _, td := range def.Tasks {
		if td.TimeoutMs < 0 || td.TimeoutMs > dag.MaxTimeout.Milliseconds() || td.MaxRetries < 0 || td.MaxRetries > dag.MaxRetries {
			return nil, fmt.Errorf("task %s exceeds retry or timeout limits", td.ID)
		}
		if (td.Provider == "") != (td.Model == "") {
			return nil, fmt.Errorf("task %s must configure both provider and model", td.ID)
		}
		if td.AgentID != "" && td.Provider != "" {
			return nil, fmt.Errorf("task %s must choose either an explicit agent or provider and model", td.ID)
		}
		task := core.NewTask(td.ID, workflow.ID, td.Name, td.Description, td.Input, td.Dependencies)
		task.Provider, task.Model = td.Provider, td.Model
		task.Options = td.Options.Clone()
		task.Timeout = time.Duration(td.TimeoutMs) * time.Millisecond
		task.WithAgentID(td.AgentID).WithOutputSchema(td.OutputSchema).WithApproval(td.RequiresApproval).WithFailurePolicy(td.FailurePolicy)
		if td.MaxRetries > 0 {
			task.WithRetryPolicy(core.RetryPolicy{MaxRetries: td.MaxRetries, Strategy: core.RetryStrategyImmediate})
		}
		if err := workflow.AddTask(task); err != nil {
			return nil, fmt.Errorf("task %s: %w", td.ID, err)
		}
	}
	if err := dag.ValidateDefinition(workflow); err != nil {
		return nil, err
	}
	return workflow, nil
}
