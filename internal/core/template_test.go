package core

import "testing"

func validTemplateFixture() WorkflowTemplateSpec {
	return WorkflowTemplateSpec{
		ID:          "ops-digest",
		Name:        "Ops Digest",
		Description: "Collect metrics and publish digest",
		InputSchema: FieldSchema{"topic": {Type: "string", Required: true}},
		OutputSchema: FieldSchema{"summary": {Type: "string", Required: true}},
		RequiredConnections: []TemplateConnectionRequirement{
			{Alias: "drive", Provider: "google_workspace", Scopes: []string{"drive.readonly"}},
		},
		Skills: []SkillSpec{
			{ID: "summarize-skill", Name: "Summarize", Instructions: "Write 3 concise bullets."},
		},
		Agents: []AgentSpec{
			{ID: "analyst", Name: "Analyst", Role: "RESEARCHER", Provider: "openai", Model: "gpt-4o-mini", SkillRefs: []SkillRef{{ID: "summarize-skill"}}},
		},
		Workflow: TemplateWorkflowDef{
			Name: "Ops Digest Workflow",
			Tasks: []TemplateTaskDef{
				{ID: "fetch", Name: "Fetch", ConnectionAlias: "drive", AgentID: "analyst", Input: map[string]any{"folder": "weekly"}},
				{ID: "write", Name: "Write", Dependencies: []string{"fetch"}, AgentID: "analyst", Input: map[string]any{"prompt": "Summarize"}},
			},
		},
	}
}

func TestTemplateSpecAndBundleValidation(t *testing.T) {
	spec := validTemplateFixture()
	if err := spec.Validate(); err != nil {
		t.Fatalf("expected valid spec, got %v", err)
	}
	sum, err := ComputeTemplateChecksum(spec)
	if err != nil {
		t.Fatal(err)
	}
	bundle := TemplateBundle{
		Format: TemplateBundleFormat, ID: spec.ID, Version: 1, Status: "PUBLISHED", Checksum: sum, Spec: spec,
	}
	if err := bundle.Validate(); err != nil {
		t.Fatalf("expected valid bundle, got %v", err)
	}

	// Tampered checksum rejected.
	badSum := bundle
	badSum.Checksum = "deadbeef"
	if err := badSum.Validate(); err == nil {
		t.Fatal("expected checksum mismatch error")
	}

	// Draft bundle rejected.
	draft := bundle
	draft.Status = "DRAFT"
	if err := draft.Validate(); err == nil {
		t.Fatal("expected draft bundle rejection")
	}

	// Cycle rejected.
	cyc := validTemplateFixture()
	cyc.Workflow.Tasks[0].Dependencies = []string{"write"}
	if err := cyc.Validate(); err == nil {
		t.Fatal("expected cycle rejection")
	}

	// Undeclared connection alias rejected.
	badAlias := validTemplateFixture()
	badAlias.Workflow.Tasks[0].ConnectionAlias = "undeclared"
	if err := badAlias.Validate(); err == nil {
		t.Fatal("expected undeclared connectionAlias rejection")
	}

	// Author credential keys & inline secrets rejected.
	badCred := validTemplateFixture()
	badCred.Workflow.Tasks[0].Options = &ExecutionOptions{Credential: "author-cred-1"}
	if err := badCred.Validate(); err == nil {
		t.Fatal("expected hardcoded option credential rejection")
	}

	badInputKey := validTemplateFixture()
	badInputKey.Workflow.Tasks[0].Input["connectorId"] = "ws-a-connector"
	if err := badInputKey.Validate(); err == nil {
		t.Fatal("expected connectorId leak rejection")
	}

	badSecret := validTemplateFixture()
	badSecret.Workflow.Tasks[1].SystemPrompt = "Use token sk-abcdefghijklmnop1234"
	if err := badSecret.Validate(); err == nil {
		t.Fatal("expected inline secret rejection")
	}
}

