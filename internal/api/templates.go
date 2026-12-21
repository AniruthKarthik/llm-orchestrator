package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func (s *Server) handleTemplates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		heads, err := s.store.ListTemplateHeads(ctx)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		versions, err := s.store.ListTemplateVersions(ctx, "")
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"heads":    heads,
			"versions": versions,
		})
	case http.MethodPost:
		var spec core.WorkflowTemplateSpec
		if !decodeRequest(w, r, &spec) {
			return
		}
		actor := executor.ActorFrom(ctx)
		if actor == "" {
			actor = "anonymous"
		}
		created, err := s.store.SaveTemplateVersion(ctx, spec, actor)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, created)
	}
}

func (s *Server) handleTemplateVersions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	verStr := r.PathValue("version")
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if verStr != "" {
			version, err := strconv.Atoi(verStr)
			if err != nil || version < 0 {
				writeError(w, http.StatusBadRequest, "invalid template version")
				return
			}
			v, err := s.store.GetTemplateVersion(ctx, id, version)
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, v)
			return
		}
		versions, err := s.store.ListTemplateVersions(ctx, id)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		var head *store.TemplateHead
		if h, hErr := s.store.GetTemplateHead(ctx, id); hErr == nil {
			head = &h
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":       id,
			"head":     head,
			"versions": versions,
		})
	case http.MethodPost:
		version, err := strconv.Atoi(verStr)
		if err != nil || version < 1 {
			writeError(w, http.StatusBadRequest, "invalid template version")
			return
		}
		published, err := s.store.PublishTemplateVersion(ctx, id, version)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, published)
	}
}

func (s *Server) handleTemplateRollback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	var body struct {
		TargetVersion int `json:"targetVersion"`
	}
	if !decodeRequest(w, r, &body) {
		return
	}
	head, err := s.store.RollbackTemplate(r.Context(), id, body.TargetVersion)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, head)
}

func (s *Server) handleTemplateExport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	version, err := strconv.Atoi(r.PathValue("version"))
	if err != nil || version < 0 {
		writeError(w, http.StatusBadRequest, "invalid template version")
		return
	}
	tv, err := s.store.GetTemplateVersion(r.Context(), id, version)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if tv.Status != store.VersionPublished {
		writeError(w, http.StatusBadRequest, "only published template versions can be exported")
		return
	}
	bundle := core.TemplateBundle{
		Format:   core.TemplateBundleFormat,
		ID:       tv.ID,
		Version:  tv.Version,
		Status:   tv.Status,
		Checksum: tv.Checksum,
		Spec:     tv.Spec,
	}
	writeJSON(w, http.StatusOK, bundle)
}

func (s *Server) handleTemplateImport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var bundle core.TemplateBundle
	if !decodeRequest(w, r, &bundle) {
		return
	}
	actor := executor.ActorFrom(r.Context())
	if actor == "" {
		actor = "anonymous"
	}
	imported, err := s.store.ImportTemplateBundle(r.Context(), bundle, actor)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, imported)
}

