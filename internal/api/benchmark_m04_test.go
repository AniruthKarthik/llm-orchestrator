package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func waitForRunTerminal(t *testing.T, st store.Store, runID string, timeout time.Duration) store.RunDetail {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		detail, err := st.GetRun(t.Context(), runID)
		if err == nil && (detail.Status == store.RunCompleted || detail.Status == store.RunFailed || detail.Status == store.RunCanceled || detail.Status == store.RunInterrupted) {
			return detail
		}
		time.Sleep(15 * time.Millisecond)
	}
	detail, _ := st.GetRun(t.Context(), runID)
	t.Fatalf("run %s did not reach terminal state within %s (last=%s)", runID, timeout, detail.Status)
	return detail
}

func waitForPendingApproval(t *testing.T, st store.Store, workflowID, runID string, timeout time.Duration) store.ApprovalRecord {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		approvals, err := st.ListApprovals(t.Context(), store.ApprovalPending, 50)
		if err == nil {
			for _, a := range approvals {
				if a.WorkflowID == workflowID && a.RunID == runID {
					return a
				}
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("pending approval for workflow=%s run=%s not found within %s", workflowID, runID, timeout)
	return store.ApprovalRecord{}
}

func TestM04BenchmarkWorkflowsAndEnterpriseFailureMatrix(t *testing.T) {
	ctx := t.Context()

	var sheetsCalls, slackPosts, llmCalls atomic.Int32
	var forceLLMOutage atomic.Bool

	// Loopback external service fixtures: Google Sheets, Slack, and local LLM/decision endpoint.
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v4/spreadsheets/"):
			sheetsCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"range":  "Sheet1!A1:B2",
				"values": [][]any{{"Quarter", "Revenue"}, {"Q4", 4200}},
			})
		case r.URL.Path == "/api/chat.postMessage":
			slackPosts.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "ts": "1700000000.000100"})
		case r.URL.Path == "/v1/chat/completions":
			llmCalls.Add(1)
			if forceLLMOutage.Load() {
				http.Error(w, "upstream outage", http.StatusInternalServerError)
				return
			}
			var body struct {
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			joined := ""
			for _, m := range body.Messages {
				joined += m.Content + "\n"
			}
			content := `{"summary":"ok","status":"complete"}`
			if strings.Contains(joined, `"invoice"`) || strings.Contains(joined, "invoice") {
				content = `{"decision":"invoice","confidence":0.94}`
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":    "cmpl-m04",
				"model": "local-m04",
				"choices": []map[string]any{{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": content},
					"finish_reason": "stop",
				}},
				"usage": map[string]int{"prompt_tokens": 12, "completion_tokens": 8, "total_tokens": 20},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer extSrv.Close()

	// Build two isolated tenant runtimes ("alpha" and "beta").
	newTenant := func(wsID, ownerKey string) (*Server, *store.MemoryStore, http.Handler) {
		db, err := store.NewMemoryWorkspace(wsID)
		if err != nil {
			t.Fatal(err)
		}
		srv := newTestServer(t, db)
		srv.apiKey = ownerKey
		if err := srv.EnableVault(testVaultKey(t)); err != nil {
			t.Fatal(err)
		}
		return srv, db, srv.Routes()
	}

	alphaKey := strings.Repeat("a", 32)
	betaKey := strings.Repeat("b", 32)
	alphaSrv, alphaDB, alphaH := newTenant("alpha", alphaKey)
	betaSrv, betaDB, betaH := newTenant("beta", betaKey)

	doJSON := func(h http.Handler, key, method, path string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://example.test"+path, &buf)
		req.Header.Set("Origin", "http://example.test")
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		return rec
	}

	var latencies []time.Duration
	recordLatency := func(start time.Time) {
		latencies = append(latencies, time.Since(start))
	}

	// Create distinct roles on alpha.
	createMember := func(h http.Handler, ownerKey, id, role string) string {
		rec := doJSON(h, ownerKey, http.MethodPost, "/api/v1/members", map[string]any{"id": id, "kind": "user", "role": role}, http.StatusCreated)
		var out struct{ Key string }
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Key
	}
	alphaOp := createMember(alphaH, alphaKey, "alice", "operator")
	alphaApprover := createMember(alphaH, alphaKey, "approver-1", "approver")
	alphaReader := createMember(alphaH, alphaKey, "reader-1", "reader")

	// Configure vault credentials, offline local model connection, and team OAuth grants for alpha.
	const modelCredID = "cred-alpha-local"
	const revocableCredID = "cred-alpha-revocable"
	const localSecret = "local-m04-secret-value"
	const voiceSecret = "voice-m04-secret-value"
	const triggerSecret = "trigger-m04-secret-value"
	expiry := time.Now().Add(24 * time.Hour)

	for _, agentID := range []string{"spec-fin", "spec-ops", "classify", "rev-check", "offline"} {
		cid := modelCredID + "-" + agentID
		if agentID == "rev-check" {
			cid = revocableCredID
		}
		if err := alphaSrv.vault.Put(ctx, cid, secrets.Scope{AgentID: agentID, Provider: "local", Action: "generate"}, localSecret, expiry); err != nil {
			t.Fatal(err)
		}
	}
	if err := alphaSrv.vault.Put(ctx, voiceWebhookCredID, secrets.Scope{AgentID: "connector:voice", Provider: "voice", Action: "connector.client"}, voiceSecret, expiry); err != nil {
		t.Fatal(err)
	}
	if err := alphaSrv.vault.Put(ctx, "trg-sec-m04", secrets.Scope{AgentID: "connector:trigger:trg-m04", Provider: "webhook", Action: "connector.client"}, triggerSecret, expiry); err != nil {
		t.Fatal(err)
	}
	if _, err := alphaDB.PutModelConnection(ctx, store.ModelConnection{
		ID: "alpha-local", Provider: "local", AccountType: store.AccountLocal, Endpoint: extSrv.URL + "/v1",
		CredentialID: modelCredID + "-spec-fin", Privacy: store.PrivacyLocalOnly, Models: []string{"local-m04"},
		Capabilities: store.ModelCapabilities{Local: true, JSON: true}, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := alphaDB.PutModelConnection(ctx, store.ModelConnection{
		ID: "alpha-classify", Provider: "local", AccountType: store.AccountLocal, Endpoint: extSrv.URL + "/v1",
		CredentialID: modelCredID + "-classify", Privacy: store.PrivacyLocalOnly, Models: []string{"local-m04"},
		Capabilities: store.ModelCapabilities{Local: true, JSON: true}, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := alphaDB.PutModelConnection(ctx, store.ModelConnection{
		ID: "alpha-offline", Provider: "local", AccountType: store.AccountLocal, Endpoint: extSrv.URL + "/v1",
		CredentialID: modelCredID + "-offline", Privacy: store.PrivacyLocalOnly, Models: []string{"local-m04"},
		Capabilities: store.ModelCapabilities{Local: true, JSON: true}, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Team Google Sheets and Slack grants.
	if err := alphaSrv.vault.PutConnectorGrant(ctx, "grant-sheets", "team", "google_workspace", secrets.OAuthTokenBundle{
		AccessToken: "at-sheets-m04", ExpiresAt: expiry, Scopes: []string{"https://www.googleapis.com/auth/spreadsheets.readonly"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := alphaDB.PutConnectorGrant(ctx, store.ConnectorGrant{
		ID: "sheets-team", Provider: "google_workspace", GrantType: store.GrantTeam, OwnerMemberID: "team",
		AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
		ClientID: "cid", CredentialID: "grant-sheets", RequestedScopes: []string{"https://www.googleapis.com/auth/spreadsheets.readonly"},
		GrantedScopes: []string{"https://www.googleapis.com/auth/spreadsheets.readonly"}, Status: store.ConnectorConnected,
	}); err != nil {
		t.Fatal(err)
	}
	if err := alphaSrv.vault.PutConnectorGrant(ctx, "grant-slack", "team", "slack", secrets.OAuthTokenBundle{
		AccessToken: "xoxb-slack-m04", ExpiresAt: expiry, Scopes: []string{"chat:write"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := alphaDB.PutConnectorGrant(ctx, store.ConnectorGrant{
		ID: "slack-team", Provider: "slack", GrantType: store.GrantTeam, OwnerMemberID: "team",
		AuthURL: "https://slack.com/oauth/v2/authorize", TokenURL: "https://slack.com/api/oauth.v2.access",
		ClientID: "cid", CredentialID: "grant-slack", RequestedScopes: []string{"chat:write"},
		GrantedScopes: []string{"chat:write"}, Status: store.ConnectorConnected,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Operator goal delegation across discovered specialists (no manual assignment) + External A2A invocation.
	for _, spec := range []core.AgentSpec{
		{ID: "spec-fin", Name: "Finance Specialist", Role: "EXECUTOR", Capabilities: []string{"finance"}, Provider: "local", Model: "local-m04", SystemPrompt: "Summarize finance."},
		{ID: "spec-ops", Name: "Ops Specialist", Role: "EXECUTOR", Capabilities: []string{"ops"}, Provider: "local", Model: "local-m04", SystemPrompt: "Summarize ops."},
	} {
		if _, err := alphaDB.SaveAgentVersion(ctx, spec, "owner"); err != nil {
			t.Fatal(err)
		}
		if _, err := alphaDB.PublishAgentVersion(ctx, spec.ID, 1); err != nil {
			t.Fatal(err)
		}
	}
	t0 := time.Now()
	goalRec := doJSON(alphaH, alphaOp, http.MethodPost, "/api/v1/goals", map[string]any{
		"goal": "Prepare quarterly finance and ops briefing", "requiredCapabilities": []string{"finance", "ops"}, "maxDepth": 2, "maxTasks": 4,
	}, http.StatusAccepted)
	var goalPlan executor.GoalPlan
	_ = json.Unmarshal(goalRec.Body.Bytes(), &goalPlan)
	if len(goalPlan.Selections) != 2 {
		t.Fatalf("expected 2 discovered specialists, got %+v", goalPlan)
	}
	waitForRunTerminal(t, alphaDB, goalPlan.RunID, 5*time.Second)
	recordLatency(t0)

	// External A2A client invokes shared workflow on alpha.
	doJSON(alphaH, alphaKey, http.MethodPost, "/api/v1/workflows", map[string]any{
		"id": "shared-wf", "name": "Alpha Shared",
		"tasks": []map[string]any{{"id": "step", "name": "file.create", "input": map[string]any{"name": "alpha.txt", "mediaType": "text/plain", "content": "alpha-only"}}},
	}, http.StatusCreated)
	doJSON(betaH, betaKey, http.MethodPost, "/api/v1/workflows", map[string]any{
		"id": "shared-wf", "name": "Beta Shared",
		"tasks": []map[string]any{{"id": "step", "name": "file.create", "input": map[string]any{"name": "beta.txt", "mediaType": "text/plain", "content": "beta-only"}}},
	}, http.StatusCreated)

	t1 := time.Now()
	a2aRec := doJSON(alphaH, alphaOp, http.MethodPost, "/api/v1/a2a/tasks", map[string]any{
		"protocolVersion": "0.2.0", "workflowId": "shared-wf", "idempotencyKey": "m04-a2a-1",
	}, http.StatusAccepted)
	var a2aOut struct {
		RunID string `json:"id"`
	}
	_ = json.Unmarshal(a2aRec.Body.Bytes(), &a2aOut)
	if d := waitForRunTerminal(t, alphaDB, a2aOut.RunID, 5*time.Second); d.Status != store.RunCompleted {
		t.Fatalf("A2A run failed: %+v", d)
	}
	recordLatency(t1)

	// 2. Scoped corpus + scheduled multi-source report (Sheets -> Markdown -> PDF) + reviewed Slack update (deny & approve).
	corpusRec := doJSON(alphaH, alphaKey, http.MethodPost, "/api/v1/knowledge/documents", map[string]any{
		"sourceType": "manual", "sourceId": "m04-sop", "title": "Q4 Reporting SOP", "revision": "v1",
		"text": "Q4 revenue must be reported alongside spreadsheet actuals.", "allowedMembers": []string{"alice"}, "allowedRoles": []string{"operator"},
	}, http.StatusCreated)
	var corpusOut struct{ ID string }
	_ = json.Unmarshal(corpusRec.Body.Bytes(), &corpusOut)
	searchOK := doJSON(alphaH, alphaOp, http.MethodPost, "/api/v1/knowledge/search", map[string]any{"query": "Q4 revenue"}, http.StatusOK)
	if !strings.Contains(searchOK.Body.String(), "Q4 Reporting SOP") {
		t.Fatalf("authorized member missed scoped corpus: %s", searchOK.Body.String())
	}
	searchDeny := doJSON(alphaH, alphaReader, http.MethodPost, "/api/v1/knowledge/search", map[string]any{"query": "Q4 revenue"}, http.StatusOK)
	if strings.Contains(searchDeny.Body.String(), "Q4 Reporting SOP") {
		t.Fatalf("unauthorized reader saw restricted corpus: %s", searchDeny.Body.String())
	}

	doJSON(alphaH, alphaKey, http.MethodPost, "/api/v1/workflows", map[string]any{
		"id": "m04-report", "name": "M04 Multi-Source Report",
		"tasks": []map[string]any{
			{"id": "sheet", "name": "sheets.read", "input": map[string]any{"connectorId": "sheets-team", "spreadsheetId": "sheet-1", "range": "Sheet1!A1:B2", "baseUrl": extSrv.URL}},
			{"id": "draft", "name": "file.create", "dependencies": []string{"sheet"}, "input": map[string]any{"name": "q4.md", "mediaType": "text/markdown", "content": "# Q4 Report\n\nRevenue 4200 grounded in Q4 Reporting SOP."}},
			{"id": "pdf", "name": "document.convert", "dependencies": []string{"draft"}, "input": map[string]any{"fileFromTask": "draft", "targetFormat": "pdf", "name": "q4.pdf"}},
		},
	}, http.StatusCreated)
	doJSON(alphaH, alphaOp, http.MethodPost, "/api/v1/schedules", map[string]any{
		"id": "m04-sched", "name": "Q4 Daily", "workflowId": "m04-report", "kind": "cron", "cronExpr": "0 9 * * *", "timezone": "UTC", "enabled": true,
	}, http.StatusCreated)
	t2 := time.Now()
	schedTrig := doJSON(alphaH, alphaOp, http.MethodPost, "/api/v1/schedules/m04-sched/trigger", nil, http.StatusAccepted)
	if !strings.Contains(schedTrig.Body.String(), `"COMPLETED"`) || sheetsCalls.Load() < 1 {
		t.Fatalf("scheduled multi-source report did not complete: sheets=%d body=%s", sheetsCalls.Load(), schedTrig.Body.String())
	}
	recordLatency(t2)

	// Reviewed Slack update: rejected run sends 0 messages; approved run sends exactly 1.
	doJSON(alphaH, alphaKey, http.MethodPost, "/api/v1/workflows", map[string]any{
		"id": "m04-slack", "name": "M04 Reviewed Slack",
		"tasks": []map[string]any{
			{"id": "post", "name": "slack.post", "requiresApproval": true, "input": map[string]any{"connectorId": "slack-team", "channel": "C-REPORTS", "text": "Q4 PDF ready for review", "baseUrl": extSrv.URL}},
		},
	}, http.StatusCreated)
	rejExec := doJSON(alphaH, alphaOp, http.MethodPost, "/api/v1/workflows/m04-slack/execute", nil, http.StatusAccepted)
	var rejRun struct {
		RunID string `json:"runId"`
	}
	_ = json.Unmarshal(rejExec.Body.Bytes(), &rejRun)
	rejApp := waitForPendingApproval(t, alphaDB, "m04-slack", rejRun.RunID, 5*time.Second)
	doJSON(alphaH, alphaApprover, http.MethodPost, "/api/v1/workflows/m04-slack/tasks/post/reject", map[string]any{"approvalId": rejApp.ID, "reason": "needs revision"}, http.StatusOK)
	waitForRunTerminal(t, alphaDB, rejRun.RunID, 5*time.Second)
	if slackPosts.Load() != 0 {
		t.Fatalf("denied approval still posted to Slack (%d calls)", slackPosts.Load())
	}

	appExec := doJSON(alphaH, alphaOp, http.MethodPost, "/api/v1/workflows/m04-slack/execute", nil, http.StatusAccepted)
	var appRun struct {
		RunID string `json:"runId"`
	}
	_ = json.Unmarshal(appExec.Body.Bytes(), &appRun)
	okApp := waitForPendingApproval(t, alphaDB, "m04-slack", appRun.RunID, 5*time.Second)
	doJSON(alphaH, alphaApprover, http.MethodPost, "/api/v1/workflows/m04-slack/tasks/post/approve", map[string]any{"approvalId": okApp.ID}, http.StatusOK)
	if d := waitForRunTerminal(t, alphaDB, appRun.RunID, 5*time.Second); d.Status != store.RunCompleted || slackPosts.Load() != 1 {
		t.Fatalf("approved Slack update failed: status=%s posts=%d", d.Status, slackPosts.Load())
	}

	// 3. Media classification (O06 decision) -> template (U02) -> published app view (U03).
	doJSON(alphaH, alphaKey, http.MethodPost, "/api/v1/templates", core.WorkflowTemplateSpec{
		ID: "m04-media-cls", Name: "Media Classifier",
		InputSchema: core.FieldSchema{"text": {Type: "string", Required: true}},
		Workflow: core.TemplateWorkflowDef{
			Name: "Classify WF",
			Tasks: []core.TemplateTaskDef{{
				ID: "classify", Name: "decision.classify",
				Input: map[string]any{"text": "invoice #42 total $100", "model": "local-m04"},
				Options: &core.ExecutionOptions{
					ModelPolicy: &core.ModelRoutingPolicy{ConnectionID: "alpha-classify", Privacy: "local_only"},
					Decision:    &core.DecisionSpec{Kind: "enum", Labels: []string{"invoice", "receipt", "contract"}, MinConfidence: 0.7},
				},
			}},
		},
	}, http.StatusCreated)
	doJSON(alphaH, alphaKey, http.MethodPost, "/api/v1/templates/m04-media-cls/versions/1/publish", nil, http.StatusOK)
	instRec := doJSON(alphaH, alphaKey, http.MethodPost, "/api/v1/templates/m04-media-cls/instantiate", map[string]any{"workflowId": "m04-cls-inst", "pinned": true}, http.StatusCreated)
	var instOut struct{ Instance store.TemplateInstance }
	_ = json.Unmarshal(instRec.Body.Bytes(), &instOut)
	pubRec := doJSON(alphaH, alphaKey, http.MethodPost, "/api/v1/published-apps", map[string]any{
		"slug": "m04-classifier", "title": "Classifier App", "mode": "form",
		"templateInstanceId": instOut.Instance.ID, "allowedOutputs": []string{"outcome", "decision", "confidence"},
	}, http.StatusCreated)
	var pubOut struct {
		AppToken string `json:"appToken"`
	}
	_ = json.Unmarshal(pubRec.Body.Bytes(), &pubOut)

	// App credential cannot reach operator APIs.
	doJSON(alphaH, pubOut.AppToken, http.MethodGet, "/api/v1/workflows", nil, http.StatusForbidden)
	doJSON(alphaH, pubOut.AppToken, http.MethodGet, "/api/v1/session", nil, http.StatusForbidden)

	t3 := time.Now()
	appRunRec := doJSON(alphaH, pubOut.AppToken, http.MethodPost, "/api/v1/apps/m04-classifier/runs", map[string]any{"inputs": map[string]any{"text": "invoice #42"}}, http.StatusAccepted)
	var appRunOut struct {
		RunID string `json:"runId"`
	}
	_ = json.Unmarshal(appRunRec.Body.Bytes(), &appRunOut)
	if d := waitForRunTerminal(t, alphaDB, appRunOut.RunID, 5*time.Second); d.Status != store.RunCompleted {
		t.Fatalf("classifier app run failed: %+v", d)
	}
	appDetail := doJSON(alphaH, pubOut.AppToken, http.MethodGet, "/api/v1/apps/m04-classifier/runs/"+appRunOut.RunID, nil, http.StatusOK)
	if !strings.Contains(appDetail.Body.String(), `"invoice"`) {
		t.Fatalf("app view missing decision output: %s", appDetail.Body.String())
	}
	recordLatency(t3)

	// 4. Voice flow: consent gate + human handoff + duplicate delivery.
	if _, err := alphaDB.PutChannelIdentity(ctx, store.ChannelIdentity{Channel: "voice", ExternalUserID: "+15550001234", MemberID: "alice", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	postVoice := func(payload map[string]any) map[string]any {
		raw, _ := json.Marshal(payload)
		tsHdr, sigHdr := signVoiceWebhook(voiceSecret, time.Now(), raw)
		req := httptest.NewRequest(http.MethodPost, "http://example.test/api/v1/channels/voice/webhook", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Voice-Timestamp", tsHdr)
		req.Header.Set("X-Voice-Signature", sigHdr)
		rec := httptest.NewRecorder()
		alphaH.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("voice webhook failed: %d %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	if out := postVoice(map[string]any{"event": "call.turn", "deliveryId": "v1", "callId": "vc1", "from": "+15550001234", "consentGranted": false, "transcript": "hi"}); out["status"] != store.VoiceStatusConsentRequired {
		t.Fatalf("voice consent not enforced: %+v", out)
	}
	if out := postVoice(map[string]any{"event": "call.turn", "deliveryId": "v2", "callId": "vc1", "from": "+15550001234", "consentGranted": true, "transcript": "please escalate to a human"}); out["status"] != store.VoiceStatusHandoffRequested {
		t.Fatalf("voice handoff not triggered: %+v", out)
	}
	if out := postVoice(map[string]any{"event": "call.turn", "deliveryId": "v2", "callId": "vc1", "from": "+15550001234", "consentGranted": true, "transcript": "replay"}); out["status"] != "duplicate" {
		t.Fatalf("voice replay not deduplicated: %+v", out)
	}

	// 5. Two-tenant isolation: beta cannot see alpha's workflows, corpus, voice sessions, apps, or files.
	betaWFs := doJSON(betaH, betaKey, http.MethodGet, "/api/v1/workflows", nil, http.StatusOK)
	if strings.Contains(betaWFs.Body.String(), "m04-report") || strings.Contains(betaWFs.Body.String(), "Alpha Shared") {
		t.Fatalf("tenant beta saw alpha workflow: %s", betaWFs.Body.String())
	}
	betaDocs := doJSON(betaH, betaKey, http.MethodGet, "/api/v1/knowledge/documents", nil, http.StatusOK)
	if strings.Contains(betaDocs.Body.String(), "Q4 Reporting SOP") {
		t.Fatalf("tenant beta saw alpha knowledge corpus: %s", betaDocs.Body.String())
	}
	betaVoice := doJSON(betaH, betaKey, http.MethodGet, "/api/v1/voice/sessions", nil, http.StatusOK)
	if strings.Contains(betaVoice.Body.String(), "vc1") {
		t.Fatalf("tenant beta saw alpha voice session: %s", betaVoice.Body.String())
	}
	if _, err := betaDB.GetPublishedApp(ctx, "m04-classifier"); err == nil {
		t.Fatal("tenant beta saw alpha published app")
	}

	// 6. Failure matrix: duplicate K03 trigger, credential revocation, offline outage, budget cap, restart recovery.
	doJSON(alphaH, alphaOp, http.MethodPost, "/api/v1/triggers", map[string]any{"id": "trg-m04", "source": "webhook", "workflowId": "shared-wf", "secretRef": "trg-sec-m04", "enabled": true}, http.StatusCreated)
	tsStr := fmt.Sprintf("%d", time.Now().Unix())
	trigBody := `{"deliveryId":"dup-trig-1","eventType":"ping","payload":{"ok":true}}`
	sig := signOrchTrigger(triggerSecret, tsStr, trigBody)
	postTrig := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://example.test/api/v1/triggers/trg-m04/events", strings.NewReader(trigBody))
		r.Header.Set("X-Orch-Timestamp", tsStr)
		r.Header.Set("X-Orch-Signature", sig)
		r.Header.Set("X-Orch-Delivery-ID", "dup-trig-1")
		w := httptest.NewRecorder()
		alphaH.ServeHTTP(w, r)
		return w
	}
	if r1 := postTrig(); r1.Code != http.StatusAccepted {
		t.Fatalf("first trigger failed: %d %s", r1.Code, r1.Body.String())
	}
	if r2 := postTrig(); !strings.Contains(r2.Body.String(), "duplicate") {
		t.Fatalf("duplicate trigger not deduplicated: %d %s", r2.Code, r2.Body.String())
	}

	// Credential revocation fails closed without leaking secret.
	if err := alphaDB.DeleteCredential(ctx, revocableCredID); err != nil {
		t.Fatal(err)
	}
	if _, err := alphaSrv.vault.ResolveModelSecret(ctx, revocableCredID, "rev-check", "local"); err == nil || strings.Contains(err.Error(), localSecret) {
		t.Fatalf("revoked credential did not fail closed safely: %v", err)
	}

	// Offline routing fails on local outage with zero cloud fallback.
	forceLLMOutage.Store(true)
	callsBeforeOutage := llmCalls.Load()
	outageWF := core.NewWorkflow("m04-outage", "Outage", "")
	outageTask := core.NewTask("offline", "m04-outage", "decision.classify", "", map[string]any{"text": "invoice", "model": "local-m04"}, nil)
	outageTask.Options = &core.ExecutionOptions{
		ModelPolicy: &core.ModelRoutingPolicy{ConnectionID: "alpha-offline", Privacy: "local_only", AllowFallback: true},
		Decision:    &core.DecisionSpec{Kind: "bool"},
	}
	if err := outageWF.AddTask(outageTask); err != nil {
		t.Fatal(err)
	}
	if err := alphaSrv.executor.Execute(ctx, outageWF); err == nil {
		t.Fatal("expected outage failure with zero cloud fallback")
	}
	forceLLMOutage.Store(false)
	if llmCalls.Load() != callsBeforeOutage+1 {
		t.Fatalf("expected exactly 1 local attempt (no fallback egress), got delta %d", llmCalls.Load()-callsBeforeOutage)
	}

	// Budget spend cap blocks unpriced calls pre-dispatch.
	doJSON(alphaH, alphaKey, http.MethodPut, "/api/v1/budget", map[string]any{"maxSpendUsdMicros": 100, "maxTokensPerDay": 1000}, http.StatusOK)
	callsBeforeBudget := llmCalls.Load()
	budgetWF := core.NewWorkflow("m04-budget", "Budget", "")
	budgetTask := core.NewTask("offline", "m04-budget", "decision.classify", "", map[string]any{"text": "invoice", "model": "local-m04"}, nil)
	budgetTask.Options = &core.ExecutionOptions{
		ModelPolicy: &core.ModelRoutingPolicy{ConnectionID: "alpha-offline", Privacy: "local_only"},
		Decision:    &core.DecisionSpec{Kind: "bool"},
	}
	if err := budgetWF.AddTask(budgetTask); err != nil {
		t.Fatal(err)
	}
	if err := alphaSrv.executor.Execute(ctx, budgetWF); err == nil || llmCalls.Load() != callsBeforeBudget {
		t.Fatalf("budget cap failed to block unpriced call pre-dispatch: calls=%d->%d err=%v", callsBeforeBudget, llmCalls.Load(), err)
	}

	// Restart recovery: InterruptRuns marks RUNNING -> INTERRUPTED while preserving QUEUED runs.
	now := time.Now().UTC()
	runRunning := store.WorkflowRecord{ID: "restart-run", Name: "Restart", Status: store.RunRunning, RunID: "r-running", CreatedAt: now, StartedAt: &now}
	if err := betaDB.CreateRun(ctx, store.RunRecord{ID: "r-running", WorkflowID: "restart-run", Status: store.RunQueued, CreatedAt: now, Definition: store.Definition{Workflow: runRunning}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := betaDB.StartRun(ctx, runRunning, nil); err != nil {
		t.Fatal(err)
	}
	runQueued := store.WorkflowRecord{ID: "restart-queued", Name: "Queued", Status: store.RunQueued, RunID: "r-queued", CreatedAt: now}
	if err := betaDB.CreateRun(ctx, store.RunRecord{ID: "r-queued", WorkflowID: "restart-queued", Status: store.RunQueued, CreatedAt: now, Definition: store.Definition{Workflow: runQueued}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if count, err := betaDB.InterruptRuns(ctx); err != nil || count != 1 {
		t.Fatalf("expected InterruptRuns=1, got %d (%v)", count, err)
	}
	if d, _ := betaDB.GetRun(ctx, "r-running"); d.Status != store.RunInterrupted {
		t.Fatalf("expected r-running INTERRUPTED, got %s", d.Status)
	}
	if d, _ := betaDB.GetRun(ctx, "r-queued"); d.Status != store.RunQueued {
		t.Fatalf("expected r-queued preserved as QUEUED, got %s", d.Status)
	}
	if betaSrv == nil {
		t.Fatal("unexpected nil beta server")
	}

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p50 := latencies[len(latencies)/2]
	p95 := latencies[len(latencies)-1]
	t.Logf("M04 benchmark workload completed: flows=%d p50=%s p95=%s sheets=%d slackPosts=%d llmCalls=%d",
		len(latencies), p50, p95, sheetsCalls.Load(), slackPosts.Load(), llmCalls.Load())
}
