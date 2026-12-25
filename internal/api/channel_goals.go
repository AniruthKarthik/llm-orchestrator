package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const startGoalRoute = "POST /api/v1/goals"

func validateChannelGoal(goal string) error {
	if goal == "" || len(goal) > core.MaxRunGoalBytes {
		return fmt.Errorf("goal must be 1-%d bytes", core.MaxRunGoalBytes)
	}
	return nil
}

func (s *Server) admitChannelGoal(w http.ResponseWriter, r *http.Request, member, goal string, delivery store.ChannelGoalAdmission) (runID string, admitted bool) {
	plan, err := s.executor.StartChannelGoal(executor.WithActor(r.Context(), member), goal, delivery)
	switch {
	case err == nil:
		return plan.RunID, true
	case errors.Is(err, store.ErrChannelGoalDuplicate):
		return "", true
	case errors.Is(err, store.ErrAdmissionActor):
		writeError(w, http.StatusForbidden, "mapped chat member is no longer authorized")
	case errors.Is(err, store.ErrBudgetExhausted), errors.Is(err, store.ErrChannelGoalRateLimit):
		writeError(w, http.StatusTooManyRequests, err.Error())
	default:
		s.writeStoreError(w, err)
	}
	return "", false
}

func chatGoalCommand(text string) (string, bool) {
	text = strings.TrimSpace(text)
	fields := strings.Fields(text)
	if len(fields) == 0 || !strings.EqualFold(fields[0], "goal") {
		return "", false
	}
	return strings.TrimSpace(text[len(fields[0]):]), true
}
