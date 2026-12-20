package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestApprovalAttributionDigestAndEffectRBAC(t *testing.T) {
	providers.Register(fakeWorkflowProvider{})
	defer providers.Clear()
	server, storage := testServer(t)
	server.apiKey = "owner-secret-key"
	h := server.Routes()

	req := func(key, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test/api/v1"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}

	keys := map[string]string{}
	for _, role := range []string{"reader", "builder", "operator", "approver"} {
		res := req("owner-secret-key", "POST", "/members", `{"id":"`+role+`-id","role":"`+role+`","kind":"user"}`, 201)
		var grant struct{ Key string }
		if err := json.Unmarshal(res.Body.Bytes(), &grant); err != nil {
			t.Fatal(err)
		}
		keys[role] = grant.Key
	}

	// Builder creates a spend-gated workflow containing sensitive input keys.
	req(keys["builder"], "POST", "/workflows", `{
		"id":"publish-wf","name":"Publish",
		"tasks":[{
			"id":"post","name":"Publish post","provider":"r1-fake","model":"fake-model",
			"input":{"prompt":"release notes","api_key":"top-secret-value"},
			"requiresApproval":true,
			"options":{"action":{"category":"publish","operation":"site.publish","destination":"docs.example.com","scope":"site:write","idempotencyKey":"rel-1"}}
		}]
	}`, 201)

	// Operator launches execution.
	execRes := req(keys["operator"], "POST", "/workflows/publish-wf/execute", "", 202)
	var accepted struct{ RunID string }
	if err := json.Unmarshal(execRes.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	approval := awaitRunApproval(t, server.executor, accepted.RunID)

	// GET /approvals exposes operation/destination/scope and redacted preview without secret.
	listRes := req(keys["reader"], "GET", "/approvals", "", 200)
	var listed []store.ApprovalRecord
	if err := json.Unmarshal(listRes.Body.Bytes(), &listed); err != nil || len(listed) != 1 {
		t.Fatalf("pending approvals: %s (%v)", listRes.Body, err)
	}
	if listed[0].Operation != "site.publish" || listed[0].Destination != "docs.example.com" || listed[0].Scope != "site:write" {
		t.Fatalf("missing action metadata: %+v", listed[0])
	}
	if strings.Contains(listed[0].Preview, "top-secret-value") || !strings.Contains(listed[0].Preview, "[REDACTED]") {
		t.Fatalf("preview did not redact secret: %s", listed[0].Preview)
	}

	// Stale paramDigest is rejected with 409 Conflict.
	req(keys["approver"], "POST", "/workflows/publish-wf/tasks/post/approve",
		`{"approvalId":"`+approval.ID+`","paramDigest":"stale"}`, 409)

	// Approver approves with matching digest and reason.
	req(keys["approver"], "POST", "/workflows/publish-wf/tasks/post/approve",
		`{"approvalId":"`+approval.ID+`","paramDigest":"`+listed[0].ParamDigest+`","reason":"checked release"}`, 200)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := server.executor.Wait(ctx); err != nil {
		t.Fatal(err)
	}

	// Recreate server against same store to verify approval & effect durability across restart.
	restarted := newTestServer(t, storage)
	restarted.apiKey = "owner-secret-key"
	h = restarted.Routes()

	approvedRes := req(keys["reader"], "GET", "/approvals?status=APPROVED", "", 200)
	var approved []store.ApprovalRecord
	if err := json.Unmarshal(approvedRes.Body.Bytes(), &approved); err != nil || len(approved) != 1 {
		t.Fatalf("approved list after restart: %s (%v)", approvedRes.Body, err)
	}
	if approved[0].DecidedBy != "approver-id" || approved[0].Reason != "checked release" || approved[0].DecidedAt == nil {
		t.Fatalf("lost attribution across restart: %+v", approved[0])
	}

	// Invalid status filters return 400.
	req(keys["reader"], "GET", "/approvals?status=BOGUS", "", 400)
	req(keys["reader"], "GET", "/effects?status=BOGUS", "", 400)

	// Seed an uncertain effect and verify RBAC on POST /effects/{key}/resolve.
	if _, _, err := storage.BeginActionEffect(ctx, store.ActionEffect{
		IdempotencyKey: "uncertain-key-1", RunID: accepted.RunID, WorkflowID: "publish-wf", TaskID: "post",
		Category: "message", Operation: "slack.post", Destination: "slack:#ops", Scope: "chat:write", ParamDigest: "p1",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.FinishActionEffect(ctx, "uncertain-key-1", store.EffectUncertain, "", nil, "timeout"); err != nil {
		t.Fatal(err)
	}
	for _, denied := range []string{"reader", "builder", "operator"} {
		req(keys[denied], "GET", "/effects?status=UNCERTAIN", "", 200)
		req(keys[denied], "POST", "/effects/uncertain-key-1/resolve", `{"resolution":"applied","reason":"nope"}`, 403)
	}
	res := req(keys["approver"], "POST", "/effects/uncertain-key-1/resolve",
		`{"resolution":"applied","externalRef":"msg-99","reason":"verified in channel"}`, 200)
	var resolved store.ActionEffect
	if err := json.Unmarshal(res.Body.Bytes(), &resolved); err != nil {
		t.Fatal(err)
	}
	if resolved.Status != store.EffectResolved || resolved.ResolvedBy != "approver-id" || resolved.ExternalRef != "msg-99" || resolved.Resolution != store.ResolutionApplied {
		t.Fatalf("unexpected resolved effect: %+v", resolved)
	}
	// Resolving twice returns 409 Conflict.
	req(keys["approver"], "POST", "/effects/uncertain-key-1/resolve", `{"resolution":"not_applied"}`, 409)
}
