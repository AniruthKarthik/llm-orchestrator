package api

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func executionRequestID(w http.ResponseWriter, r *http.Request, operation, scope string) (string, bool) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		return "", true
	}
	if len(key) > 128 || strings.TrimSpace(key) != key {
		writeError(w, http.StatusBadRequest, "Idempotency-Key must contain 1–128 characters without surrounding whitespace")
		return "", false
	}
	return fmt.Sprintf("run-%x", sha256.Sum256([]byte(operation+"\x00"+scope+"\x00"+key))), true
}

func (s *Server) replayExecution(w http.ResponseWriter, r *http.Request, id string) bool {
	if id == "" {
		return false
	}
	run, err := s.store.GetRunSummary(r.Context(), id)
	if err != nil {
		return false
	}
	writeExecutionLocation(w, r, run.ID)
	writeJSON(w, http.StatusAccepted, executionAccepted(run))
	return true
}

func executionAccepted(run store.RunRecord) map[string]string {
	return map[string]string{"status": "executing", "workflowId": run.WorkflowID, "runId": run.ID, "runStatus": run.Status}
}

func (s *Server) launchExecution(w http.ResponseWriter, r *http.Request, reservation *executor.Reservation, workflow *core.Workflow, run store.RunRecord) {
	go func() {
		defer reservation.Release()
		if err := reservation.Execute(workflow); err != nil {
			slog.Error("workflow execution failed", "workflow_id", workflow.ID, "run_id", run.ID, "error", err)
		}
	}()
	writeExecutionLocation(w, r, run.ID)
	writeJSON(w, http.StatusAccepted, executionAccepted(run))
}

func writeExecutionLocation(w http.ResponseWriter, r *http.Request, runID string) {
	location := "/api/v1/executions/" + runID
	if triggerWorkflow(r) != "" {
		location += "/status"
	}
	w.Header().Set("Location", location)
}

func (s *Server) handleExecutionStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	run, err := s.store.GetRunSummary(r.Context(), r.PathValue("runID"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if allowed := triggerWorkflow(r); allowed != "" && run.WorkflowID != allowed {
		s.writeStoreError(w, store.ErrNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"runId": run.ID, "workflowId": run.WorkflowID, "status": run.Status})
}

func (s *Server) handleListExecutions(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := s.store.ListRuns(r.Context(), r.URL.Query().Get("workflowId"), r.URL.Query().Get("before"), limit)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, runs)
}

func (s *Server) handleGetExecution(w http.ResponseWriter, r *http.Request) {
	run, err := s.store.GetRun(r.Context(), r.PathValue("runID"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		store.RunDetail
		Definition store.Definition `json:"definition"`
	}{run, run.Definition})
}

func (s *Server) handleRunEvents(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	entries, err := s.store.ListRunEvents(r.Context(), r.PathValue("runID"), limit)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

func (s *Server) handleCancelExecution(w http.ResponseWriter, r *http.Request) {
	run, err := s.store.GetRun(r.Context(), r.PathValue("runID"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if run.Status != store.RunQueued && run.Status != store.RunRunning {
		s.writeStoreError(w, store.ErrConflict)
		return
	}
	if err := s.executor.CancelRun(run.WorkflowID, run.ID); err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "canceling", "runId": run.ID})
}

func (s *Server) handleResumeExecution(w http.ResponseWriter, r *http.Request) {
	parentID := r.PathValue("runID")
	id, ok := executionRequestID(w, r, "resume", parentID)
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
	s.launchExecution(w, r, reservation, workflow, run)
}
