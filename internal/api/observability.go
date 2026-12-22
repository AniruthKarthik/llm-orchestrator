package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func (s *Server) handleListWorkflowEvents(w http.ResponseWriter, r *http.Request) {
	workflowID := r.PathValue("id")
	events, err := s.store.ListEvents(r.Context(), workflowID, 500)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if events == nil {
		events = []store.EventRecord{}
	}
	writeJSON(w, http.StatusOK, events)
}

func (s *Server) handleListEvents(w http.ResponseWriter, r *http.Request) {
	workflowID := r.URL.Query().Get("workflowId")
	if value := r.URL.Query().Get("cursor"); value != "" {
		var after *int64
		if value != "latest" {
			position, err := strconv.ParseInt(value, 10, 64)
			if err != nil || position < 0 {
				writeError(w, http.StatusBadRequest, "invalid event cursor")
				return
			}
			after = &position
		}
		page, err := s.store.ReadEventPage(r.Context(), workflowID, after, 200)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, page)
		return
	}
	events, err := s.store.ListEvents(r.Context(), workflowID, 500)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if events == nil {
		events = []store.EventRecord{}
	}
	writeJSON(w, http.StatusOK, events)
}

func (s *Server) handleGetMetrics(w http.ResponseWriter, r *http.Request) {
	metrics, err := s.store.ReadMetrics(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}

	providerList := providers.CachedCatalog()
	if s.shared {
		providerList = []providers.ProviderInfo{}
	}

	tokenList, err := s.store.ReadTokenTotals(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	budget, err := s.store.GetBudgetSummary(r.Context(), time.Now().UTC())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	alerts, unpriced, err := s.workspaceAlerts(r, tokenList, budget)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	var totalPrompt, totalCompletion, totalTokens int64
	for _, totals := range tokenList {
		totalPrompt += totals.PromptTokens
		totalCompletion += totals.CompletionTokens
		totalTokens += totals.TotalTokens
	}

	var droppedEvents uint64
	if s.eb != nil {
		droppedEvents = s.eb.Dropped()
	}
	catalogAgents, err := s.store.ListAgentVersions(r.Context(), "")
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"workspaceId":       s.store.WorkspaceID(),
		"droppedLiveEvents": droppedEvents,
		"activeWorkflows":   metrics.Active,
		"completedWorkflows": metrics.Completed,
		"failedWorkflows":    metrics.Failed,
		"pendingWorkflows":   metrics.Pending,
		"totalWorkflows":     metrics.Total,
		"catalogAgents":      len(catalogAgents),
		"tasksInQueue":       metrics.QueueDepth,
		"queueCounts": map[string]int{"PENDING": metrics.PendingTasks, "RUNNING": metrics.RunningTasks,
			"WAITING_FOR_APPROVAL": metrics.WaitingTasks},
		"providersOnline": len(providerList),
		"providers":       providerList,
		"unpricedCalls":   max(budget.UnpricedCalls, len(unpriced)),
		"unpricedModels":  unpriced,
		"budget":          budget,
		"alerts":          alerts,
		"tokenUsage": map[string]any{
			"totalPromptTokens":     totalPrompt,
			"totalCompletionTokens": totalCompletion,
			"totalTokens":           totalTokens,
			"byModel":               tokenList,
		},
	})
}
