package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const appTokenPrefix = "app_"

var forbiddenAppOutputKeys = map[string]bool{
	"credential":     true,
	"credentialid":   true,
	"connectorid":    true,
	"apikey":         true,
	"api_key":        true,
	"accesstoken":    true,
	"access_token":   true,
	"refreshtoken":   true,
	"refresh_token":  true,
	"clientsecret":   true,
	"client_secret":  true,
	"secret":         true,
	"secretref":      true,
	"authorization":  true,
	"signingsecret":  true,
	"signing_secret": true,
	"webhooksecret":  true,
	"webhook_secret": true,
	"system_prompt":  true,
	"stack":          true,
	"error":          true,
}

var defaultAppOutputKeys = map[string]bool{
	"response": true,
	"output":   true,
	"summary":  true,
	"report":   true,
	"message":  true,
	"text":     true,
}

func appBearerToken(r *http.Request) string {
	if tok := strings.TrimSpace(r.Header.Get("X-App-Token")); tok != "" {
		return tok
	}
	return strings.TrimSpace(headerKey(r))
}

func (s *Server) authenticateApp(w http.ResponseWriter, r *http.Request, slug string) (store.PublishedApp, store.AppRelease, bool) {
	tok := appBearerToken(r)
	if tok == "" {
		writeError(w, http.StatusUnauthorized, "app access token required")
		return store.PublishedApp{}, store.AppRelease{}, false
	}
	app, err := s.store.GetPublishedApp(r.Context(), slug)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "invalid app credentials")
		} else {
			s.writeStoreError(w, err)
		}
		return store.PublishedApp{}, store.AppRelease{}, false
	}
	gotDigest := keyDigest(tok)
	if app.TokenDigest == "" || subtle.ConstantTimeCompare([]byte(gotDigest), []byte(app.TokenDigest)) != 1 {
		writeError(w, http.StatusUnauthorized, "invalid app credentials")
		return store.PublishedApp{}, store.AppRelease{}, false
	}
	if app.Status != store.AppStatusActive {
		writeError(w, http.StatusForbidden, "this app has been revoked")
		return store.PublishedApp{}, store.AppRelease{}, false
	}
	rel, err := s.store.GetAppRelease(r.Context(), slug, app.ActiveVersion)
	if err != nil {
		s.writeStoreError(w, err)
		return store.PublishedApp{}, store.AppRelease{}, false
	}
	return app, rel, true
}

func (s *Server) isAppCredential(r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get("X-App-Token")) != "" {
		return true
	}
	tok := strings.TrimSpace(headerKey(r))
	if tok == "" || !strings.HasPrefix(tok, appTokenPrefix) {
		return false
	}
	_, err := s.store.GetPublishedAppByTokenDigest(r.Context(), keyDigest(tok))
	return err == nil
}

// --- Operator management handlers ---

