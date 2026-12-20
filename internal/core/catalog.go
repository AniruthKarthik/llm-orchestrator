package core

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode"
)

const (
	MaxSkillInstructionsBytes = 32 << 10
	MaxRunGoalBytes           = 16 << 10
	MaxRunInputBytes          = 128 << 10
)

var (
	catalogIDPattern    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	inlineSecretPattern = regexp.MustCompile(`(?i)(?:bearer\s+[A-Za-z0-9._~+/=-]{8,}|sk-[A-Za-z0-9_-]{12,}|gsk_[A-Za-z0-9_-]{12,}|AIza[A-Za-z0-9_-]{20,}|xox[baprs]-[A-Za-z0-9-]{12,}|ghp_[A-Za-z0-9]{20,})`)
)

type FieldSpec struct {
	Type        string `json:"type" yaml:"type"` // string, int, number, bool, map, array, file
	Required    bool   `json:"required,omitempty" yaml:"required,omitempty"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
}

type FieldSchema map[string]FieldSpec

func (s FieldSchema) Validate() error {
	if len(s) > 64 {
		return fmt.Errorf("schema supports at most 64 fields")
	}
	for name, spec := range s {
		if name == "" || len(name) > 128 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			return fmt.Errorf("invalid schema field name %q", name)
		}
		switch spec.Type {
		case "string", "int", "number", "bool", "map", "array", "file":
		default:
			return fmt.Errorf("field %q has unsupported type %q", name, spec.Type)
		}
	}
	return nil
}

func (s FieldSchema) ValidateValues(values map[string]any, workspaceID string) error {
	for name, spec := range s {
		val, exists := values[name]
		if !exists || val == nil {
			if spec.Required {
				return fmt.Errorf("missing required field %q", name)
			}
			continue
		}
		if err := validateFieldValue(spec.Type, val, workspaceID); err != nil {
			return fmt.Errorf("field %q: %w", name, err)
		}
	}
	for name := range values {
		if len(s) > 0 {
			if _, ok := s[name]; !ok {
				return fmt.Errorf("unknown field %q", name)
			}
		}
	}
	return nil
}

func validateFieldValue(expected string, val any, workspaceID string) error {
	switch expected {
	case "string":
		if _, ok := val.(string); !ok {
			return fmt.Errorf("expected string")
		}
	case "int":
		switch n := val.(type) {
		case int, int32, int64:
		case float64:
			if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n {
				return fmt.Errorf("expected integer")
			}
		default:
			return fmt.Errorf("expected integer")
		}
	case "number":
		switch n := val.(type) {
		case int, int32, int64:
		case float64:
			if math.IsNaN(n) || math.IsInf(n, 0) {
				return fmt.Errorf("expected finite number")
			}
		default:
			return fmt.Errorf("expected number")
		}
	case "bool":
		if _, ok := val.(bool); !ok {
			return fmt.Errorf("expected bool")
		}
	case "map":
		if _, ok := val.(map[string]any); !ok {
			return fmt.Errorf("expected object")
		}
	case "array":
		if _, ok := val.([]any); !ok {
			return fmt.Errorf("expected array")
		}
	case "file":
		raw, err := json.Marshal(val)
		if err != nil {
			return fmt.Errorf("invalid file handle")
		}
		var h FileHandle
		if err := json.Unmarshal(raw, &h); err != nil || h.ID == "" || h.Version < 1 || (workspaceID != "" && h.WorkspaceID != workspaceID) {
			return fmt.Errorf("expected valid workspace file handle")
		}
	default:
		return fmt.Errorf("unsupported type %q", expected)
	}
	return nil
}

type SkillRef struct {
	ID      string `json:"id" yaml:"id"`
	Version int    `json:"version,omitempty" yaml:"version,omitempty"` // 0 = latest published at run pin time
}

type SkillSpec struct {
	ID               string      `json:"id" yaml:"id"`
	Name             string      `json:"name" yaml:"name"`
	Description      string      `json:"description,omitempty" yaml:"description,omitempty"`
	Instructions     string      `json:"instructions" yaml:"instructions"`
	InputSchema      FieldSchema `json:"inputSchema,omitempty" yaml:"input_schema,omitempty"`
	OutputSchema     FieldSchema `json:"outputSchema,omitempty" yaml:"output_schema,omitempty"`
	Capabilities     []string    `json:"capabilities,omitempty" yaml:"capabilities,omitempty"`
	CredentialScopes []string    `json:"credentialScopes,omitempty" yaml:"credential_scopes,omitempty"`
}

func (s SkillSpec) Validate() error {
	if !catalogIDPattern.MatchString(s.ID) || strings.TrimSpace(s.Name) == "" || len(s.Name) > 256 {
		return fmt.Errorf("valid skill id and name are required")
	}
	if strings.TrimSpace(s.Instructions) == "" || len(s.Instructions) > MaxSkillInstructionsBytes {
		return fmt.Errorf("skill instructions must be between 1 and %d bytes", MaxSkillInstructionsBytes)
	}
	if inlineSecretPattern.MatchString(s.Instructions) {
		return fmt.Errorf("skill instructions must not embed raw credentials")
	}
	if err := s.InputSchema.Validate(); err != nil {
		return fmt.Errorf("inputSchema: %w", err)
	}
	if err := s.OutputSchema.Validate(); err != nil {
		return fmt.Errorf("outputSchema: %w", err)
	}
	for _, capName := range s.Capabilities {
		if !catalogIDPattern.MatchString(capName) {
			return fmt.Errorf("invalid capability reference %q", capName)
		}
	}
	for _, scope := range s.CredentialScopes {
		if !catalogIDPattern.MatchString(scope) || inlineSecretPattern.MatchString(scope) {
			return fmt.Errorf("credentialScopes must contain scope IDs only")
		}
	}
	return nil
}

type AgentSpec struct {
	ID              string     `json:"id" yaml:"id"`
	Name            string     `json:"name" yaml:"name"`
	Description     string     `json:"description,omitempty" yaml:"description,omitempty"`
	Role            string     `json:"role" yaml:"role"`
	Provider        string     `json:"provider,omitempty" yaml:"provider,omitempty"`
	Model           string     `json:"model,omitempty" yaml:"model,omitempty"`
	SystemPrompt    string     `json:"systemPrompt,omitempty" yaml:"system_prompt,omitempty"`
	Capabilities    []string   `json:"capabilities,omitempty" yaml:"capabilities,omitempty"`
	CredentialScope string     `json:"credentialScope,omitempty" yaml:"credential_scope,omitempty"`
	SkillRefs       []SkillRef `json:"skillRefs,omitempty" yaml:"skill_refs,omitempty"`
}

func (a AgentSpec) Validate() error {
	if !catalogIDPattern.MatchString(a.ID) || strings.TrimSpace(a.Name) == "" || len(a.Name) > 256 {
		return fmt.Errorf("valid agent id and name are required")
	}
	switch a.Role {
	case "PLANNER", "RESEARCHER", "EXECUTOR", "REVIEWER", "EVALUATOR":
	default:
		return fmt.Errorf("unsupported agent role %q", a.Role)
	}
	if (a.Provider == "") != (a.Model == "") {
		return fmt.Errorf("agent must configure both provider and model or neither")
	}
	if len(a.SystemPrompt) > MaxSkillInstructionsBytes || inlineSecretPattern.MatchString(a.SystemPrompt) {
		return fmt.Errorf("systemPrompt exceeds size limit or embeds a raw credential")
	}
	if a.CredentialScope != "" && (!catalogIDPattern.MatchString(a.CredentialScope) || inlineSecretPattern.MatchString(a.CredentialScope)) {
		return fmt.Errorf("credentialScope must be a scope ID only")
	}
	for _, capName := range a.Capabilities {
		if !catalogIDPattern.MatchString(capName) {
			return fmt.Errorf("invalid capability reference %q", capName)
		}
	}
	for _, ref := range a.SkillRefs {
		if !catalogIDPattern.MatchString(ref.ID) || ref.Version < 0 {
			return fmt.Errorf("invalid skill reference %q", ref.ID)
		}
	}
	return nil
}

// RunInput carries validated per-run goal, event, file, and parameter inputs
// pinned independently of later workflow definition edits.
type RunInput struct {
	Goal   string         `json:"goal,omitempty"`
	Event  map[string]any `json:"event,omitempty"`
	Files  []FileHandle   `json:"files,omitempty"`
	Params map[string]any `json:"params,omitempty"`
}

func (in *RunInput) Validate(workspaceID string) error {
	if in == nil {
		return nil
	}
	if len(in.Goal) > MaxRunGoalBytes {
		return fmt.Errorf("goal exceeds %d bytes", MaxRunGoalBytes)
	}
	if len(in.Files) > 32 {
		return fmt.Errorf("at most 32 input files are allowed per run")
	}
	for _, h := range in.Files {
		if h.ID == "" || h.Version < 1 || (workspaceID != "" && h.WorkspaceID != workspaceID) {
			return fmt.Errorf("invalid or cross-workspace input file handle")
		}
	}
	raw, err := json.Marshal(in)
	if err != nil || len(raw) > MaxRunInputBytes {
		return fmt.Errorf("run input must be valid JSON at most %d bytes", MaxRunInputBytes)
	}
	return nil
}

