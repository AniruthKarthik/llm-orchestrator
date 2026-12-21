package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestResearchAndCRMApprovalGatesEndToEndAPI(t *testing.T) {
	var resCalls, crmCalls atomic.Int32
	const token = "api-crm-secret-999"

	resSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		resCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"name":"Grace Hopper","company":"Navy","email":"grace@navy.test"}]`))
	}))
	defer resSrv.Close()
	ru, _ := url.Parse(resSrv.URL)

	crmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		crmCalls.Add(1)
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"stale etag"}`))
	}))
	defer crmSrv.Close()

	server, storage := testServer(t)
	server.apiKey = "owner-key"
	if err := server.EnableVault(testVaultKey(t)); err != nil {
		t.Fatal(err)
	}
	h := server.Routes()

	call := func(key, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}

	apRes := call("owner-key", "POST", "/api/v1/members", `{"id":"ap-b","role":"approver","kind":"user"}`, 201)
	var ap struct{ Key string }
	_ = json.Unmarshal(apRes.Body.Bytes(), &ap)

	exp := time.Now().UTC().Add(time.Hour)
	_ = server.vault.PutConnectorGrant(t.Context(), "conn-crm", "", "generic_oauth", secrets.OAuthTokenBundle{
		AccessToken: token, ExpiresAt: exp, Scopes: []string{"crm.read", "crm.write"},
	})
	_, _ = storage.PutConnectorGrant(t.Context(), store.ConnectorGrant{
		ID: "crm-1", Provider: "generic_oauth", GrantType: store.GrantTeam,
		AuthURL: "https://crm.test/auth", TokenURL: "https://crm.test/token",
		ClientID: "cid", CredentialID: "conn-crm",
		RequestedScopes: []string{"crm.read", "crm.write"}, GrantedScopes: []string{"crm.read", "crm.write"},
		Status: store.ConnectorConnected, ExpiresAt: &exp,
	})

	// 1. research.collect approval gate blocks HTTP until approved, then exports CSV.
	resWF := fmt.Sprintf(`{"id":"wf-res-api","name":"Research","tasks":[{"id":"r1","name":"research.collect","requiresApproval":true,"input":{"sources":[%q],"allowedHosts":[%q],"allowLoopbackTest":true,"dataUse":"lead_research","storeInMemory":true,"exportFormat":"csv"}}]}`, resSrv.URL, ru.Host)
	call("owner-key", "POST", "/api/v1/workflows", resWF, 201)
	er1 := call("owner-key", "POST", "/api/v1/workflows/wf-res-api/execute", "", 202)
	var s1 struct{ RunID string `json:"runId"` }
	_ = json.Unmarshal(er1.Body.Bytes(), &s1)

	var pending []store.ApprovalRecord
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_ = json.Unmarshal(call(ap.Key, "GET", "/api/v1/approvals?status=PENDING", "", 200).Body.Bytes(), &pending)
		if len(pending) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(pending) != 1 || resCalls.Load() != 0 {
		t.Fatalf("expected 1 pending approval and 0 HTTP calls before approval, got len=%d calls=%d", len(pending), resCalls.Load())
	}
	call(ap.Key, "POST", "/api/v1/workflows/wf-res-api/tasks/r1/approve", fmt.Sprintf(`{"approvalId":%q}`, pending[0].ID), 200)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(call("owner-key", "GET", "/api/v1/executions/"+s1.RunID+"/status", "", 200).Body.String(), `"COMPLETED"`) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if resCalls.Load() != 1 {
		t.Fatalf("expected 1 research fetch after approval, got %d", resCalls.Load())
	}

	// 2. crm.upsert approval preview redacts secrets, and 409 conflict fails the run cleanly.
	crmWF := fmt.Sprintf(`{"id":"wf-crm-api","name":"CRM Upsert","tasks":[{"id":"c1","name":"crm.upsert","requiresApproval":true,"input":{"connectorId":"crm-1","baseUrl":%q,"contactId":"c1","expectedEtag":"stale","fields":{"note":"Bearer %s"}}}]}`, crmSrv.URL, token)
	call("owner-key", "POST", "/api/v1/workflows", crmWF, 201)
	er2 := call("owner-key", "POST", "/api/v1/workflows/wf-crm-api/execute", "", 202)
	var s2 struct{ RunID string `json:"runId"` }
	_ = json.Unmarshal(er2.Body.Bytes(), &s2)

	pending = nil
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_ = json.Unmarshal(call(ap.Key, "GET", "/api/v1/approvals?status=PENDING", "", 200).Body.Bytes(), &pending)
		if len(pending) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(pending) != 1 || strings.Contains(pending[0].Preview, token) {
		t.Fatalf("unexpected CRM approval preview: %+v", pending)
	}
	call(ap.Key, "POST", "/api/v1/workflows/wf-crm-api/tasks/c1/approve", fmt.Sprintf(`{"approvalId":%q}`, pending[0].ID), 200)
	deadline = time.Now().Add(3 * time.Second)
	failed := false
	for time.Now().Before(deadline) {
		if strings.Contains(call("owner-key", "GET", "/api/v1/executions/"+s2.RunID+"/status", "", 200).Body.String(), `"FAILED"`) {
			failed = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !failed || crmCalls.Load() != 1 {
		t.Fatalf("expected FAILED run on CRM 409 conflict (calls=%d)", crmCalls.Load())
	}
	// Precondition conflict (409) is definitively not applied: must NOT create a false UNCERTAIN effect.
	if unc := call(ap.Key, "GET", "/api/v1/effects?status=UNCERTAIN", "", 200); strings.TrimSpace(unc.Body.String()) != "[]" {
		t.Fatalf("409 conflict must not be marked UNCERTAIN, got %s", unc.Body)
	}
	if fld := call(ap.Key, "GET", "/api/v1/effects?status=FAILED", "", 200); !strings.Contains(fld.Body.String(), `"FAILED"`) {
		t.Fatalf("expected FAILED action effect on 409 conflict, got %s", fld.Body)
	}
}