func (s *Server) handlePublishedApps(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		apps, err := s.store.ListPublishedApps(ctx)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, apps)
	case http.MethodPost:
		var req struct {
			Slug               string           `json:"slug"`
			Title              string           `json:"title"`
			Description        string           `json:"description"`
			Mode               string           `json:"mode"`
			TemplateInstanceID string           `json:"templateInstanceId"`
			AllowedInputs      core.FieldSchema `json:"allowedInputs"`
			AllowedOutputs     []string         `json:"allowedOutputs"`
			AllowArtifacts     *bool            `json:"allowArtifacts"`
			AllowFiles         *bool            `json:"allowFiles"`
			RotateToken        bool             `json:"rotateToken"`
		}
		if !decodeRequest(w, r, &req) {
			return
		}
		inst, err := s.store.GetTemplateInstance(ctx, strings.TrimSpace(req.TemplateInstanceID))
		if err != nil {
			writeError(w, http.StatusBadRequest, "templateInstanceId not found")
			return
		}
		if !inst.Pinned {
			writeError(w, http.StatusBadRequest, "published app must be backed by a pinned template instance")
			return
		}
		tv, err := s.store.GetTemplateVersion(ctx, inst.TemplateID, inst.TemplateVersion)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		allowedInputs := req.AllowedInputs
		if len(allowedInputs) == 0 && len(tv.Spec.InputSchema) > 0 {
			allowedInputs = tv.Spec.InputSchema
		}
		if err := allowedInputs.Validate(); err != nil {
			writeError(w, http.StatusBadRequest, "invalid allowedInputs: "+err.Error())
			return
		}
		// Ensure allowedInputs does not expose fields outside the template's inputSchema (when declared).
		if len(tv.Spec.InputSchema) > 0 {
			for k := range allowedInputs {
				if _, ok := tv.Spec.InputSchema[k]; !ok {
					writeError(w, http.StatusBadRequest, fmt.Sprintf("allowedInput %q is not declared in template inputSchema", k))
					return
				}
			}
		}
		slug := strings.TrimSpace(req.Slug)
		_, existingErr := s.store.GetPublishedApp(ctx, slug)
		rawToken := ""
		digest := ""
		if errors.Is(existingErr, store.ErrNotFound) || req.RotateToken {
			rawToken = appTokenPrefix + rand.Text()
			digest = keyDigest(rawToken)
		}
		allowArt := true
		if req.AllowArtifacts != nil {
			allowArt = *req.AllowArtifacts
		}
		allowFiles := true
		if req.AllowFiles != nil {
			allowFiles = *req.AllowFiles
		}
		actor := executor.ActorFrom(ctx)
		if actor == "" {
			actor = "anonymous"
		}
		cleanOuts := make([]string, 0, len(req.AllowedOutputs))
		for _, o := range req.AllowedOutputs {
			if trimmed := strings.TrimSpace(o); trimmed != "" {
				cleanOuts = append(cleanOuts, trimmed)
			}
		}
		app, rel, err := s.store.PublishAppRelease(ctx,
			store.PublishedApp{
				Slug:        slug,
				Title:       strings.TrimSpace(req.Title),
				Description: strings.TrimSpace(req.Description),
				Mode:        strings.TrimSpace(req.Mode),
				TemplateID:  inst.TemplateID,
				TokenDigest: digest,
				CreatedBy:   actor,
			},
			store.AppRelease{
				Slug:            slug,
				TemplateID:      inst.TemplateID,
				TemplateVersion: inst.TemplateVersion,
				WorkflowID:      inst.WorkflowID,
				AllowedInputs:   allowedInputs,
				AllowedOutputs:  cleanOuts,
				AllowArtifacts:  allowArt,
				AllowFiles:      allowFiles,
				CreatedBy:       actor,
			},
		)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		resp := map[string]any{
			"app":     app,
			"release": rel,
			"url":     "/apps/" + app.Slug,
		}
		if rawToken != "" {
			resp["appToken"] = rawToken
		}
		writeJSON(w, http.StatusCreated, resp)
	}
}

func (s *Server) handlePublishedAppBySlug(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	slug := r.PathValue("slug")
	app, err := s.store.GetPublishedApp(r.Context(), slug)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	releases, err := s.store.ListAppReleases(r.Context(), slug)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"app":      app,
		"releases": releases,
	})
}

