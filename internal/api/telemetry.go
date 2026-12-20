package api

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func (s *Server) unpricedModels(tokens []store.TokenTotals) []string {
	priced := make(map[string]bool, len(s.modelPricing))
	for key := range s.modelPricing {
		if _, model, ok := strings.Cut(key, "/"); ok {
			priced[model] = true
		}
	}
	missing := []string{}
	for _, entry := range tokens {
		if !priced[entry.Model] {
			missing = append(missing, entry.Model)
		}
	}
	return missing
}

func (s *Server) workspaceAlerts(r *http.Request, tokens []store.TokenTotals, budget store.BudgetSummary) ([]observer.Alert, []string, error) {
	uncertain, err := s.store.ListActionEffects(r.Context(), "", store.EffectUncertain, 200)
	if err != nil {
		return nil, nil, err
	}
	unpriced := s.unpricedModels(tokens)
	unpricedCount := max(budget.UnpricedCalls, len(unpriced))
	var dropped uint64
	if s.eb != nil {
		dropped = s.eb.Dropped()
	}
	tracker := s.executor.Alerts()
	if tracker == nil {
		tracker = observer.NewAlertTracker(time.Minute, 3)
	}
	return tracker.Snapshot(time.Now().UTC(), dropped, len(uncertain), unpricedCount), unpriced, nil
}

func (s *Server) handleGetBudget(w http.ResponseWriter, r *http.Request) {
	summary, err := s.store.GetBudgetSummary(r.Context(), time.Now().UTC())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handleSetBudget(w http.ResponseWriter, r *http.Request) {
	var policy store.BudgetPolicy
	if !decodeRequest(w, r, &policy) {
		return
	}
	actor := executor.ActorFrom(r.Context())
	if actor == "" {
		actor = "anonymous"
	}
	policy.UpdatedBy = actor
	saved, err := s.store.SetBudget(r.Context(), policy)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleListAlerts(w http.ResponseWriter, r *http.Request) {
	tokens, err := s.store.ReadTokenTotals(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	budget, err := s.store.GetBudgetSummary(r.Context(), time.Now().UTC())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	alerts, _, err := s.workspaceAlerts(r, tokens, budget)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, alerts)
}

func (s *Server) handleExportMetrics(w http.ResponseWriter, r *http.Request) {
	metrics, err := s.store.ReadMetrics(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	tokens, err := s.store.ReadTokenTotals(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	budget, err := s.store.GetBudgetSummary(r.Context(), time.Now().UTC())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	alerts, unpriced, err := s.workspaceAlerts(r, tokens, budget)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	var dropped uint64
	if s.eb != nil {
		dropped = s.eb.Dropped()
	}
	ws := s.store.WorkspaceID()
	if r.URL.Query().Get("format") == "prometheus" {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		var b strings.Builder
		fmt.Fprintf(&b, "orchestrator_workflows_active{workspace=%q} %d\n", ws, metrics.Active)
		fmt.Fprintf(&b, "orchestrator_workflows_completed{workspace=%q} %d\n", ws, metrics.Completed)
		fmt.Fprintf(&b, "orchestrator_workflows_failed{workspace=%q} %d\n", ws, metrics.Failed)
		fmt.Fprintf(&b, "orchestrator_tasks_queue{workspace=%q} %d\n", ws, metrics.QueueDepth)
		fmt.Fprintf(&b, "orchestrator_events_dropped_total{workspace=%q} %d\n", ws, dropped)
		fmt.Fprintf(&b, "orchestrator_budget_used_tokens{workspace=%q} %d\n", ws, budget.UsedTokens)
		fmt.Fprintf(&b, "orchestrator_budget_reserved_tokens{workspace=%q} %d\n", ws, budget.ReservedTokens)
		fmt.Fprintf(&b, "orchestrator_budget_used_usd_micros{workspace=%q} %d\n", ws, budget.UsedUSDMicros)
		fmt.Fprintf(&b, "orchestrator_budget_reserved_usd_micros{workspace=%q} %d\n", ws, budget.ReservedUSDMicros)
		fmt.Fprintf(&b, "orchestrator_unpriced_calls{workspace=%q} %d\n", ws, max(budget.UnpricedCalls, len(unpriced)))
		fmt.Fprintf(&b, "orchestrator_active_alerts{workspace=%q} %d\n", ws, len(alerts))
		for _, entry := range tokens {
			fmt.Fprintf(&b, "orchestrator_model_tokens_total{workspace=%q,model=%q} %d\n", ws, entry.Model, entry.TotalTokens)
		}
		_, _ = w.Write([]byte(b.String()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"workspaceId":       ws,
		"exportedAt":        time.Now().UTC(),
		"droppedLiveEvents": dropped,
		"metrics":           metrics,
		"tokensByModel":     tokens,
		"unpricedModels":    unpriced,
		"budget":            budget,
		"alerts":            alerts,
	})
}
