package observer

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

var (
	bearerPattern = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]+`)
	secretPattern = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{12,}|gsk_[A-Za-z0-9_-]{12,}|AIza[A-Za-z0-9_-]{20,}|xox[baprs]-[A-Za-z0-9-]{12,}|ghp_[A-Za-z0-9]{20,})\b`)
)

// RedactString strips bearer credentials and common provider secret prefixes from logs and audit messages.
func RedactString(input string) string {
	if input == "" {
		return ""
	}
	redacted := bearerPattern.ReplaceAllString(input, "Bearer [REDACTED]")
	redacted = secretPattern.ReplaceAllString(redacted, "[REDACTED]")
	return redacted
}

func isTokenMetricKey(lower string) bool {
	return lower == "prompt_tokens" || lower == "completion_tokens" || lower == "total_tokens"
}

func isSensitiveAuditKey(key string) bool {
	lower := strings.ToLower(key)
	if isTokenMetricKey(lower) {
		return false
	}
	for _, marker := range []string{
		"secret", "token", "password", "passwd", "api_key", "api-key", "apikey",
		"authorization", "credential", "private_key", "private-key", "code_verifier",
		"cookie", "signature",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// RedactPayload returns a deep copy of payload with sensitive keys and secret-like strings masked.
func RedactPayload(payload map[string]any) map[string]any {
	if payload == nil {
		return nil
	}
	return redactMap(payload, 0)
}

func redactMap(input map[string]any, depth int) map[string]any {
	out := make(map[string]any, len(input))
	if depth > 6 {
		return out
	}
	for _, key := range slices.Sorted(maps.Keys(input)) {
		out[key] = redactValue(key, input[key], depth+1)
	}
	return out
}

func redactValue(key string, value any, depth int) any {
	if key != "" && isSensitiveAuditKey(key) {
		return "[REDACTED]"
	}
	if strings.EqualFold(key, "base64") {
		if s, ok := value.(string); ok {
			return fmt.Sprintf("[REDACTED: %d chars]", len(s))
		}
		return "[REDACTED]"
	}
	if depth > 6 {
		return "[TRUNCATED]"
	}
	switch v := value.(type) {
	case string:
		return RedactString(v)
	case map[string]any:
		return redactMap(v, depth)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = redactValue("", item, depth+1)
		}
		return out
	default:
		return v
	}
}

