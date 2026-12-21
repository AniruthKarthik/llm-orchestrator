package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	TemplateBundleFormat = "orch.template/v1"
	MaxTemplateBytes     = 512 << 10
	MaxTemplateTasks     = 100
)

var forbiddenTemplateInputKeys = map[string]bool{
	"credential":      true,
	"credentialid":    true,
	"connectorid":     true,
	"apikey":          true,
	"api_key":         true,
	"accesstoken":     true,
	"access_token":    true,
	"refreshtoken":    true,
	"refresh_token":   true,
	"clientsecret":    true,
	"client_secret":   true,
	"secret":          true,
	"secretref":       true,
	"authorization":   true,
	"signingsecret":   true,
	"signing_secret":  true,
	"webhooksecret":   true,
	"webhook_secret":  true,
}

type TemplateConnectionRequirement struct {
	Alias     string   `json:"alias" yaml:"alias"`
	Provider  string   `json:"provider" yaml:"provider"`
	Scopes    []string `json:"scopes" yaml:"scopes"`
	GrantType string   `json:"grantType,omitempty" yaml:"grant_type,omitempty"` // optional: team | delegated_user
}

type TemplateTaskDef struct {
	ID               string            `json:"id" yaml:"id"`
	Name             string            `json:"name" yaml:"name"`
	Description      string            `json:"description,omitempty" yaml:"description,omitempty"`
	Input            map[string]any    `json:"input,omitempty" yaml:"input,omitempty"`
	Dependencies     []string          `json:"dependencies,omitempty" yaml:"dependencies,omitempty"`
	Provider         string            `json:"provider,omitempty" yaml:"provider,omitempty"`
	Model            string            `json:"model,omitempty" yaml:"model,omitempty"`
	AgentID          string            `json:"agentId,omitempty" yaml:"agent_id,omitempty"`
	ConnectionAlias  string            `json:"connectionAlias,omitempty" yaml:"connection_alias,omitempty"`
	SystemPrompt     string            `json:"systemPrompt,omitempty" yaml:"system_prompt,omitempty"`
	OutputSchema     map[string]string `json:"outputSchema,omitempty" yaml:"output_schema,omitempty"`
	FailurePolicy    FailurePolicy     `json:"failurePolicy,omitempty" yaml:"failure_policy,omitempty"`
	RequiresApproval bool              `json:"requiresApproval,omitempty" yaml:"requires_approval,omitempty"`
	MaxRetries       int               `json:"maxRetries,omitempty" yaml:"max_retries,omitempty"`
	TimeoutMs        int64             `json:"timeoutMs,omitempty" yaml:"timeout_ms,omitempty"`
	Options          *ExecutionOptions `json:"options,omitempty" yaml:"options,omitempty"`
}

type TemplateWorkflowDef struct {
	Name          string            `json:"name" yaml:"name"`
	Description   string            `json:"description,omitempty" yaml:"description,omitempty"`
	FailurePolicy FailurePolicy     `json:"failurePolicy,omitempty" yaml:"failure_policy,omitempty"`
	TimeoutMs     int64             `json:"timeoutMs,omitempty" yaml:"timeout_ms,omitempty"`
	Tasks         []TemplateTaskDef `json:"tasks" yaml:"tasks"`
}

type WorkflowTemplateSpec struct {
	ID                  string                          `json:"id" yaml:"id"`
	Name                string                          `json:"name" yaml:"name"`
	Description         string                          `json:"description,omitempty" yaml:"description,omitempty"`
	InputSchema         FieldSchema                     `json:"inputSchema,omitempty" yaml:"input_schema,omitempty"`
	OutputSchema        FieldSchema                     `json:"outputSchema,omitempty" yaml:"output_schema,omitempty"`
	RequiredConnections []TemplateConnectionRequirement `json:"requiredConnections,omitempty" yaml:"required_connections,omitempty"`
	Workflow            TemplateWorkflowDef             `json:"workflow" yaml:"workflow"`
	Agents              []AgentSpec                     `json:"agents,omitempty" yaml:"agents,omitempty"`
	Skills              []SkillSpec                     `json:"skills,omitempty" yaml:"skills,omitempty"`
}

