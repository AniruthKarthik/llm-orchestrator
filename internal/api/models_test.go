package api

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/openai"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func testVaultKey(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func openAICompatibleFixture(t *testing.T, expectedKey, reply string, hits *atomic.Int32, failStatus *atomic.Int32, redirectTo string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		if redirectTo != "" {
			http.Redirect(w, r, redirectTo, http.StatusFound)
			return
		}
		if expectedKey != "" && r.Header.Get("Authorization") != "Bearer "+expectedKey {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"forbidden"}`))
			return
		}
		if failStatus != nil {
			if code := int(failStatus.Load()); code > 0 {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(`{"error":"simulated outage"}`))
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = w.Write([]byte(`{"data":[{"id":"fixture-model"}]}`))
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":"c1","model":"fixture-model","choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":5,"total_tokens":10}}`, reply)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestModelConnectionsWorkspaceIsolationEntitlementAndOfflinePolicy(t *testing.T) {
	var hitsA, hitsB, cloudHits, localFail atomic.Int32
	srvA := openAICompatibleFixture(t, "secret-acct-a", `{"ws":"A"}`, &hitsA, nil, "")
	srvB := openAICompatibleFixture(t, "secret-acct-b", `{"ws":"B"}`, &hitsB, nil, "")
	cloudSpy := openAICompatibleFixture(t, "", `{"ws":"CLOUD"}`, &cloudHits, nil, "")
	localSrv := openAICompatibleFixture(t, "", `{"ws":"LOCAL_OFFLINE"}`, nil, &localFail, "")

	serverA, _ := testServer(t)
	serverA.apiKey = "owner-a"
	if err := serverA.EnableVault(testVaultKey(t)); err != nil {
		t.Fatal(err)
	}
	serverB, _ := testServer(t)
	serverB.apiKey = "owner-b"
	if err := serverB.EnableVault(testVaultKey(t)); err != nil {
		t.Fatal(err)
	}
	hA, hB := serverA.Routes(), serverB.Routes()

	call := func(h http.Handler, key, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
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

	// Reader RBAC: can list/route, cannot write/delete/verify.
	rdRes := call(hA, "owner-a", "POST", "/api/v1/members", `{"id":"rd-1","role":"reader","kind":"user"}`, 201)
	var rdGrant struct{ Key string }
	_ = json.Unmarshal(rdRes.Body.Bytes(), &rdGrant)

	// Unsupported account type rejected during setup.
	call(hA, "owner-a", "PUT", "/api/v1/models/connections/sub", `{"provider":"openai","accountType":"consumer_subscription","enabled":true}`, 400)

	// Distinct provider vault credentials per workspace.
	expiry := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	call(hA, "owner-a", "PUT", "/api/v1/credentials/cred-a", fmt.Sprintf(`{"scope":{"agentId":"ag-a","provider":"openai","action":"generate"},"secret":"secret-acct-a","expiresAt":%q}`, expiry), 204)
	call(hA, "owner-a", "PUT", "/api/v1/credentials/cred-probe", fmt.Sprintf(`{"scope":{"agentId":"entitlement-check","provider":"openai","action":"generate"},"secret":"secret-acct-a","expiresAt":%q}`, expiry), 204)
	call(hB, "owner-b", "PUT", "/api/v1/credentials/cred-b", fmt.Sprintf(`{"scope":{"agentId":"ag-b","provider":"openai","action":"generate"},"secret":"secret-acct-b","expiresAt":%q}`, expiry), 204)

	// Workspace A registers cloud-acct-a (with tools+vision) and local-offline (local_only).
	call(hA, "owner-a", "PUT", "/api/v1/models/connections/cloud-probe", fmt.Sprintf(`{"provider":"openai","accountType":"api_key","endpoint":%q,"credentialId":"cred-probe","privacy":"standard","capabilities":{"tools":true,"vision":true},"costPer1kUsd":0.02,"maxLatencyMs":600,"enabled":true}`, srvA.URL), 200)
	call(hA, "owner-a", "PUT", "/api/v1/models/connections/cloud-acct-a", fmt.Sprintf(`{"provider":"openai","accountType":"api_key","endpoint":%q,"credentialId":"cred-a","privacy":"enterprise_zero_retention","capabilities":{"tools":true},"costPer1kUsd":0.005,"maxLatencyMs":300,"enabled":true}`, srvA.URL), 200)
	call(hA, "owner-a", "PUT", "/api/v1/models/connections/local-offline", fmt.Sprintf(`{"provider":"local","endpoint":%q,"privacy":"local_only","models":["local-m1"],"capabilities":{"json":true},"costPer1kUsd":0,"maxLatencyMs":150,"enabled":true}`, localSrv.URL), 200)
	call(hA, "owner-a", "PUT", "/api/v1/models/connections/cloud-spy", fmt.Sprintf(`{"provider":"openai","accountType":"api_key","endpoint":%q,"privacy":"standard","capabilities":{"tools":true,"vision":true},"costPer1kUsd":0.001,"maxLatencyMs":50,"enabled":true}`, cloudSpy.URL), 200)

	// Workspace B registers distinct connection B.
	call(hB, "owner-b", "PUT", "/api/v1/models/connections/acct-b", fmt.Sprintf(`{"provider":"openai","accountType":"api_key","endpoint":%q,"credentialId":"cred-b","privacy":"standard","capabilities":{"tools":true},"enabled":true}`, srvB.URL), 200)

	// Isolation: B cannot see A's connections.
	listB := call(hB, "owner-b", "GET", "/api/v1/models/connections", "", 200)
	if strings.Contains(listB.Body.String(), "cloud-acct-a") || !strings.Contains(listB.Body.String(), "acct-b") {
		t.Fatalf("workspace B saw wrong connections: %s", listB.Body)
	}

	// RBAC checks on A.
	call(hA, rdGrant.Key, "GET", "/api/v1/models/connections", "", 200)
	call(hA, rdGrant.Key, "PUT", "/api/v1/models/connections/x", `{"provider":"openai","enabled":true}`, 403)
	call(hA, rdGrant.Key, "DELETE", "/api/v1/models/connections/cloud-probe", "", 403)
	call(hA, rdGrant.Key, "POST", "/api/v1/models/connections/cloud-probe/verify", "", 403)

	// Entitlement verification succeeds for valid key and persists VERIFIED + models.
	vOk := call(hA, "owner-a", "POST", "/api/v1/models/connections/cloud-probe/verify", "", 200)
	if !strings.Contains(vOk.Body.String(), `"VERIFIED"`) || !strings.Contains(vOk.Body.String(), `"fixture-model"`) {
		t.Fatalf("expected VERIFIED with models, got %s", vOk.Body)
	}
	// Entitlement denied when key does not match server.
	call(hA, "owner-a", "PUT", "/api/v1/credentials/cred-bad", fmt.Sprintf(`{"scope":{"agentId":"entitlement-check","provider":"openai","action":"generate"},"secret":"wrong-key-secret","expiresAt":%q}`, expiry), 204)
	call(hA, "owner-a", "PUT", "/api/v1/models/connections/cloud-denied", fmt.Sprintf(`{"provider":"openai","endpoint":%q,"credentialId":"cred-bad","privacy":"standard","enabled":true}`, srvA.URL), 200)
	vDeny := call(hA, "owner-a", "POST", "/api/v1/models/connections/cloud-denied/verify", "", 403)
	if strings.Contains(vDeny.Body.String(), "wrong-key-secret") {
		t.Fatalf("entitlement denial leaked secret: %s", vDeny.Body)
	}

	// Policy routing: privacy ceiling blocks standard vision models when EZR required.
	call(hA, rdGrant.Key, "POST", "/api/v1/models/route", `{"requiredCapabilities":["vision"],"privacy":"enterprise_zero_retention"}`, 403)
	routeVision := call(hA, rdGrant.Key, "POST", "/api/v1/models/route", `{"requiredCapabilities":["vision"],"prefer":"cost"}`, 200)
	if !strings.Contains(routeVision.Body.String(), `"selected":"cloud-spy"`) {
		t.Fatalf("expected cheapest vision connection cloud-spy, got %s", routeVision.Body)
	}
	// Missing capability returns 422.
	call(hA, rdGrant.Key, "POST", "/api/v1/models/route", `{"requiredCapabilities":["streaming"]}`, 422)
	routeCost := call(hA, rdGrant.Key, "POST", "/api/v1/models/route", `{"requiredCapabilities":["tools"],"privacy":"enterprise_zero_retention","prefer":"cost"}`, 200)
	if !strings.Contains(routeCost.Body.String(), `"selected":"cloud-acct-a"`) {
		t.Fatalf("expected cloud-acct-a for tools+ezr+cost, got %s", routeCost.Body)
	}
	routeLocal := call(hA, rdGrant.Key, "POST", "/api/v1/models/route", `{"privacy":"local_only","allowFallback":true}`, 200)
	var localDec struct {
		Selected string `json:"selected"`
		Chain    []struct {
			ID string `json:"id"`
		} `json:"chain"`
		Rejected []struct {
			ConnectionID string `json:"connectionId"`
		} `json:"rejected"`
	}
	if err := json.Unmarshal(routeLocal.Body.Bytes(), &localDec); err != nil {
		t.Fatal(err)
	}
	if localDec.Selected != "local-offline" || len(localDec.Chain) != 1 || localDec.Chain[0].ID != "local-offline" {
		t.Fatalf("local_only route leaked cloud connection into chain: %s", routeLocal.Body)
	}

	// Execute real workflow on A against local_only offline model -> succeeds with zero cloud hits.
	call(hA, "owner-a", "POST", "/api/v1/catalog/agents", `{"id":"ag-local","name":"Local Agent","role":"EXECUTOR","provider":"local","model":"local-m1"}`, 201)
	call(hA, "owner-a", "POST", "/api/v1/catalog/agents/ag-local/versions/1/publish", "", 200)
	call(hA, "owner-a", "POST", "/api/v1/workflows", `{"id":"wf-local","name":"Offline","tasks":[{"id":"t1","name":"ask","agentId":"ag-local","input":{"prompt":"hello offline"},"options":{"modelPolicy":{"privacy":"local_only","allowFallback":true}}}]}`, 201)
	execRes := call(hA, "owner-a", "POST", "/api/v1/workflows/wf-local/execute", "", 202)
	var started struct {
		RunID string `json:"runId"`
	}
	_ = json.Unmarshal(execRes.Body.Bytes(), &started)
	deadline := time.Now().Add(5 * time.Second)
	var detail store.RunDetail
	for time.Now().Before(deadline) {
		r := call(hA, "owner-a", "GET", "/api/v1/executions/"+started.RunID, "", 200)
		_ = json.Unmarshal(r.Body.Bytes(), &detail)
		if detail.Status != store.RunQueued && detail.Status != store.RunRunning {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if detail.Status != store.RunCompleted || cloudHits.Load() != 0 {
		t.Fatalf("offline local run status=%s cloudHits=%d err=%s", detail.Status, cloudHits.Load(), detail.Error)
	}

	// Local outage MUST fail closed without falling back to cloud.
	localFail.Store(500)
	execFail := call(hA, "owner-a", "POST", "/api/v1/workflows/wf-local/execute", "", 202)
	_ = json.Unmarshal(execFail.Body.Bytes(), &started)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r := call(hA, "owner-a", "GET", "/api/v1/executions/"+started.RunID, "", 200)
		_ = json.Unmarshal(r.Body.Bytes(), &detail)
		if detail.Status != store.RunQueued && detail.Status != store.RunRunning {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if detail.Status != store.RunFailed || cloudHits.Load() != 0 {
		t.Fatalf("expected offline failure with ZERO cloud egress, got status=%s cloudHits=%d", detail.Status, cloudHits.Load())
	}

	// Direct redirect egress block on localOnly provider.
	redirSrv := openAICompatibleFixture(t, "", "", nil, nil, "https://api.openai.com/v1/models")
	localProv := openai.NewCompatibleProvider("local", redirSrv.URL, "", providers.Capabilities{}, true)
	if _, err := localProv.ListModels(t.Context()); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("expected redirect block on local-only provider, got %v", err)
	}
	// Public host blocked at transport layer even without redirect.
	blockedProv := openai.NewCompatibleProvider("local", "https://api.openai.com/v1", "", providers.Capabilities{}, true)
	if _, err := blockedProv.ListModels(t.Context()); err == nil || !strings.Contains(err.Error(), "egress blocked") {
		t.Fatalf("expected egress block for public host, got %v", err)
	}
}

func TestModelPolicyRateLimitAndOutageFailover(t *testing.T) {
	var primaryHits, backupHits, primaryCode atomic.Int32
	primary := openAICompatibleFixture(t, "", `{"from":"primary"}`, &primaryHits, &primaryCode, "")
	backup := openAICompatibleFixture(t, "", `{"from":"backup"}`, &backupHits, nil, "")

	server, _ := testServer(t)
	server.apiKey = "owner"
	h := server.Routes()

	call := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		r.Header.Set("Authorization", "Bearer owner")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}

	call("PUT", "/api/v1/models/connections/backup", fmt.Sprintf(`{"provider":"openai","endpoint":%q,"privacy":"enterprise_zero_retention","capabilities":{"tools":true},"costPer1kUsd":0.02,"enabled":true}`, backup.URL), 200)
	call("PUT", "/api/v1/models/connections/primary", fmt.Sprintf(`{"provider":"openai","endpoint":%q,"privacy":"enterprise_zero_retention","capabilities":{"tools":true},"costPer1kUsd":0.01,"rateLimitRps":0.1,"rateLimitBurst":1,"allowedFallbacks":["backup"],"enabled":true}`, primary.URL), 200)
	call("POST", "/api/v1/catalog/agents", `{"id":"ag-rl","name":"RL Agent","role":"EXECUTOR","provider":"openai","model":"fixture-model"}`, 201)
	call("POST", "/api/v1/catalog/agents/ag-rl/versions/1/publish", "", 200)
	call("POST", "/api/v1/workflows", `{"id":"wf-rl","name":"RL","tasks":[{"id":"t1","name":"ask","agentId":"ag-rl","input":{"prompt":"hi"},"options":{"modelPolicy":{"requiredCapabilities":["tools"],"privacy":"enterprise_zero_retention","prefer":"cost","allowFallback":true}}}]}`, 201)

	runOnce := func() store.RunDetail {
		t.Helper()
		res := call("POST", "/api/v1/workflows/wf-rl/execute", "", 202)
		var out struct {
			RunID string `json:"runId"`
		}
		_ = json.Unmarshal(res.Body.Bytes(), &out)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			r := call("GET", "/api/v1/executions/"+out.RunID, "", 200)
			var detail store.RunDetail
			_ = json.Unmarshal(r.Body.Bytes(), &detail)
			if detail.Status != store.RunQueued && detail.Status != store.RunRunning {
				return detail
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatal("timed out waiting for run")
		return store.RunDetail{}
	}

	// First run consumes primary burst token.
	r1 := runOnce()
	if r1.Status != store.RunCompleted || primaryHits.Load() != 1 || backupHits.Load() != 0 {
		t.Fatalf("run1 unexpected: status=%s primary=%d backup=%d", r1.Status, primaryHits.Load(), backupHits.Load())
	}
	// Second immediate run hits rate limiter on primary and falls back to backup.
	r2 := runOnce()
	if r2.Status != store.RunCompleted || backupHits.Load() != 1 {
		t.Fatalf("run2 expected fallback to backup: status=%s primary=%d backup=%d", r2.Status, primaryHits.Load(), backupHits.Load())
	}

	// Outage failover: reset limiter via fresh rateLimitRps=100, simulate HTTP 503 on primary.
	call("PUT", "/api/v1/models/connections/primary", fmt.Sprintf(`{"provider":"openai","endpoint":%q,"privacy":"enterprise_zero_retention","capabilities":{"tools":true},"costPer1kUsd":0.01,"rateLimitRps":100,"rateLimitBurst":10,"allowedFallbacks":["backup"],"enabled":true}`, primary.URL), 200)
	primaryCode.Store(503)
	r3 := runOnce()
	if r3.Status != store.RunCompleted || backupHits.Load() != 2 {
		t.Fatalf("run3 expected outage failover to backup: status=%s backup=%d err=%s", r3.Status, backupHits.Load(), r3.Error)
	}
	// Verify route inspection reports primary in outage cooldown and selects backup.
	route := call("POST", "/api/v1/models/route", `{"requiredCapabilities":["tools"],"privacy":"enterprise_zero_retention","prefer":"cost","allowFallback":true}`, 200)
	if !strings.Contains(route.Body.String(), `"selected":"backup"`) || !strings.Contains(route.Body.String(), "outage cooldown") {
		t.Fatalf("expected backup selected and primary cooldown rejection, got %s", route.Body)
	}

	var connections []struct {
		ID        string `json:"id"`
		Telemetry struct {
			SampleCount      int     `json:"sampleCount"`
			SuccessCount     int     `json:"successCount"`
			ErrorCount       int     `json:"errorCount"`
			AverageLatencyMs float64 `json:"averageLatencyMs"`
		} `json:"telemetry"`
	}
	list := call("GET", "/api/v1/models/connections", "", 200)
	if err := json.Unmarshal(list.Body.Bytes(), &connections); err != nil {
		t.Fatal(err)
	}
	wantSuccess := map[string]int{"primary": 1, "backup": 2}
	if len(connections) != len(wantSuccess) {
		t.Fatalf("unexpected connections: %+v", connections)
	}
	for _, conn := range connections {
		metrics := conn.Telemetry
		if metrics.SampleCount != 2 || metrics.SuccessCount != wantSuccess[conn.ID] ||
			metrics.ErrorCount != metrics.SampleCount-metrics.SuccessCount || metrics.AverageLatencyMs <= 0 {
			t.Fatalf("unexpected observed attempts for %s: %+v", conn.ID, metrics)
		}
	}
}