func (s *Server) handlePublishedAppRollback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	slug := r.PathValue("slug")
	var body struct {
		TargetVersion int `json:"targetVersion"`
	}
	if !decodeRequest(w, r, &body) {
		return
	}
	updated, err := s.store.RollbackApp(r.Context(), slug, body.TargetVersion)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handlePublishedAppRevoke(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	updated, err := s.store.RevokeApp(r.Context(), r.PathValue("slug"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// --- Scoped end-user app runtime handlers (app credentials only) ---

func (s *Server) handleAppView(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	slug := r.PathValue("slug")
	app, rel, ok := s.authenticateApp(w, r, slug)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"slug":            app.Slug,
		"title":           app.Title,
		"description":     app.Description,
		"mode":            app.Mode,
		"releaseVersion":  rel.ReleaseVersion,
		"templateId":      rel.TemplateID,
		"templateVersion": rel.TemplateVersion,
		"allowedInputs":   rel.AllowedInputs,
		"allowedOutputs":  rel.AllowedOutputs,
		"allowArtifacts":  rel.AllowArtifacts,
		"allowFiles":      rel.AllowFiles,
	})
}

func (s *Server) handleAppRuns(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	slug := r.PathValue("slug")
	app, rel, ok := s.authenticateApp(w, r, slug)
	if !ok {
		return
	}

	switch r.Method {
	case http.MethodGet, http.MethodHead:
		runs, err := s.store.ListAppRuns(ctx, slug, 25)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		summaries := make([]map[string]any, 0, len(runs))
		for _, ar := range runs {
			detail, dErr := s.store.GetRun(ctx, ar.RunID)
			if dErr != nil {
				continue
			}
			summaries = append(summaries, map[string]any{
				"runId":          ar.RunID,
				"releaseVersion": ar.ReleaseVersion,
				"status":         detail.Status,
				"createdAt":      ar.CreatedAt,
				"progress":       appRunProgress(detail.Tasks),
			})
		}
		writeJSON(w, http.StatusOK, summaries)

	case http.MethodPost:
		var body struct {
			Inputs map[string]any `json:"inputs"`
			Goal   string         `json:"goal"`
		}
		if !decodeRequest(w, r, &body) {
			return
		}
		inputs := body.Inputs
		if inputs == nil {
			inputs = map[string]any{}
		}
		if len(rel.AllowedInputs) > 0 {
			if err := rel.AllowedInputs.ValidateValues(inputs, s.store.WorkspaceID()); err != nil {
				writeError(w, http.StatusBadRequest, "invalid app input: "+err.Error())
				return
			}
		} else if len(inputs) > 0 {
			writeError(w, http.StatusBadRequest, "this app accepts no custom input fields")
			return
		}
		goal := strings.TrimSpace(body.Goal)
		if app.Mode != "chat" && goal != "" {
			writeError(w, http.StatusBadRequest, "free-form goal is only supported in chat mode")
			return
		}
		if len(goal) > core.MaxRunGoalBytes {
			writeError(w, http.StatusBadRequest, "goal exceeds maximum size")
			return
		}
		if goal == "" {
			if msg, ok := inputs["message"].(string); ok {
				goal = msg
			} else if prompt, ok := inputs["prompt"].(string); ok {
				goal = prompt
			}
		}
		runInput := &core.RunInput{Goal: goal, Params: inputs}
		tv, err := s.store.GetTemplateVersion(ctx, rel.TemplateID, rel.TemplateVersion)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		if tv.Status != store.VersionPublished {
			writeError(w, http.StatusConflict, "app release template version is not published")
			return
		}
		var bindings map[string]string
		if instances, lErr := s.store.ListTemplateInstances(ctx, rel.TemplateID); lErr == nil {
			for _, inst := range instances {
				if inst.WorkflowID == rel.WorkflowID {
					bindings = inst.ConnectionBindings
					break
				}
			}
		}
		wfReq := templateSpecToWorkflowRequest(rel.WorkflowID, app.Title, tv.Spec, bindings)
		def, err := makeDefinition(rel.WorkflowID, wfReq)
		if err != nil {
			writeError(w, http.StatusBadRequest, "pinned app template definition is invalid")
			return
		}
		wf := store.RecordToWorkflow(def.Workflow, def.Tasks)
		wf.ResetForRun(false)
		if err := validateExecutableWorkflow(wf); err != nil {
			writeError(w, http.StatusBadRequest, "app workflow is not executable")
			return
		}
		curApp, curErr := s.store.GetPublishedApp(ctx, slug)
		if curErr != nil || curApp.Status != store.AppStatusActive || curApp.ActiveVersion != rel.ReleaseVersion {
			writeError(w, http.StatusConflict, "app release changed or was revoked before run admission")
			return
		}
		runID := "app-" + core.NewID()
		reservation, err := s.executor.ReserveExecution(s.ctx, wf.ID)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		runCtx := executor.WithActor(executor.WithRunInput(ctx, runInput), "app:"+app.Slug)
		run, err := reservation.PrepareRun(runCtx, runID, wf)
		if err != nil {
			reservation.Release()
			s.writeStoreError(w, err)
			return
		}
		if err := s.store.RecordAppRun(ctx, store.AppRun{RunID: run.ID, Slug: app.Slug, ReleaseVersion: rel.ReleaseVersion}); err != nil {
			now := time.Now().UTC()
			wfRec := store.WorkflowToRecord(wf)
			wfRec.RunID, wfRec.Status, wfRec.FinishedAt = run.ID, store.RunCanceled, &now
			pCtx, pCancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = s.store.FinishRun(pCtx, wfRec, store.RunCanceled, "app run registration failed")
			pCancel()
			reservation.Release()
			s.writeStoreError(w, err)
			return
		}
		go func() {
			defer reservation.Release()
			_ = reservation.Execute(wf)
		}()
		writeJSON(w, http.StatusAccepted, map[string]any{
			"runId":          run.ID,
			"status":         run.Status,
			"releaseVersion": rel.ReleaseVersion,
		})
	}
}

func appRunProgress(tasks []store.TaskRecord) map[string]int {
	p := map[string]int{"total": len(tasks), "completed": 0, "failed": 0, "running": 0, "waitingApproval": 0}
	for _, t := range tasks {
		switch t.Status {
		case "COMPLETED":
			p["completed"]++
		case "FAILED", "CANCELED":
			p["failed"]++
		case "RUNNING":
			p["running"]++
		case "WAITING_FOR_APPROVAL":
			p["waitingApproval"]++
		}
	}
	return p
}

func filterAppOutputValue(v any, allowList map[string]bool, topLevel bool) (any, bool) {
	switch typed := v.(type) {
	case string:
		return observer.RedactString(typed), true
	case map[string]any:
		out := make(map[string]any)
		for k, val := range typed {
			lower := strings.ToLower(k)
			if forbiddenAppOutputKeys[lower] {
				continue
			}
			if topLevel {
				if len(allowList) > 0 && !allowList[k] {
					continue
				}
				if len(allowList) == 0 && !defaultAppOutputKeys[lower] {
					continue
				}
			}
			if clean, ok := filterAppOutputValue(val, allowList, false); ok {
				out[k] = clean
			}
		}
		if len(out) == 0 {
			return nil, false
		}
		return out, true
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			if clean, ok := filterAppOutputValue(item, allowList, false); ok {
				out = append(out, clean)
			}
		}
		return out, true
	default:
		return v, true
	}
}