// TemplateBundle is the portable, history-free and credential-free artifact
// used to transfer a published template version across workspaces.
type TemplateBundle struct {
	Format   string               `json:"format"`
	ID       string               `json:"id"`
	Version  int                  `json:"version"`
	Status   string               `json:"status"`
	Checksum string               `json:"checksum"`
	Spec     WorkflowTemplateSpec `json:"spec"`
}

func ComputeTemplateChecksum(spec WorkflowTemplateSpec) (string, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func (b TemplateBundle) Validate() error {
	if b.Format != TemplateBundleFormat {
		return fmt.Errorf("unsupported template bundle format %q (expected %s)", b.Format, TemplateBundleFormat)
	}
	if b.Version < 1 {
		return fmt.Errorf("template bundle version must be >= 1")
	}
	if b.Status != "PUBLISHED" {
		return fmt.Errorf("only PUBLISHED template bundles may be imported or exported")
	}
	if err := b.Spec.Validate(); err != nil {
		return err
	}
	if b.ID != "" && b.ID != b.Spec.ID {
		return fmt.Errorf("template bundle id %q does not match spec id %q", b.ID, b.Spec.ID)
	}
	want, err := ComputeTemplateChecksum(b.Spec)
	if err != nil {
		return fmt.Errorf("compute template checksum: %w", err)
	}
	if b.Checksum == "" || !strings.EqualFold(b.Checksum, want) {
		return fmt.Errorf("template bundle checksum mismatch")
	}
	return nil
}

func (s WorkflowTemplateSpec) Validate() error {
	if !catalogIDPattern.MatchString(s.ID) || strings.TrimSpace(s.Name) == "" || len(s.Name) > 256 {
		return fmt.Errorf("valid template id and name are required")
	}
	if err := s.InputSchema.Validate(); err != nil {
		return fmt.Errorf("inputSchema: %w", err)
	}
	if err := s.OutputSchema.Validate(); err != nil {
		return fmt.Errorf("outputSchema: %w", err)
	}

	raw, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("marshal template spec: %w", err)
	}
	if len(raw) > MaxTemplateBytes {
		return fmt.Errorf("template spec exceeds %d bytes", MaxTemplateBytes)
	}
	if inlineSecretPattern.Match(raw) {
		return fmt.Errorf("template spec must not embed raw credentials or tokens")
	}

	aliases := make(map[string]bool, len(s.RequiredConnections))
	for _, conn := range s.RequiredConnections {
		if !catalogIDPattern.MatchString(conn.Alias) || aliases[conn.Alias] {
			return fmt.Errorf("invalid or duplicate connection alias %q", conn.Alias)
		}
		if !catalogIDPattern.MatchString(conn.Provider) {
			return fmt.Errorf("invalid connection provider %q for alias %q", conn.Provider, conn.Alias)
		}
		if conn.GrantType != "" && conn.GrantType != "team" && conn.GrantType != "delegated_user" {
			return fmt.Errorf("connection %q grantType must be team or delegated_user", conn.Alias)
		}
		if len(conn.Scopes) == 0 {
			return fmt.Errorf("connection %q must declare at least one required scope", conn.Alias)
		}
		for _, scope := range conn.Scopes {
			if strings.TrimSpace(scope) == "" || strings.ContainsAny(scope, " \t\r\n") {
				return fmt.Errorf("connection %q contains invalid scope %q", conn.Alias, scope)
			}
		}
		aliases[conn.Alias] = true
	}

	skillIDs := make(map[string]bool, len(s.Skills))
	for _, sk := range s.Skills {
		if err := sk.Validate(); err != nil {
			return fmt.Errorf("skill %q: %w", sk.ID, err)
		}
		skillIDs[sk.ID] = true
	}

	agentIDs := make(map[string]bool, len(s.Agents))
	for _, ag := range s.Agents {
		if err := ag.Validate(); err != nil {
			return fmt.Errorf("agent %q: %w", ag.ID, err)
		}
		agentIDs[ag.ID] = true
	}

	if strings.TrimSpace(s.Workflow.Name) == "" {
		return fmt.Errorf("template workflow.name is required")
	}
	if s.Workflow.TimeoutMs < 0 {
		return fmt.Errorf("template workflow.timeoutMs must be non-negative")
	}
	if len(s.Workflow.Tasks) == 0 || len(s.Workflow.Tasks) > MaxTemplateTasks {
		return fmt.Errorf("template workflow must contain between 1 and %d tasks", MaxTemplateTasks)
	}

	taskIDs := make(map[string]bool, len(s.Workflow.Tasks))
	depsByTask := make(map[string][]string, len(s.Workflow.Tasks))
	for _, tk := range s.Workflow.Tasks {
		if !catalogIDPattern.MatchString(tk.ID) || taskIDs[tk.ID] {
			return fmt.Errorf("invalid or duplicate task id %q", tk.ID)
		}
		if strings.TrimSpace(tk.Name) == "" {
			return fmt.Errorf("task %q name is required", tk.ID)
		}
		if (tk.Provider == "") != (tk.Model == "") {
			return fmt.Errorf("task %q must configure both provider and model or neither", tk.ID)
		}
		if tk.MaxRetries < 0 || tk.MaxRetries > 10 || tk.TimeoutMs < 0 {
			return fmt.Errorf("task %q has invalid retry or timeout limits", tk.ID)
		}
		if tk.ConnectionAlias != "" && !aliases[tk.ConnectionAlias] {
			return fmt.Errorf("task %q references undeclared connectionAlias %q", tk.ID, tk.ConnectionAlias)
		}
		if tk.Options != nil && tk.Options.Credential != "" {
			return fmt.Errorf("template task %q must not hardcode author credential %q", tk.ID, tk.Options.Credential)
		}
		if err := rejectCredentialKeys(tk.Input, "task."+tk.ID+".input"); err != nil {
			return err
		}
		if tk.AgentID != "" && !strings.HasPrefix(tk.AgentID, "generated-") && len(s.Agents) > 0 && !agentIDs[tk.AgentID] {
			// Allow referencing a workspace agent only when not packaged; if agents are packaged, check consistency?
			// Actually fail closed for unbundled references when bundling agents? Better: always require bundled agents to match if referenced,
			// unless author omitted Agents intentionally. Leave open? Wait: safest is require embedded AgentSpec if AgentID is declared!
			return fmt.Errorf("task %q references agent %q not included in template agents", tk.ID, tk.AgentID)
		}
		taskIDs[tk.ID] = true
		depsByTask[tk.ID] = tk.Dependencies
	}

	// Verify all dependencies exist and graph is acyclic.
	for taskID, deps := range depsByTask {
		for _, dep := range deps {
			if !taskIDs[dep] {
				return fmt.Errorf("task %q depends on unknown task %q", taskID, dep)
			}
			if dep == taskID {
				return fmt.Errorf("task %q cannot depend on itself", taskID)
			}
		}
	}
	if hasCycle(depsByTask) {
		return fmt.Errorf("template workflow graph contains a cycle")
	}
	return nil
}

func rejectCredentialKeys(v any, path string) error {
	switch typed := v.(type) {
	case map[string]any:
		for k, child := range typed {
			lower := strings.ToLower(strings.TrimSpace(k))
			if forbiddenTemplateInputKeys[lower] {
				return fmt.Errorf("%s must not embed credential binding key %q", path, k)
			}
			if err := rejectCredentialKeys(child, path+"."+k); err != nil {
				return err
			}
		}
	case []any:
		for i, child := range typed {
			if err := rejectCredentialKeys(child, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func hasCycle(deps map[string][]string) bool {
	// 0 = unvisited, 1 = visiting, 2 = done
	state := make(map[string]int, len(deps))
	var visit func(string) bool
	visit = func(id string) bool {
		switch state[id] {
		case 1:
			return true
		case 2:
			return false
		}
		state[id] = 1
		for _, dep := range deps[id] {
			if visit(dep) {
				return true
			}
		}
		state[id] = 2
		return false
	}
	for id := range deps {
		if visit(id) {
			return true
		}
	}
	return false
}

