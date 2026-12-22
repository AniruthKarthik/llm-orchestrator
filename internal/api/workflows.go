package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/dag"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type TaskRequest struct {
	Options          *core.ExecutionOptions `json:"options,omitempty"`
	ID               string                 `json:"id"`
	Name             string                 `json:"name"`
	Description      string                 `json:"description"`
	Input            map[string]any         `json:"input"`
	Dependencies     []string               `json:"dependencies"`
	Provider         string                 `json:"provider"`
	Model            string                 `json:"model"`
	AgentID          string                 `json:"agentId,omitempty"`
	SystemPrompt     *string                `json:"systemPrompt"`
	OutputSchema     map[string]string      `json:"outputSchema"`
	FailurePolicy    core.FailurePolicy     `json:"failurePolicy"`
	RequiresApproval bool                   `json:"requiresApproval"`
	MaxRetries       int                    `json:"maxRetries"`
	TimeoutMs        int64                  `json:"timeoutMs"`
}

type CreateWorkflowRequest struct {
	ID            string             `json:"id"`
	Name          string             `json:"name"`
	Description   string             `json:"description"`
	FailurePolicy core.FailurePolicy `json:"failurePolicy"`
	TimeoutMs     int64              `json:"timeoutMs"`
	Tasks         []TaskRequest      `json:"tasks"`
}

func decodeRequest(w http.ResponseWriter, r *http.Request, value any) bool {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	err := decoder.Decode(value)
	if err == nil {
		if err = decoder.Decode(new(any)); err == io.EOF {
			return true
		}
		if err == nil {
			err = errors.New("expected one JSON value")
		}
	}
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
	} else if strings.HasPrefix(r.URL.Path, "/api/v1/credentials/") || r.URL.Path == "/api/v1/session" || r.URL.Path == "/api/v1/members" {
		writeError(w, 400, "invalid request body")
	} else {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
	}
	return false
}

func makeDefinition(id string, req CreateWorkflowRequest) (store.Definition, error) {
	if id == "" {
		id = "wf-" + core.NewID()
	}
	if len(req.Tasks) > dag.MaxTasks || req.TimeoutMs < 0 || req.TimeoutMs > dag.MaxTimeout.Milliseconds() {
		return store.Definition{}, errors.New("workflow exceeds task or timeout limits")
	}
	workflow := core.NewWorkflow(id, strings.TrimSpace(req.Name), req.Description)
	if req.FailurePolicy != "" {
		workflow.WithFailurePolicy(req.FailurePolicy)
	}
	workflow.Timeout = time.Duration(req.TimeoutMs) * time.Millisecond
	var def store.Definition
	for _, tr := range req.Tasks {
		if tr.ID == "" {
			tr.ID = "task-" + core.NewID()
		}
		if tr.TimeoutMs < 0 || tr.TimeoutMs > dag.MaxTimeout.Milliseconds() ||
			tr.MaxRetries < 0 || tr.MaxRetries > dag.MaxRetries {
			return def, fmt.Errorf("task %s exceeds retry or timeout limits", tr.ID)
		}
		task := core.NewTask(tr.ID, id, strings.TrimSpace(tr.Name), tr.Description, tr.Input, tr.Dependencies)
		prompt, _ := task.Input["system_prompt"].(string)
		if tr.SystemPrompt != nil {
			prompt = *tr.SystemPrompt
			task.SetInput("system_prompt", prompt)
		}
		task.Provider, task.Model = strings.TrimSpace(tr.Provider), strings.TrimSpace(tr.Model)
		task.Timeout = time.Duration(tr.TimeoutMs) * time.Millisecond
		task.Options = tr.Options.Clone()
		task.WithOutputSchema(tr.OutputSchema).WithFailurePolicy(tr.FailurePolicy).WithApproval(tr.RequiresApproval)
		if tr.MaxRetries > 0 {
			task.WithRetryPolicy(core.RetryPolicy{MaxRetries: tr.MaxRetries, Strategy: core.RetryStrategyImmediate})
		}
		explicitAgentID := strings.TrimSpace(tr.AgentID)
		if explicitAgentID != "" && !strings.HasPrefix(explicitAgentID, "generated-") {
			task.WithAgentID(explicitAgentID)
		} else if task.Provider != "" && task.Model != "" {
			agent := &agents.Agent{
				ID:   fmt.Sprintf("generated-%x", sha256.Sum256([]byte(id+"\x00"+task.ID))),
				Name: task.Name, Provider: task.Provider, Model: task.Model,
				Role: agents.RoleExecutor, SystemPrompt: prompt,
			}
			task.WithAgentID(agent.ID)
			def.Agents = append(def.Agents, store.AgentToRecord(agent))
		} else if explicitAgentID != "" {
			task.WithAgentID(explicitAgentID)
		}
		if err := workflow.AddTask(task); err != nil {
			return def, fmt.Errorf("task %s: %w", task.ID, err)
		}
		def.Tasks = append(def.Tasks, store.TaskToRecord(id, task))
	}
	if err := dag.ValidateDefinition(workflow); err != nil {
		return def, err
	}
	def.Workflow = store.WorkflowToRecord(workflow)
	def.Workflow.TaskCount = len(def.Tasks)
	return def, nil
}

