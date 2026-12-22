// Package providertest contains integration checks shared by provider adapters.
package providertest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

func Generation(t *testing.T, build func(string, time.Duration) providers.Provider, success string) {
	t.Helper()
	request := providers.GenerateRequest{
		Model: "fake", Messages: []providers.Message{{Role: "user", Content: "Hello"}},
	}
	for _, test := range []struct {
		name   string
		status int
		body   string
		retry  bool
	}{
		{"success", http.StatusOK, success, false},
		{"empty", http.StatusOK, "{}", false},
		{"empty result", http.StatusOK, `{"choices":[{}],"candidates":[{}],"content":[{}]}`, false},
		{"malformed", http.StatusOK, "{", false},
		{"unauthorized", http.StatusUnauthorized, "invalid credential", false},
		{"throttled", http.StatusTooManyRequests, "rate limit", true},
		{"unavailable", http.StatusServiceUnavailable, "backend unavailable", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					t.Errorf("provider sent %s", r.Method)
				}
				w.Header().Set("Retry-After", "90")
				w.WriteHeader(test.status)
				_, _ = fmt.Fprint(w, test.body)
			}))
			defer server.Close()
			result, err := build(server.URL, time.Second).Generate(t.Context(), request)
			if test.name == "success" {
				want := providers.TokenUsage{PromptTokens: 2, CompletionTokens: 3, TotalTokens: 5}
				if err != nil || result == nil || result.Content != "result" || result.Usage != want {
					t.Fatalf("result = %+v, err = %v", result, err)
				}
				return
			}
			if err == nil || result != nil || providers.CanRetry(err) != test.retry || providers.CanFallback(err) != test.retry {
				t.Fatalf("result = %+v, err = %v, retry = %v", result, err, providers.CanRetry(err))
			}
			if test.status == http.StatusTooManyRequests && providers.RetryDelay(err) != time.Minute {
				t.Fatalf("retry hint = %v", providers.RetryDelay(err))
			}
		})
	}

	t.Run("unusable response preserves reported usage", func(t *testing.T) {
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(success), &body); err != nil {
			t.Fatal(err)
		}
		delete(body, "choices")
		delete(body, "candidates")
		delete(body, "content")
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if err := json.NewEncoder(w).Encode(body); err != nil {
				t.Error(err)
			}
		}))
		t.Cleanup(server.Close)
		result, err := build(server.URL, time.Second).Generate(t.Context(), request)
		var responseError *providers.ResponseError
		if result != nil || !errors.As(err, &responseError) {
			t.Fatalf("unusable response must return a response error: %v, %v", result, err)
		}
		want := providers.TokenUsage{PromptTokens: 2, CompletionTokens: 3, TotalTokens: 5}
		var reported interface{ ReportedUsage() providers.TokenUsage }
		if !errors.As(err, &reported) {
			t.Fatalf("response error lost its usage: %v", err)
		}
		if usage := reported.ReportedUsage(); usage != want {
			t.Fatalf("usage = %+v, want %+v", usage, want)
		}
	})
	t.Run("timeout and cancellation", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		}))
		defer server.Close()
		provider := build(server.URL, 50*time.Millisecond)
		_, err := provider.Generate(t.Context(), request)
		if !errors.Is(err, context.DeadlineExceeded) || !providers.CanRetry(err) {
			t.Fatalf("client timeout should be transient: %v", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = provider.Generate(ctx, request)
		if !errors.Is(err, context.Canceled) || providers.CanRetry(err) {
			t.Fatalf("caller cancellation should stop retries: %v", err)
		}
	})
}
