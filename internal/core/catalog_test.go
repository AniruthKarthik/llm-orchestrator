package core

import (
	"strings"
	"testing"
)

func TestFieldSchemaAndCatalogValidation(t *testing.T) {
	schema := FieldSchema{
		"name":    {Type: "string", Required: true},
		"count":   {Type: "int", Required: true},
		"ratio":   {Type: "number"},
		"active":  {Type: "bool"},
		"meta":    {Type: "map"},
		"tags":    {Type: "array"},
		"doc":     {Type: "file"},
	}
	if err := schema.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (FieldSchema{"bad": {Type: "xml"}}).Validate(); err == nil {
		t.Fatal("expected unsupported type error")
	}
	if err := schema.ValidateValues(map[string]any{
		"name":   "ok",
		"count":  float64(3),
		"ratio":  0.5,
		"active": true,
		"meta":   map[string]any{"k": "v"},
		"tags":   []any{"a"},
		"doc":    map[string]any{"workspaceId": "ws-1", "id": "f1", "version": float64(1)},
	}, "ws-1"); err != nil {
		t.Fatalf("valid values rejected: %v", err)
	}
	for _, tc := range []struct {
		name string
		vals map[string]any
	}{
		{"missing required", map[string]any{"name": "ok"}},
		{"non-int float", map[string]any{"name": "ok", "count": 3.5}},
		{"unknown field", map[string]any{"name": "ok", "count": 1, "extra": true}},
		{"wrong workspace file", map[string]any{"name": "ok", "count": 1, "doc": map[string]any{"workspaceId": "ws-2", "id": "f1", "version": float64(1)}}},
	} {
		if err := schema.ValidateValues(tc.vals, "ws-1"); err == nil {
			t.Errorf("%s: expected error", tc.name)
		}
	}

	// SkillSpec rejects oversized instructions and inline secrets.
	if err := (SkillSpec{ID: "s1", Name: "One", Instructions: strings.Repeat("a", MaxSkillInstructionsBytes+1)}).Validate(); err == nil {
		t.Fatal("expected oversized skill instructions error")
	}
	if err := (SkillSpec{ID: "s1", Name: "One", Instructions: "Authorization: Bearer supersecretvalue"}).Validate(); err == nil {
		t.Fatal("expected bearer secret rejection in skill")
	}
	if err := (SkillSpec{ID: "bad id!", Name: "One"}).Validate(); err == nil {
		t.Fatal("expected invalid skill id error")
	}

	// AgentSpec enforces valid role, provider+model pairing, and scope-only credentials.
	if err := (AgentSpec{ID: "a1", Name: "A", Role: "WIZARD"}).Validate(); err == nil {
		t.Fatal("expected invalid role error")
	}
	if err := (AgentSpec{ID: "a1", Name: "A", Role: "EXECUTOR", Provider: "openai"}).Validate(); err == nil {
		t.Fatal("expected provider without model error")
	}
	if err := (AgentSpec{ID: "a1", Name: "A", Role: "EXECUTOR", CredentialScope: "sk-live1234567890abcdef"}).Validate(); err == nil {
		t.Fatal("expected raw secret rejection in credentialScope")
	}
	if err := (AgentSpec{ID: "a1", Name: "A", Role: "EXECUTOR", Provider: "openai", Model: "gpt-4o", CredentialScope: "openai-prod"}).Validate(); err != nil {
		t.Fatalf("valid agent rejected: %v", err)
	}

	// RunInput rejects cross-workspace files, >32 files, and oversized goals.
	if err := (&RunInput{Goal: strings.Repeat("x", MaxRunGoalBytes+1)}).Validate("ws-1"); err == nil {
		t.Fatal("expected oversized goal error")
	}
	if err := (&RunInput{Files: []FileHandle{{WorkspaceID: "ws-2", ID: "f1", Version: 1}}}).Validate("ws-1"); err == nil {
		t.Fatal("expected cross-workspace file handle error")
	}
	tooMany := make([]FileHandle, 33)
	for i := range tooMany {
		tooMany[i] = FileHandle{WorkspaceID: "ws-1", ID: "f1", Version: 1}
	}
	if err := (&RunInput{Files: tooMany}).Validate("ws-1"); err == nil {
		t.Fatal("expected >32 files error")
	}
}
