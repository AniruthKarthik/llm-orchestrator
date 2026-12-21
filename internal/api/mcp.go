package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	mcpRoute           = "POST /api/v1/mcp"
	mcpLatestVersion   = "2025-03-26"
	mcpFallbackVersion = "2024-11-05"
)

var supportedMCPVersions = map[string]bool{
	mcpLatestVersion:   true,
	mcpFallbackVersion: true,
}

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCResponse struct {
	JSONRPC string        `json:"jsonrpc"`
	ID      any           `json:"id"`
	Result  any           `json:"result,omitempty"`
	Error   *jsonRPCError `json:"error,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func writeRPC(w http.ResponseWriter, status int, id any, result any, rpcErr *jsonRPCError) {
	writeJSON(w, status, jsonRPCResponse{JSONRPC: "2.0", ID: id, Result: result, Error: rpcErr})
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req jsonRPCRequest
	if !decodeRequest(w, r, &req) {
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32600, Message: "invalid JSON-RPC 2.0 request"})
		return
	}
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &params); err != nil {
				writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32602, Message: "invalid initialize params"})
				return
			}
		}
		version := params.ProtocolVersion
		if version == "" {
			version = mcpLatestVersion
		}
		if !supportedMCPVersions[version] {
			writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32602, Message: "unsupported MCP protocolVersion: " + version})
			return
		}
		writeRPC(w, http.StatusOK, req.ID, map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "llm-orchestrator", "version": "1.0.0"},
		}, nil)

	case "tools/list":
		workflows, err := s.store.ListWorkflows(r.Context())
		if err != nil {
			writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32603, Message: "failed to list workflows"})
			return
		}
		allowedWf := triggerWorkflow(r)
		tools := []map[string]any{
			{
				"name":        "execution.status",
				"description": "Read execution status by authorized run handle.",
				"inputSchema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"runId": map[string]any{"type": "string"}},
					"required":   []string{"runId"},
				},
			},
		}
		for _, wf := range workflows {
			if allowedWf != "" && wf.ID != allowedWf {
				continue
			}
			tools = append(tools, map[string]any{
				"name":        "workflow:" + wf.ID,
				"description": wf.Description,
				"inputSchema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"idempotencyKey": map[string]any{"type": "string"},
						"input":          map[string]any{"type": "object"},
					},
				},
			})
		}
		writeRPC(w, http.StatusOK, req.ID, map[string]any{"tools": tools}, nil)

	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32602, Message: "invalid tools/call params"})
			return
		}
		if params.Name == "execution.status" {
			runID, _ := params.Arguments["runId"].(string)
			if runID == "" {
				writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32602, Message: "runId is required"})
				return
			}
			run, err := s.store.GetRunSummary(r.Context(), runID)
			if err != nil {
				writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32004, Message: "execution not found"})
				return
			}
			if allowedWf := triggerWorkflow(r); allowedWf != "" && run.WorkflowID != allowedWf {
				writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32004, Message: "execution not found"})
				return
			}
			payload, _ := json.Marshal(map[string]any{
				"runId": run.ID, "workflowId": run.WorkflowID, "status": run.Status, "error": run.Error,
			})
			writeRPC(w, http.StatusOK, req.ID, map[string]any{
				"content": []map[string]any{{"type": "text", "text": string(payload)}},
			}, nil)
			return
		}
		if !strings.HasPrefix(params.Name, "workflow:") {
			writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32601, Message: "unknown MCP tool: " + params.Name})
			return
		}
		if !s.canInvokeWorkflow(r, strings.TrimPrefix(params.Name, "workflow:")) {
			writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32003, Message: "role does not allow invoking this workflow"})
			return
		}
		wfID := strings.TrimPrefix(params.Name, "workflow:")
		idemKey, _ := params.Arguments["idempotencyKey"].(string)
		if triggerWorkflow(r) != "" && idemKey == "" {
			writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32602, Message: "idempotencyKey is required for trigger credentials"})
			return
		}
		var runInput *core.RunInput
		if rawIn, ok := params.Arguments["input"]; ok && rawIn != nil {
			b, err := json.Marshal(rawIn)
			if err != nil {
				writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32602, Message: "invalid input payload"})
				return
			}
			var parsed core.RunInput
			if err := json.Unmarshal(b, &parsed); err != nil {
				writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32602, Message: "invalid input schema"})
				return
			}
			if err := parsed.Validate(s.store.WorkspaceID()); err != nil {
				writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32602, Message: err.Error()})
				return
			}
			runInput = &parsed
		}
		run, err := s.startWorkflowRun(r.Context(), wfID, "mcp-start", idemKey, runInput)
		if err != nil {
			writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32000, Message: err.Error()})
			return
		}
		payload, _ := json.Marshal(map[string]any{
			"runId": run.ID, "workflowId": run.WorkflowID, "status": run.Status,
			"handle": "/api/v1/executions/" + run.ID + "/status",
		})
		writeRPC(w, http.StatusOK, req.ID, map[string]any{
			"content": []map[string]any{{"type": "text", "text": string(payload)}},
		}, nil)

	default:
		writeRPC(w, http.StatusOK, req.ID, nil, &jsonRPCError{Code: -32601, Message: "unsupported MCP method: " + req.Method})
	}
}

func (s *Server) canInvokeWorkflow(r *http.Request, wfID string) bool {
	if s.apiKey == "" {
		return true
	}
	if allowedWf := triggerWorkflow(r); allowedWf != "" {
		return allowedWf == wfID
	}
	member, ok := r.Context().Value(memberKey{}).(store.Member)
	return ok && (member.Role == "owner" || member.Role == "operator")
}

func (s *Server) startWorkflowRun(ctx context.Context, wfID, op, idemKey string, runInput *core.RunInput) (store.RunRecord, error) {
	runID := ""
	if idemKey != "" {
		runID = deterministicRunID(op, wfID, idemKey)
		if existing, err := s.store.GetRunSummary(ctx, runID); err == nil {
			return existing, nil
		}
	}
	reservation, err := s.executor.ReserveExecution(s.ctx, wfID)
	if err != nil {
		if runID != "" {
			if existing, gErr := s.store.GetRunSummary(ctx, runID); gErr == nil {
				return existing, nil
			}
		}
		return store.RunRecord{}, err
	}
	launch := false
	defer func() {
		if !launch {
			reservation.Release()
		}
	}()
	record, err := s.store.GetWorkflow(ctx, wfID)
	if err != nil {
		return store.RunRecord{}, err
	}
	tasks, err := s.store.GetWorkflowTasks(ctx, wfID)
	if err != nil {
		return store.RunRecord{}, err
	}
	workflow := store.RecordToWorkflow(record, tasks)
	workflow.ResetForRun(false)
	if err := validateExecutableWorkflow(workflow); err != nil {
		return store.RunRecord{}, err
	}
	prepCtx := executor.WithRunInput(ctx, runInput)
	run, err := reservation.PrepareRun(prepCtx, runID, workflow)
	if err != nil {
		if runID != "" && errors.Is(err, store.ErrConflict) {
			if existing, gErr := s.store.GetRunSummary(ctx, runID); gErr == nil {
				return existing, nil
			}
		}
		return store.RunRecord{}, err
	}
	launch = true
	go func() {
		defer reservation.Release()
		_ = reservation.Execute(workflow)
	}()
	return run, nil
}

