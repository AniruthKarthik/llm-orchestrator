package openai

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

func TestCompatibleProviderLocalOnlyAndResponseErrors(t *testing.T) {
	// 1. Public host blocked before any network call.
	pub := NewCompatibleProvider("local", "https://api.openai.com/v1", "", providers.Capabilities{}, true)
	if _, err := pub.ListModels(t.Context()); err == nil || !strings.Contains(err.Error(), "egress blocked") {
		t.Fatalf("expected egress block, got %v", err)
	}

	// 2. Redirect blocked when localOnly is true.
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://api.openai.com/v1/models", http.StatusFound)
	}))
	defer redir.Close()
	rp := NewCompatibleProvider("local", redir.URL, "", providers.Capabilities{}, true)
	if _, err := rp.ListModels(t.Context()); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("expected redirect block, got %v", err)
	}

	// 3. ListModels preserves *providers.ResponseError status codes (401/403/503).
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		p := NewCompatibleProvider("local", srv.URL, "k", providers.Capabilities{}, true)
		_, err := p.ListModels(t.Context())
		srv.Close()
		var re *providers.ResponseError
		if !errors.As(err, &re) || re.Status != status {
			t.Fatalf("status %d: expected ResponseError(%d), got %v", status, status, err)
		}
	}
}

