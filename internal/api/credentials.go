package api

import (
	"errors"
	"net/http"
	"time"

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
		if err := s.vault.Put(r.Context(), id, body.Scope, body.Secret, body.ExpiresAt); err != nil {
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
