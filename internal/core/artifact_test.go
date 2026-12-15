package core

import (
	"fmt"
	"testing"
)

func TestArtifactViewsAreScopedAndStable(t *testing.T) {
	registry := NewArtifactRegistry()
	for _, artifact := range []*Artifact{
		{ID: "previous", WorkflowID: "workflow", RunID: "previous", TaskID: "task"},
		{ID: "current", WorkflowID: "workflow", RunID: "current", TaskID: "task"},
		{ID: "different workflow", WorkflowID: "different", RunID: "current", TaskID: "task"},
	} {
		if err := registry.Register(artifact); err != nil {
			t.Fatal(err)
		}
	}
	view := registry.View("workflow", "current")
	if err := registry.Register(&Artifact{ID: "late", WorkflowID: "workflow", RunID: "current"}); err != nil {
		t.Fatal(err)
	}
	if got := view.List(); len(got) != 1 || got[0].ID != "current" {
		t.Fatalf("unexpected stage artifacts: %+v", got)
	}
	if got := registry.ListByRun("workflow", "current"); len(got) != 2 || got[0].ID != "late" {
		t.Fatalf("unexpected run artifacts: %+v", got)
	}
}

func BenchmarkArtifactRunLookup(b *testing.B) {
	registry := NewArtifactRegistry()
	for run := range 100 {
		for task := range 20 {
			id := fmt.Sprintf("%d-%d", run, task)
			if err := registry.Register(&Artifact{ID: id, WorkflowID: "workflow", RunID: fmt.Sprint(run), TaskID: id}); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.Run("scan", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var entries []*Artifact
			for _, artifact := range registry.ListAll() {
				if artifact.RunID == "57" {
					entries = append(entries, artifact)
				}
			}
			sortArtifacts(entries)
		}
	})
	b.Run("index", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			registry.ListByRun("workflow", "57")
		}
	})
}
