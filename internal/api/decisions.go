package api

import (
	"net/http"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
)

func (s *Server) handleEvaluateDecision(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Spec        core.DecisionSpec        `json:"spec"`
		Fixture     []executor.LabeledExample `json:"fixture"`
		AgentID     string                   `json:"agentId,omitempty"`
		Provider    string                   `json:"provider,omitempty"`
		Model       string                   `json:"model,omitempty"`
		Credential  string                   `json:"credential,omitempty"`
		ModelPolicy *core.ModelRoutingPolicy `json:"modelPolicy,omitempty"`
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
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

