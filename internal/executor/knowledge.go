package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func buildKnowledgeChunks(input map[string]any, ws string, readFile func(core.FileHandle) (store.FileRecord, error)) ([]store.KnowledgeChunk, error) {
	locPrefix, _ := input["locationPrefix"].(string)
	locPrefix = strings.TrimSpace(locPrefix)
	if locPrefix == "" {
		locPrefix = "section"
	}
	if rawChunks, ok := input["chunks"].([]any); ok && len(rawChunks) > 0 {
		var chunks []store.KnowledgeChunk
		for _, item := range rawChunks {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			txt, _ := m["text"].(string)
			txt = observer.RedactString(strings.TrimSpace(txt))
			if txt == "" {
				continue
			}
			loc, _ := m["location"].(string)
			if strings.TrimSpace(loc) == "" {
				loc = fmt.Sprintf("%s:%d", locPrefix, len(chunks)+1)
			}
			chunks = append(chunks, store.KnowledgeChunk{
				ChunkIndex: len(chunks),
				Location:   strings.TrimSpace(loc),
				Text:       txt,
			})
		}
		if len(chunks) > 0 {
			return chunks, nil
		}
	}
	if rawText, ok := input["text"].(string); ok && strings.TrimSpace(rawText) != "" {
		return store.ChunkKnowledgeText(observer.RedactString(rawText), locPrefix, 900), nil
	}
	if rawRows, ok := input["rows"].([]any); ok && len(rawRows) > 0 {
		sheetName, _ := input["sheetName"].(string)
		if strings.TrimSpace(sheetName) == "" {
			sheetName = "Sheet1"
		}
		var chunks []store.KnowledgeChunk
		var buf strings.Builder
		startRow := 1
		flush := func(endRow int) {
			if buf.Len() == 0 {
				return
			}
			txt := observer.RedactString(strings.TrimSpace(buf.String()))
			chunks = append(chunks, store.KnowledgeChunk{
				ChunkIndex: len(chunks),
				Location:   fmt.Sprintf("%s!R%d-R%d", sheetName, startRow, endRow),
				Text:       txt,
			})
			buf.Reset()
		}
		for i, item := range rawRows {
			b, _ := json.Marshal(redactMemoryValue(item))
			buf.Write(b)
			buf.WriteByte('\n')
			if (i+1)%20 == 0 || i == len(rawRows)-1 {
				flush(i + 1)
				startRow = i + 2
			}
		}
		return chunks, nil
	}
	if rawHandle, ok := input["fileHandle"].(map[string]any); ok {
		id, _ := rawHandle["id"].(string)
		ver := 0
		switch v := rawHandle["version"].(type) {
		case float64:
			ver = int(v)
		case int:
			ver = v
		}
		hws, _ := rawHandle["workspaceId"].(string)
		if hws == "" {
			hws = ws
		}
		if hws != ws || id == "" || ver <= 0 {
			return nil, fmt.Errorf("%w: invalid fileHandle for knowledge indexing", ErrNotApplied)
		}
		rec, err := readFile(core.FileHandle{WorkspaceID: ws, ID: id, Version: ver})
		if err != nil {
			return nil, err
		}
		return store.ChunkKnowledgeText(observer.RedactString(string(rec.Data)), fmt.Sprintf("file:%s@v%d", rec.Name, rec.Handle.Version), 900), nil
	}
	return nil, fmt.Errorf("%w: text, rows, or fileHandle is required for knowledge.index", ErrNotApplied)
}

type knowledgeWorker struct {
	executor  *Executor
	operation string // knowledge.index, knowledge.search, knowledge.status
}

