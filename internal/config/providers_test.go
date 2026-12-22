package config

import (
	"errors"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

type mapSecrets map[string]string

func (m mapSecrets) Get(key string) (string, error) {
	v, ok := m[key]
	if !ok {
		return "", errors.New("missing")
	}
	return v, nil
}

func TestRegisterProvidersIncludesOfflineLocalWithoutCloudKeys(t *testing.T) {
	providers.Clear()
	defer providers.Clear()

	n := RegisterProviders(mapSecrets{"LOCAL_LLM_URL": "http://127.0.0.1:11434/v1"})
	if n != 1 {
		t.Fatalf("expected 1 registered provider, got %d", n)
	}
	p, err := providers.Get("local")
	if err != nil || p.Name() != "local" {
		t.Fatalf("expected local provider registered, got %v (%v)", p, err)
	}
	if _, err := providers.Get("openai"); err == nil {
		t.Fatal("expected no cloud provider registered")
	}
}

func TestRegisterProvidersOllamaAndOpenRouter(t *testing.T) {
	providers.Clear()
	defer providers.Clear()

	n := RegisterProviders(mapSecrets{
		"OLLAMA_BASE_URL":    "http://127.0.0.1:11434",
		"OPENROUTER_API_KEY": "or-test-key",
	})
	if n != 2 {
		t.Fatalf("expected 2 registered providers, got %d", n)
	}
	if _, err := providers.Get("local"); err != nil {
		t.Fatalf("expected ollama registered as local: %v", err)
	}
	if _, err := providers.Get("openrouter"); err != nil {
		t.Fatalf("expected openrouter registered: %v", err)
	}
}

