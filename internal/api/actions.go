package api

import (
	"net/http"
	"strconv"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func (s *Server) handleListEffects(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	switch status {
	case "", store.EffectPending, store.EffectSucceeded, store.EffectFailed, store.EffectUncertain, store.EffectResolved:
	default:
		writeError(w, http.StatusBadRequest, "invalid effect status filter")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	effects, err := s.store.ListActionEffects(r.Context(), r.URL.Query().Get("runId"), status, limit)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, effects)
}

func (s *Server) handleResolveEffect(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if key == "" {
		writeError(w, http.StatusBadRequest, "effect key is required")
		return
	}
	var body struct {
		Resolution  string `json:"resolution"`
		ExternalRef string `json:"externalRef"`
		Reason      string `json:"reason"`
	}
	if !decodeRequest(w, r, &body) {
		return
	}
	actor := executor.ActorFrom(r.Context())
	if actor == "" {
		actor = "anonymous"
	}
	effect, err := s.store.ResolveActionEffect(r.Context(), key, body.Resolution, actor, body.ExternalRef, body.Reason)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if s.eb != nil {
		ev := events.NewEvent(events.ActionResolved, effect.WorkflowID, effect.TaskID, map[string]any{
			"idempotencyKey": effect.IdempotencyKey,
			"category":       effect.Category,
			"operation":      effect.Operation,
			"resolution":     effect.Resolution,
			"resolvedBy":     effect.ResolvedBy,
			"externalRef":    effect.ExternalRef,
			"reason":         effect.ResolutionReason,
		})
		ev.ID, ev.RunID, ev.Timestamp = core.NewID(), effect.RunID, effect.UpdatedAt
		s.eb.Publish(ev)
	}
	writeJSON(w, http.StatusOK, effect)
}
