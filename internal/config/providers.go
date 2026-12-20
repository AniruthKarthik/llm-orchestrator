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
	}
	return count
}
