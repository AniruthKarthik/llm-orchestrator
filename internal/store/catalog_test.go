package store

import (
	"errors"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

func TestVersionedCatalogPublishAndRollback(t *testing.T) {
	for _, mode := range []string{"memory", "postgres"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			var s Store
			if mode == "memory" {
				s = NewMemoryStore()
			} else {
				pg, err := NewPostgresStore(ctx, postgresTestSchema(t), postgresTestMigrations)
				if err != nil {
					t.Fatal(err)
				}
				release, err := pg.AcquireExecutionOwner(ctx)
				if err != nil {
					pg.Close()
					t.Fatal(err)
				}
				t.Cleanup(func() { release(); pg.Close() })
				s = pg
			}

			// Reject embedded raw secret in skill instructions and credentialScope.
			if _, err := s.SaveSkillVersion(ctx, core.SkillSpec{
				ID: "bad", Name: "Bad", Instructions: "use sk-live-1234567890abcdef",
			}, "builder"); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected raw secret rejection, got %v", err)
			}

			// Create & publish skill v1 and v2, then roll back head to v1.
			sv1, err := s.SaveSkillVersion(ctx, core.SkillSpec{
				ID: "summarize", Name: "Summarize", Instructions: "Write 3 bullets.",
				InputSchema:  core.FieldSchema{"doc": {Type: "file", Required: true}},
				OutputSchema: core.FieldSchema{"summary": {Type: "string", Required: true}},
				Capabilities: []string{"text.summarize"}, CredentialScopes: []string{"openai-default"},
			}, "builder")
			if err != nil || sv1.Version != 1 || sv1.Status != VersionDraft {
				t.Fatalf("skill v1: %+v (%v)", sv1, err)
			}
			// Agent referencing unpublished skill (version=0) fails closed.
			if _, err := s.SaveAgentVersion(ctx, core.AgentSpec{
				ID: "writer", Name: "Writer", Role: "EXECUTOR", Provider: "fake", Model: "m1",
				SkillRefs: []core.SkillRef{{ID: "summarize"}},
			}, "builder"); !errors.Is(err, ErrInvalid) {
				t.Fatalf("agent referenced unpublished skill: %v", err)
			}
			if _, err := s.PublishSkillVersion(ctx, "summarize", 1); err != nil {
				t.Fatal(err)
			}
			sv2, err := s.SaveSkillVersion(ctx, core.SkillSpec{
				ID: "summarize", Name: "Summarize", Instructions: "Write 5 bullets.",
			}, "builder")
			if err != nil || sv2.Version != 2 {
				t.Fatalf("skill v2: %+v (%v)", sv2, err)
			}
			if _, err := s.PublishSkillVersion(ctx, "summarize", 2); err != nil {
				t.Fatal(err)
			}
			head, _ := s.GetSkillVersion(ctx, "summarize", 0)
			if head.Version != 2 {
				t.Fatalf("expected head v2, got %+v", head)
			}
			// Roll back head to v1.
			if _, err := s.PublishSkillVersion(ctx, "summarize", 1); err != nil {
				t.Fatal(err)
			}
			head, _ = s.GetSkillVersion(ctx, "summarize", 0)
			if head.Version != 1 || head.Spec.Instructions != "Write 3 bullets." {
				t.Fatalf("rollback failed: %+v", head)
			}

			// Create & publish agent v1 -> v2 -> roll back to v1; check projected agents table matches head.
			av1, err := s.SaveAgentVersion(ctx, core.AgentSpec{
				ID: "writer", Name: "Writer v1", Role: "EXECUTOR", Provider: "fake", Model: "m1",
				SystemPrompt: "Base v1", CredentialScope: "cred-alpha",
				Capabilities: []string{"text.summarize"}, SkillRefs: []core.SkillRef{{ID: "summarize", Version: 1}},
			}, "builder")
			if err != nil || av1.Version != 1 {
				t.Fatalf("agent v1: %+v (%v)", av1, err)
			}
			if _, err := s.PublishAgentVersion(ctx, "writer", 1); err != nil {
				t.Fatal(err)
			}
			av2, err := s.SaveAgentVersion(ctx, core.AgentSpec{
				ID: "writer", Name: "Writer v2", Role: "EXECUTOR", Provider: "fake", Model: "m2",
				SystemPrompt: "Base v2",
			}, "builder")
			if err != nil || av2.Version != 2 {
				t.Fatalf("agent v2: %+v (%v)", av2, err)
			}
			if _, err := s.PublishAgentVersion(ctx, "writer", 2); err != nil {
				t.Fatal(err)
			}
			if _, err := s.PublishAgentVersion(ctx, "writer", 1); err != nil {
				t.Fatal(err)
			}
			projected, err := s.GetAgent(ctx, "writer")
			if err != nil || projected.Name != "Writer v1" || projected.Model != "m1" {
				t.Fatalf("agent projection did not roll back: %+v (%v)", projected, err)
			}
		})
	}
}

