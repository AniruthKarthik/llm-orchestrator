package api

import (
	"net/http"
	"strconv"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
)

func (s *Server) handleSkillVersions(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	verStr := r.PathValue("version")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if verStr != "" {
			version, err := strconv.Atoi(verStr)
			if err != nil || version < 0 {
				writeError(w, http.StatusBadRequest, "invalid skill version")
				return
			}
			item, err := s.store.GetSkillVersion(r.Context(), id, version)
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, item)
			return
		}
		items, err := s.store.ListSkillVersions(r.Context(), id)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, items)
	case http.MethodPost:
		if verStr != "" {
			version, err := strconv.Atoi(verStr)
			if err != nil || version < 1 {
				writeError(w, http.StatusBadRequest, "invalid skill version")
				return
			}
			published, err := s.store.PublishSkillVersion(r.Context(), id, version)
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, published)
			return
		}
		var spec core.SkillSpec
		if !decodeRequest(w, r, &spec) {
			return
		}
		actor := executor.ActorFrom(r.Context())
		if actor == "" {
			actor = "anonymous"
		}
		created, err := s.store.SaveSkillVersion(r.Context(), spec, actor)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, created)
	}
}

func (s *Server) handleAgentVersions(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	verStr := r.PathValue("version")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if verStr != "" {
			version, err := strconv.Atoi(verStr)
			if err != nil || version < 0 {
				writeError(w, http.StatusBadRequest, "invalid agent version")
				return
			}
			item, err := s.store.GetAgentVersion(r.Context(), id, version)
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, item)
			return
		}
		items, err := s.store.ListAgentVersions(r.Context(), id)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, items)
	case http.MethodPost:
		if verStr != "" {
			version, err := strconv.Atoi(verStr)
			if err != nil || version < 1 {
				writeError(w, http.StatusBadRequest, "invalid agent version")
				return
			}
			published, err := s.store.PublishAgentVersion(r.Context(), id, version)
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, published)
			return
		}
		var spec core.AgentSpec
		if !decodeRequest(w, r, &spec) {
			return
		}
		actor := executor.ActorFrom(r.Context())
		if actor == "" {
			actor = "anonymous"
		}
		created, err := s.store.SaveAgentVersion(r.Context(), spec, actor)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, created)
	}
}

