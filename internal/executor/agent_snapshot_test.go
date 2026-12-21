package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type snapshotFixtureProvider struct {
	mockProvider
	credential string
}

func (p *snapshotFixtureProvider) Generate(_ context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	var system strings.Builder
	for _, message := range req.Messages {
		if message.Role == "system" {
			system.WriteString(message.Content)
		}
	}
	data, err := json.Marshal(map[string]string{"instructions": system.String(), "credential": p.credential})
	if err != nil {
		return nil, err
	}
	return &providers.GenerateResponse{Content: string(data)}, nil
}

type snapshotFixtureResolver struct{}

func (snapshotFixtureResolver) Provider(_ context.Context, credential, agent, provider string) (providers.Provider, error) {
	if credential != "credential-"+agent && credential != "override-"+agent {
		return nil, fmt.Errorf("credential does not match fixture agent %q", agent)
	}
	if provider != "mock" {
		return nil, fmt.Errorf("unexpected fixture provider %q", provider)
	}
	return &snapshotFixtureProvider{credential: credential}, nil
}

func TestPublishedAgentSnapshotUsesResolvedSkillAndDefaultCredential(t *testing.T) {
	ctx := t.Context()
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)
	e.RequireManagedProviders()
	e.SetProviderResolver(snapshotFixtureResolver{})
	publishAgent := func(t *testing.T, id string, refs []core.SkillRef) {
		t.Helper()
		av, err := db.SaveAgentVersion(ctx, core.AgentSpec{
			ID: id, Name: id, Role: "EXECUTOR", Provider: "mock", Model: "fixture",
			SystemPrompt: "Base instructions", CredentialScope: "credential-" + id, SkillRefs: refs,
		}, "owner")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.PublishAgentVersion(ctx, av.ID, av.Version); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("same skill resolves per agent at admission", func(t *testing.T) {
		for _, instructions := range []string{"FIRST VERSION", "SECOND VERSION"} {
			v, err := db.SaveSkillVersion(ctx, core.SkillSpec{ID: "style", Name: "Style", Instructions: instructions}, "owner")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.PublishSkillVersion(ctx, v.ID, v.Version); err != nil {
				t.Fatal(err)
			}
		}
		publishAgent(t, "pinned", []core.SkillRef{{ID: "style", Version: 1}})
		publishAgent(t, "follows-head", []core.SkillRef{{ID: "style"}})
		const id = "agent-skill-snapshot"
		first := core.NewTask("first", id, "First", "", nil, nil).WithAgentID("pinned")
		second := core.NewTask("second", id, "Second", "", nil, nil).WithAgentID("follows-head")
		wf := testWorkflow(t, id, first, second)
		reservation, err := e.ReserveExecution(ctx, wf.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer reservation.Release()
		if _, err := reservation.PrepareRun(ctx, "", wf); err != nil {
			t.Fatal(err)
		}
		saved, err := db.GetRun(ctx, wf.RunID)
		if err != nil {
			t.Fatal(err)
		}
		for _, agent := range saved.Definition.Agents {
			var refs []core.SkillRef
			raw, err := json.Marshal(agent.Config["skillRefs"])
			if err != nil || json.Unmarshal(raw, &refs) != nil || len(refs) != 1 {
				t.Fatalf("invalid saved skill reference for %s: %s (%v)", agent.ID, raw, err)
			}
			want := 1
			if agent.ID == "follows-head" {
				want = 2
			}
			if refs[0].Version != want {
				t.Fatalf("saved reference for %s is %+v, expected version %d", agent.ID, refs[0], want)
			}
		}
		if _, err := db.PublishSkillVersion(ctx, "style", 1); err != nil {
			t.Fatal(err)
		}
		if err := reservation.Execute(wf); err != nil {
			t.Fatal(err)
		}
		for i, task := range []*core.Task{first, second} {
			want, wrong := "FIRST VERSION", "SECOND VERSION"
			if i == 1 {
				want, wrong = wrong, want
			}
			instructions, _ := task.GetOutput()["instructions"].(string)
			if !strings.Contains(instructions, want) || strings.Contains(instructions, wrong) {
				t.Fatalf("task %s used the wrong admitted skill: %q", task.ID, instructions)
			}
		}
	})

	t.Run("published scope without skills or run input", func(t *testing.T) {
		publishAgent(t, "plain", nil)
		const id = "agent-default-credential"
		task := core.NewTask("default", id, "Default", "", nil, nil).WithAgentID("plain")
		override := core.NewTask("override", id, "Override", "", nil, nil).WithAgentID("plain")
		override.Options = &core.ExecutionOptions{Credential: "override-plain"}
		if err := e.Execute(ctx, testWorkflow(t, id, task, override)); err != nil {
			t.Fatal(err)
		}
		if task.Options != nil || override.Options.Credential != "override-plain" {
			t.Fatal("runtime credential resolution changed the task configuration")
		}
		if task.GetOutput()["credential"] != "credential-plain" || override.GetOutput()["credential"] != "override-plain" {
			t.Fatalf("incorrect credential selection: default=%v override=%v", task.GetOutput(), override.GetOutput())
		}
	})

	t.Run("published scope remains part of approval", func(t *testing.T) {
		publishAgent(t, "approval", nil)
		const id = "agent-approval-credential"
		task := core.NewTask("review", id, "Review", "", nil, nil).WithAgentID("approval")
		wf := testWorkflow(t, id, task)
		def, err := e.snapshotDefinition(ctx, wf)
		if err != nil {
			t.Fatal(err)
		}
		execCtx := NewExecutionContext(id, core.NewArtifactRegistry(), nil, nil, nil)
		if err := configureRunAgents(execCtx, def); err != nil {
			t.Fatal(err)
		}
		desc, err := e.describeAction(ctx, execCtx, wf, task, nil, nil)
		if err != nil || desc.Scope != "workspace:"+db.WorkspaceID()+":credential:credential-approval" || !strings.Contains(desc.Preview, "credential-approval") {
			t.Fatalf("approval did not bind the selected credential: %+v (%v)", desc, err)
		}
		unbound := core.NewTask("unbound", id, "Unbound", "", nil, nil)
		agent, _ := execCtx.configuredAgents["approval"].registry.Get("approval")
		if agentCredential(unbound, agent) != "" {
			t.Fatal("implicit routing cannot derive an unreviewed credential")
		}
	})
}