func (w knowledgeWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	switch w.operation {
	case "knowledge.index":
		sourceType, _ := task.Input["sourceType"].(string)
		sourceID, _ := task.Input["sourceId"].(string)
		title, _ := task.Input["title"].(string)
		revision, _ := task.Input["revision"].(string)
		sourceURL, _ := task.Input["sourceUrl"].(string)
		connectorID, _ := task.Input["connectorId"].(string)
		provenance := &store.KnowledgeProvenance{}
		chunks, err := buildKnowledgeChunks(task.Input, w.executor.store.WorkspaceID(), func(h core.FileHandle) (store.FileRecord, error) {
			rec, err := w.executor.store.ReadFile(ctx, h)
			if err == nil {
				provenance.File = &rec.Handle
			}
			return rec, err
		})
		if err != nil {
			w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "knowledge", w.operation, "", observer.RedactString(err.Error()))
			return nil, err
		}
		if len(chunks) == 0 {
			return nil, fmt.Errorf("%w: no indexable content extracted", ErrNotApplied)
		}
		parentDocID, _ := task.Input["parentDocumentId"].(string)
		provenance.ParentID = parentDocID
		allowedMembers, allowedRoles, connectorID, pErr := narrowKnowledgePolicy(
			ctx, w.executor.store, parentDocID,
			parseStringSliceInput(task.Input["allowedMembers"]),
			parseStringSliceInput(task.Input["allowedRoles"]),
			connectorID,
		)
		if pErr != nil {
			w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "knowledge", w.operation, "", observer.RedactString(pErr.Error()))
			return nil, pErr
		}
		doc, err := w.executor.store.PutKnowledgeDocument(ctx, store.KnowledgeDocument{
			SourceType:     sourceType,
			SourceID:       sourceID,
			Title:          observer.RedactString(title),
			Revision:       revision,
			SourceURL:      sourceURL,
			ConnectorID:    connectorID,
			AllowedMembers: allowedMembers,
			AllowedRoles:   allowedRoles,
			Status:         store.KnowledgeStatusActive,
			Provenance:     provenance,
		}, chunks)
		if err != nil {
			return nil, err
		}
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "knowledge", doc.SourceType+":"+doc.SourceID, doc.ID, "")
		return map[string]any{"document": doc, "chunkCount": len(chunks)}, nil

	case "knowledge.search":
		query, _ := task.Input["query"].(string)
		memberID, role, err := w.searchPrincipal(ctx, execCtx)
		if err != nil {
			return nil, err
		}
		includeStale, _ := task.Input["includeStale"].(bool)
		limit := 5
		switch v := task.Input["limit"].(type) {
		case float64:
			if int(v) > 0 {
				limit = int(v)
			}
		case int:
			if v > 0 {
				limit = v
			}
		}
		hits, err := w.executor.store.SearchKnowledge(ctx, store.KnowledgeQuery{
			Query:        query,
			MemberID:     strings.TrimSpace(memberID),
			Role:         strings.TrimSpace(role),
			SourceTypes:  parseStringSliceInput(task.Input["sourceTypes"]),
			IncludeStale: includeStale,
			Limit:        limit,
		})
		if err != nil {
			return nil, err
		}
		msg := ""
		if len(hits) == 0 {
			msg = "No authorized evidence found."
		}
		return map[string]any{"query": query, "evidence": len(hits) > 0, "count": len(hits), "hits": hits, "message": msg}, nil

	case "knowledge.status":
		id, _ := task.Input["documentId"].(string)
		status, _ := task.Input["status"].(string)
		if err := w.executor.store.SetKnowledgeDocumentStatus(ctx, id, status); err != nil {
			return nil, err
		}
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "knowledge", id, status, "")
		return map[string]any{"documentId": id, "status": strings.ToUpper(strings.TrimSpace(status))}, nil
	}
	return nil, fmt.Errorf("%w: unsupported knowledge operation %q", ErrNotApplied, w.operation)
}

// searchPrincipal uses the admitted actor and resolves their current role. Runtime
// actors without a current membership can read only unrestricted publications.
func (w knowledgeWorker) searchPrincipal(ctx context.Context, ec *ExecutionContext) (string, string, error) {
	if ec == nil || ec.requestedBy == "" {
		return "", "", nil
	}
	if ec.requestedBy == "owner" {
		return "owner", "owner", nil
	}
	member, err := w.executor.store.MemberByID(ctx, ec.requestedBy)
	if errors.Is(err, store.ErrNotFound) {
		return "", "", nil
	}
	return member.ID, member.Role, err
}
