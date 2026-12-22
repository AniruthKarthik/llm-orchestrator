package config

import (
	"testing"
	"time"
)

func TestDecisionBackendConfigDefaultsAndParsing(t *testing.T) {
	t.Setenv("DECISION_BACKEND_NAME", "")
	t.Setenv("DECISION_BACKEND_URL", "")
	t.Setenv("DECISION_BACKEND_ALLOWED_HOSTS", "")
	t.Setenv("DECISION_BACKEND_CREDENTIAL_ID", "")
	t.Setenv("DECISION_BACKEND_TIMEOUT_MS", "")
	t.Setenv("DECISION_BACKEND_MODEL", "")
	t.Setenv("DECISION_BACKEND_LOCAL_ONLY", "")
	t.Setenv("DECISION_BACKEND_FALLBACK_LLM", "")

	cfg := Load()
	if cfg.Decision.BackendName != "http-classifier" {
		t.Fatalf("expected default backend name http-classifier, got %q", cfg.Decision.BackendName)
	}
	if cfg.Decision.Timeout != 10*time.Second {
		t.Fatalf("expected default timeout 10s, got %s", cfg.Decision.Timeout)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("unexpected validate error: %v", err)
	}

	t.Setenv("DECISION_BACKEND_NAME", "local-nli")
	t.Setenv("DECISION_BACKEND_URL", "http://127.0.0.1:9001/classify")
	t.Setenv("DECISION_BACKEND_ALLOWED_HOSTS", "127.0.0.1:9001, localhost:9001")
	t.Setenv("DECISION_BACKEND_CREDENTIAL_ID", "clf-token")
	t.Setenv("DECISION_BACKEND_TIMEOUT_MS", "2500")
	t.Setenv("DECISION_BACKEND_MODEL", "nli-small")
	t.Setenv("DECISION_BACKEND_LOCAL_ONLY", "true")
	t.Setenv("DECISION_BACKEND_FALLBACK_LLM", "true")

	cfg = Load()
	if cfg.Decision.BackendName != "local-nli" || cfg.Decision.Timeout != 2500*time.Millisecond || !cfg.Decision.LocalOnly || !cfg.Decision.FallbackToLLM || len(cfg.Decision.AllowedHosts) != 2 {
		t.Fatalf("unexpected decision config: %+v", cfg.Decision)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected valid local decision config, got %v", err)
	}
}

func TestDecisionBackendConfigValidationRejectsUnsafeValues(t *testing.T) {
	t.Setenv("DECISION_BACKEND_URL", "http://127.0.0.1:9001/classify")
	t.Setenv("DECISION_BACKEND_TIMEOUT_MS", "-5")
	if err := Load().Validate(); err == nil {
		t.Fatal("expected negative timeout error")
	}

	t.Setenv("DECISION_BACKEND_TIMEOUT_MS", "1000")
	t.Setenv("DECISION_BACKEND_URL", "https://clf.example.com/classify")
	t.Setenv("DECISION_BACKEND_LOCAL_ONLY", "true")
	if err := Load().Validate(); err == nil {
		t.Fatal("expected local_only remote host rejection")
	}

	t.Setenv("DECISION_BACKEND_LOCAL_ONLY", "false")
	t.Setenv("DECISION_BACKEND_ALLOWED_HOSTS", "other.example.com")
	if err := Load().Validate(); err == nil {
		t.Fatal("expected SSRF allowlist rejection")
	}

	t.Setenv("DECISION_BACKEND_ALLOWED_HOSTS", "")
	t.Setenv("DECISION_BACKEND_URL", "http://remote.example.com/classify")
	if err := Load().Validate(); err == nil {
		t.Fatal("expected plaintext remote HTTP rejection")
	}
}

