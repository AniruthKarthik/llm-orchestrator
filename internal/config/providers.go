package config

import (
	"log/slog"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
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
	return count
}
