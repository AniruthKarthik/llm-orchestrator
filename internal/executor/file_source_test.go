package executor

import (
	"context"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestFileMissingSource(t *testing.T) {
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)
	if err := e.registry.Register("structured", testWorker(func(context.Context, *ExecutionContext, *core.Task) (map[string]any, error) {
		return map[string]any{"rows": []any{"valuable result"}}, nil
	})); err != nil {
		t.Fatal(err)
	}
	wf := testWorkflow(t, "report", core.NewTask("data", "report", "structured", "", nil, nil), core.NewTask("file", "report", "file.create", "", map[string]any{"name": "report.csv", "mediaType": "text/csv", "fromTask": "data"}, []string{"data"}))
	if err := e.Execute(t.Context(), wf); err == nil {
		t.Fatal("missing dependency response became a successful empty file")
	}
}
