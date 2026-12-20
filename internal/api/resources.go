package api

import (
	"net/http"
	"sort"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func (s *Server) handleListProviders(w http.ResponseWriter, r *http.Request) {
	if s.shared {
		writeJSON(w, 200, []providers.ProviderInfo{})
		return
	}
	writeJSON(w, http.StatusOK, providers.List(r.Context()))
}

func (s *Server) handleListAgents(w http.ResponseWriter, r *http.Request) {
	// Use the persistent store — not the in-memory agent registry — so agents
	// survive a server restart.
	records, err := s.store.ListAgents(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}

	// Merge with in-memory registry (dynamic agents registered at runtime but
	// not yet persisted). The in-memory registry is the authoritative source
	// for agents that were just registered in this session.
	inMem := s.executor.GetAgentRegistry().List()
	storeIDs := make(map[string]bool, len(records))
	for _, r := range records {
		storeIDs[r.ID] = true
	}
	for _, a := range inMem {
		if !storeIDs[a.ID] {
			records = append(records, store.AgentRecord{
				ID:       a.ID,
				Name:     a.Name,
				Role:     string(a.Role),
				Model:    a.Model,
				Provider: a.Provider,
				Tools:    a.Tools,
			})
		}
	}

	if records == nil {
		records = []store.AgentRecord{}
	}
	writeJSON(w, http.StatusOK, records)
}

func (s *Server) handleListArtifacts(w http.ResponseWriter, r *http.Request) {
	runID := r.URL.Query().Get("runId")
	workflowID := r.URL.Query().Get("workflowId")
	taskID := r.URL.Query().Get("taskId")
	if taskID != "" && workflowID == "" && runID == "" {
		writeError(w, http.StatusBadRequest, "workflowId is required when filtering by taskId")
		return
	}
	var records []store.ArtifactRecord
	var err error
	if r.URL.Query().Get("legacy") == "true" {
		if runID != "" {
			writeError(w, http.StatusBadRequest, "legacy artifact requests cannot include runId")
			return
		}
		records, err = s.store.ListLegacyArtifacts(r.Context(), workflowID)
	} else if runID != "" {
		var run store.RunDetail
		run, err = s.store.GetRun(r.Context(), runID)
		if err == nil && workflowID != "" && workflowID != run.WorkflowID {
			err = store.ErrNotFound
		}
		records = run.Artifacts
	} else if workflowID == "" {
		records, err = s.store.ListAllArtifacts(r.Context())
	} else {
		records, err = s.store.ListArtifactsByWorkflow(r.Context(), workflowID)
	}
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	filtered := make([]store.ArtifactRecord, 0, len(records))
	for _, record := range records {
		if taskID == "" || record.TaskID == taskID {
			filtered = append(filtered, record)
		}
	}
	sort.Slice(filtered, func(i, j int) bool {
		if filtered[i].CreatedAt.Equal(filtered[j].CreatedAt) {
			return filtered[i].ID < filtered[j].ID
		}
		return filtered[i].CreatedAt.After(filtered[j].CreatedAt)
	})
	writeJSON(w, http.StatusOK, filtered)
}

func (s *Server) handleListQueues(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("limit") || r.URL.Query().Has("after") {
		s.handleQueuePage(w, r)
		return
	}
	all, err := s.store.ListTasksByStatus(r.Context(), string(core.TaskPending), string(core.TaskRunning), string(core.TaskWaitingForApproval))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Status != all[j].Status {
			return all[i].Status < all[j].Status
		}
		if all[i].WorkflowID != all[j].WorkflowID {
			return all[i].WorkflowID < all[j].WorkflowID
		}
		return all[i].ID < all[j].ID
	})
	if all == nil {
		all = []store.TaskRecord{}
	}
	writeJSON(w, http.StatusOK, all)
}
