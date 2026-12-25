package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func (s *Server) handleKnowledgeDocuments(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	actor, role := s.requestMemberRole(r)

	switch r.Method {
	case http.MethodGet, http.MethodHead:
		var access []store.KnowledgeQuery
		if role != "owner" {
			access = append(access, store.KnowledgeQuery{
				MemberID: actor, Role: role, IncludeStale: r.URL.Query().Get("includeStale") == "true",
			})
		}
		docs, err := s.store.ListKnowledgeDocuments(ctx, r.URL.Query().Get("sourceType"), access...)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, docs)

	case http.MethodPost:
		var body struct {
			SourceType     string   `json:"sourceType"`
			SourceID       string   `json:"sourceId"`
			Title          string   `json:"title"`
			Revision       string   `json:"revision"`
			SourceURL      string   `json:"sourceUrl"`
			ConnectorID    string   `json:"connectorId"`
			AllowedMembers []string `json:"allowedMembers"`
			AllowedRoles   []string `json:"allowedRoles"`
			Text           string   `json:"text"`
			LocationPrefix string   `json:"locationPrefix"`
			SheetName      string   `json:"sheetName"`
			Rows           []any    `json:"rows"`
		}
		if !decodeRequest(w, r, &body) {
			return
		}
		var chunks []store.KnowledgeChunk
		if strings.TrimSpace(body.Text) != "" {
			chunks = store.ChunkKnowledgeText(observer.RedactString(body.Text), body.LocationPrefix, 900)
		} else if len(body.Rows) > 0 {
			name := strings.TrimSpace(body.SheetName)
			if name == "" {
				name = "Sheet1"
			}
			var buf strings.Builder
			startRow := 1
			for i, row := range body.Rows {
				b, _ := json.Marshal(redactMemoryMap(row))
				buf.Write(b)
				buf.WriteByte('\n')
				if (i+1)%20 == 0 || i == len(body.Rows)-1 {
					chunks = append(chunks, store.KnowledgeChunk{
						ChunkIndex: len(chunks),
						Location:   fmt.Sprintf("%s!R%d-R%d", name, startRow, i+1),
						Text:       observer.RedactString(strings.TrimSpace(buf.String())),
					})
					buf.Reset()
					startRow = i + 2
				}
			}
		}
		if len(chunks) == 0 {
			writeError(w, http.StatusBadRequest, "text or rows required to index knowledge document")
			return
		}
		saved, err := s.store.PutKnowledgeDocument(ctx, store.KnowledgeDocument{
			SourceType:     body.SourceType,
			SourceID:       body.SourceID,
			Title:          observer.RedactString(body.Title),
			Revision:       body.Revision,
			SourceURL:      body.SourceURL,
			ConnectorID:    body.ConnectorID,
			AllowedMembers: body.AllowedMembers,
			AllowedRoles:   body.AllowedRoles,
			Status:         store.KnowledgeStatusActive,
		}, chunks)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, saved)
	}
}

func (s *Server) handleKnowledgeDocumentByID(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	id := r.PathValue("id")
	actor, role := s.requestMemberRole(r)

	switch r.Method {
	case http.MethodGet, http.MethodHead:
		doc, err := s.store.GetKnowledgeDocument(ctx, id, store.KnowledgeQuery{
			MemberID: actor, Role: role, IncludeStale: role == "owner",
		})
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, doc)
	case http.MethodDelete:
		if err := s.store.DeleteKnowledgeDocument(ctx, id); err != nil {
			s.writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) handleKnowledgeDocumentStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct {
		Status string `json:"status"`
	}
	if !decodeRequest(w, r, &body) {
		return
	}
	id := r.PathValue("id")
	if err := s.store.SetKnowledgeDocumentStatus(r.Context(), id, body.Status); err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": id, "status": strings.ToUpper(strings.TrimSpace(body.Status))})
}

func (s *Server) handleKnowledgeSearch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct {
		Query        string   `json:"query"`
		ConnectorID  string   `json:"connectorId"`
		SourceTypes  []string `json:"sourceTypes"`
		IncludeStale bool     `json:"includeStale"`
		Limit        int      `json:"limit"`
	}
	if !decodeRequest(w, r, &body) {
		return
	}
	actor, role := s.requestMemberRole(r)
	hits, err := s.store.SearchKnowledge(r.Context(), store.KnowledgeQuery{
		Query:        body.Query,
		ConnectorID:  strings.TrimSpace(body.ConnectorID),
		MemberID:     actor,
		Role:         role,
		SourceTypes:  body.SourceTypes,
		IncludeStale: body.IncludeStale,
		Limit:        body.Limit,
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	msg := ""
	if len(hits) == 0 {
		msg = "No authorized evidence found."
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"query":    body.Query,
		"evidence": len(hits) > 0,
		"count":    len(hits),
		"hits":     hits,
		"message":  msg,
	})
}