func (s *Server) handleTemplatePackage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	var req struct {
		ID                  string                               `json:"id"`
		Name                string                               `json:"name"`
		Description         string                               `json:"description"`
		WorkflowID          string                               `json:"workflowId"`
		InputSchema         core.FieldSchema                     `json:"inputSchema"`
		OutputSchema        core.FieldSchema                     `json:"outputSchema"`
		RequiredConnections []core.TemplateConnectionRequirement `json:"requiredConnections"`
		TaskConnections     map[string]string                    `json:"taskConnections"`
		Publish             bool                                 `json:"publish"`
	}
	if !decodeRequest(w, r, &req) {
		return
	}
	wfRec, err := s.store.GetWorkflow(ctx, strings.TrimSpace(req.WorkflowID))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	tasks, err := s.store.GetWorkflowTasks(ctx, wfRec.ID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}

	specTasks := make([]core.TemplateTaskDef, 0, len(tasks))
	referencedAgents := make(map[string]bool)
	for _, t := range tasks {
		cleanInput := core.DeepCopyMap(t.Input)
		connAlias := ""
		if req.TaskConnections != nil {
			connAlias = strings.TrimSpace(req.TaskConnections[t.ID])
		}
		if connAlias != "" && cleanInput != nil {
			// Replace author's concrete connector binding with portable alias.
			delete(cleanInput, "connectorId")
			delete(cleanInput, "connector_id")
		}
		sysPrompt, _ := cleanInput["system_prompt"].(string)
		delete(cleanInput, "system_prompt")
		var cleanOpts *core.ExecutionOptions
		if t.Options != nil {
			cleanOpts = t.Options.Clone()
			if connAlias != "" {
				cleanOpts.Credential = ""
			}
		}
		agentID := t.AgentID
		if strings.HasPrefix(agentID, "generated-") {
			agentID = ""
		}
		if agentID != "" {
			referencedAgents[agentID] = true
		}
		maxRetries := 0
		if t.RetryPolicy != nil {
			maxRetries = t.RetryPolicy.MaxRetries
		}
		specTasks = append(specTasks, core.TemplateTaskDef{
			ID:               t.ID,
			Name:             t.Name,
			Description:      t.Description,
			Input:            cleanInput,
			Dependencies:     append([]string(nil), t.Dependencies...),
			Provider:         t.Provider,
			Model:            t.Model,
			AgentID:          agentID,
			ConnectionAlias:  connAlias,
			SystemPrompt:     sysPrompt,
			OutputSchema:     t.OutputSchema,
			FailurePolicy:    t.FailurePolicy,
			RequiresApproval: t.RequiresApproval,
			MaxRetries:       maxRetries,
			TimeoutMs:        t.Timeout.Milliseconds(),
			Options:          cleanOpts,
		})
	}

	var bundledAgents []core.AgentSpec
	bundledSkillsMap := make(map[string]core.SkillSpec)
	for agentID := range referencedAgents {
		rec, aErr := s.store.GetAgent(ctx, agentID)
		if aErr != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("referenced agent %q not found", agentID))
			return
		}
		var refs []core.SkillRef
		if rawRefs, ok := rec.Config["skillRefs"]; ok && rawRefs != nil {
			if raw, mErr := json.Marshal(rawRefs); mErr == nil {
				_ = json.Unmarshal(raw, &refs)
			}
		}
		for i, ref := range refs {
			sv, sErr := s.store.GetSkillVersion(ctx, ref.ID, ref.Version)
			if sErr == nil {
				bundledSkillsMap[sv.ID] = sv.Spec
				// Reset pinned version so target workspace binds cleanly to its imported skill.
				refs[i].Version = 0
			}
		}
		caps := rec.Tools
		if len(caps) == 0 {
			if rawCaps, ok := rec.Config["capabilities"]; ok {
				if raw, mErr := json.Marshal(rawCaps); mErr == nil {
					_ = json.Unmarshal(raw, &caps)
				}
			}
		}
		credScope, _ := rec.Config["credentialScope"].(string)
		role := rec.Role
		if role == "" {
			role = "EXECUTOR"
		}
		bundledAgents = append(bundledAgents, core.AgentSpec{
			ID:              rec.ID,
			Name:            rec.Name,
			Description:     rec.Description,
			Role:            role,
			Provider:        rec.Provider,
			Model:           rec.Model,
			SystemPrompt:    rec.SystemPrompt,
			Capabilities:    caps,
			CredentialScope: credScope,
			SkillRefs:       refs,
		})
	}
	bundledSkills := make([]core.SkillSpec, 0, len(bundledSkillsMap))
	for _, sk := range bundledSkillsMap {
		bundledSkills = append(bundledSkills, sk)
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = wfRec.Name
	}
	desc := req.Description
	if desc == "" {
		desc = wfRec.Description
	}
	spec := core.WorkflowTemplateSpec{
		ID:                  strings.TrimSpace(req.ID),
		Name:                name,
		Description:         desc,
		InputSchema:         req.InputSchema,
		OutputSchema:        req.OutputSchema,
		RequiredConnections: req.RequiredConnections,
		Workflow: core.TemplateWorkflowDef{
			Name:          wfRec.Name,
			Description:   wfRec.Description,
			FailurePolicy: wfRec.FailurePolicy,
			TimeoutMs:     wfRec.Timeout.Milliseconds(),
			Tasks:         specTasks,
		},
		Agents: bundledAgents,
		Skills: bundledSkills,
	}

	actor := executor.ActorFrom(ctx)
	if actor == "" {
		actor = "anonymous"
	}
	saved, err := s.store.SaveTemplateVersion(ctx, spec, actor)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if req.Publish {
		saved, err = s.store.PublishTemplateVersion(ctx, saved.ID, saved.Version)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusCreated, saved)
}

