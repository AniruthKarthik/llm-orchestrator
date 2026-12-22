package store

import (
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

func TestMemoryStore_DeepCopy(t *testing.T) {
	s := NewMemoryStore()
	workflowID := "w1"
	if err := s.SaveWorkflow(t.Context(), WorkflowRecord{ID: workflowID}); err != nil {
		t.Fatal(err)
	}

	nestedMap := map[string]any{
		"key1": "val1",
		"nested": map[string]any{
			"inner": "orig",
		},
	}

	task := TaskRecord{
		ID:         "t1",
		WorkflowID: workflowID,
		Input:      nestedMap,
	}

	// Save task
	err := s.SaveTask(t.Context(), task)
	if err != nil {
		t.Fatalf("failed to save task: %v", err)
	}

	// Mutate the original map
	nestedMap["nested"].(map[string]any)["inner"] = "mutated"

	// Retrieve task from store
	retrieved, err := s.GetTask(t.Context(), workflowID, "t1")
	if err != nil {
		t.Fatalf("failed to get task: %v", err)
	}

	// Check if retrieved task has original value
	innerVal := retrieved.Input["nested"].(map[string]any)["inner"]
	if innerVal != "orig" {
		t.Errorf("expected inner value 'orig', got '%v'", innerVal)
	}

	// Mutate retrieved task
	retrieved.Input["nested"].(map[string]any)["inner"] = "mutated_again"

	// Retrieve again
	retrieved2, _ := s.GetTask(t.Context(), workflowID, "t1")
	innerVal2 := retrieved2.Input["nested"].(map[string]any)["inner"]
	if innerVal2 != "orig" {
		t.Errorf("expected inner value 'orig' on second retrieval, got '%v'", innerVal2)
	}
}

func TestCoreTask_DeepCopy(t *testing.T) {
	input := map[string]any{
		"nested": map[string]any{
			"key": "val",
		},
	}
	task := core.NewTask("t1", "w1", "name", "desc", input, nil)

	// Mutate input
	input["nested"].(map[string]any)["key"] = "changed"

	// Task input should remain "val"
	taskInput := task.Input["nested"].(map[string]any)["key"]
	if taskInput != "val" {
		t.Errorf("expected 'val', got '%v'", taskInput)
	}

	// Mutate task input via GetOutput (actually task.Output is empty, let's use Complete)
	output := map[string]any{
		"res": map[string]any{"ok": true},
	}
	if err := task.Start(); err != nil {
		t.Fatal(err)
	}
	if err := task.Complete(output); err != nil {
		t.Fatal(err)
	}

	// Mutate output map
	output["res"].(map[string]any)["ok"] = false

	// Task output should remain true
	taskOutput := task.GetOutput()["res"].(map[string]any)["ok"]
	if taskOutput != true {
		t.Errorf("expected true, got '%v'", taskOutput)
	}
}

func TestMemoryStore_ListWorkflows(t *testing.T) {
	s := NewMemoryStore()
	if err := s.SaveWorkflow(t.Context(), WorkflowRecord{ID: "w1", Name: "Workflow 1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveWorkflow(t.Context(), WorkflowRecord{ID: "w2", Name: "Workflow 2"}); err != nil {
		t.Fatal(err)
	}

	workflows, err := s.ListWorkflows(t.Context())
	if err != nil {
		t.Fatalf("ListWorkflows failed: %v", err)
	}

	if len(workflows) != 2 {
		t.Errorf("expected 2 workflows, got %d", len(workflows))
	}

	foundW1 := false
	foundW2 := false
	for _, w := range workflows {
		if w.ID == "w1" {
			foundW1 = true
		}
		if w.ID == "w2" {
			foundW2 = true
		}
	}

	if !foundW1 || !foundW2 {
		t.Errorf("expected to find w1 and w2, foundW1: %v, foundW2: %v", foundW1, foundW2)
	}
}
