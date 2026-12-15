package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/dag"
)

func TestScaffoldAndLintAreOfflineAndDeterministic(t *testing.T) {
	for _, suffix := range []string{".yaml", ".json"} {
		path := filepath.Join(t.TempDir(), "workflow"+suffix)
		var stdout, stderr bytes.Buffer
		scaffold := []string{"scaffold", "-id", "example", "-o", path}
		if handled, err := runCommand(scaffold, &stdout, &stderr); !handled || err != nil {
			t.Fatalf("scaffold: %v", err)
		}
		if _, err := runCommand(scaffold, &stdout, &stderr); err == nil {
			t.Fatal("scaffold overwrote an existing file")
		}
		if _, err := runCommand([]string{"lint", "-json", path}, &stdout, &stderr); err != nil {
			t.Fatal(err)
		}
		var plan dag.ExecutionPlan
		if err := json.Unmarshal(stdout.Bytes(), &plan); err != nil || plan.WorkflowID != "example" || len(plan.Stages) != 1 {
			t.Fatalf("unexpected deterministic plan: %s (%v)", stdout.String(), err)
		}
		if err := os.WriteFile(path, []byte("unknown-field: true\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := runCommand([]string{"lint", path}, &stdout, &stderr); err == nil {
			t.Fatal("accepted an invalid definition")
		}
	}
}
