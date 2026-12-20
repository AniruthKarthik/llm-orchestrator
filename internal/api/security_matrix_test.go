package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurityMatrixRBACWorkerAndCrossWorkspaceIsolation(t *testing.T) {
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
	triggerKeys, err := ParseWorkflowTriggerKeys(`{"wf-1":"trigger-secret-value-00000000000000"}`, serverA.apiKey)
	if err != nil {
		t.Fatal(err)
	}
	serverA.SetWorkflowTriggerKeys(triggerKeys)

	hA, hB := serverA.Routes(), serverB.Routes()

	send := func(h http.Handler, key, method, path, body string) int {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}

	issue := func(id, role string) string {
		r := httptest.NewRequest("POST", "http://example.test/api/v1/members", strings.NewReader(`{"id":"`+id+`","role":"`+role+`","kind":"user"}`))
		r.Header.Set("Origin", "http://example.test")
		r.Header.Set("Authorization", "Bearer owner-a")
		w := httptest.NewRecorder()
		hA.ServeHTTP(w, r)
		if w.Code != 201 {
			t.Fatalf("create %s: %d %s", id, w.Code, w.Body)
		}
		var out struct{ Key string }
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out.Key
	}

	reader := issue("rd", "reader")
	builder := issue("bd", "builder")
	operator := issue("op", "operator")
	approver := issue("ap", "approver")

	// Register an external worker key in A.
	wReq := httptest.NewRequest("POST", "http://example.test/api/v1/workers", strings.NewReader(`{"id":"wk-a","actionType":"remote.test"}`))
	wReq.Header.Set("Origin", "http://example.test")
	wReq.Header.Set("Authorization", "Bearer owner-a")
	wRec := httptest.NewRecorder()
	hA.ServeHTTP(wRec, wReq)
	var wk struct{ WorkerKey string `json:"workerKey"` }
	_ = json.Unmarshal(wRec.Body.Bytes(), &wk)

	// External worker key MUST receive 403 on EVERY control-plane route across F01-G01.
	for _, route := range [][2]string{
		{"GET", "/api/v1/catalog/skills"},
		{"POST", "/api/v1/catalog/skills"},
		{"GET", "/api/v1/catalog/agents"},
		{"POST", "/api/v1/catalog/agents"},
		{"GET", "/api/v1/tools"},
		{"PUT", "/api/v1/tools/t1"},
		{"POST", "/api/v1/mcp"},
		{"GET", "/api/v1/a2a/agent"},
		{"POST", "/api/v1/a2a/tasks"},
		{"POST", "/api/v1/goals"},
		{"GET", "/api/v1/goals/missing"},
		{"GET", "/api/v1/models/connections"},
		{"PUT", "/api/v1/models/connections/m1"},
		{"POST", "/api/v1/models/route"},
		{"POST", "/api/v1/decisions/evaluate"},
		{"GET", "/api/v1/connectors"},
		{"POST", "/api/v1/connectors"},
		{"GET", "/api/v1/budget"},
		{"GET", "/api/v1/alerts"},
		{"GET", "/api/v1/metrics/export"},
	} {
		if code := send(hA, wk.WorkerKey, route[0], route[1], `{}`); code != 403 {
			t.Errorf("worker key %s %s got %d want 403", route[0], route[1], code)
		}
	}

	// Trigger key MUST receive 403 on non-trigger routes across O01-G01.
	trig := "trigger-secret-value-00000000000000"
	for _, route := range [][2]string{
		{"GET", "/api/v1/catalog/agents"},
		{"GET", "/api/v1/tools"},
		{"GET", "/api/v1/a2a/agent"},
		{"POST", "/api/v1/goals"},
		{"GET", "/api/v1/models/connections"},
		{"POST", "/api/v1/decisions/evaluate"},
		{"GET", "/api/v1/connectors"},
	} {
		if code := send(hA, trig, route[0], route[1], `{}`); code != 403 {
			t.Errorf("trigger key %s %s got %d want 403", route[0], route[1], code)
		}
	}

	// Role RBAC denials across O01-G01 mutating routes.
	checks := []struct {
		key    string
		method string
		path   string
		want   int
	}{
		{reader, "POST", "/api/v1/catalog/skills", 403},
		{operator, "POST", "/api/v1/catalog/skills", 403},
		{approver, "PUT", "/api/v1/tools/x", 403},
		{builder, "POST", "/api/v1/goals", 403},
		{approver, "POST", "/api/v1/goals", 403},
		{reader, "POST", "/api/v1/decisions/evaluate", 403},
		{builder, "POST", "/api/v1/decisions/evaluate", 403},
		{approver, "POST", "/api/v1/decisions/evaluate", 403},
		{reader, "PUT", "/api/v1/models/connections/m1", 403},
		{builder, "PUT", "/api/v1/models/connections/m1", 403},
		{operator, "PUT", "/api/v1/models/connections/m1", 403},
		{operator, "DELETE", "/api/v1/models/connections/m1", 403},
		{operator, "POST", "/api/v1/models/connections/m1/verify", 403},
		{reader, "POST", "/api/v1/connectors", 403},
		{builder, "POST", "/api/v1/connectors", 403},
		{approver, "POST", "/api/v1/connectors", 403},
		{reader, "GET", "/api/v1/models/connections", 200},
		{reader, "GET", "/api/v1/connectors", 200},
		{reader, "GET", "/api/v1/tools", 200},
		{reader, "GET", "/api/v1/catalog/agents", 200},
		{reader, "GET", "/api/v1/a2a/agent", 200},
	}
	for _, c := range checks {
		if code := send(hA, c.key, c.method, c.path, `{}`); code != c.want {
			t.Errorf("%s %s (key len %d) got %d want %d", c.method, c.path, len(c.key), code, c.want)
		}
	}

	// Cross-workspace isolation on O01-O05-G01 resources.
	if code := send(hA, "owner-a", "POST", "/api/v1/catalog/skills", `{"id":"sk-a","name":"Skill A","instructions":"secret-a"}`); code != 201 {
		t.Fatalf("seed skill A: %d", code)
	}
	if code := send(hA, "owner-a", "PUT", "/api/v1/tools/tool-a", `{"method":"GET","baseUrl":"https://api.example.com","allowedHosts":["api.example.com"]}`); code != 200 {
		t.Fatalf("seed tool A: %d", code)
	}
	if code := send(hA, "owner-a", "PUT", "/api/v1/models/connections/conn-a", `{"provider":"local","endpoint":"http://127.0.0.1:11434/v1","enabled":true}`); code != 200 {
		t.Fatalf("seed model conn A: %d", code)
	}
	if code := send(hA, "owner-a", "POST", "/api/v1/connectors", `{"id":"c-a","provider":"google_workspace","grantType":"team","authUrl":"https://accounts.google.com/o/oauth2/v2/auth","tokenUrl":"https://oauth2.googleapis.com/token","clientId":"cid","requestedScopes":["drive.readonly"]}`); code != 201 {
		t.Fatalf("seed connector A: %d", code)
	}
	// Workspace A owner key is rejected by B (401), and B's own owner sees none of A's records.
	if code := send(hB, "owner-a", "GET", "/api/v1/tools", ""); code != 401 {
		t.Fatalf("owner-a accepted by workspace B: %d", code)
	}
	for _, p := range []string{"/api/v1/catalog/skills/sk-a/versions", "/api/v1/tools/tool-a", "/api/v1/models/connections/conn-a", "/api/v1/connectors/c-a"} {
		if code := send(hB, "owner-b", "GET", p, ""); code != 404 && code != 200 {
			t.Fatalf("workspace B %s unexpected status %d", p, code)
		} else if code == 200 && p != "/api/v1/catalog/skills/sk-a/versions" {
			t.Fatalf("workspace B read workspace A record %s", p)
		}
	}
	// Confirm B's catalog skills list does not contain sk-a.
	r := httptest.NewRequest("GET", "http://example.test/api/v1/catalog/skills", nil)
	r.Header.Set("Authorization", "Bearer owner-b")
	w := httptest.NewRecorder()
	hB.ServeHTTP(w, r)
	if strings.Contains(w.Body.String(), "sk-a") {
		t.Fatalf("workspace B saw workspace A skill: %s", w.Body)
	}
}
