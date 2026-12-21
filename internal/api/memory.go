package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
)

func redactMemoryMap(v any) any {
	switch val := v.(type) {
	case string:
		return observer.RedactString(val)
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "secret") || strings.Contains(lk, "token") || strings.Contains(lk, "password") || strings.Contains(lk, "api_key") || strings.Contains(lk, "apikey") || strings.Contains(lk, "api-key") || strings.Contains(lk, "private-key") {
				out[k] = "[REDACTED]"
				continue
			}
			out[k] = redactMemoryMap(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = redactMemoryMap(item)
		}
		return out
	default:
		return v
	}
}

func (s *Server) requestMemberRole(r *http.Request) (string, string) {
	actor := executor.ActorFrom(r.Context())
	if actor == "" || actor == "owner" {
		return "owner", "owner"
	}
	role, exists, err := s.liveMemberRole(r, actor)
	if err != nil || !exists {
		return actor, ""
	}
	return actor, role
}

func (s *Server) handleMemories(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	actor, role := s.requestMemberRole(r)
	isOwner := role == "owner"

	switch r.Method {
	case http.MethodGet, http.MethodHead:
		q := r.URL.Query()
		scope := strings.ToLower(strings.TrimSpace(q.Get("scope")))
		scopeID := strings.TrimSpace(q.Get("scopeId"))
		if scope == core.MemoryScopeAgent && !isOwner && scopeID != actor {
			writeError(w, http.StatusForbidden, "cannot access another agent's private memory")
			return
		}
		includeExpired := isOwner && q.Get("includeExpired") == "true"
		limit, _ := strconv.Atoi(q.Get("limit"))
		list, err := s.store.ListMemories(ctx, core.MemoryQuery{
			Scope:          scope,
			ScopeID:        scopeID,
			CallerAgentID:  actor,
			IncludePrivate: isOwner,
			Kind:           q.Get("kind"),
			Key:            q.Get("key"),
			Tag:            q.Get("tag"),
			IncludeExpired: includeExpired,
			Limit:          limit,
		})
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, list)

	case http.MethodPost:
		var body struct {
			Scope           string                `json:"scope"`
			ScopeID         string                `json:"scopeId"`
			Kind            string                `json:"kind"`
			Key             string                `json:"key"`
			Data            map[string]any        `json:"data"`
			Tags            []string              `json:"tags"`
			Provenance      core.MemoryProvenance `json:"provenance"`
			ExpectedVersion int                   `json:"expectedVersion"`
			TTLSeconds      int                   `json:"ttlSeconds"`
		}
		if !decodeRequest(w, r, &body) {
			return
		}
		if body.Scope == "" {
			body.Scope = core.MemoryScopeWorkspace
		}
		if strings.EqualFold(body.Scope, core.MemoryScopeAgent) && !isOwner && strings.TrimSpace(body.ScopeID) != actor {
			writeError(w, http.StatusForbidden, "cannot write another agent's private memory")
			return
		}
		body.Provenance.Actor = actor
		body.Provenance.SourceRef = observer.RedactString(body.Provenance.SourceRef)
		var expiresAt *time.Time
		if body.TTLSeconds > 0 {
			t := time.Now().UTC().Add(time.Duration(body.TTLSeconds) * time.Second)
			expiresAt = &t
		}
		cleanData, _ := redactMemoryMap(body.Data).(map[string]any)
		saved, err := s.store.PutMemory(ctx, core.MemoryRecord{
			Scope:      body.Scope,
			ScopeID:    body.ScopeID,
			Kind:       body.Kind,
			Key:        body.Key,
			Data:       cleanData,
			Tags:       body.Tags,
			Provenance: body.Provenance,
			ExpiresAt:  expiresAt,
		}, body.ExpectedVersion)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, saved)
	}
}

func (s *Server) handleMemoryByID(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	id := r.PathValue("id")
	actor, role := s.requestMemberRole(r)
	isOwner := role == "owner"

	cur, err := s.store.GetMemory(ctx, id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if cur.Scope == core.MemoryScopeAgent && !isOwner && cur.ScopeID != actor {
		writeError(w, http.StatusForbidden, "cannot access another agent's private memory")
		return
	}

	switch r.Method {
	case http.MethodGet, http.MethodHead:
		writeJSON(w, http.StatusOK, cur)
	case http.MethodPut:
		var body struct {
			Data            map[string]any        `json:"data"`
			Tags            []string              `json:"tags"`
			Provenance      core.MemoryProvenance `json:"provenance"`
			ExpectedVersion int                   `json:"expectedVersion"`
			TTLSeconds      int                   `json:"ttlSeconds"`
		}
		if !decodeRequest(w, r, &body) {
			return
		}
		if body.ExpectedVersion <= 0 {
			writeError(w, http.StatusBadRequest, "expectedVersion > 0 is required for updates")
			return
		}
		body.Provenance.Actor = actor
		body.Provenance.SourceRef = observer.RedactString(body.Provenance.SourceRef)
		expiresAt := cur.ExpiresAt
		if body.TTLSeconds > 0 {
			t := time.Now().UTC().Add(time.Duration(body.TTLSeconds) * time.Second)
			expiresAt = &t
		}
		cleanData, _ := redactMemoryMap(body.Data).(map[string]any)
		saved, err := s.store.PutMemory(ctx, core.MemoryRecord{
			ID:         cur.ID,
			Scope:      cur.Scope,
			ScopeID:    cur.ScopeID,
			Kind:       cur.Kind,
			Key:        cur.Key,
			Data:       cleanData,
			Tags:       body.Tags,
			Provenance: body.Provenance,
			ExpiresAt:  expiresAt,
		}, body.ExpectedVersion)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, saved)
	case http.MethodDelete:
		if err := s.store.DeleteMemory(ctx, id); err != nil {
			s.writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) handlePruneMemories(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	n, err := s.store.PruneExpiredMemories(r.Context(), time.Now().UTC())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"deleted": n})
}
