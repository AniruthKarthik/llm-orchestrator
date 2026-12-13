package agents

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

func TestRequestBudgetPreservesItemAndInlineImage(t *testing.T) {
	agent := &Agent{Provider: "openai", Model: "gpt-4.1-mini", SystemPrompt: "Be concise."}
	task := core.NewTask("task", "wf", "Task", "", map[string]any{
		"prompt": "Analyze {{item.name}} then {{huge.body}}", "iteration_item": map[string]any{"name": "sample"}, "iteration_index": 0,
	}, nil)
	artifacts := []*core.Artifact{{ID: "1", TaskID: "huge", Name: "Huge", Data: map[string]any{"body": strings.Repeat("界", 4000)}}}
	task.Options = &core.ExecutionOptions{
		Context: &core.ContextBudget{WindowTokens: 4096, MaxOutputTokens: 512},
		Images:  []core.ImageInput{{MIMEType: "image/png", Base64: "image-bytes"}},
	}
	request, err := prepareRequest(agent, task, providers.Capabilities{SupportsVision: true}, artifacts)
	if err != nil {
		t.Fatal(err)
	}
	if len(request.Messages) != 2 || request.MaxTokens != 512 {
		t.Fatalf("invalid request %+v", request)
	}
	system, user := request.Messages[0], request.Messages[1]
	if !strings.Contains(system.Content, `"name":"sample"`) || !strings.Contains(user.Content, "Analyze sample") ||
		!utf8.ValidString(user.Content) || len(user.Images) != 1 || len(system.Content)+len(user.Content)+32+2048+request.MaxTokens > 4096 {
		t.Fatalf("request exceeded budget or lost inputs: %+v", request)
	}
	if _, err := prepareRequest(agent, task, providers.Capabilities{}, artifacts); err == nil {
		t.Fatal("sent image to a text-only provider")
	}
}

func BenchmarkPromptAssembly(b *testing.B) {
	for _, prompt := range []string{"Summarize the run", "Summarize {{artifact-0000.body}}"} {
		b.Run(prompt, func(b *testing.B) {
			agent := &Agent{Provider: "openai", Model: "gpt-4.1-mini", SystemPrompt: "Be concise."}
			task := core.NewTask("task", "workflow", "Task", "", map[string]any{"prompt": prompt}, nil)
			task.Options = &core.ExecutionOptions{Context: &core.ContextBudget{WindowTokens: 8192, MaxOutputTokens: 512}}
			artifacts := make([]*core.Artifact, 1000)
			data := map[string]any{"body": strings.Repeat("日本語 café مرحبًا ", 2000)}
			for i := range artifacts {
				id := fmt.Sprintf("artifact-%04d", i)
				artifacts[i] = &core.Artifact{ID: id, TaskID: id, Name: id, Data: data}
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := prepareRequest(agent, task, providers.Capabilities{}, artifacts); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
