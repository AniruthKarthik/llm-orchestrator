package store

import (
	"errors"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresWorkspaceUpgrade(t *testing.T) {
	ctx := t.Context()
	dsn := postgresTestSchema(t)
	migrator, err := migrate.New("file://"+postgresTestMigrations, dsn)
	if err != nil {
		t.Fatal(err)
	}
	mustMigrate(t, migrator.Migrate(14))
	if a, b := migrator.Close(); a != nil || b != nil {
		t.Fatal(a, b)
	}
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedLegacyTask(t, db)
	execPostgres(t, db, `INSERT INTO execution_runs(id,workflow_id,status,definition,projected,created_at)
        VALUES ('first','original','FAILED','{}',false,now());
        INSERT INTO execution_runs(id,workflow_id,parent_id,status,definition,projected,created_at)
        VALUES ('second','original','first','COMPLETED','{}',true,now());`)
	if other, err := OpenWorkspace(ctx, dsn, postgresTestMigrations, "other"); !errors.Is(err, ErrWorkspace) {
		if other != nil {
			other.Close()
		}
		t.Fatalf("adopted populated legacy data: %v", err)
	}
	legacy, err := NewPostgresStore(ctx, dsn, postgresTestMigrations)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if _, err := legacy.GetTask(ctx, "original", "root"); err != nil {
		t.Fatal(err)
	}
	child, err := legacy.GetRun(ctx, "second")
	if err != nil || child.ParentID != "first" || legacy.WorkspaceID() != "default" {
		t.Fatalf("legacy lineage: %+v %v", child, err)
	}
}

func TestPostgresWorkspaceIsolation(t *testing.T) {
	open := func(dsn, id string) *PostgresStore {
		t.Helper()
		s, err := OpenWorkspace(t.Context(), dsn, postgresTestMigrations, id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	dsn := postgresTestSchema(t)
	a := open(dsn, "red")
	b := open(postgresTestSchema(t), "blue")
	checkWorkspaceIsolation(t, a, b)
	if s, err := OpenWorkspace(t.Context(), dsn, postgresTestMigrations, "blue"); !errors.Is(err, ErrWorkspace) {
		if s != nil {
			s.Close()
		}
		t.Fatalf("wrong workspace opened: %v", err)
	}
	if again := open(dsn, "red"); again.WorkspaceID() != "red" {
		t.Fatal("binding lost on restart")
	}
}

func TestMemoryWorkspaceIsolation(t *testing.T) {
	a, err := NewMemoryWorkspace("red")
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewMemoryWorkspace("blue")
	if err != nil {
		t.Fatal(err)
	}
	checkWorkspaceIsolation(t, a, b)
	for _, bad := range []string{"", "Red", "red,blue", "../blue", "red blue"} {
		if _, err := NewMemoryWorkspace(bad); !errors.Is(err, ErrWorkspace) {
			t.Errorf("accepted %q", bad)
		}
	}
}

func checkWorkspaceIsolation(t *testing.T, a, b Store) {
	t.Helper()
	ctx := t.Context()
	now := time.Now()
	for _, s := range []Store{a, b} {
		id := s.WorkspaceID()
		wf := WorkflowRecord{ID: "workflow", Name: id, Status: "RUNNING", CreatedAt: now, RunID: "run"}
		task := TaskRecord{ID: "task", Name: id, WorkflowID: wf.ID, RunID: "run", CreatedAt: now, Status: "PENDING"}
		agent := AgentRecord{ID: "agent", Name: id, Provider: "model", Role: "executor", Model: "fake"}
		if err := s.SaveAgent(ctx, agent); err != nil {
			t.Fatal(err)
		}
		run := RunRecord{ID: "run", WorkflowID: wf.ID, CreatedAt: now, Status: RunQueued, Projected: true,
			Definition: Definition{Workflow: wf, Tasks: []TaskRecord{task}}}
		if err := s.CreateRun(ctx, run, []TaskRecord{task}, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.StartRun(ctx, wf, []TaskRecord{task}); err != nil {
			t.Fatal(err)
		}
		task.Status = "WAITING_FOR_APPROVAL"
		approval := ApprovalRecord{ID: "review", WorkflowID: wf.ID, TaskID: task.ID, TaskName: id, RunID: "run", Status: ApprovalPending, CreatedAt: now}
		if err := s.SaveApproval(ctx, approval, task); err != nil {
			t.Fatal(err)
		}
		approval.Status = ApprovalApproved
		approval.DecidedAt = &now
		if err := s.DecideRunApproval(ctx, approval); err != nil {
			t.Fatal(err)
		}
		task.Status = "COMPLETED"
		task.FinishedAt = &now
		artifact := ArtifactRecord{ID: "file", Name: id, RunID: "run", WorkflowID: wf.ID, TaskID: task.ID, CreatedAt: now, Type: "JSON"}
		if err := s.CompleteTask(ctx, task, artifact); err != nil {
			t.Fatal(err)
		}
		event := EventRecord{ID: "usage", Type: "TASK_TOKEN_USAGE", RunID: "run", WorkflowID: wf.ID, Timestamp: now, Severity: "info", Payload: map[string]any{"model": id, "total_tokens": 7}}
		if err := s.SaveEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
		wf.Status, wf.FinishedAt = "FAILED", &now
		if err := s.FinishRun(ctx, wf, RunFailed, "failure"); err != nil {
			t.Fatal(err)
		}
		run.ID, run.ParentID, run.Projected = "next-"+id, "run", false
		task.RunID = run.ID
		if err := s.CreateRun(ctx, run, []TaskRecord{task}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []Store{a, b} {
		id := s.WorkspaceID()
		run, err := s.GetRun(ctx, "run")
		if err != nil || run.Definition.Workflow.Name != id || len(run.Artifacts) != 1 || run.Artifacts[0].Name != id || len(run.Approvals) != 1 || run.Approvals[0].TaskName != id {
			t.Fatalf("run %+v %v", run, err)
		}
		wf, err := s.GetWorkflow(ctx, "workflow")
		if err != nil || wf.Name != id {
			t.Fatalf("workflow %+v %v", wf, err)
		}
		agents, err := s.ListAgents(ctx)
		if err != nil || len(agents) != 1 || agents[0].Name != id {
			t.Fatalf("agents %+v %v", agents, err)
		}
		totals, err := s.ReadTokenTotals(ctx)
		if err != nil || len(totals) != 1 || totals[0].Model != id || totals[0].TotalTokens != 7 {
			t.Fatalf("usage %+v %v", totals, err)
		}
		events, err := s.ListEvents(ctx, "workflow", 100)
		if err != nil || len(events) == 0 {
			t.Fatalf("events %+v %v", events, err)
		}
		for _, event := range events {
			if event.ID == "usage" && event.Payload["model"] != id {
				t.Fatal("foreign usage event")
			}
		}
	}
	if _, err := b.GetRun(ctx, "next-red"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign continuation: %v", err)
	}
	if err := b.DeleteWorkflow(ctx, "workflow"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.GetWorkflow(ctx, "workflow"); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresWorkspaceMembers(t *testing.T) {
	ctx := t.Context()
	dsn := postgresTestSchema(t)
	s, err := OpenWorkspace(ctx, dsn, postgresTestMigrations, "red")
	if err != nil {
		t.Fatal(err)
	}
	member := Member{ID: "alice", Kind: "user", Role: "reader", KeyDigest: "digest"}
	if err := s.CreateMember(ctx, member); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = OpenWorkspace(ctx, dsn, postgresTestMigrations, "red")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SetMemberRole(ctx, "alice", "builder"); err != nil {
		t.Fatal(err)
	}
	got, err := s.MemberByDigest(ctx, "digest")
	if err != nil || got.Role != "builder" {
		t.Fatal(got, err)
	}
	sso := Member{ID: "sso-alice", Kind: "sso", Role: "operator", KeyDigest: "sso-session", SubjectDigest: "issuer-subject"}
	if err := s.CreateMember(ctx, sso); err != nil {
		t.Fatal(err)
	}
	if got, err := s.MemberBySubject(ctx, "issuer-subject"); err != nil || got.ID != sso.ID || got.KeyDigest != "sso-session" {
		t.Fatal(got, err)
	}
	if err := s.CreateMember(ctx, Member{ID: "duplicate-sso", Kind: "sso", Role: "reader", KeyDigest: "different", SubjectDigest: "issuer-subject"}); !errors.Is(err, ErrConflict) {
		t.Fatal("duplicate SSO subject", err)
	}
	if err := s.DeleteMember(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MemberByDigest(ctx, "digest"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}