func filterArtifactForApp(art store.ArtifactRecord, allowedOutputs []string) (any, bool) {
	allowSet := make(map[string]bool, len(allowedOutputs))
	for _, name := range allowedOutputs {
		allowSet[name] = true
	}
	var parsed any = art.Data
	if s, ok := art.Data.(string); ok {
		var tmp any
		if json.Unmarshal([]byte(s), &tmp) == nil {
			parsed = tmp
		}
	}
	// If artifact name itself is explicitly allowlisted, still redact sensitive nested keys.
	if len(allowSet) > 0 && allowSet[art.Name] {
		return filterAppOutputValue(parsed, nil, false)
	}
	if _, isMap := parsed.(map[string]any); isMap {
		return filterAppOutputValue(parsed, allowSet, true)
	}
	if len(allowSet) > 0 {
		return nil, false
	}
	return filterAppOutputValue(parsed, nil, false)
}

func collectArtifactFileHandles(v any, workspaceID string, out map[string]core.FileHandle) {
	if v == nil {
		return
	}
	if s, isStr := v.(string); isStr {
		trimmed := strings.TrimSpace(s)
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			var decoded any
			if json.Unmarshal([]byte(trimmed), &decoded) == nil {
				v = decoded
			}
		}
	}
	if _, isMap := v.(map[string]any); !isMap {
		if _, isSlice := v.([]any); !isSlice {
			if _, isStr := v.(string); isStr {
				return
			}
			raw, err := json.Marshal(v)
			if err != nil {
				return
			}
			var decoded any
			if json.Unmarshal(raw, &decoded) != nil {
				return
			}
			v = decoded
		}
	}
	switch typed := v.(type) {
	case map[string]any:
		if id, ok := typed["id"].(string); ok && id != "" {
			if ws, ok := typed["workspaceId"].(string); ok && ws == workspaceID {
				var ver int
				switch n := typed["version"].(type) {
				case float64:
					ver = int(n)
				case int:
					ver = n
				}
				if ver >= 1 {
					key := fmt.Sprintf("%s@%d", id, ver)
					out[key] = core.FileHandle{ID: id, Version: ver, WorkspaceID: ws}
				}
			}
		}
		for _, child := range typed {
			collectArtifactFileHandles(child, workspaceID, out)
		}
	case []any:
		for _, child := range typed {
			collectArtifactFileHandles(child, workspaceID, out)
		}
	}
}

