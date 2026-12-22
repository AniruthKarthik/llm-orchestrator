package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func tplDo(t *testing.T, h http.Handler, method, path, apiKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, "http://example.test"+path, &buf)
	req.Header.Set("Origin", "http://example.test")
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func seedConnector(t *testing.T, st store.Store, id, provider string, scopes []string, status string) {
	t.Helper()
	exp := time.Now().UTC().Add(24 * time.Hour)
	_, err := st.PutConnectorGrant(context.Background(), store.ConnectorGrant{
		ID:              id,
		Provider:        provider,
		GrantType:       store.GrantTeam,
		AuthURL:         "https://accounts.example.com/auth",
		TokenURL:        "https://oauth.example.com/token",
		ClientID:        "client-" + id,
		RequestedScopes: scopes,
		GrantedScopes:   scopes,
		Status:          status,
		ExpiresAt:       &exp,
	})
	if err != nil {
		t.Fatalf("seed connector %s: %v", id, err)
	}
}

func TestU02TemplateCrossWorkspaceIsolationUpgradeRollbackAndPinning(t *testing.T) {
	// Workspace A (author) and Workspace B (consumer) have completely independent stores.
	srvA, stA := testServer(t)
	srvA.apiKey = "owner-ws-a"
	hA := srvA.Routes()

	srvB, stB := testServer(t)
	srvB.apiKey = "owner-ws-b"
	hB := srvB.Routes()

	// Create operator and reader in Workspace B for RBAC verification.
	rr := tplDo(t, hB, http.MethodPost, "/api/v1/members", srvB.apiKey, map[string]any{"id": "op-b", "role": "operator", "kind": "user"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create op-b: %d %s", rr.Code, rr.Body.String())
	}
	var opB struct{ Key string }
	_ = json.Unmarshal(rr.Body.Bytes(), &opB)
	rr = tplDo(t, hB, http.MethodPost, "/api/v1/members", srvB.apiKey, map[string]any{"id": "rd-b", "role": "reader", "kind": "user"})
	var rdB struct{ Key string }
	_ = json.Unmarshal(rr.Body.Bytes(), &rdB)

	// Author creates skill, agent, connector, workflow, AND private history/artifact in Workspace A.
	rr = tplDo(t, hA, http.MethodPost, "/api/v1/catalog/skills", srvA.apiKey, core.SkillSpec{
		ID: "digest-skill", Name: "Digest Skill", Instructions: "Write 3 concise bullets.",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("save skill: %d %s", rr.Code, rr.Body.String())
	}
	tplDo(t, hA, http.MethodPost, "/api/v1/catalog/skills/digest-skill/versions/1/publish", srvA.apiKey, nil)

	rr = tplDo(t, hA, http.MethodPost, "/api/v1/catalog/agents", srvA.apiKey, core.AgentSpec{
		ID: "digest-agent", Name: "Digest Agent", Role: "RESEARCHER",
		Provider: "u02-prov", Model: "u02-mod",
		Capabilities: []string{"drive_list"},
		SkillRefs:    []core.SkillRef{{ID: "digest-skill", Version: 1}},
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("save agent: %d %s", rr.Code, rr.Body.String())
	}
	tplDo(t, hA, http.MethodPost, "/api/v1/catalog/agents/digest-agent/versions/1/publish", srvA.apiKey, nil)

	seedConnector(t, stA, "ws-a-drive", "google_workspace", []string{"drive.readonly"}, store.ConnectorConnected)
	rr = tplDo(t, hA, http.MethodPost, "/api/v1/workflows", srvA.apiKey, map[string]any{
		"id": "wf-author", "name": "Author Digest",
		"tasks": []map[string]any{{
			"id": "t1", "name": "Read Drive", "agentId": "digest-agent",
			"provider": "u02-prov", "model": "u02-mod",
			"input": map[string]any{"connectorId": "ws-a-drive", "prompt": "Pull weekly notes"},
		}},
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create workflow A: %d %s", rr.Code, rr.Body.String())
	}
	if err := stA.SaveArtifact(context.Background(), store.ArtifactRecord{
		ID: "art-secret-a", WorkflowID: "wf-author", TaskID: "t1", Name: "author-private", Type: "TEXT", Data: "TOP SECRET WORKSPACE A",
	}); err != nil {
		t.Fatal(err)
	}

	// Package workflow into published template v1 (replaces ws-a-drive with portable alias "drive").
	rr = tplDo(t, hA, http.MethodPost, "/api/v1/templates/package", srvA.apiKey, map[string]any{
		"id": "weekly-digest", "name": "Weekly Digest", "workflowId": "wf-author",
		"inputSchema":  core.FieldSchema{"period": {Type: "string", Required: true}},
		"outputSchema": core.FieldSchema{"digest": {Type: "string", Required: true}},
		"requiredConnections": []core.TemplateConnectionRequirement{
			{Alias: "drive", Provider: "google_workspace", Scopes: []string{"drive.readonly"}},
		},
		"taskConnections": map[string]string{"t1": "drive"},
		"publish":         true,
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("package v1: %d %s", rr.Code, rr.Body.String())
	}

	// Export portable bundle v1 and verify no author connector/artifact/history leaked.
	rr = tplDo(t, hA, http.MethodGet, "/api/v1/templates/weekly-digest/versions/1/export", srvA.apiKey, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("export v1: %d %s", rr.Code, rr.Body.String())
	}
	rawBundle := rr.Body.String()
	if bytes.Contains([]byte(rawBundle), []byte("ws-a-drive")) || bytes.Contains([]byte(rawBundle), []byte("TOP SECRET WORKSPACE A")) {
		t.Fatalf("author connector or history leaked in exported bundle: %s", rawBundle)
	}
	var bundleV1 core.TemplateBundle
	if err := json.Unmarshal([]byte(rawBundle), &bundleV1); err != nil {
		t.Fatal(err)
	}

	// Import v1 into Workspace B (RBAC: reader and operator cannot import).
	if r := tplDo(t, hB, http.MethodPost, "/api/v1/templates/import", rdB.Key, bundleV1); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for reader import, got %d", r.Code)
	}
	if r := tplDo(t, hB, http.MethodPost, "/api/v1/templates/import", opB.Key, bundleV1); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for operator import, got %d", r.Code)
	}
	rr = tplDo(t, hB, http.MethodPost, "/api/v1/templates/import", srvB.apiKey, bundleV1)
	if rr.Code != http.StatusCreated {
		t.Fatalf("import v1 in WS B: %d %s", rr.Code, rr.Body.String())
	}

	// Workspace B cannot see Workspace A's artifacts or author workflow.
	artsB, _ := stB.ListAllArtifacts(context.Background())
	if len(artsB) != 0 {
		t.Fatalf("expected zero artifacts in WS B, got %+v", artsB)
	}
	if _, err := stB.GetWorkflow(context.Background(), "wf-author"); err == nil {
		t.Fatal("expected WS B not to contain author workflow")
	}

	// Instantiate fails without binding, with missing scope, and with revoked connector.
	if r := tplDo(t, hB, http.MethodPost, "/api/v1/templates/weekly-digest/instantiate", opB.Key, map[string]any{"workflowId": "wf-b1"}); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without binding, got %d %s", r.Code, r.Body.String())
	}
	seedConnector(t, stB, "ws-b-revoked", "google_workspace", []string{"drive.readonly"}, store.ConnectorRevoked)
	if r := tplDo(t, hB, http.MethodPost, "/api/v1/templates/weekly-digest/instantiate", opB.Key, map[string]any{
		"workflowId": "wf-b1", "connectionBindings": map[string]string{"drive": "ws-b-revoked"},
	}); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for revoked connector, got %d %s", r.Code, r.Body.String())
	}
	seedConnector(t, stB, "ws-b-narrow", "google_workspace", []string{"sheets.readonly"}, store.ConnectorConnected)
	if r := tplDo(t, hB, http.MethodPost, "/api/v1/templates/weekly-digest/instantiate", opB.Key, map[string]any{
		"workflowId": "wf-b1", "connectionBindings": map[string]string{"drive": "ws-b-narrow"},
	}); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing scope, got %d %s", r.Code, r.Body.String())
	}

	// Workspace B instantiates v1 with its own valid connector (pinned=true default).
	seedConnector(t, stB, "ws-b-drive", "google_workspace", []string{"drive.readonly"}, store.ConnectorConnected)
	rr = tplDo(t, hB, http.MethodPost, "/api/v1/templates/weekly-digest/instantiate", opB.Key, map[string]any{
		"workflowId":         "wf-b1",
		"connectionBindings": map[string]string{"drive": "ws-b-drive"},
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("instantiate v1 in WS B: %d %s", rr.Code, rr.Body.String())
	}
	var instResp struct {
		Instance store.TemplateInstance `json:"instance"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &instResp)
	if !instResp.Instance.Pinned || instResp.Instance.TemplateVersion != 1 {
		t.Fatalf("expected pinned v1 instance, got %+v", instResp.Instance)
	}
	tasksB, _ := stB.GetWorkflowTasks(context.Background(), "wf-b1")
	if len(tasksB) != 1 || tasksB[0].Input["connectorId"] != "ws-b-drive" {
		t.Fatalf("expected ws-b-drive bound into WS B workflow task, got %+v", tasksB)
	}
	// Agent & skill materialized cleanly in Workspace B.
	if _, err := stB.GetAgent(context.Background(), "digest-agent"); err != nil {
		t.Fatalf("expected materialized agent in WS B: %v", err)
	}
	if _, err := stB.GetSkillVersion(context.Background(), "digest-skill", 0); err != nil {
		t.Fatalf("expected materialized skill in WS B: %v", err)
	}

	// Publish v2 requiring an extra scope ("sheets.readonly") and a second task.
	specV2 := bundleV1.Spec
	specV2.RequiredConnections = []core.TemplateConnectionRequirement{
		{Alias: "drive", Provider: "google_workspace", Scopes: []string{"drive.readonly", "sheets.readonly"}},
	}
	specV2.Workflow.Tasks = append(specV2.Workflow.Tasks, core.TemplateTaskDef{
		ID: "t2", Name: "Publish", Dependencies: []string{"t1"}, AgentID: "digest-agent",
	})
	rr = tplDo(t, hB, http.MethodPost, "/api/v1/templates", srvB.apiKey, specV2)
	if rr.Code != http.StatusCreated {
		t.Fatalf("save v2: %d %s", rr.Code, rr.Body.String())
	}
	rr = tplDo(t, hB, http.MethodPost, "/api/v1/templates/weekly-digest/versions/2/publish", srvB.apiKey, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("publish v2: %d %s", rr.Code, rr.Body.String())
	}

	// Pinned instance rejects upgrade with 409 Conflict.
	if r := tplDo(t, hB, http.MethodPost, "/api/v1/template-instances/"+instResp.Instance.ID+"/upgrade", opB.Key, map[string]any{"targetVersion": 2}); r.Code != http.StatusConflict {
		t.Fatalf("expected 409 upgrading pinned instance, got %d %s", r.Code, r.Body.String())
	}

	// Rollback head from v2 -> v1; instance stays intact at v1.
	rr = tplDo(t, hB, http.MethodPost, "/api/v1/templates/weekly-digest/rollback", srvB.apiKey, map[string]any{})
	if rr.Code != http.StatusOK {
		t.Fatalf("rollback: %d %s", rr.Code, rr.Body.String())
	}
	var head store.TemplateHead
	_ = json.Unmarshal(rr.Body.Bytes(), &head)
	if head.CurrentVersion != 1 || head.PreviousVersion != 2 {
		t.Fatalf("unexpected head after rollback: %+v", head)
	}

	// Unpin & upgrade directly to v2 fails until WS B connector has sheets.readonly scope.
	if r := tplDo(t, hB, http.MethodPost, "/api/v1/template-instances/"+instResp.Instance.ID+"/pin", opB.Key, map[string]any{"pinned": false}); r.Code != http.StatusOK {
		t.Fatalf("unpin: %d %s", r.Code, r.Body.String())
	}
	if r := tplDo(t, hB, http.MethodPost, "/api/v1/template-instances/"+instResp.Instance.ID+"/upgrade", opB.Key, map[string]any{"targetVersion": 2}); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 missing v2 scope on upgrade, got %d %s", r.Code, r.Body.String())
	}
	seedConnector(t, stB, "ws-b-drive-v2", "google_workspace", []string{"drive.readonly", "sheets.readonly"}, store.ConnectorConnected)
	rr = tplDo(t, hB, http.MethodPost, "/api/v1/template-instances/"+instResp.Instance.ID+"/upgrade", opB.Key, map[string]any{
		"targetVersion":      2,
		"connectionBindings": map[string]string{"drive": "ws-b-drive-v2"},
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("upgrade to v2 with expanded scope: %d %s", rr.Code, rr.Body.String())
	}
	tasksV2, _ := stB.GetWorkflowTasks(context.Background(), "wf-b1")
	if len(tasksV2) != 2 {
		t.Fatalf("expected 2 tasks after v2 upgrade, got %+v", tasksV2)
	}

	// Reader denied on instantiate/upgrade/pin/export.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/templates/weekly-digest/versions/1/export"},
		{http.MethodPost, "/api/v1/templates/weekly-digest/instantiate"},
		{http.MethodPost, "/api/v1/template-instances/" + instResp.Instance.ID + "/pin"},
		{http.MethodPost, "/api/v1/template-instances/" + instResp.Instance.ID + "/upgrade"},
	} {
		if r := tplDo(t, hB, tc.method, tc.path, rdB.Key, map[string]any{}); r.Code != http.StatusForbidden {
			t.Fatalf("reader expected 403 on %s %s, got %d", tc.method, tc.path, r.Code)
		}
	}
}

func TestTemplateInstantiateRollsBackRelatedWrites(t *testing.T) {
	srv, db := testServer(t)
	h := srv.Routes()
	spec := core.WorkflowTemplateSpec{
		ID: "template", Name: "Template",
		Workflow: core.TemplateWorkflowDef{Name: "Workflow", Tasks: []core.TemplateTaskDef{{ID: "task", Name: "Task"}}},
		Skills:   []core.SkillSpec{{ID: "bundled-skill", Name: "Bundled skill", Instructions: "Return a summary."}},
	}
	tpl, err := db.SaveTemplateVersion(t.Context(), spec, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.PublishTemplateVersion(t.Context(), tpl.ID, tpl.Version); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"id": "existing", "name": "Existing", "tasks": []map[string]any{{"id": "original", "name": "Original"}}}
	if resp := tplDo(t, h, http.MethodPost, "/api/v1/workflows", srv.apiKey, body); resp.Code != http.StatusCreated {
		t.Fatalf("create fixture workflow: %d %s", resp.Code, resp.Body.String())
	}
	resp := tplDo(t, h, http.MethodPost, "/api/v1/templates/template/instantiate", srv.apiKey, map[string]any{"workflowId": "existing"})
	if resp.Code != http.StatusConflict {
		t.Fatalf("instantiate with a conflicting workflow: %d %s", resp.Code, resp.Body.String())
	}
	if _, err := db.GetSkillVersion(t.Context(), "bundled-skill", 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("failed instantiation published bundled skill: %v", err)
	}
	tasks, err := db.GetWorkflowTasks(t.Context(), "existing")
	if err != nil || len(tasks) != 1 || tasks[0].ID != "original" {
		t.Fatalf("failed instantiation replaced existing tasks: %+v (%v)", tasks, err)
	}
}

type templateUpgradeFailure struct{ store.Store }

func (s templateUpgradeFailure) SaveTemplateInstance(context.Context, store.TemplateInstance) (store.TemplateInstance, error) {
	return store.TemplateInstance{}, store.ErrUnavailable
}

func (s templateUpgradeFailure) UpgradeTemplate(context.Context, store.TemplateInstance, store.TemplateInstance, store.Definition, string) (store.TemplateInstance, error) {
	return store.TemplateInstance{}, store.ErrUnavailable
}

func TestTemplateUpgradePreservesOldDefinitionOnFailure(t *testing.T) {
	srv, db := testServer(t)
	ctx := t.Context()
	spec := core.WorkflowTemplateSpec{
		ID: "template", Name: "Template",
		Workflow: core.TemplateWorkflowDef{Name: "Workflow", Tasks: []core.TemplateTaskDef{{ID: "original", Name: "Original"}}},
	}
	publish := func(spec core.WorkflowTemplateSpec) {
		t.Helper()
		version, err := db.SaveTemplateVersion(ctx, spec, "owner")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.PublishTemplateVersion(ctx, version.ID, version.Version); err != nil {
			t.Fatal(err)
		}
	}
	publish(spec)
	h := srv.Routes()
	r := tplDo(t, h, http.MethodPost, "/api/v1/templates/template/instantiate", srv.apiKey, map[string]any{
		"workflowId": "workflow", "version": 1, "pinned": false,
	})
	if r.Code != http.StatusCreated {
		t.Fatalf("instantiate: %d %s", r.Code, r.Body.String())
	}
	inst, err := db.GetTemplateInstanceByWorkflow(ctx, "workflow")
	if err != nil {
		t.Fatal(err)
	}
	spec.Workflow.Tasks = []core.TemplateTaskDef{{ID: "replacement", Name: "Replacement"}}
	spec.Skills = []core.SkillSpec{{ID: "bundled-skill", Name: "Bundled skill", Instructions: "Return a summary."}}
	publish(spec)
	srv.store = templateUpgradeFailure{Store: db}
	r = tplDo(t, h, http.MethodPost, "/api/v1/template-instances/"+inst.ID+"/upgrade", srv.apiKey, map[string]any{"targetVersion": 2})
	if r.Code != http.StatusServiceUnavailable {
		t.Fatalf("upgrade: %d %s", r.Code, r.Body.String())
	}
	tasks, err := db.GetWorkflowTasks(ctx, "workflow")
	if err != nil || len(tasks) != 1 || tasks[0].ID != "original" {
		t.Fatalf("failed upgrade changed workflow tasks: %+v (%v)", tasks, err)
	}
	if _, err := db.GetSkillVersion(ctx, "bundled-skill", 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("failed upgrade published bundled skill: %v", err)
	}
}
