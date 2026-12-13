package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"testing"
)

func TestScalarBranchAndInlineImageValidation(t *testing.T) {
	ref := OutputReference{TaskID: "source", Path: []string{"rows", "0", "value"}}
	output := map[string]any{"rows": []any{map[string]any{"value": float64(2)}}}
	for _, test := range []struct {
		operator string
		value    any
		want     bool
	}{
		{"equals", 2, true}, {"equals", "2", false}, {"not_equals", 3, true}, {"exists", nil, true},
	} {
		matches, err := (BranchCondition{Source: ref, Operator: test.operator, Value: test.value}).Matches(output)
		if err != nil || matches != test.want {
			t.Fatalf("%s: %v, %v", test.operator, matches, err)
		}
	}
	ref.Path = []string{"missing"}
	matches, err := (BranchCondition{Source: ref, Operator: "not_equals", Value: 1}).Matches(output)
	if err != nil || matches {
		t.Fatal("a missing field matched a not-equals branch")
	}
	for _, width := range []int{1, 1025} {
		var raw bytes.Buffer
		if err := png.Encode(&raw, image.NewRGBA(image.Rect(0, 0, width, 1))); err != nil {
			t.Fatal(err)
		}
		options := &ExecutionOptions{Images: []ImageInput{{MIMEType: "image/png", Base64: base64.StdEncoding.EncodeToString(raw.Bytes())}}}
		if err := options.Validate(nil); (err != nil) != (width > 1024) {
			t.Fatalf("image width %d: %v", width, err)
		}
		options.Images[0].MIMEType = "image/jpeg"
		if err := options.Validate(nil); err == nil {
			t.Fatal("image bytes accepted as the wrong MIME type")
		}
	}
}

func TestCheckpointCompatibilityBeforeExecutionOptions(t *testing.T) {
	wf := NewWorkflow("wf", "Workflow", "")
	if err := wf.AddTask(NewTask("task", "wf", "Task", "", nil, nil)); err != nil {
		t.Fatal(err)
	}
	oldDefinition := `{"ID":"wf","Name":"Workflow","Description":"","Tasks":{"task":{"Name":"Task","Description":"","AgentID":"","Provider":"","Model":"","Dependencies":[],"Input":null,"Schema":null,"Approval":false,"Policy":"","Retry":null,"Timeout":0}},"Timeout":0,"Policy":"FAIL_FAST"}`
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(oldDefinition)))
	checkpoint := []byte(fmt.Sprintf(`{"version":1,"definition":"%s","workflow":{"id":"wf","status":"RUNNING"},"tasks":{"task":{"id":"task","status":"COMPLETED"}}}`, digest))
	if err := wf.ValidateCheckpoint(checkpoint); err != nil {
		t.Fatalf("previously persisted checkpoint became invalid: %v", err)
	}
	wf.Tasks["task"].Options = &ExecutionOptions{Context: &ContextBudget{WindowTokens: 4096}}
	if err := wf.ValidateCheckpoint(checkpoint); err == nil {
		t.Fatal("changed execution options accepted as the old definition")
	}
}
