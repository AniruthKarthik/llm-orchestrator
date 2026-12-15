package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type unavailableStore struct{ *store.MemoryStore }

func (unavailableStore) Ping(context.Context) error { return errors.New("offline") }

func TestHealthAndReadiness(t *testing.T) {
	for _, tc := range []struct {
		name  string
		store store.Store
		ready int
	}{
		{"memory", store.NewMemoryStore(), http.StatusOK},
		{"unavailable", unavailableStore{store.NewMemoryStore()}, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &Server{store: tc.store, apiKey: "private", ctx: t.Context()}
			for path, want := range map[string]int{"/api/v1/health": http.StatusOK, "/api/v1/ready": tc.ready} {
				response := httptest.NewRecorder()
				server.Routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
				if response.Code != want {
					t.Errorf("%s: status %d, want %d", path, response.Code, want)
				}
			}
		})
	}
}