func (s *Server) writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrKnowledgeAccess):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, store.ErrUnavailable), errors.Is(err, context.DeadlineExceeded):
		slog.Warn("storage request failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, "storage unavailable")
	case errors.Is(err, executor.ErrShuttingDown), errors.Is(err, executor.ErrAtCapacity):
		writeError(w, http.StatusServiceUnavailable, err.Error())
	default:
		slog.Error("workflow operation failed", "error", err)
		writeError(w, http.StatusInternalServerError, "workflow operation failed")
	}
}

func (s *Server) handleCreateWorkflow(w http.ResponseWriter, r *http.Request) {
	var req CreateWorkflowRequest
	if !decodeRequest(w, r, &req) {
		return
	}
	def, err := makeDefinition(req.ID, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.store.SaveDefinition(r.Context(), def, false); err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, def.Workflow)
}

func (s *Server) handleUpdateWorkflow(w http.ResponseWriter, r *http.Request) {
	var req CreateWorkflowRequest
	if !decodeRequest(w, r, &req) {
		return
	}
	id := r.PathValue("id")
	if req.ID != "" && req.ID != id {
		writeError(w, http.StatusBadRequest, "workflow ID does not match route")
		return
	}
	def, err := makeDefinition(id, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	reservation, err := s.executor.Reserve(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	defer reservation.Release()
	existing, err := s.store.GetWorkflow(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	def.Workflow.CreatedAt = existing.CreatedAt
	if err := s.store.SaveDefinition(r.Context(), def, true); err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, def.Workflow)
}

func (s *Server) handleDeleteWorkflow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	reservation, err := s.executor.Reserve(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	defer reservation.Release()
	if err := s.store.DeleteWorkflow(r.Context(), id); err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) handleExecuteWorkflow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	operation := "start"
	if allowed := triggerWorkflow(r); allowed != "" {
		if id != allowed {
			writeError(w, http.StatusForbidden, "workflow trigger credential does not allow this workflow")
			return
		}
		if r.Header.Get("Idempotency-Key") == "" {
			writeError(w, http.StatusBadRequest, "Idempotency-Key is required for workflow triggers")
			return
		}
		operation = "trigger-start"
	}
	runID, ok := executionRequestID(w, r, operation, id)
	if !ok || s.replayExecution(w, r, runID) {
		return
	}
	var runInput *core.RunInput
	if r.Body != nil {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			var limit *http.MaxBytesError
			if errors.As(err, &limit) {
				writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			} else {
				writeError(w, http.StatusBadRequest, "failed to read request body")
			}
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			var body struct {
				Input *core.RunInput `json:"input"`
			}
			dec := json.NewDecoder(strings.NewReader(string(raw)))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&body); err != nil {
				writeError(w, http.StatusBadRequest, "invalid execution input body")
				return
			}
			if body.Input != nil {
				if err := body.Input.Validate(s.store.WorkspaceID()); err != nil {
					writeError(w, http.StatusBadRequest, err.Error())
					return
				}
				runInput = body.Input
			}
		}
	}
	reservation, err := s.executor.ReserveExecution(s.ctx, id)
	if err != nil {
		if !s.replayExecution(w, r, runID) {
			s.writeStoreError(w, err)
		}
		return
	}
	launch := false
	defer func() {
		if !launch {
			reservation.Release()
		}
	}()
	record, err := s.store.GetWorkflow(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	tasks, err := s.store.GetWorkflowTasks(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	workflow := store.RecordToWorkflow(record, tasks)
	workflow.ResetForRun(false)
	if err := validateExecutableWorkflow(workflow); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	run, err := reservation.PrepareRun(executor.WithRunInput(r.Context(), runInput), runID, workflow)
	if err != nil {
		if !s.replayExecution(w, r, runID) {
			s.writeStoreError(w, err)
		}
		return
	}
	launch = true
	s.launchExecution(w, r, reservation, workflow, run)
}

func validateExecutableWorkflow(workflow *core.Workflow) error {
	if len(workflow.Tasks) == 0 {
		return errors.New("workflow has no tasks to execute")
	}
	if err := dag.ValidateDefinition(workflow); err != nil {
		return err
	}
	for _, task := range workflow.Tasks {
		if (task.Provider == "") != (task.Model == "") {
			return fmt.Errorf("task %s must configure both provider and model", task.ID)
		}
		if task.Provider != "" && (task.Options == nil || task.Options.Credential == "") {
			if _, err := providers.Get(task.Provider); err != nil {
				return fmt.Errorf("task %s: %w", task.ID, err)
			}
		}
	}
	return nil
}

func (s *Server) handleListApprovals(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	if status == "" {
		status = store.ApprovalPending
	}
	switch status {
	case "ALL", store.ApprovalPending, store.ApprovalApproved, store.ApprovalRejected, store.ApprovalExpired, store.ApprovalInvalidated:
	default:
		writeError(w, http.StatusBadRequest, "invalid approval status filter")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	records, err := s.store.ListApprovals(r.Context(), status, limit)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if status == store.ApprovalPending || status == "ALL" {
		seen := make(map[string]bool, len(records))
		for _, rec := range records {
			seen[rec.ID] = true
		}
		for _, live := range s.executor.PendingApprovals() {
			if !seen[live.ID] {
				records = append(records, live)
			}
		}
	}
	writeJSON(w, http.StatusOK, records)
}

func (s *Server) handleApproveTask(w http.ResponseWriter, r *http.Request) {
	s.handleApprovalDecision(w, r, true)
}

func (s *Server) handleRejectTask(w http.ResponseWriter, r *http.Request) {
	s.handleApprovalDecision(w, r, false)
}

func (s *Server) handleApprovalDecision(w http.ResponseWriter, r *http.Request, approved bool) {
	var body struct {
		ApprovalID  string `json:"approvalId"`
		ParamDigest string `json:"paramDigest"`
		Reason      string `json:"reason"`
	}
	if !decodeRequest(w, r, &body) {
		return
	}
	if body.ApprovalID == "" {
		writeError(w, http.StatusBadRequest, "approvalId is required")
		return
	}
	if err := s.executor.DecideApprovalWithOptions(r.Context(), r.PathValue("id"), r.PathValue("taskID"), body.ApprovalID, approved, body.ParamDigest, body.Reason); err != nil {
		s.writeStoreError(w, err)
		return
	}
	status := "approved"
	if !approved {
		status = "rejected"
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": status})
}

func (s *Server) handleListWorkflows(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("limit") || r.URL.Query().Has("after") || r.URL.Query().Has("status") {
		s.handleWorkflowPage(w, r)
		return
	}
	records, err := s.store.ListWorkflows(r.Context())
	if err != nil {
		slog.Error("listWorkflows", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if records == nil {
		records = []store.WorkflowRecord{}
	}
	writeJSON(w, http.StatusOK, records)
}

func (s *Server) handleGetWorkflow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	record, err := s.store.GetWorkflow(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}

	tasks, err := s.store.GetWorkflowTasks(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}

	// Build a response map with camelCase fields and tasks map keyed by ID
	tasksMap := make(map[string]store.TaskRecord, len(tasks))
	for _, t := range tasks {
		delete(t.Input, "dep_outputs")
		tasksMap[t.ID] = t
	}
	record.TaskCount = len(tasks)

	type WorkflowResponse struct {
		store.WorkflowRecord
		Tasks map[string]store.TaskRecord `json:"tasks"`
	}
	writeJSON(w, http.StatusOK, WorkflowResponse{
		WorkflowRecord: record,
		Tasks:          tasksMap,
	})
}

type executionPlanNode struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Status           string `json:"status"`
	Attempt          int    `json:"attempt"`
	MaxRetries       int    `json:"maxRetries"`
	Provider         string `json:"provider,omitempty"`
	Model            string `json:"model,omitempty"`
	RequiresApproval bool   `json:"requiresApproval,omitempty"`
}

type executionPlanEdge struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Target string `json:"target"`
}

type executionPlanResponse struct {
	WorkflowID string               `json:"workflowId"`
	Stages     []dag.ExecutionStage `json:"stages"`
	Nodes      []executionPlanNode  `json:"nodes"`
	Edges      []executionPlanEdge  `json:"edges"`
}

func (s *Server) handleValidateWorkflow(w http.ResponseWriter, r *http.Request) {
	var req CreateWorkflowRequest
	if !decodeRequest(w, r, &req) {
		return
	}
	def, err := makeDefinition(req.ID, req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"valid": false, "error": err.Error()})
		return
	}
	workflow := store.RecordToWorkflow(def.Workflow, def.Tasks)
	if err := validateExecutableWorkflow(workflow); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"valid": false, "error": err.Error()})
		return
	}
	for _, task := range def.Tasks {
		if task.AgentID != "" && !strings.HasPrefix(task.AgentID, "generated-") {
			if _, err := s.store.GetAgent(r.Context(), task.AgentID); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"valid": false,
					"error": fmt.Sprintf("task %s references unknown agent %q", task.ID, task.AgentID),
				})
				return
			}
		}
	}
	plan, err := dag.NewTopologicalPlanner().BuildExecutionPlan(workflow)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"valid": false, "error": "invalid workflow DAG: " + err.Error()})
		return
	}
	nodes, edges := buildPlanGraph(def.Tasks)
	writeJSON(w, http.StatusOK, map[string]any{
		"valid":      true,
		"workflowId": def.Workflow.ID,
		"stages":     plan.Stages,
		"nodes":      nodes,
		"edges":      edges,
	})
}

