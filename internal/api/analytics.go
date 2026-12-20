package api

import (
	"net/http"

	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type traceExecution struct {
	store.RunDetail
	Definition store.Definition `json:"definition"`
}

type tracePage struct {
	Execution *traceExecution        `json:"execution,omitempty"`
	Analytics *observer.RunAnalytics `json:"analytics,omitempty"`
	Spans     []observer.Span        `json:"spans,omitempty"`
	Events    []store.EventRecord    `json:"events"`
	Next      string                 `json:"next,omitempty"`
}

func (s *Server) handleRunTrace(w http.ResponseWriter, r *http.Request) {
	const pageSize = 100
	id, after := r.PathValue("runID"), r.URL.Query().Get("after")
	var page tracePage
	if after == "" {
		run, err := s.store.GetRun(r.Context(), id)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		usage, err := s.store.ReadTrace(r.Context(), id, "", 0, true)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		page.Execution = &traceExecution{run, run.Definition}
		analytics := observer.ModelUsage(run, usage, s.modelPricing)
		page.Analytics = &analytics
		if recorder, ok := s.executor.Tracer().(*observer.SpanRecorder); ok {
			if spans := recorder.ListByRun(id); len(spans) > 0 {
				page.Spans = spans
			}
		}
	}
	entries, err := s.store.ReadTrace(r.Context(), id, after, pageSize+1, false)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if len(entries) > pageSize {
		page.Next = entries[pageSize-1].ID
		entries = entries[:pageSize]
	}
	page.Events = entries
	writeJSON(w, http.StatusOK, page)
}
