package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestMemorySnapshotsAndValidation(t *testing.T) {
	s := NewMemoryStore()
	ctx := t.Context()
	timeValue := time.Now()
	raw := json.RawMessage(`{"value":1}`)
	input := map[string][]json.RawMessage{"nested": {raw}}
	if err := s.SaveWorkflow(ctx, WorkflowRecord{ID: "workflow"}); err != nil {
		t.Fatal(err)
	}
	task := TaskRecord{
		ID: "task", WorkflowID: "workflow", StartedAt: &timeValue,
		Input: map[string]any{"typed": input}, RetryPolicy: &core.RetryPolicy{MaxRetries: 2},
	}
	if err := s.SaveTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	raw[9] = '9'
	task.RetryPolicy.MaxRetries = 99
	snapshot, err := s.GetTask(ctx, "workflow", "task")
	if err != nil {
		t.Fatal(err)
	}
	if string(snapshot.Input["typed"].(map[string][]json.RawMessage)["nested"][0]) != `{"value":1}` ||
		snapshot.RetryPolicy.MaxRetries != 2 {
		t.Fatalf("write shares state with caller: %+v", snapshot)
	}
	runtimeTask := RecordToTask(snapshot)
	*runtimeTask.StartedAt = time.Time{}
	runtimeTask.RetryPolicy.MaxRetries++
	if snapshot.StartedAt.IsZero() || snapshot.RetryPolicy.MaxRetries != 2 {
		t.Fatal("record mapper shares pointer fields")
	}
	if err := s.SaveEvent(ctx, EventRecord{Payload: map[string]any{"bad": make(chan int)}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid input: %v", err)
	}
}

func TestPostgresArchitectureProjections(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	storage, err := NewPostgresStore(ctx, postgresTestSchema(t), "../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()

	for _, count := range []int{10, 1000} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			_, err := storage.pool.Exec(ctx, "TRUNCATE workflows CASCADE")
			if err != nil {
				t.Fatal(err)
			}
			_, err = storage.pool.Exec(ctx, `INSERT INTO workflows(id,name,status,created_at,timeout)
				SELECT 'wf-' || lpad(i::text,4,'0'), 'workflow ' || i, 'PENDING', now(), 0
				FROM generate_series(1,$1::int) i`, count)
			if err != nil {
				t.Fatal(err)
			}
			_, err = storage.pool.Exec(ctx, `INSERT INTO tasks(id,workflow_id,name,status,created_at,timeout)
				SELECT 'task',id,'name','PENDING',now(),0 FROM workflows`)
			if err != nil {
				t.Fatal(err)
			}
			metrics, err := storage.ReadMetrics(ctx)
			if err != nil || metrics.PendingTasks != count || metrics.Total != count || metrics.QueueDepth != count {
				t.Fatalf("metrics %+v: %v", metrics, err)
			}
			sampleWorkflowPages(t, ctx, storage, count)
			if _, err := storage.pool.Exec(ctx, "ANALYZE workflows, tasks"); err != nil {
				t.Fatal(err)
			}
			workflowPlan := listingPlan(t, ctx, storage.pool, workflowPageQuery, "wf-0001", 3, "", "")
			queuePlan := listingPlan(t, ctx, storage.pool, queuePageQuery, "", "", "", 3, "")
			if count == 1000 && (!strings.Contains(workflowPlan, "workflows_page_idx") || !strings.Contains(queuePlan, "tasks_queue_page_idx")) {
				t.Fatalf("expected indexed pagination at %d rows", count)
			}
		})
	}
	for _, id := range []string{"first", "second", "third"} {
		event := EventRecord{ID: id, WorkflowID: "wf-0001", Type: "TEST", Severity: "info", Timestamp: time.Now()}
		if err := storage.SaveEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	first := int64(0)
	page, err := storage.ReadEventPage(ctx, "wf-0001", &first, 2)
	if err != nil || !page.More || len(page.Events) != 2 || page.Events[1].ID != "second" {
		t.Fatalf("first page %+v: %v", page, err)
	}
	page, err = storage.ReadEventPage(ctx, "wf-0001", &page.Cursor, 2)
	if err != nil || page.More || len(page.Events) != 1 || page.Events[0].ID != "third" {
		t.Fatalf("second page %+v: %v", page, err)
	}

	run := RunRecord{ID: "run", WorkflowID: "wf-0001", Status: RunQueued, CreatedAt: time.Now(),
		Definition: Definition{Workflow: WorkflowRecord{ID: "wf-0001"}}}
	if err := storage.CreateRun(ctx, run, nil, nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		event := EventRecord{ID: "usage", RunID: run.ID, WorkflowID: run.WorkflowID, Type: "TASK_TOKEN_USAGE",
			Severity: "info", Timestamp: time.Now(), Payload: map[string]any{"model": "fake", "total_tokens": 12}}
		if err := storage.SaveEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	totals, err := storage.ReadTokenTotals(ctx)
	if err != nil || len(totals) != 1 || totals[0].Model != "fake" || totals[0].TotalTokens != 12 {
		t.Fatalf("deduplicated usage %+v: %v", totals, err)
	}

	lock, err := storage.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := lock.Rollback(ctx); err != nil {
			t.Error(err)
		}
	}()
	if _, err := lock.Exec(ctx, "LOCK TABLE workflows IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	deadline, stop := context.WithTimeout(ctx, 75*time.Millisecond)
	defer stop()
	start := time.Now()
	if _, err := storage.GetWorkflow(deadline, "wf-0001"); !errors.Is(err, ErrUnavailable) ||
		!errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatalf("stalled workflow read did not honor caller deadline: %v after %v", err, time.Since(start))
	}
}

func sampleWorkflowPages(t *testing.T, ctx context.Context, storage *PostgresStore, count int) {
	t.Helper()
	workflows, err := storage.ListWorkflowPage(ctx, "wf-0001", "", 3)
	if err != nil || len(workflows) != 3 || workflows[0].ID != "wf-0002" || workflows[0].TaskCount != 1 {
		t.Fatalf("workflow page %+v: %v", workflows, err)
	}
	match, err := storage.ListWorkflowPage(ctx, "", fmt.Sprintf("FLOW %d", count), 1)
	if err != nil || len(match) != 1 || !strings.HasSuffix(match[0].ID, fmt.Sprintf("%04d", count)) {
		t.Fatalf("workflow search %+v: %v", match, err)
	}
	queue, err := storage.ListQueuePage(ctx, QueueCursor{}, "", 2)
	if err != nil || len(queue) != 2 {
		t.Fatalf("queue page %+v: %v", queue, err)
	}
	next, err := storage.ListQueuePage(ctx, queue[1].Cursor(), "", 2)
	if err != nil || len(next) != 2 || next[0].WorkflowID != "wf-0003" || next[0].ID != queue[1].ID {
		t.Fatalf("queue cursor %+v: %v", next, err)
	}
}

func listingPlan(t *testing.T, ctx context.Context, pool *pgxpool.Pool, query string, args ...any) string {
	t.Helper()
	rows, err := pool.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&plan, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	t.Log("\n" + plan.String())
	return plan.String()
}
