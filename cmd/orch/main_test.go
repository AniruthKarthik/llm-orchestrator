package main

import (
	"context"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

type cliFakeProvider struct{}

func (cliFakeProvider) Name() string                         { return "r1-fake" }
func (cliFakeProvider) Capabilities() providers.Capabilities { return providers.Capabilities{} }
func (cliFakeProvider) ListModels(context.Context) ([]string, error) {
	return []string{"fake-model"}, nil
}
func (cliFakeProvider) Generate(_ context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	return &providers.GenerateResponse{Model: req.Model, Content: `{"response":"fake result"}`}, nil
}
func (cliFakeProvider) Stream(context.Context, providers.GenerateRequest) (<-chan providers.StreamChunk, <-chan error) {
	return nil, nil
}

func TestCLIApproval(t *testing.T) {
	file := filepath.Join(t.TempDir(), "workflow.yaml")
	if err := os.WriteFile(file, []byte(`id: example
name: Example
tasks:
  - id: shared
    name: Shared
    provider: r1-fake
    model: fake-model
    requires_approval: true
    output_schema:
      response: string
`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, input, message string
		success              bool
	}{
		{"approve", "y\n", "fake result", true},
		{"reject", "n\n", "approval rejected", false},
		{"eof", "", "approval rejected", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCLIProcess$")
			cmd.Env = append(os.Environ(), "ORCH_TEST_WORKFLOW="+file, "GROQ_API_KEY=", "OPENAI_API_KEY=", "ANTHROPIC_API_KEY=", "GEMINI_API_KEY=")
			cmd.Stdin = strings.NewReader(tc.input)
			output, err := cmd.CombinedOutput()
			if ctx.Err() != nil || (err == nil) != tc.success || !strings.Contains(string(output), tc.message) {
				t.Fatalf("CLI got %v: %s", err, output)
			}
			if tc.success && !strings.Contains(string(output), "r1-fake/fake-model: 1 calls") {
				t.Fatalf("CLI omitted recorded model usage: %s", output)
			}
		})
	}
}

func TestCLIProcess(t *testing.T) {
	workflow := os.Getenv("ORCH_TEST_WORKFLOW")
	if workflow == "" {
		return
	}
	providers.Register(cliFakeProvider{})
	flag.CommandLine = flag.NewFlagSet("orch", flag.ExitOnError)
	os.Args = []string{"orch", workflow}
	main()
}
