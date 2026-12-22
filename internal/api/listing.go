package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type listPage[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"nextCursor,omitempty"`
	Total      *int   `json:"total,omitempty"`
}

func pageLimit(w http.ResponseWriter, r *http.Request) (int, bool) {
	if !r.URL.Query().Has("limit") {
		return 100, true
	}
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit < 1 || limit > 200 {
		writeError(w, http.StatusBadRequest, "limit must be between 1 and 200")
		return 0, false
	}
	return limit, true
}

func parseWorkflowStatusFilter(w http.ResponseWriter, raw string) (string, bool) {
	status := strings.ToUpper(strings.TrimSpace(raw))
	switch status {
	case "", "PENDING", "RUNNING", "COMPLETED", "FAILED":
		return status, true
	default:
		writeError(w, http.StatusBadRequest, "status must be PENDING, RUNNING, COMPLETED, or FAILED")
		return "", false
	}
}

func (s *Server) handleWorkflowPage(w http.ResponseWriter, r *http.Request) {
	limit, ok := pageLimit(w, r)
	if !ok {
		return
	}
	status, ok := parseWorkflowStatusFilter(w, r.URL.Query().Get("status"))
	if !ok {
		return
	}
	after := r.URL.Query().Get("after")
	search := r.URL.Query().Get("search")

	var (
		items []store.WorkflowRecord
		total *int
		err   error
	)
	type filteredWorkflowLister interface {
		ListWorkflowPageFiltered(ctx context.Context, after, search, status string, limit int) ([]store.WorkflowRecord, int, error)
	}
	if fl, hasFilter := s.store.(filteredWorkflowLister); hasFilter {
		var count int
		items, count, err = fl.ListWorkflowPageFiltered(r.Context(), after, search, status, limit+1)
		total = &count
	} else {
		items, err = s.store.ListWorkflowPage(r.Context(), after, search, limit+1)
	}
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	page := listPage[store.WorkflowRecord]{Items: items, Total: total}
	if len(items) > limit {
		page.Items, page.NextCursor = items[:limit], items[limit-1].ID
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleQueuePage(w http.ResponseWriter, r *http.Request) {
	limit, ok := pageLimit(w, r)
	if !ok {
		return
	}
	var after store.QueueCursor
	if raw := r.URL.Query().Get("after"); raw != "" {
		data, err := base64.RawURLEncoding.DecodeString(raw)
		if err != nil || json.Unmarshal(data, &after) != nil || after.Status == "" || after.ID == "" || after.WorkflowID == "" {
			writeError(w, http.StatusBadRequest, "invalid queue cursor")
			return
		}
	}
	items, err := s.store.ListQueuePage(r.Context(), after, r.URL.Query().Get("search"), limit+1)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	page := listPage[store.QueueEntry]{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		cursor, _ := json.Marshal(items[limit-1].Cursor())
		page.NextCursor = base64.RawURLEncoding.EncodeToString(cursor)
	}
	writeJSON(w, http.StatusOK, page)
}