func (s *Server) validateTemplateConnections(ctx context.Context, role, callerID string, reqs []core.TemplateConnectionRequirement, bindings map[string]string) error {
	for _, req := range reqs {
		connID := strings.TrimSpace(bindings[req.Alias])
		if connID == "" {
			return fmt.Errorf("missing connection binding for required alias %q (provider %s, scopes %s)", req.Alias, req.Provider, strings.Join(req.Scopes, ","))
		}
		grant, err := s.store.GetConnectorGrant(ctx, connID)
		if err != nil {
			return fmt.Errorf("bound connector %q for alias %q not found in this workspace", connID, req.Alias)
		}
		if !canAccessConnector(role, callerID, grant) {
			return fmt.Errorf("caller is not authorized to use delegated connector %q", connID)
		}
		if grant.Provider != req.Provider {
			return fmt.Errorf("connector %q provider %q does not match required provider %q", connID, grant.Provider, req.Provider)
		}
		if req.GrantType != "" && grant.GrantType != req.GrantType {
			return fmt.Errorf("connector %q grantType %q does not match required grantType %q", connID, grant.GrantType, req.GrantType)
		}
		health := s.connectorHealth(ctx, grant)
		if health.ComputedStatus == store.ConnectorRevoked || health.ComputedStatus == store.ConnectorExpired {
			return fmt.Errorf("connector %q is %s; reconnect or refresh before instantiating", connID, health.ComputedStatus)
		}
		missing := store.MissingScopes(req.Scopes, grant.GrantedScopes)
		if len(missing) > 0 {
			return fmt.Errorf("connector %q is missing required scopes for alias %q: %s", connID, req.Alias, strings.Join(missing, ", "))
		}
	}
	return nil
}

func (s *Server) materializeTemplateCatalog(ctx context.Context, spec core.WorkflowTemplateSpec, actor string) error {
	for _, sk := range spec.Skills {
		existing, err := s.store.GetSkillVersion(ctx, sk.ID, 0)
		if err == nil {
			a, _ := json.Marshal(existing.Spec)
			b, _ := json.Marshal(sk)
			if string(a) == string(b) {
				continue
			}
		}
		sv, err := s.store.SaveSkillVersion(ctx, sk, actor)
		if err != nil {
			return err
		}
		if _, err := s.store.PublishSkillVersion(ctx, sv.ID, sv.Version); err != nil {
			return err
		}
	}
	for _, ag := range spec.Agents {
		existing, err := s.store.GetAgentVersion(ctx, ag.ID, 0)
		if err == nil {
			a, _ := json.Marshal(existing.Spec)
			b, _ := json.Marshal(ag)
			if string(a) == string(b) {
				continue
			}
		}
		av, err := s.store.SaveAgentVersion(ctx, ag, actor)
		if err != nil {
			return err
		}
		if _, err := s.store.PublishAgentVersion(ctx, av.ID, av.Version); err != nil {
			return err
		}
	}
	return nil
}

func templateSpecToWorkflowRequest(workflowID, overrideName string, spec core.WorkflowTemplateSpec, bindings map[string]string) CreateWorkflowRequest {
	name := strings.TrimSpace(overrideName)
	if name == "" {
		name = spec.Workflow.Name
	}
	tasks := make([]TaskRequest, 0, len(spec.Workflow.Tasks))
	for _, tk := range spec.Workflow.Tasks {
		input := core.DeepCopyMap(tk.Input)
		if input == nil {
			input = map[string]any{}
		}
		if tk.ConnectionAlias != "" && bindings[tk.ConnectionAlias] != "" {
			input["connectorId"] = strings.TrimSpace(bindings[tk.ConnectionAlias])
		}
		var sysPrompt *string
		if tk.SystemPrompt != "" {
			sp := tk.SystemPrompt
			sysPrompt = &sp
		}
		tasks = append(tasks, TaskRequest{
			ID:               tk.ID,
			Name:             tk.Name,
			Description:      tk.Description,
			Input:            input,
			Dependencies:     append([]string(nil), tk.Dependencies...),
			Provider:         tk.Provider,
			Model:            tk.Model,
			AgentID:          tk.AgentID,
			SystemPrompt:     sysPrompt,
			OutputSchema:     tk.OutputSchema,
			FailurePolicy:    tk.FailurePolicy,
			RequiresApproval: tk.RequiresApproval,
			MaxRetries:       tk.MaxRetries,
			TimeoutMs:        tk.TimeoutMs,
			Options:          tk.Options.Clone(),
		})
	}
	return CreateWorkflowRequest{
		ID:            workflowID,
		Name:          name,
		Description:   spec.Workflow.Description,
		FailurePolicy: spec.Workflow.FailurePolicy,
		TimeoutMs:     spec.Workflow.TimeoutMs,
		Tasks:         tasks,
	}
}

