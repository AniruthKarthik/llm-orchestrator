package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func (s *Server) handleListGoals(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	statusFilter := strings.ToUpper(strings.TrimSpace(q.Get("status")))
	before := strings.TrimSpace(q.Get("before"))
	limit := 25
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 100 {
			writeError(w, http.StatusBadRequest, "limit must be between 1 and 100")
			return
		}
		limit = parsed
	}
	runs, err := s.store.ListRuns(r.Context(), "", "", 200)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	goals := make([]map[string]any, 0)
	skipping := before != ""
	for _, run := range runs {
		if !strings.HasPrefix(run.WorkflowID, "goal-") {
			continue
		}
		if skipping {
			if run.ID == before {
				skipping = false
			}
			continue
		}
		if statusFilter != "" && strings.ToUpper(run.Status) != statusFilter {
			continue
		}
		goals = append(goals, map[string]any{
			"runId":      run.ID,
			"workflowId": run.WorkflowID,
			"status":     run.Status,
			"error":      run.Error,
			"createdAt":  run.CreatedAt,
			"startedAt":  run.StartedAt,
			"finishedAt": run.FinishedAt,
		})
		if len(goals) > limit {
			break
		}
	}
	hasMore := len(goals) > limit
	nextCursor := ""
	if hasMore {
		goals = goals[:limit]
		nextCursor, _ = goals[len(goals)-1]["runId"].(string)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"goals":      goals,
		"nextCursor": nextCursor,
		"hasMore":    hasMore,
	})
}

func (s *Server) handleStartGoal(w http.ResponseWriter, r *http.Request) {
	var req executor.GoalRequest
	if !decodeRequest(w, r, &req) {
		return
	}
	plan, err := s.executor.StartGoal(r.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, executor.ErrGoalPlannerUnavailable):
			writeError(w, http.StatusServiceUnavailable, err.Error())
		case errors.Is(err, store.ErrBudgetExhausted):
			writeError(w, http.StatusTooManyRequests, err.Error())
		default:
			s.writeStoreError(w, err)
		}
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
	goalText := ""
	if run.Definition.RunInput != nil {
		goalText = run.Definition.RunInput.Goal
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"runId":      run.ID,
		"workflowId": run.WorkflowID,
		"status":     run.Status,
		"goal":       goalText,
		"plan":       run.Definition.GoalPlan,
		"error":      run.Error,
		"result":     merged,
		"handoffs":   handoffs,
		"createdAt":  run.CreatedAt,
		"startedAt":  run.StartedAt,
		"finishedAt": run.FinishedAt,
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