func (s *Server) handleAppRunDetail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	slug := r.PathValue("slug")
	runID := r.PathValue("runId")
	_, rel, ok := s.authenticateApp(w, r, slug)
	if !ok {
		return
	}
	ar, err := s.store.GetAppRun(ctx, slug, runID)
	if err != nil {
		writeError(w, http.StatusNotFound, "run not found for this app")
		return
	}
	// Use the release that created this run so policy stays consistent across rollbacks.
	if runRel, rErr := s.store.GetAppRelease(ctx, slug, ar.ReleaseVersion); rErr == nil {
		rel = runRel
	}
	detail, err := s.store.GetRun(ctx, runID)
	if err != nil {
		writeError(w, http.StatusNotFound, "run not found")
		return
	}

	outputs := make([]map[string]any, 0)
	artifacts := make([]map[string]any, 0)
	handleSet := make(map[string]core.FileHandle)
	for _, art := range detail.Artifacts {
		if filtered, keep := filterArtifactForApp(art, rel.AllowedOutputs); keep {
			outputs = append(outputs, map[string]any{
				"artifactId": art.ID,
				"name":       art.Name,
				"type":       art.Type,
				"data":       filtered,
			})
			if rel.AllowArtifacts {
				artifacts = append(artifacts, map[string]any{
					"id":          art.ID,
					"name":        art.Name,
					"type":        art.Type,
					"downloadUrl": fmt.Sprintf("/api/v1/apps/%s/runs/%s/artifacts/%s", slug, runID, art.ID),
				})
			}
			if rel.AllowFiles {
				collectArtifactFileHandles(filtered, s.store.WorkspaceID(), handleSet)
			}
		}
	}

	files := make([]map[string]any, 0, len(handleSet))
	if rel.AllowFiles {
		for _, h := range handleSet {
			f, fErr := s.store.ReadFile(ctx, h)
			if fErr != nil || f.RunID != runID {
				continue
			}
			files = append(files, map[string]any{
				"id":          f.Handle.ID,
				"version":     f.Handle.Version,
				"name":        f.Name,
				"mediaType":   f.MediaType,
				"downloadUrl": fmt.Sprintf("/api/v1/apps/%s/runs/%s/files/%s/versions/%d", slug, runID, f.Handle.ID, f.Handle.Version),
			})
		}
	}

	resp := map[string]any{
		"runId":          runID,
		"releaseVersion": ar.ReleaseVersion,
		"status":         detail.Status,
		"progress":       appRunProgress(detail.Tasks),
		"outputs":        outputs,
		"artifacts":      artifacts,
		"files":          files,
	}
	if detail.Status == "FAILED" {
		resp["message"] = "Execution did not complete. Please contact the workspace operator."
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAppArtifactDownload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	slug, runID, artID := r.PathValue("slug"), r.PathValue("runId"), r.PathValue("artifactId")
	_, rel, ok := s.authenticateApp(w, r, slug)
	if !ok {
		return
	}
	ar, err := s.store.GetAppRun(ctx, slug, runID)
	if err != nil {
		writeError(w, http.StatusNotFound, "run not found for this app")
		return
	}
	if runRel, rErr := s.store.GetAppRelease(ctx, slug, ar.ReleaseVersion); rErr == nil {
		rel = runRel
	}
	if !rel.AllowArtifacts {
		writeError(w, http.StatusForbidden, "artifact download is disabled for this app release")
		return
	}
	detail, err := s.store.GetRun(ctx, runID)
	if err != nil {
		writeError(w, http.StatusNotFound, "run not found")
		return
	}
	for _, art := range detail.Artifacts {
		if art.ID != artID {
			continue
		}
		filtered, keep := filterArtifactForApp(art, rel.AllowedOutputs)
		if !keep {
			writeError(w, http.StatusForbidden, "artifact is excluded by app output policy")
			return
		}
		payload, _ := json.MarshalIndent(filtered, "", "  ")
		name := strings.ReplaceAll(art.Name, "/", "-")
		if !strings.HasSuffix(strings.ToLower(name), ".json") {
			name += ".json"
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
		return
	}
	writeError(w, http.StatusNotFound, "artifact not found for this run")
}

func (s *Server) handleAppFileDownload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	slug, runID, fileID := r.PathValue("slug"), r.PathValue("runId"), r.PathValue("fileId")
	version, err := strconv.Atoi(r.PathValue("version"))
	if err != nil || version < 1 {
		writeError(w, http.StatusBadRequest, "invalid file revision")
		return
	}
	_, rel, ok := s.authenticateApp(w, r, slug)
	if !ok {
		return
	}
	ar, err := s.store.GetAppRun(ctx, slug, runID)
	if err != nil {
		writeError(w, http.StatusNotFound, "run not found for this app")
		return
	}
	if runRel, rErr := s.store.GetAppRelease(ctx, slug, ar.ReleaseVersion); rErr == nil {
		rel = runRel
	}
	if !rel.AllowFiles {
		writeError(w, http.StatusForbidden, "file download is disabled for this app release")
		return
	}
	detail, err := s.store.GetRun(ctx, runID)
	if err != nil {
		writeError(w, http.StatusNotFound, "run not found")
		return
	}
	handleSet := make(map[string]core.FileHandle)
	for _, art := range detail.Artifacts {
		if filtered, keep := filterArtifactForApp(art, rel.AllowedOutputs); keep {
			collectArtifactFileHandles(filtered, s.store.WorkspaceID(), handleSet)
		}
	}
	key := fmt.Sprintf("%s@%d", fileID, version)
	handle, allowedHandle := handleSet[key]
	if !allowedHandle {
		writeError(w, http.StatusForbidden, "file is not accessible from this app run")
		return
	}
	f, err := s.store.ReadFile(ctx, handle)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if f.RunID != runID {
		writeError(w, http.StatusForbidden, "file is not accessible from this app run")
		return
	}
	w.Header().Set("Content-Type", f.MediaType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Content-Length", strconv.Itoa(len(f.Data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(f.Data)
}
