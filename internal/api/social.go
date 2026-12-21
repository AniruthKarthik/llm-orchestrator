package api

import (
	"net/http"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
)

func (s *Server) handleSocialCapabilities(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, executor.SocialCapabilities())
}

