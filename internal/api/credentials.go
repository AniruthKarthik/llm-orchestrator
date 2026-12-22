package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
)

// EnableVault installs the same workspace resolver for administration and execution.
func (s *Server) EnableVault(encoded string) error {
	if encoded == "" {
		return nil
	}
	if s.apiKey == "" || s.composeEditing {
		return errors.New("vault requires API_KEY and disabled Compose editing")
	}
	vault, err := secrets.NewVault(s.store, encoded)
	if err != nil {
		return err
	}
	s.vault = vault
	s.executor.SetProviderResolver(vault)
	s.executor.SetModelSecretResolver(vault)
	s.executor.SetToolSecretResolver(vault)
	s.executor.SetConnectorTokenResolver(vault)
	return nil
}

func (s *Server) handleCredential(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	if !memberID.MatchString(id) {
		writeError(w, 400, "invalid credential ID")
		return
	}
	if r.Method == http.MethodDelete {
		if err := s.store.DeleteCredential(r.Context(), id); err != nil {
			s.writeStoreError(w, err)
			return
		}
	} else {
		var body struct {
			Scope     secrets.Scope `json:"scope"`
			Secret    string        `json:"secret"`
			ExpiresAt time.Time     `json:"expiresAt"`
		}
		if !decodeRequest(w, r, &body) {
			return
		}
		put := s.vault.Put
		if body.Scope.Action == "tool.invoke" {
			if strings.HasPrefix(body.Scope.Provider, "mcp:") || strings.HasPrefix(body.Scope.Provider, "a2a:") {
				canonical, err := executor.InteropCredentialDestination(body.Scope.Destination, body.Scope.Provider, body.Scope.ActionRevision)
				if err != nil {
					writeError(w, http.StatusBadRequest, "interop enrollment requires an approved endpoint and supported protocol version")
					return
				}
				body.Scope.Destination = canonical
			} else {
				put = s.vault.EnrollToolSecret
			}
		}
		if err := put(r.Context(), id, body.Scope, body.Secret, body.ExpiresAt); err != nil {
			if errors.Is(err, secrets.ErrDenied) {
				writeError(w, 400, "invalid credential, scope or expiry")
				return
			}
			s.writeStoreError(w, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
