package store

import (
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const postgresTestMigrations = "../../migrations"

func postgresTestSchema(t testing.TB) string {
	t.Helper()
	connString := os.Getenv("TEST_DB_URL")
	if connString == "" {
		t.Skip("TEST_DB_URL is required for the PostgreSQL integration tests")
	}
	dsn, err := url.Parse(connString)
	if err != nil {
		t.Fatal(err)
	}
	schema := "orch_test_" + strings.ToLower(rand.Text())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, connString)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := admin.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	identifier := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+identifier); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP SCHEMA "+identifier+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	query := dsn.Query()
	query.Set("search_path", schema)
	dsn.RawQuery = query.Encode()
	return dsn.String()
}

func TestPostgresStore(t *testing.T) {
	connString := postgresTestSchema(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := NewPostgresStore(ctx, connString, postgresTestMigrations)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 1. Test Workflow
	wID := "wf-1"
	workflow := WorkflowRecord{
		ID:          wID,
		Name:        "Test Workflow",
		Description: "A test workflow",
		Status:      string(core.WorkflowPending),
		CreatedAt:   time.Now().Round(time.Microsecond).UTC(), // Postgres precision
		Timeout:     time.Hour,
	}

	err = s.SaveWorkflow(t.Context(), workflow)
	if err != nil {
		t.Errorf("SaveWorkflow failed: %v", err)
	}

	retrievedW, err := s.GetWorkflow(t.Context(), wID)
	if err != nil {
		t.Errorf("GetWorkflow failed: %v", err)
	}
	if retrievedW.Name != workflow.Name {
		t.Errorf("Expected name %s, got %s", workflow.Name, retrievedW.Name)
	}

	workflow.Status = string(core.WorkflowRunning)
	now := time.Now().Round(time.Microsecond).UTC()
	workflow.StartedAt = &now
	err = s.UpdateWorkflow(t.Context(), workflow)
	if err != nil {
		t.Errorf("UpdateWorkflow failed: %v", err)
	}

	retrievedW, _ = s.GetWorkflow(t.Context(), wID)
	if retrievedW.Status != string(core.WorkflowRunning) {
		t.Errorf("Expected status %s, got %s", core.WorkflowRunning, retrievedW.Status)
	}

	// 2. Test Tasks
	tID := "task-1"
	task := TaskRecord{
		ID:         tID,
		WorkflowID: wID,
		Name:       "Test Task",
		Status:     string(core.TaskPending),
		Input:      map[string]any{"key": "value"},
		CreatedAt:  time.Now().Round(time.Microsecond).UTC(),
		Timeout:    time.Minute,
	}

	err = s.SaveTask(t.Context(), task)
	if err != nil {
		t.Errorf("SaveTask failed: %v", err)
	}

	retrievedT, err := s.GetTask(t.Context(), wID, tID)
	if err != nil {
		t.Errorf("GetTask failed: %v", err)
	}
	if retrievedT.Input["key"] != "value" {
		t.Errorf("Expected input value 'value', got %v", retrievedT.Input["key"])
	}

	workflows, err := s.ListWorkflows(t.Context())
	if err != nil || len(workflows) != 1 || workflows[0].TaskCount != 1 {
		t.Fatalf("workflow task projection: %+v, %v", workflows, err)
	}
	metrics, err := s.ReadMetrics(ctx)
	if err != nil || metrics != (Metrics{Active: 1, Total: 1, QueueDepth: 1, PendingTasks: 1}) {
		t.Fatalf("metrics = %+v, %v", metrics, err)
	}
	past := now.Add(-2 * time.Minute)
	task.Status, task.StartedAt = string(core.TaskRunning), &past
	if err := s.UpdateTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	overdue, err := s.ListOverdueWorkflows(ctx, now)
	if err != nil || len(overdue) != 1 || overdue[0].WorkflowID != wID {
		t.Fatalf("overdue workflows = %+v, %v", overdue, err)
	}
	if err := s.SaveTask(t.Context(), TaskRecord{ID: "bad", WorkflowID: wID, Input: map[string]any{"invalid": make(chan int)}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid task JSON error = %v", err)
	}

	task.Status = string(core.TaskCompleted)
	task.Options = &core.ExecutionOptions{Context: &core.ContextBudget{WindowTokens: 8192, MaxOutputTokens: 512}}
	task.Output = map[string]any{"result": 42.0} // JSON numbers are float64
	err = s.UpdateTask(t.Context(), task)
	if err != nil {
		t.Errorf("UpdateTask failed: %v", err)
	}

	tasks, err := s.GetWorkflowTasks(t.Context(), wID)
	if err != nil {
		t.Errorf("GetWorkflowTasks failed: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("Expected 1 task, got %d", len(tasks))
	}
	if tasks[0].Options == nil || tasks[0].Options.Context.MaxOutputTokens != 512 {
		t.Fatalf("execution options did not survive PostgreSQL: %+v", tasks[0].Options)
	}
	// Check output
	if tasks[0].Output["result"] != 42.0 {
		t.Errorf("Expected output result 42, got %v", tasks[0].Output["result"])
	}

	// 3. Test Checkpoints
	checkpoint := CheckpointRecord{
		WorkflowID: wID,
		StateData:  []byte(`{"state": "saved"}`),
		Timestamp:  time.Now().Round(time.Microsecond).UTC(),
	}

	err = s.SaveCheckpoint(t.Context(), checkpoint)
	if err != nil {
		t.Errorf("SaveCheckpoint failed: %v", err)
	}

	latestCP, err := s.GetLatestCheckpoint(t.Context(), wID)
	if err != nil {
		t.Errorf("GetLatestCheckpoint failed: %v", err)
	}
	if string(latestCP.StateData) != string(checkpoint.StateData) {
		t.Errorf("Expected state data %s, got %s", checkpoint.StateData, latestCP.StateData)
	}
}

func TestPostgresArtifactMigrations(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		upgrade func(*testing.T, *migrate.Migrate, *pgxpool.Pool)
	}{
		{"fresh", nil},
		{"locally corrected v7", func(t *testing.T, m *migrate.Migrate, db *pgxpool.Pool) {
			mustMigrate(t, m.Migrate(7))
			execPostgres(t, db, `
				ALTER TABLE tasks ADD UNIQUE (id);
				ALTER TABLE artifacts DROP CONSTRAINT artifacts_task_workflow_fkey;
				ALTER TABLE artifacts ADD FOREIGN KEY (task_id) REFERENCES tasks(id);
			`)
			seedLegacyTask(t, db)
			execPostgres(t, db, `INSERT INTO artifacts (id, workflow_id, task_id, name, type, created_at)
				VALUES ('artifact', 'original', 'root', 'Result', 'JSON', now())`)
		}},
		{"dirty v4", func(t *testing.T, m *migrate.Migrate, db *pgxpool.Pool) {
			mustMigrate(t, m.Migrate(3))
			seedLegacyTask(t, db)
			execPostgres(t, db, `UPDATE schema_migrations SET version = 4, dirty = TRUE`)
			err := m.Up()
			var dirty migrate.ErrDirty
			if !errors.As(err, &dirty) || dirty.Version != 4 {
				t.Fatalf("expected dirty version 4, got %v", err)
			}
			mustMigrate(t, m.Force(3))
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			dsn := postgresTestSchema(t)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			db, err := pgxpool.New(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			m, err := migrate.New("file://"+postgresTestMigrations, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				sourceErr, dbErr := m.Close()
				if err := errors.Join(sourceErr, dbErr); err != nil {
					t.Error(err)
				}
			}()
			if scenario.upgrade != nil {
				scenario.upgrade(t, m, db)
			}
			mustMigrate(t, m.Up())
			version, dirty, err := m.Version()
			if err != nil || version != 46 || dirty {
				t.Fatalf("expected clean version 46, got %d, dirty=%v, err=%v", version, dirty, err)
			}
			if scenario.upgrade == nil {
				seedLegacyTask(t, db)
			}
			s := &PostgresStore{pool: db}
			for _, read := range []func() ([]TaskRecord, error){
				func() ([]TaskRecord, error) {
					task, err := s.GetTask(t.Context(), "original", "root")
					return []TaskRecord{task}, err
				},
				func() ([]TaskRecord, error) { return s.GetWorkflowTasks(t.Context(), "original") },
				func() ([]TaskRecord, error) {
					return s.ListTasksByStatus(context.Background(), string(core.TaskPending))
				},
			} {
				tasks, err := read()
				if err != nil || len(tasks) != 1 || tasks[0].ID != "root" ||
					tasks[0].Provider != "" || tasks[0].Description != "" || len(tasks[0].Dependencies) != 0 {
					t.Fatalf("legacy task read: %+v, %v", tasks, err)
				}
			}
			if scenario.name == "locally corrected v7" {
				if _, err := s.GetArtifact(t.Context(), "artifact"); err != nil {
					t.Fatalf("legacy artifact was lost: %v", err)
				}
				archived, err := s.ListLegacyArtifacts(ctx, "original")
				if err != nil || len(archived) != 1 || archived[0].ID != "artifact" || archived[0].RunID != "" {
					t.Fatalf("legacy archive: %+v (%v)", archived, err)
				}
			}
			execPostgres(t, db, `INSERT INTO workflows (id, name, status, created_at, timeout)
				VALUES ('other', 'Other', 'PENDING', now(), 0)`)
			err = s.SaveArtifact(t.Context(), ArtifactRecord{
				ID: "wrong-owner", WorkflowID: "other", TaskID: "root", Name: "Result",
				Type: "JSON", CreatedAt: time.Now(),
			})
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
				t.Fatalf("expected composite foreign key violation, got %v", err)
			}
		})
	}
}

func seedLegacyTask(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	execPostgres(t, db, `
		INSERT INTO workflows (id, name, status, created_at, timeout)
		VALUES ('original', 'Original', 'PENDING', now(), 0);
		INSERT INTO tasks (id, workflow_id, name, status, created_at, timeout)
		VALUES ('root', 'original', 'Root', 'PENDING', now(), 0);
	`)
}

func execPostgres(t *testing.T, db *pgxpool.Pool, query string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := db.Exec(ctx, query); err != nil {
		t.Fatal(err)
	}
}

func mustMigrate(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPostgresDefinitionAndCompletionAreAtomic(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := NewPostgresStore(ctx, postgresTestSchema(t), postgresTestMigrations)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	wf := WorkflowRecord{ID: "definition", Name: "Original", Status: "PENDING", CreatedAt: time.Now(), FailurePolicy: core.FailurePolicyContinueOnFailure}
	task := TaskRecord{ID: "root", WorkflowID: wf.ID, Name: "Task", Status: "PENDING", CreatedAt: time.Now(), FailurePolicy: core.FailurePolicyFailFast}
	agent := AgentRecord{ID: "agent", Name: "Agent", Provider: "fake", Model: "model", Role: "EXECUTOR"}
	def := Definition{Workflow: wf, Tasks: []TaskRecord{task}, Agents: []AgentRecord{agent}}
	if err := s.SaveDefinition(ctx, def, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveDefinition(ctx, def, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate create: %v", err)
	}

	def.Workflow.Name = "Changed"
	def.Tasks[0].Name = "invalid\x00text"
	def.Agents[0].SystemPrompt = "uncommitted"
	if err := s.SaveDefinition(ctx, def, true); err == nil {
		t.Fatal("expected invalid task to roll back replacement")
	}
	record, err := s.GetWorkflow(t.Context(), wf.ID)
	if err != nil || record.Name != "Original" || record.FailurePolicy != wf.FailurePolicy {
		t.Fatalf("workflow changed after failed transaction: %+v, %v", record, err)
	}
	storedAgent, err := s.GetAgent(t.Context(), agent.ID)
	if err != nil || storedAgent.SystemPrompt != "" {
		t.Fatalf("agent changed after failed transaction: %+v, %v", storedAgent, err)
	}
	task.Status = "COMPLETED"
	artifact := ArtifactRecord{ID: "artifact", WorkflowID: wf.ID, TaskID: task.ID, Name: "invalid\x00text", Type: "JSON", CreatedAt: time.Now()}
	if err := s.CompleteTask(ctx, task, artifact); err == nil {
		t.Fatal("expected invalid artifact to roll back task completion")
	}
	savedTask, err := s.GetTask(t.Context(), wf.ID, task.ID)
	if err != nil || savedTask.Status != "PENDING" || savedTask.FailurePolicy != task.FailurePolicy {
		t.Fatalf("task changed after failed transaction: %+v, %v", savedTask, err)
	}
}

func TestPostgresDurableRunsAndReconciliation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dsn := postgresTestSchema(t)
	s, err := NewPostgresStore(ctx, dsn, postgresTestMigrations)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	release, err := s.AcquireExecutionOwner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := s.AcquireExecutionOwner(ctx); !errors.Is(err, ErrConflict) {
		if second != nil {
			second()
		}
		t.Fatalf("second executor acquired schema: %v", err)
	}
	defer release()

	now := time.Now().UTC()
	wf := WorkflowRecord{ID: "workflow", Name: "Workflow", Status: "RUNNING", RunID: "run1", CreatedAt: now, StartedAt: &now}
	task := TaskRecord{ID: "task", WorkflowID: wf.ID, Name: "Task", Status: "PENDING", RunID: wf.RunID, CreatedAt: now}
	run := RunRecord{ID: wf.RunID, WorkflowID: wf.ID, Status: RunQueued, CreatedAt: now,
		Definition: Definition{Workflow: wf, Tasks: []TaskRecord{task}}, Projected: true}
	if err := s.CreateRun(ctx, run, []TaskRecord{task}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRun(ctx, run, []TaskRecord{task}, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate delivery: %v", err)
	}
	if err := s.StartRun(ctx, wf, []TaskRecord{task}); err != nil {
		t.Fatal(err)
	}
	if err := s.StartRun(ctx, wf, []TaskRecord{task}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate start: %v", err)
	}
	task.Status, task.Attempt, task.StartedAt = "WAITING_FOR_APPROVAL", 1, &now
	approval := ApprovalRecord{ID: "approval", RunID: run.ID, WorkflowID: wf.ID, TaskID: task.ID, Status: ApprovalPending, CreatedAt: now}
	if err := s.SaveApproval(ctx, approval, task); err != nil {
		t.Fatal(err)
	}
	if count, err := s.InterruptRuns(ctx); err != nil || count != 1 {
		t.Fatalf("reconcile: %d, %v", count, err)
	}
	if count, err := s.InterruptRuns(ctx); err != nil || count != 0 {
		t.Fatalf("duplicate reconcile: %d, %v", count, err)
	}
	view, err := s.GetRun(ctx, run.ID)
	if err != nil || view.Status != RunInterrupted || len(view.Tasks) != 1 || view.Tasks[0].Status != "CANCELED" ||
		len(view.Approvals) != 1 || view.Approvals[0].Status != ApprovalExpired ||
		len(view.Attempts) != 1 || view.Attempts[0].Status != "CANCELED" {
		t.Fatalf("interrupted history: %+v (%v)", view, err)
	}
	summary, err := s.GetRunSummary(ctx, run.ID)
	if err != nil || summary.ID != run.ID || summary.WorkflowID != wf.ID || summary.Status != RunInterrupted || summary.Definition.Workflow.ID != "" || len(summary.Definition.Tasks) != 0 {
		t.Fatalf("interrupted summary: %+v (%v)", summary, err)
	}
	if _, err := s.GetRunSummary(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing summary: %v", err)
	}
	entries, err := s.ListRunEvents(ctx, run.ID, 100)
	if err != nil || len(entries) != 3 || entries[2].Type != "WORKFLOW_INTERRUPTED" {
		t.Fatalf("interrupted timeline: %+v (%v)", entries, err)
	}

	run.ID, run.ParentID, run.CreatedAt = "run2", "run1", now.Add(time.Second)
	wf.RunID, task.RunID, task.Status, task.Attempt = run.ID, run.ID, "PENDING", 0
	if err := s.CreateRun(ctx, run, []TaskRecord{task}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.StartRun(ctx, wf, []TaskRecord{task}); err != nil {
		t.Fatal(err)
	}
	task.Status, task.Attempt, task.FinishedAt = "COMPLETED", 1, &now
	artifact := ArtifactRecord{RunID: run.ID, WorkflowID: wf.ID, TaskID: task.ID, ID: "result", Name: "Result", Type: "JSON", CreatedAt: now}
	if err := s.CompleteTask(ctx, task, artifact); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveCheckpoint(t.Context(), CheckpointRecord{RunID: run.ID, WorkflowID: wf.ID, StateData: []byte(`{}`), Timestamp: now}); err != nil {
		t.Fatal(err)
	}
	wf.Status, wf.FinishedAt = "COMPLETED", &now
	if err := s.FinishRun(ctx, wf, RunCompleted, ""); err != nil {
		t.Fatal(err)
	}
	last, err := s.GetRun(ctx, run.ID)
	if err != nil || last.Status != RunCompleted || len(last.Artifacts) != 1 || last.Artifacts[0].RunID != run.ID {
		t.Fatalf("completed history: %+v (%v)", last, err)
	}
	past, err := s.ListRuns(ctx, wf.ID, run.ID, 1)
	if err != nil || len(past) != 1 || past[0].ID != "run1" {
		t.Fatalf("run cursor: %+v (%v)", past, err)
	}
	if err := s.DeleteWorkflow(t.Context(), wf.ID); err != nil {
		t.Fatal(err)
	}
	last, err = s.GetRun(ctx, run.ID)
	if err != nil || len(last.Artifacts) != 1 {
		t.Fatalf("deleted workflow lost run history: %+v (%v)", last, err)
	}
	entries, err = s.ListRunEvents(ctx, run.ID, 100)
	if err != nil || len(entries) != 3 {
		t.Fatalf("terminal timeline: %+v (%v)", entries, err)
	}
	page, err := s.ReadTrace(ctx, run.ID, "", 2, false)
	if err != nil || len(page) != 2 {
		t.Fatalf("first trace page: %+v (%v)", page, err)
	}
	next, err := s.ReadTrace(ctx, run.ID, page[1].ID, 2, false)
	if err != nil || len(next) != 1 || !eventBefore(page[1], next[0]) {
		t.Fatalf("trace cursor: %+v (%v)", next, err)
	}
}

func TestPostgresEventTriggerEnrollmentMigration(t *testing.T) {
	dsn := postgresTestSchema(t)
	db, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m, err := migrate.New("file://"+postgresTestMigrations, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		sourceErr, dbErr := m.Close()
		if err := errors.Join(sourceErr, dbErr); err != nil {
			t.Error(err)
		}
	}()
	mustMigrate(t, m.Migrate(36))
	execPostgres(t, db, `INSERT INTO event_triggers (id,source,workflow_id,secret_ref,created_by,cursor)
		VALUES ('legacy','webhook','workflow','secret-ref','owner','saved-cursor')`)
	s := &PostgresStore{pool: db}
	for range 2 {
		mustMigrate(t, m.Migrate(37))
		trigger, err := s.GetEventTrigger(t.Context(), "legacy")
		if err != nil || trigger.ExecutionIdentity.MemberID != "" || trigger.CreatedBy != "owner" || trigger.Cursor != "saved-cursor" {
			t.Fatalf("legacy trigger enrollment = %q, creator = %q, cursor = %q, err = %v", trigger.ExecutionIdentity.MemberID, trigger.CreatedBy, trigger.Cursor, err)
		}
		execPostgres(t, db, `UPDATE event_triggers SET execution_actor='owner', execution_actor_digest='owner' WHERE id='legacy'`)
		mustMigrate(t, m.Migrate(36))
	}
}

func TestPostgresScheduleEnrollmentMigration(t *testing.T) {
	dsn := postgresTestSchema(t)
	db, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m, err := migrate.New("file://"+postgresTestMigrations, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		sourceErr, dbErr := m.Close()
		if err := errors.Join(sourceErr, dbErr); err != nil {
			t.Error(err)
		}
	}()
	mustMigrate(t, m.Migrate(37))
	execPostgres(t, db, `INSERT INTO schedules (id,workflow_id,kind,created_by,poll_cursor)
		VALUES ('legacy','workflow','interval','owner','saved-cursor')`)
	execPostgres(t, db, `INSERT INTO schedule_deliveries (id,schedule_id,scheduled_for,run_id,status)
		VALUES ('old-delivery','legacy',now(),'old-run','TRIGGERED')`)
	s := &PostgresStore{pool: db}
	for range 2 {
		mustMigrate(t, m.Migrate(38))
		schedule, err := s.GetSchedule(t.Context(), "legacy")
		if err != nil || schedule.ExecutionIdentity.MemberID != "" || schedule.CreatedBy != "owner" || schedule.PollCursor != "saved-cursor" {
			t.Fatalf("legacy schedule enrollment = %q, creator = %q, cursor = %q, err = %v", schedule.ExecutionIdentity.MemberID, schedule.CreatedBy, schedule.PollCursor, err)
		}
		pending, err := s.PendingScheduleDeliveries(t.Context(), "")
		if err != nil || len(pending) != 0 {
			t.Fatalf("legacy deliveries in recovery sweep = %+v, err = %v", pending, err)
		}
		mustMigrate(t, m.Migrate(37))
	}
}

func TestPostgresAppReleaseBindingMigration(t *testing.T) {
	dsn := postgresTestSchema(t)
	db, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m, err := migrate.New("file://"+postgresTestMigrations, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		sourceErr, dbErr := m.Close()
		if err := errors.Join(sourceErr, dbErr); err != nil {
			t.Error(err)
		}
	}()
	mustMigrate(t, m.Migrate(38))
	execPostgres(t, db, `INSERT INTO template_versions (id, version, status, spec, checksum) VALUES
		('plain', 1, 'PUBLISHED', '{"workflow":{"tasks":[{"id":"step","name":"file.create"}]}}', 'fixture'),
		('bound', 1, 'PUBLISHED', '{"requiredConnections":[{"alias":"logs"}],"workflow":{"tasks":[{"id":"step","name":"file.create","connectionAlias":"logs"}]}}', 'fixture')`)
	execPostgres(t, db, `INSERT INTO published_apps (slug,title,mode,template_id,token_digest)
		VALUES ('legacy','Legacy','report','plain','fixture')`)
	execPostgres(t, db, `INSERT INTO app_releases (slug,release_version,template_id,template_version,workflow_id) VALUES
		('legacy',1,'plain',1,'plain-workflow'),('legacy',2,'bound',1,'bound-workflow'),('legacy',3,'missing',1,'missing-workflow')`)
	s := &PostgresStore{pool: db}
	for range 2 {
		mustMigrate(t, m.Migrate(39))
		releases, err := s.ListAppReleases(t.Context(), "legacy")
		if err != nil || len(releases) != 3 {
			t.Fatalf("legacy release count = %d, err = %v", len(releases), err)
		}
		if releases[0].ConnectionBindings == nil || len(releases[0].ConnectionBindings) != 0 ||
			releases[1].ConnectionBindings != nil || releases[2].ConnectionBindings != nil {
			t.Fatal("migration should enroll only the binding-free release")
		}
		mustMigrate(t, m.Migrate(38))
	}
}

func TestPostgresToolActionRevisionMigration(t *testing.T) {
	dsn := postgresTestSchema(t)
	db, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m, err := migrate.New("file://"+postgresTestMigrations, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		sourceErr, dbErr := m.Close()
		if err := errors.Join(sourceErr, dbErr); err != nil {
			t.Error(err)
		}
	}()
	mustMigrate(t, m.Migrate(39))
	execPostgres(t, db, `INSERT INTO tool_actions (name,method,base_url,credential_id)
		VALUES ('directory.read','GET','https://fixture.test','candidate')`)
	s := &PostgresStore{pool: db}
	for range 2 {
		mustMigrate(t, m.Migrate(40))
		tool, err := s.GetToolAction(t.Context(), "directory.read")
		if err != nil || tool.ActionRevision == "" || tool.CredentialID != "candidate" {
			t.Fatalf("revision = %q, credential reference = %q, err = %v", tool.ActionRevision, tool.CredentialID, err)
		}
		reapplied := m.Migrate(40)
		if !errors.Is(reapplied, migrate.ErrNoChange) {
			t.Fatalf("repeat migration: %v", reapplied)
		}
		unchanged, err := s.GetToolAction(t.Context(), "directory.read")
		if err != nil || unchanged.ActionRevision != tool.ActionRevision {
			t.Fatalf("revision changed during repeated migration: %q, err = %v", unchanged.ActionRevision, err)
		}
		original := CredentialRecord{ID: tool.CredentialID, Ciphertext: []byte("original fixture")}
		if err := s.EnrollToolCredential(t.Context(), tool.Name, tool.ActionRevision, original); err != nil {
			t.Fatal(err)
		}
		revised, err := s.PutToolAction(t.Context(), tool)
		if err != nil {
			t.Fatal(err)
		}
		latest := CredentialRecord{ID: tool.CredentialID, Ciphertext: []byte("current fixture")}
		if err := s.EnrollToolCredential(t.Context(), tool.Name, revised.ActionRevision, latest); err != nil {
			t.Fatal(err)
		}
		if err := s.EnrollToolCredential(t.Context(), tool.Name, tool.ActionRevision, original); !errors.Is(err, ErrConflict) {
			t.Fatalf("stale grant enrollment returned %v", err)
		}
		current, err := s.Credential(t.Context(), tool.CredentialID)
		if err != nil || string(current.Ciphertext) != "current fixture" {
			t.Fatalf("stale enrollment replaced the current credential, err = %v", err)
		}
		mustMigrate(t, m.Migrate(39))
	}
}

func TestPostgresMailDestinationMigration(t *testing.T) {
	dsn := postgresTestSchema(t)
	db, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m, err := migrate.New("file://"+postgresTestMigrations, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		sourceErr, dbErr := m.Close()
		if err := errors.Join(sourceErr, dbErr); err != nil {
			t.Error(err)
		}
	}()
	mustMigrate(t, m.Migrate(40))
	execPostgres(t, db, `INSERT INTO connector_grants (id,provider,grant_type,credential_id,status)
		VALUES ('legacy-mail','imap_smtp','team','credential-fixture','CONNECTED')`)
	s := &PostgresStore{pool: db}
	for range 2 {
		mustMigrate(t, m.Migrate(41))
		grant, err := s.GetConnectorGrant(t.Context(), "legacy-mail")
		if err != nil || grant.MailDestinations != nil || grant.CredentialID != "credential-fixture" {
			t.Fatalf("legacy mail destination = %+v, credential ref = %q, err = %v", grant.MailDestinations, grant.CredentialID, err)
		}
		grant.AuthURL, grant.TokenURL, grant.ClientID = "https://fixture.test/auth", "https://fixture.test/token", "fixture"
		grant.RequestedScopes = []string{"imap.read"}
		grant.MailDestinations = map[string]string{"imap.poll": "imap://127.0.0.2:1143"}
		if _, err := s.UpdateConnectorGrant(t.Context(), grant); err != nil {
			t.Fatal(err)
		}
		enrolled, err := s.GetConnectorGrant(t.Context(), grant.ID)
		if err != nil || enrolled.MailDestinations["imap.poll"] != "imap://127.0.0.2:1143" {
			t.Fatalf("approved endpoint = %+v, err = %v", enrolled.MailDestinations, err)
		}
		mustMigrate(t, m.Migrate(40))
	}
}

func TestPostgresKnowledgeProvenanceMigration(t *testing.T) {
	dsn := postgresTestSchema(t)
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	migration, err := migrate.New("file://"+postgresTestMigrations, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		sourceErr, databaseErr := migration.Close()
		if err := errors.Join(sourceErr, databaseErr); err != nil {
			t.Error(err)
		}
	}()
	mustMigrate(t, migration.Migrate(41))
	execPostgres(t, pool, `INSERT INTO knowledge_documents(id,source_type,source_id,title) VALUES ('legacy','manual','source','Legacy title');
		INSERT INTO knowledge_chunks(id,document_id,chunk_index,text) VALUES ('legacy-chunk','legacy',0,'Legacy data');`)
	db := &PostgresStore{pool: pool}
	ctx := t.Context()
	for range 2 {
		mustMigrate(t, migration.Migrate(42))
		docs, err := db.ListKnowledgeDocuments(ctx, "")
		if err != nil || len(docs) != 1 || !docs[0].RequiresReindex {
			t.Fatalf("legacy publication did not require reindexing: %+v (%v)", docs, err)
		}
		owner := KnowledgeQuery{Query: "legacy", Role: "owner", IncludeStale: true}
		if _, err := db.GetKnowledgeDocument(ctx, "legacy", owner); !errors.Is(err, ErrKnowledgeAccess) {
			t.Fatalf("legacy detail returned %v", err)
		}
		if hits, err := db.SearchKnowledge(ctx, owner); err != nil || len(hits) != 0 {
			t.Fatalf("legacy chunks were exposed: %+v (%v)", hits, err)
		}
		mustMigrate(t, migration.Up())
		doc, err := db.PutKnowledgeDocument(ctx, KnowledgeDocument{SourceType: "manual", SourceID: "source"}, ChunkKnowledgeText("Re-enrolled data", "section", 100))
		if err != nil || doc.RequiresReindex || doc.ID != "legacy" {
			t.Fatalf("re-enrolled publication = %+v (%v)", doc, err)
		}
		mustMigrate(t, migration.Migrate(41))
	}
}
