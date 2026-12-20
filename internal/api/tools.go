package api

import (
	"net/http"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func (s *Server) handleTools(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if name != "" {
			tool, err := s.store.GetToolAction(r.Context(), name)
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, tool)
			return
		}
		tools, err := s.store.ListToolActions(r.Context())
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, tools)
	case http.MethodPut:
		var action store.ToolAction
		if !decodeRequest(w, r, &action) {
			return
		}
		if action.Name != "" && action.Name != name {
			writeError(w, http.StatusBadRequest, "tool name does not match route")
			return
		}
		action.Name = name
		actor := executor.ActorFrom(r.Context())
		if actor == "" {
			actor = "anonymous"
		}
		action.CreatedBy = actor
		saved, err := s.store.PutToolAction(r.Context(), action)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, saved)
	case http.MethodDelete:
		if err := s.store.DeleteToolAction(r.Context(), name); err != nil {
			s.writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