func (s *Server) handleTemplateInstantiate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	templateID := r.PathValue("id")
	role, callerID := s.callerRoleAndID(r)
	var req struct {
		Version            int               `json:"version"`
		WorkflowID         string            `json:"workflowId"`
		WorkflowName       string            `json:"workflowName"`
		ConnectionBindings map[string]string `json:"connectionBindings"`
		Pinned             *bool             `json:"pinned"`
	}
	if !decodeRequest(w, r, &req) {
		return
	}
	tv, err := s.store.GetTemplateVersion(ctx, templateID, req.Version)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if tv.Status != store.VersionPublished {
		writeError(w, http.StatusBadRequest, "only published template versions can be instantiated")
		return
	}
	if err := s.validateTemplateConnections(ctx, role, callerID, tv.Spec.RequiredConnections, req.ConnectionBindings); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	actor := executor.ActorFrom(ctx)
	if actor == "" {
		actor = "anonymous"
	}
	if err := s.materializeTemplateCatalog(ctx, tv.Spec, actor); err != nil {
		s.writeStoreError(w, err)
		return
	}
	wfID := strings.TrimSpace(req.WorkflowID)
	if wfID == "" {
		wfID = "wf-" + core.NewID()
	}
	wfReq := templateSpecToWorkflowRequest(wfID, req.WorkflowName, tv.Spec, req.ConnectionBindings)
	def, err := makeDefinition(wfID, wfReq)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.store.SaveDefinition(ctx, def, false); err != nil {
		s.writeStoreError(w, err)
		return
	}
	pinned := true
	if req.Pinned != nil {
		pinned = *req.Pinned
	}
	inst, err := s.store.SaveTemplateInstance(ctx, store.TemplateInstance{
		ID:                 "ti-" + core.NewID(),
		TemplateID:         tv.ID,
		TemplateVersion:    tv.Version,
		WorkflowID:         def.Workflow.ID,
		Pinned:             pinned,
		ConnectionBindings: req.ConnectionBindings,
		CreatedBy:          actor,
	})
	if err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.store.DeleteWorkflow(cleanupCtx, def.Workflow.ID)
		cancel()
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"instance": inst,
		"workflow": def.Workflow,
	})
}

func (s *Server) handleTemplateInstances(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	list, err := s.store.ListTemplateInstances(r.Context(), r.URL.Query().Get("templateId"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleTemplateInstanceUpgrade(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	instID := r.PathValue("id")
	role, callerID := s.callerRoleAndID(r)
	var req struct {
		TargetVersion      int               `json:"targetVersion"`
		ConnectionBindings map[string]string `json:"connectionBindings"`
		Force              bool              `json:"force"`
		Pinned             *bool             `json:"pinned"`
	}
	if !decodeRequest(w, r, &req) {
		return
	}
	inst, err := s.store.GetTemplateInstance(ctx, instID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if inst.Pinned && !req.Force {
		writeError(w, http.StatusConflict, fmt.Sprintf("instance %q is pinned to version %d; unpin or set force=true to upgrade", inst.ID, inst.TemplateVersion))
		return
	}
	tv, err := s.store.GetTemplateVersion(ctx, inst.TemplateID, req.TargetVersion)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if tv.Status != store.VersionPublished {
		writeError(w, http.StatusBadRequest, "only published template versions can be upgraded to")
		return
	}
	mergedBindings := make(map[string]string, len(inst.ConnectionBindings)+len(req.ConnectionBindings))
	for k, v := range inst.ConnectionBindings {
		mergedBindings[k] = v
	}
	for k, v := range req.ConnectionBindings {
		mergedBindings[k] = v
	}
	if err := s.validateTemplateConnections(ctx, role, callerID, tv.Spec.RequiredConnections, mergedBindings); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	actor := executor.ActorFrom(ctx)
	if actor == "" {
		actor = "anonymous"
	}
	if err := s.materializeTemplateCatalog(ctx, tv.Spec, actor); err != nil {
		s.writeStoreError(w, err)
		return
	}
	reservation, resErr := s.executor.Reserve(ctx, inst.WorkflowID)
	if resErr != nil {
		s.writeStoreError(w, resErr)
		return
	}
	defer reservation.Release()
	existingWF, wfErr := s.store.GetWorkflow(ctx, inst.WorkflowID)
	if wfErr != nil && !errors.Is(wfErr, store.ErrNotFound) {
		s.writeStoreError(w, wfErr)
		return
	}
	wfReq := templateSpecToWorkflowRequest(inst.WorkflowID, existingWF.Name, tv.Spec, mergedBindings)
	def, err := makeDefinition(inst.WorkflowID, wfReq)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if wfErr == nil {
		def.Workflow.CreatedAt = existingWF.CreatedAt
	}
	if err := s.store.SaveDefinition(ctx, def, !errors.Is(wfErr, store.ErrNotFound)); err != nil {
		s.writeStoreError(w, err)
		return
	}
	inst.TemplateVersion = tv.Version
	inst.ConnectionBindings = mergedBindings
	if req.Pinned != nil {
		inst.Pinned = *req.Pinned
	}
	updated, err := s.store.SaveTemplateInstance(ctx, inst)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"instance": updated,
		"workflow": def.Workflow,
	})
}

func (s *Server) handleTemplateInstancePin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	instID := r.PathValue("id")
	var req struct {
		Pinned bool `json:"pinned"`
	}
	if !decodeRequest(w, r, &req) {
		return
	}
	inst, err := s.store.GetTemplateInstance(ctx, instID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	inst.Pinned = req.Pinned
	updated, err := s.store.SaveTemplateInstance(ctx, inst)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}
