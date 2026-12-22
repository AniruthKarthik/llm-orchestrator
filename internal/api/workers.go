package api

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type workerContextKey struct{}

const (
	workerClaimRoute  = "POST /api/v1/worker/claim"
	workerResultRoute = "POST /api/v1/worker/assignments/{id}/result"
)

func (s *Server) workerRequest(r *http.Request) (*http.Request, bool) {
	key := headerKey(r)
	if key == "" {
		return r, false
	}
	worker, err := s.store.ExternalWorkerByDigest(r.Context(), keyDigest(key))
	if err != nil {
		return r, false
	}
	return r.WithContext(context.WithValue(r.Context(), workerContextKey{}, worker)), true
}

func (s *Server) handleWorkers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		workers, err := s.store.ListExternalWorkers(r.Context())
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, workers)
	case http.MethodPost:
		var body struct {
			ID                  string   `json:"id"`
			ActionType          string   `json:"actionType"`
			AllowedDestinations []string `json:"allowedDestinations"`
			MaxOutputBytes      int      `json:"maxOutputBytes"`
			MaxTimeoutMs        int      `json:"maxTimeoutMs"`
		}
		if !decodeRequest(w, r, &body) {
			return
		}
		if !memberID.MatchString(body.ID) || strings.TrimSpace(body.ActionType) == "" {
			writeError(w, http.StatusBadRequest, "valid worker id and actionType are required")
			return
		}
		rawKey := "wrk-" + rand.Text()
		actor := executor.ActorFrom(r.Context())
		if actor == "" {
			actor = "anonymous"
		}
		record := store.ExternalWorker{
			ID:                  body.ID,
			KeyDigest:           keyDigest(rawKey),
			ActionType:          strings.TrimSpace(body.ActionType),
			AllowedDestinations: body.AllowedDestinations,
			MaxOutputBytes:      body.MaxOutputBytes,
			MaxTimeoutMs:        body.MaxTimeoutMs,
			CreatedBy:           actor,
		}
		if err := s.store.RegisterExternalWorker(r.Context(), record); err != nil {
			s.writeStoreError(w, err)
			return
		}
		saved, err := s.store.GetExternalWorker(r.Context(), record.ID)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"worker": saved, "workerKey": rawKey})
	case http.MethodDelete:
		id := r.PathValue("id")
		if err := s.store.RevokeExternalWorker(r.Context(), id); err != nil {
			s.writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) authenticateWorker(w http.ResponseWriter, r *http.Request) (store.ExternalWorker, bool) {
	if worker, ok := r.Context().Value(workerContextKey{}).(store.ExternalWorker); ok {
		return worker, true
	}
	key := headerKey(r)
	if key == "" {
		writeError(w, http.StatusUnauthorized, "worker credential required")
		return store.ExternalWorker{}, false
	}
	worker, err := s.store.ExternalWorkerByDigest(r.Context(), keyDigest(key))
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid or revoked worker credential")
		return store.ExternalWorker{}, false
	}
	return worker, true
}

func (s *Server) handleWorkerClaim(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	worker, ok := s.authenticateWorker(w, r)
	if !ok {
		return
	}
	assignment, claimed, err := s.store.ClaimNextAssignment(r.Context(), worker.ID)
	if err != nil {
		if errors.Is(err, store.ErrWorkerRevoked) {
			writeError(w, http.StatusUnauthorized, err.Error())
			return
		}
		s.writeStoreError(w, err)
		return
	}
	if !claimed {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":             assignment.ID,
		"actionType":     assignment.ActionType,
		"leaseEpoch":     assignment.LeaseEpoch,
		"destination":    assignment.Destination,
		"scratchScope":   assignment.ScratchScope,
		"deadline":       assignment.Deadline,
		"input":          assignment.Input,
		"maxOutputBytes": assignment.OutputLimit(worker.MaxOutputBytes),
	})
}

func (s *Server) handleWorkerResult(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	worker, ok := s.authenticateWorker(w, r)
	if !ok {
		return
	}
	var body struct {
		LeaseEpoch int            `json:"leaseEpoch"`
		Status     string         `json:"status"`
		Output     map[string]any `json:"output"`
		Error      string         `json:"error"`
	}
	if !decodeRequest(w, r, &body) {
		return
	}
	assignment, duplicate, err := s.store.SubmitAssignmentResult(
		r.Context(), r.PathValue("id"), worker.ID, body.LeaseEpoch, body.Status, body.Output, body.Error,
	)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrWorkerRevoked):
			writeError(w, http.StatusUnauthorized, err.Error())
		case errors.Is(err, store.ErrOutputTooLarge):
			writeError(w, http.StatusRequestEntityTooLarge, err.Error())
		default:
			s.writeStoreError(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":        assignment.ID,
		"status":    assignment.Status,
		"duplicate": duplicate,
	})
}
