package api

import (
	"net/http"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
)

func (s *Server) handleStartGoal(w http.ResponseWriter, r *http.Request) {
	var req executor.GoalRequest
	if !decodeRequest(w, r, &req) {
		return
	}
	plan, err := s.executor.StartGoal(r.Context(), req)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, plan)
}

func (s *Server) handleGetGoal(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("runID")
	run, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	handoffs, err := s.store.ListHandoffs(r.Context(), runID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	var merged map[string]any
	if len(run.Artifacts) > 0 {
		if m, ok := run.Artifacts[0].Data.(map[string]any); ok {
			merged = m
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"runId":      run.ID,
		"workflowId": run.WorkflowID,
		"status":     run.Status,
		"error":      run.Error,
		"result":     merged,
		"handoffs":   handoffs,
	})
}

func (s *Server) handleCancelGoal(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("runID")
	if !s.executor.CancelGoal(runID) {
		s.handleCancelExecution(w, r)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "canceling", "runId": runID})
}

