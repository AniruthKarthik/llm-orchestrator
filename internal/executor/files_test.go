package executor

import (
	"encoding/json"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestFileHandlesAcrossTasks(t *testing.T) {
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)
	wf := testWorkflow(t, "files",
		core.NewTask("create", "files", "file.create", "", map[string]any{"name": "report.md", "mediaType": "text/markdown", "content": "first revision"}, nil),
		core.NewTask("read", "files", "file.read", "", map[string]any{"fromTask": "create"}, []string{"create"}),
		core.NewTask("edit", "files", "file.write", "", map[string]any{"fromTask": "create", "name": "report.md", "mediaType": "text/markdown", "content": "second revision"}, []string{"create"}),
		core.NewTask("readAgain", "files", "file.read", "", map[string]any{"fromTask": "edit"}, []string{"edit"}),
	)
	if err := e.Execute(t.Context(), wf); err != nil {
		t.Fatal(err)
	}
	read, err := db.GetTask(t.Context(), "files", "read")
	if err != nil || read.Output["content"] != "first revision" {
		t.Fatal(read.Output, err)
	}
	again, err := db.GetTask(t.Context(), "files", "readAgain")
	if err != nil || again.Output["content"] != "second revision" {
		t.Fatal(again.Output, err)
	}
	var handle core.FileHandle
	raw, err := json.Marshal(again.Output["file"])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &handle); err != nil {
		t.Fatal(err)
	}
	if handle.Version != 2 {
		t.Fatal(handle)
	}
	// A fresh executor can read the stored handle without the prior in-memory registry.
	after := newLifecycleExecutor(db, nil)
	follow := testWorkflow(t, "later", core.NewTask("read", "later", "file.read", "", map[string]any{"file": handle}, nil))
	if err := after.Execute(t.Context(), follow); err != nil {
		t.Fatal(err)
	}
}