func buildPlanGraph(tasks []store.TaskRecord) ([]executionPlanNode, []executionPlanEdge) {
	sorted := append([]store.TaskRecord(nil), tasks...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	nodes := make([]executionPlanNode, 0, len(sorted))
	edges := make([]executionPlanEdge, 0)
	for _, task := range sorted {
		maxRetries := 0
		if task.RetryPolicy != nil {
			maxRetries = task.RetryPolicy.MaxRetries
		}
		nodes = append(nodes, executionPlanNode{
			ID:               task.ID,
			Name:             task.Name,
			Status:           task.Status,
			Attempt:          task.Attempt,
			MaxRetries:       maxRetries,
			Provider:         task.Provider,
			Model:            task.Model,
			RequiresApproval: task.RequiresApproval,
		})
		for _, depID := range task.Dependencies {
			edges = append(edges, executionPlanEdge{
				ID:     fmt.Sprintf("e-%s-%s", depID, task.ID),
				Source: depID,
				Target: task.ID,
			})
		}
	}
	sort.Slice(edges, func(i, j int) bool { return edges[i].ID < edges[j].ID })
	return nodes, edges
}

func (s *Server) handleGetWorkflowPlan(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	record, err := s.store.GetWorkflow(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}

	tasks, err := s.store.GetWorkflowTasks(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}

	workflow := store.RecordToWorkflow(record, tasks)
	plan, err := dag.NewTopologicalPlanner().BuildExecutionPlan(workflow)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid workflow DAG: "+err.Error())
		return
	}

	nodes, edges := buildPlanGraph(tasks)

	writeJSON(w, http.StatusOK, executionPlanResponse{
		WorkflowID: id,
		Stages:     plan.Stages,
		Nodes:      nodes,
		Edges:      edges,
	})
}
