//go:build browser_smoke

package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

type browserSmokeProvider struct{}

func (browserSmokeProvider) Name() string { return "browser-smoke" }
func (browserSmokeProvider) Capabilities() providers.Capabilities {
	return providers.Capabilities{}
}
func (browserSmokeProvider) ListModels(context.Context) ([]string, error) {
	return []string{"local-echo"}, nil
}
func (browserSmokeProvider) Generate(_ context.Context, request providers.GenerateRequest) (*providers.GenerateResponse, error) {
	prompt := request.Messages[len(request.Messages)-1].Content
	content, err := json.Marshal(map[string]string{"response": prompt})
	if err != nil {
		return nil, err
	}
	return &providers.GenerateResponse{
		Model: request.Model, Content: string(content),
		Usage: providers.TokenUsage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5},
	}, nil
}

func TestBrowserSmokeServer(t *testing.T) {
	providers.Register(browserSmokeProvider{})
	if err := run(); err != nil {
		t.Fatal(err)
	}
}
