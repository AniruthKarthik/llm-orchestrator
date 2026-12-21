package api

import (
	"errors"
	"net/http"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func (s *Server) handleTools(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	role, _ := s.callerRoleAndID(r)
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
		put := s.store.PutToolAction
		if role != "owner" {
			put = s.store.PutPublicToolAction
		}
		saved, err := put(r.Context(), action)
		if errors.Is(err, store.ErrManagedTool) {
			writeError(w, 403, err.Error())
			return
		}
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, saved)
	case http.MethodDelete:
		deleteTool := s.store.DeleteToolAction
		if role != "owner" {
			deleteTool = s.store.DeletePublicToolAction
		}
		if err := deleteTool(r.Context(), name); err != nil {
			if errors.Is(err, store.ErrManagedTool) {
				writeError(w, 403, err.Error())
				return
			}
			s.writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
