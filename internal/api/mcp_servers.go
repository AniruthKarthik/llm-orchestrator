package api

import (
	"errors"
	"net/http"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func (s *Server) handleMCPServers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	id := r.PathValue("id")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if id != "" {
			srv, err := s.store.GetMCPServer(ctx, id)
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, srv)
			return
		}
		list, err := s.store.ListMCPServers(ctx)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, list)
	case http.MethodPut:
		var srv store.MCPServer
		if !decodeRequest(w, r, &srv) {
			return
		}
		if srv.ID != "" && srv.ID != id {
			writeError(w, http.StatusBadRequest, "mcp server id does not match route")
			return
		}
		srv.ID = id
		if actor := executor.ActorFrom(ctx); actor != "" {
			srv.CreatedBy = actor
		}
		saved, err := s.store.PutMCPServer(ctx, srv)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, saved)
	case http.MethodDelete:
		if err := s.store.DeleteMCPServer(ctx, id); err != nil {
			s.writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) handleDiscoverMCPServerTools(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	tools, err := s.executor.DiscoverMCPTools(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrInvalid):
			s.writeStoreError(w, err)
		case errors.Is(err, executor.ErrNotApplied):
			writeError(w, http.StatusBadGateway, err.Error())
		default:
			writeError(w, http.StatusBadGateway, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"serverId": id, "tools": tools})
}

