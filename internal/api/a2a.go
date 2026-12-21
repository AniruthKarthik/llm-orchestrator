package api

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const a2aProtocolVersion = "0.2.0"

func deterministicRunID(operation, scope, key string) string {
	return fmt.Sprintf("run-%x", sha256.Sum256([]byte(operation+"\x00"+scope+"\x00"+key)))
}

func (s *Server) handleWellKnownAgentCard(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"name":            "llm-orchestrator",
		"protocolVersion": a2aProtocolVersion,
		"capabilities":    map[string]any{"streaming": false, "pushNotifications": false, "resumable": true},
		"endpoints": map[string]string{
			"agentCard": "/api/v1/a2a/agent",
			"tasks":     "/api/v1/a2a/tasks",
			"mcp":       "/api/v1/mcp",
		},
		"authentication": map[string]any{"schemes": []string{"bearer"}},
	})
}

func (s *Server) handleA2AAgentCard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	workflows, err := s.store.ListWorkflows(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	skills := make([]map[string]any, 0, len(workflows))
	for _, wf := range workflows {
		skills = append(skills, map[string]any{
			"id":          wf.ID,
			"name":        wf.Name,
			"description": wf.Description,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":            "llm-orchestrator",
		"workspaceId":     s.store.WorkspaceID(),
		"protocolVersion": a2aProtocolVersion,
		"capabilities":    map[string]any{"resumable": true, "cancelable": true},
		"skills":          skills,
	})
}

func (s *Server) handleA2ACreateTask(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProtocolVersion string         `json:"protocolVersion"`
		WorkflowID      string         `json:"workflowId"`
		IdempotencyKey  string         `json:"idempotencyKey"`
		Input           *core.RunInput `json:"input"`
	}
	if !decodeRequest(w, r, &body) {
		return
	}
	if body.ProtocolVersion != "" && body.ProtocolVersion != a2aProtocolVersion {
		writeError(w, http.StatusBadRequest, "unsupported A2A protocolVersion: "+body.ProtocolVersion)
		return
	}
	if strings.TrimSpace(body.WorkflowID) == "" {
		writeError(w, http.StatusBadRequest, "workflowId is required")
		return
	}
	if body.IdempotencyKey == "" {
		body.IdempotencyKey = r.Header.Get("Idempotency-Key")
	}
	if body.Input != nil {
		if err := body.Input.Validate(s.store.WorkspaceID()); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	run, err := s.startWorkflowRun(r.Context(), body.WorkflowID, "a2a-start", body.IdempotencyKey, body.Input)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"id":              run.ID,
		"protocolVersion": a2aProtocolVersion,
		"workflowId":      run.WorkflowID,
		"status":          run.Status,
	})
}

func (s *Server) handleA2AGetTask(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	detail, err := s.store.GetRun(r.Context(), r.PathValue("runID"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":              detail.ID,
		"protocolVersion": a2aProtocolVersion,
		"workflowId":      detail.WorkflowID,
		"parentId":        detail.ParentID,
		"status":          detail.Status,
		"error":           detail.Error,
		"artifacts":       detail.Artifacts,
	})
}

func (s *Server) handleA2ACancelTask(w http.ResponseWriter, r *http.Request) {
	s.handleCancelExecution(w, r)
}

func (s *Server) handleA2AResumeTask(w http.ResponseWriter, r *http.Request) {
	parentID := r.PathValue("runID")
	id, ok := executionRequestID(w, r, "a2a-resume", parentID)
	if !ok || s.replayExecution(w, r, id) {
		return
	}
	parent, err := s.store.GetRun(r.Context(), parentID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	reservation, err := s.executor.Reserve(s.ctx, parent.WorkflowID)
	if err != nil {
		if !s.replayExecution(w, r, id) {
			s.writeStoreError(w, err)
		}
		return
	}
	launch := false
	defer func() {
		if !launch {
			reservation.Release()
		}
	}()
	workflow, run, err := reservation.PrepareResume(r.Context(), id, parent)
	if err != nil {
		if !s.replayExecution(w, r, id) {
			s.writeStoreError(w, err)
		}
		return
	}
	launch = true
	go func() {
		defer reservation.Release()
		_ = reservation.Execute(workflow)
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{
		"id":              run.ID,
		"protocolVersion": a2aProtocolVersion,
		"workflowId":      run.WorkflowID,
		"parentId":        parentID,
		"status":          store.RunQueued,
	})
}

