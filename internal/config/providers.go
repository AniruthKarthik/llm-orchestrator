package config

import (
	"log/slog"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/anthropic"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/gemini"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/groq"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/openai"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
)

// RegisterProviders loads the same configured adapters for the CLI and server.
func RegisterProviders(sm secrets.SecretManager) int {
	adapters := []struct {
		env string
		new func(string) providers.Provider
	}{
		{"GROQ_API_KEY", func(key string) providers.Provider { return groq.NewGroqProvider(key) }},
		{"OPENAI_API_KEY", func(key string) providers.Provider { return openai.NewOpenAIProvider(key) }},
		{"ANTHROPIC_API_KEY", func(key string) providers.Provider { return anthropic.NewAnthropicProvider(key) }},
		{"GEMINI_API_KEY", func(key string) providers.Provider { return gemini.NewGeminiProvider(key) }},
	}
	var count int
	for _, adapter := range adapters {
		key, err := sm.Get(adapter.env)
		if err != nil {
			continue
		}
		provider := adapter.new(key)
		providers.Register(provider)
		slog.Info("provider registered", "provider", provider.Name())
		count++
	}
	return count
}
