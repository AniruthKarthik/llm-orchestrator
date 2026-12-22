package config

import (
	"log/slog"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/openai"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
)

// RegisterProviders loads the same configured adapters for the CLI and server.
func RegisterProviders(sm secrets.SecretManager) int {
	var count int
	for _, name := range []string{"groq", "openai", "anthropic", "gemini"} {
		key, err := sm.Get(strings.ToUpper(name) + "_API_KEY")
		if err != nil {
			continue
		}
		provider, err := secrets.Adapter(name, key)
		if err != nil {
			continue
		}
		providers.Register(provider)
		slog.Info("provider registered", "provider", provider.Name())
		count++
	}
	if localURL, err := sm.Get("LOCAL_LLM_URL"); err == nil && strings.TrimSpace(localURL) != "" {
		localKey, _ := sm.Get("LOCAL_LLM_API_KEY")
		local := openai.NewCompatibleProvider("local", localURL, localKey, providers.Capabilities{}, true)
		providers.Register(local)
		slog.Info("local offline provider registered", "provider", local.Name())
		count++
	} else if ollamaURL, err := sm.Get("OLLAMA_BASE_URL"); err == nil && strings.TrimSpace(ollamaURL) != "" {
		base := strings.TrimRight(strings.TrimSpace(ollamaURL), "/")
		if !strings.HasSuffix(base, "/v1") {
			base += "/v1"
		}
		ollamaKey, _ := sm.Get("OLLAMA_API_KEY")
		ollama := openai.NewCompatibleProvider("local", base, ollamaKey, providers.Capabilities{}, true)
		providers.Register(ollama)
		slog.Info("ollama local provider registered", "provider", ollama.Name(), "endpoint", base)
		count++
	}
	if orKey, err := sm.Get("OPENROUTER_API_KEY"); err == nil && strings.TrimSpace(orKey) != "" {
		orURL, _ := sm.Get("OPENROUTER_BASE_URL")
		if strings.TrimSpace(orURL) == "" {
			orURL = "https://openrouter.ai/api/v1"
		}
		or := openai.NewCompatibleProvider("openrouter", orURL, orKey, providers.Capabilities{}, false)
		providers.Register(or)
		slog.Info("openrouter provider registered", "provider", or.Name())
		count++
	}
	return count
}
