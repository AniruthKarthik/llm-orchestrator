package api

import (
	"errors"
	"net/http"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type modelConnectionResponse struct {
	store.ModelConnection
	Telemetry *executor.ModelConnectionTelemetry `json:"telemetry,omitempty"`
}

func (s *Server) modelConnectionResponse(conn store.ModelConnection) modelConnectionResponse {
	out := modelConnectionResponse{ModelConnection: conn}
	if telemetry, found := s.executor.ModelPool().ConnectionTelemetry(conn.ID); found {
		out.Telemetry = &telemetry
	}
	return out
}

func (s *Server) handleModelConnections(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	id := r.PathValue("id")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if id != "" {
			conn, err := s.store.GetModelConnection(ctx, id)
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, s.modelConnectionResponse(conn))
			return
		}
		conns, err := s.store.ListModelConnections(ctx)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		out := make([]modelConnectionResponse, 0, len(conns))
		for _, conn := range conns {
			out = append(out, s.modelConnectionResponse(conn))
		}
		writeJSON(w, http.StatusOK, out)
	case http.MethodPut:
		var conn store.ModelConnection
		if !decodeRequest(w, r, &conn) {
			return
		}
		conn.ID = id
		saved, err := s.store.PutModelConnection(ctx, conn)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, saved)
	case http.MethodDelete:
		if err := s.store.DeleteModelConnection(ctx, id); err != nil {
			s.writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) handleVerifyModelConnection(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	var resolver executor.ModelSecretResolver
	if s.vault != nil {
		resolver = s.vault
	}
	conn, err := s.executor.ModelPool().VerifyEntitlement(r.Context(), id, "", resolver)
	if err != nil {
		var respErr *providers.ResponseError
		switch {
		case errors.Is(err, store.ErrNotFound):
			s.writeStoreError(w, err)
		case errors.Is(err, store.ErrUnsupportedModel):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.As(err, &respErr) && (respErr.Status == http.StatusUnauthorized || respErr.Status == http.StatusForbidden):
			writeJSON(w, http.StatusForbidden, map[string]any{"connection": conn, "error": observer.RedactString(err.Error())})
		default:
			writeJSON(w, http.StatusBadGateway, map[string]any{"connection": conn, "error": observer.RedactString(err.Error())})
		}
		return
	}
	writeJSON(w, http.StatusOK, conn)
}

func (s *Server) handleRouteModel(w http.ResponseWriter, r *http.Request) {
	var policy core.ModelRoutingPolicy
	if !decodeRequest(w, r, &policy) {
		return
	}
	decision, err := s.executor.ModelPool().Route(r.Context(), &policy)
	if err != nil {
		switch {
		case errors.Is(err, executor.ErrPrivacyViolation):
			writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error(), "rejected": decision.Rejected})
		case errors.Is(err, executor.ErrMissingCapability):
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error(), "rejected": decision.Rejected})
		case errors.Is(err, executor.ErrProviderOutage):
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error(), "rejected": decision.Rejected})
		default:
			s.writeStoreError(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, decision)
}
