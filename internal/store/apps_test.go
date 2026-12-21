package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAppStoreLifecycleRollbackRevokeAndRunIsolation(t *testing.T) {
	ctx := t.Context()
	st := NewMemoryStore()

	// Invalid slug, mode, and missing initial token digest rejected.
	if _, _, err := st.PublishAppRelease(ctx, PublishedApp{Slug: "BAD SLUG", Title: "X", Mode: "form", TokenDigest: "d1"}, AppRelease{TemplateID: "t", TemplateVersion: 1, WorkflowID: "wf"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bad slug, got %v", err)
	}
	if _, _, err := st.PublishAppRelease(ctx, PublishedApp{Slug: "good-slug", Title: "X", Mode: "invalid", TokenDigest: "d1"}, AppRelease{TemplateID: "t", TemplateVersion: 1, WorkflowID: "wf"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bad mode, got %v", err)
	}
	if _, _, err := st.PublishAppRelease(ctx, PublishedApp{Slug: "good-slug", Title: "X", Mode: "form"}, AppRelease{TemplateID: "t", TemplateVersion: 1, WorkflowID: "wf"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for missing initial token digest, got %v", err)
	}

	// Initial publish v1.
	app1, rel1, err := st.PublishAppRelease(ctx,
		PublishedApp{Slug: "ops-app", Title: "Ops App", Mode: "form", TokenDigest: "digest-1", CreatedBy: "alice"},
		AppRelease{TemplateID: "tpl-a", TemplateVersion: 1, WorkflowID: "wf-a", AllowArtifacts: true, AllowFiles: true},
	)
	if err != nil || app1.ActiveVersion != 1 || rel1.ReleaseVersion != 1 {
		t.Fatalf("publish v1: %+v %+v err=%v", app1, rel1, err)
	}
	foundByDigest, err := st.GetPublishedAppByTokenDigest(ctx, "digest-1")
	if err != nil || foundByDigest.Slug != "ops-app" {
		t.Fatalf("GetPublishedAppByTokenDigest: %+v err=%v", foundByDigest, err)
	}
	if _, err := st.GetPublishedAppByTokenDigest(ctx, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for empty digest, got %v", err)
	}

	// Publish v2 without rotating token: preserves digest-1 and records PreviousVersion=1.
	app2, rel2, err := st.PublishAppRelease(ctx,
		PublishedApp{Slug: "ops-app", Title: "Ops App v2", Mode: "report"},
		AppRelease{TemplateID: "tpl-b", TemplateVersion: 2, WorkflowID: "wf-b", AllowArtifacts: false, AllowFiles: false},
	)
	if err != nil || app2.ActiveVersion != 2 || app2.PreviousVersion != 1 || app2.TokenDigest != "digest-1" || rel2.ReleaseVersion != 2 {
		t.Fatalf("publish v2: %+v %+v err=%v", app2, rel2, err)
	}

	// Rollback restores activeVersion=1 and templateId=tpl-a.
	rolled, err := st.RollbackApp(ctx, "ops-app", 0)
	if err != nil || rolled.ActiveVersion != 1 || rolled.TemplateID != "tpl-a" || rolled.PreviousVersion != 2 {
		t.Fatalf("rollback: %+v err=%v", rolled, err)
	}
	if _, err := st.RollbackApp(ctx, "ops-app", 99); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for invalid rollback target, got %v", err)
	}

	// Revoke marks app REVOKED.
	rev, err := st.RevokeApp(ctx, "ops-app")
	if err != nil || rev.Status != AppStatusRevoked {
		t.Fatalf("revoke: %+v err=%v", rev, err)
	}

	// Cross-slug app run isolation & ordering.
	t0 := time.Now().UTC().Add(-time.Minute)
	if err := st.RecordAppRun(ctx, AppRun{RunID: "r1", Slug: "ops-app", ReleaseVersion: 1, CreatedAt: t0}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordAppRun(ctx, AppRun{RunID: "r2", Slug: "ops-app", ReleaseVersion: 2, CreatedAt: t0.Add(30 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetAppRun(ctx, "other-app", "r1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-slug run lookup, got %v", err)
	}
	runs, err := st.ListAppRuns(ctx, "ops-app", 10)
	if err != nil || len(runs) != 2 || runs[0].RunID != "r2" {
		t.Fatalf("expected newest-first runs [r2, r1], got %+v err=%v", runs, err)
	}

	// Canceled context rejected.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := st.ListPublishedApps(cctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

