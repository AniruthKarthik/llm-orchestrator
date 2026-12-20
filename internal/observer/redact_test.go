package observer

import (
	"testing"
)

func TestRedactPayloadCoversOAuthAndHeaderSecrets(t *testing.T) {
	in := map[string]any{
		"prompt_tokens":     12,
		"completion_tokens": 8,
		"total_tokens":      20,
		"access_token":      "ya29.secret",
		"refresh_token":     "1//refresh-secret",
		"client_secret":     "cs-secret",
		"code_verifier":     "pkce-verifier-secret",
		"x-api-key":         "header-secret",
		"private-key":       "pem-secret",
		"note":              "Bearer supersecretvalue123 and sk-live1234567890abcd",
		"base64":            "YWJjZGVm",
	}
	out := RedactPayload(in)
	if out["prompt_tokens"] != 12 || out["completion_tokens"] != 8 || out["total_tokens"] != 20 {
		t.Fatalf("token metrics must be preserved: %+v", out)
	}
	for _, k := range []string{"access_token", "refresh_token", "client_secret", "code_verifier", "x-api-key", "private-key"} {
		if out[k] != "[REDACTED]" {
			t.Fatalf("expected %s redacted, got %v", k, out[k])
		}
	}
	if out["note"] != "Bearer [REDACTED] and [REDACTED]" {
		t.Fatalf("unexpected note redaction: %q", out["note"])
	}
	if out["base64"] != "[REDACTED: 8 chars]" {
		t.Fatalf("unexpected base64 redaction: %q", out["base64"])
	}
}

