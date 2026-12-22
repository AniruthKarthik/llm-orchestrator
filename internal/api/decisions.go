package api

import (
	"errors"
	"net/http"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func (s *Server) writeDecisionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, executor.ErrPrivacyViolation):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, store.ErrBudgetExhausted):
		writeError(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, executor.ErrNotApplied):
		writeError(w, http.StatusBadGateway, err.Error())
	default:
		s.writeStoreError(w, err)
	}
}

func (s *Server) handleClassifyDecision(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Spec        core.DecisionSpec        `json:"spec"`
		Input       map[string]any           `json:"input"`
		AgentID     string                   `json:"agentId,omitempty"`
		Provider    string                   `json:"provider,omitempty"`
		Model       string                   `json:"model,omitempty"`
		Credential  string                   `json:"credential,omitempty"`
		ModelPolicy *core.ModelRoutingPolicy `json:"modelPolicy,omitempty"`
	}
	if !decodeRequest(w, r, &body) {
		return
	}
	if body.Input == nil {
		body.Input = map[string]any{}
	}
	task := core.NewTask("decision-classify", "decision-classify", "decision.classify", "", body.Input, nil)
	task.AgentID = body.AgentID
	task.Provider = body.Provider
	task.Model = body.Model
	task.Options = &core.ExecutionOptions{
		Credential:  body.Credential,
		ModelPolicy: body.ModelPolicy,
		Decision:    &body.Spec,
	}
	execCtx := executor.NewExecutionContext("decision-classify", core.NewArtifactRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy())
	if member, ok := r.Context().Value(memberKey{}).(store.Member); ok && member.ID != "" {
		ctx := executor.WithActor(r.Context(), member.ID)
		result, err := s.executor.ExecuteDecision(ctx, execCtx, task, body.Spec, body.Input)
		if err != nil {
			s.writeDecisionError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
		return
	}
	result, err := s.executor.ExecuteDecision(r.Context(), execCtx, task, body.Spec, body.Input)
	if err != nil {
		s.writeDecisionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleEvaluateDecision(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Spec        core.DecisionSpec         `json:"spec"`
		Fixture     []executor.LabeledExample `json:"fixture"`
		AgentID     string                    `json:"agentId,omitempty"`
		Provider    string                    `json:"provider,omitempty"`
		Model       string                    `json:"model,omitempty"`
		Credential  string                    `json:"credential,omitempty"`
		ModelPolicy *core.ModelRoutingPolicy  `json:"modelPolicy,omitempty"`
	}
	if !decodeRequest(w, r, &body) {
		return
	}
	task := core.NewTask("decision-eval", "decision-eval", "decision.evaluate", "", nil, nil)
	task.AgentID = body.AgentID
	task.Provider = body.Provider
	task.Model = body.Model
	if body.Credential != "" || body.ModelPolicy != nil {
		task.Options = &core.ExecutionOptions{
			Credential:  body.Credential,
			ModelPolicy: body.ModelPolicy,
			Decision:    &body.Spec,
		}
	} else {
		task.Options = &core.ExecutionOptions{Decision: &body.Spec}
	}
	execCtx := executor.NewExecutionContext("decision-eval", core.NewArtifactRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy())
	report, err := s.executor.EvaluateDecisionFixture(r.Context(), execCtx, task, body.Spec, body.Fixture)
	if err != nil {
		s.writeDecisionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

