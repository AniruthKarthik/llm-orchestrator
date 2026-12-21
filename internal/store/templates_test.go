package store

import (
	"context"
	"errors"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

func TestTemplateStoreLifecycleIsolationAndEdgeCases(t *testing.T) {
	ctx := t.Context()
	st := NewMemoryStore()

	spec := core.WorkflowTemplateSpec{
		ID:   "audit-tpl",
		Name: "Audit Template",
		Workflow: core.TemplateWorkflowDef{
			Name:  "Audit WF",
			Tasks: []core.TemplateTaskDef{{ID: "t1", Name: "Step 1", Input: map[string]any{"k": "v1"}}},
		},
	}

	// Save v1 (DRAFT) and verify deep-clone isolation.
	v1, err := st.SaveTemplateVersion(ctx, spec, "alice")
	if err != nil || v1.Version != 1 || v1.Status != VersionDraft {
		t.Fatalf("save v1: %+v err=%v", v1, err)
	}
	v1.Spec.Workflow.Tasks[0].Input["k"] = "mutated"
	reRead, err := st.GetTemplateVersion(ctx, "audit-tpl", 1)
	if err != nil || reRead.Spec.Workflow.Tasks[0].Input["k"] != "v1" {
		t.Fatalf("expected immutable clone on v1, got %+v err=%v", reRead, err)
	}

	// Head unavailable before publish.
	if _, err := st.GetTemplateVersion(ctx, "audit-tpl", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound before publish, got %v", err)
	}
	if _, err := st.RollbackTemplate(ctx, "audit-tpl", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound rollback before publish, got %v", err)
	}

	// Publish v1; rollback with no previous published fails ErrInvalid.
	if _, err := st.PublishTemplateVersion(ctx, "audit-tpl", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RollbackTemplate(ctx, "audit-tpl", 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid when no previous version, got %v", err)
	}

	// Re-publishing v1 must not overwrite PreviousVersion with itself.
	if _, err := st.PublishTemplateVersion(ctx, "audit-tpl", 1); err != nil {
		t.Fatal(err)
	}
	h, _ := st.GetTemplateHead(ctx, "audit-tpl")
	if h.CurrentVersion != 1 || h.PreviousVersion != 0 {
		t.Fatalf("unexpected head on idempotent republish: %+v", h)
	}

	// Save v2 (draft), verify rolling back to draft fails.
	spec.Workflow.Tasks[0].Input["k"] = "v2"
	v2, err := st.SaveTemplateVersion(ctx, spec, "alice")
	if err != nil || v2.Version != 2 {
		t.Fatalf("save v2: %+v err=%v", v2, err)
	}
	if _, err := st.RollbackTemplate(ctx, "audit-tpl", 2); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid rolling back to draft, got %v", err)
	}
	if _, err := st.PublishTemplateVersion(ctx, "audit-tpl", 2); err != nil {
		t.Fatal(err)
	}
	h, err = st.RollbackTemplate(ctx, "audit-tpl", 0)
	if err != nil || h.CurrentVersion != 1 || h.PreviousVersion != 2 {
		t.Fatalf("rollback v2->v1 failed: %+v err=%v", h, err)
	}

	// ImportBundle: preserves version gap, idempotent on identical checksum, ErrConflict on differing checksum, older import doesn't regress head.
	specGap := spec
	specGap.ID = "gap-tpl"
	sumGap, _ := core.ComputeTemplateChecksum(specGap)
	b3 := core.TemplateBundle{Format: core.TemplateBundleFormat, ID: "gap-tpl", Version: 3, Status: VersionPublished, Checksum: sumGap, Spec: specGap}
	if _, err := st.ImportTemplateBundle(ctx, b3, "bob"); err != nil {
		t.Fatalf("import v3: %v", err)
	}
	if _, err := st.ImportTemplateBundle(ctx, b3, "bob"); err != nil {
		t.Fatalf("idempotent re-import v3 failed: %v", err)
	}
	// Missing intermediate version 1 returns ErrNotFound.
	if _, err := st.GetTemplateVersion(ctx, "gap-tpl", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for gap version 1, got %v", err)
	}
	// Older version import (v1) must NOT regress head from v3.
	specV1 := specGap
	specV1.Description = "older"
	sumV1, _ := core.ComputeTemplateChecksum(specV1)
	b1 := core.TemplateBundle{Format: core.TemplateBundleFormat, ID: "gap-tpl", Version: 1, Status: VersionPublished, Checksum: sumV1, Spec: specV1}
	if _, err := st.ImportTemplateBundle(ctx, b1, "bob"); err != nil {
		t.Fatalf("import older v1: %v", err)
	}
	gapHead, _ := st.GetTemplateHead(ctx, "gap-tpl")
	if gapHead.CurrentVersion != 3 {
		t.Fatalf("older bundle import regressed head: %+v", gapHead)
	}
	// Same version, different checksum -> ErrConflict.
	b3Alt := b3
	b3Alt.Spec.Description = "tampered-but-rehashed"
	b3Alt.Checksum, _ = core.ComputeTemplateChecksum(b3Alt.Spec)
	if _, err := st.ImportTemplateBundle(ctx, b3Alt, "bob"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for conflicting checksum, got %v", err)
	}

	// Instance edge cases: unknown version ErrNotFound, duplicate workflowId ErrConflict, lookup by workflow.
	if _, err := st.SaveTemplateInstance(ctx, TemplateInstance{ID: "ti-bad", TemplateID: "audit-tpl", TemplateVersion: 99, WorkflowID: "wf-x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing template version, got %v", err)
	}
	inst, err := st.SaveTemplateInstance(ctx, TemplateInstance{ID: "ti-1", TemplateID: "audit-tpl", TemplateVersion: 1, WorkflowID: "wf-1", Pinned: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveTemplateInstance(ctx, TemplateInstance{ID: "ti-2", TemplateID: "audit-tpl", TemplateVersion: 1, WorkflowID: "wf-1"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for duplicate workflowId, got %v", err)
	}
	byWF, err := st.GetTemplateInstanceByWorkflow(ctx, "wf-1")
	if err != nil || byWF.ID != inst.ID {
		t.Fatalf("GetTemplateInstanceByWorkflow failed: %+v err=%v", byWF, err)
	}

	// Canceled context rejected.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := st.ListTemplateHeads(cctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

