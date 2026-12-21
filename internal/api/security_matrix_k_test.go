package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurityMatrixG07ThroughK03Endpoints(t *testing.T) {
	srvA, _ := testServer(t)
	srvA.apiKey = "owner-a"
	if err := srvA.EnableVault(testVaultKey(t)); err != nil {
		t.Fatal(err)
	}
	srvB, _ := testServer(t)
	srvB.apiKey = "owner-b"
	trigKeys, err := ParseWorkflowTriggerKeys(`{"wf-1":"trigger-k-secret-value-0000000000000"}`, srvA.apiKey)
	if err != nil {
		t.Fatal(err)
	}
	srvA.SetWorkflowTriggerKeys(trigKeys)
	hA, hB := srvA.Routes(), srvB.Routes()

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
		var out struct{ Key string }
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out.Key
	}

	reader := issue("rd-k", "reader")
	builder := issue("bd-k", "builder")
	operator := issue("op-k", "operator")
	approver := issue("ap-k", "approver")

	wReq := httptest.NewRequest("POST", "http://example.test/api/v1/workers", strings.NewReader(`{"id":"wk-k","actionType":"remote.k"}`))
	wReq.Header.Set("Origin", "http://example.test")
	wReq.Header.Set("Authorization", "Bearer owner-a")
	wRec := httptest.NewRecorder()
	hA.ServeHTTP(wRec, wReq)
	var wk struct{ WorkerKey string `json:"workerKey"` }
	_ = json.Unmarshal(wRec.Body.Bytes(), &wk)

	// Unauthenticated requests rejected with 401 across all protected G07-K03 routes.
	protected := [][2]string{
		{"GET", "/api/v1/channels/identities"},
		{"PUT", "/api/v1/channels/identities/slack/U1"},
		{"GET", "/api/v1/memories"},
		{"POST", "/api/v1/memories"},
		{"POST", "/api/v1/memories/prune"},
		{"GET", "/api/v1/schedules"},
		{"POST", "/api/v1/schedules"},
		{"POST", "/api/v1/schedules/s1/pause"},
		{"POST", "/api/v1/schedules/s1/resume"},
		{"POST", "/api/v1/schedules/s1/trigger"},
		{"GET", "/api/v1/schedules/s1/deliveries"},
		{"GET", "/api/v1/triggers"},
		{"POST", "/api/v1/triggers"},
		{"POST", "/api/v1/triggers/t1/renew"},
		{"GET", "/api/v1/triggers/t1/deliveries"},
	}
	for _, rt := range protected {
		if code := send(hA, "", rt[0], rt[1], `{}`); code != 401 {
			t.Errorf("unauth %s %s got %d want 401", rt[0], rt[1], code)
		}
		if code := send(hA, wk.WorkerKey, rt[0], rt[1], `{}`); code != 403 {
			t.Errorf("worker key %s %s got %d want 403", rt[0], rt[1], code)
		}
		if code := send(hA, "trigger-k-secret-value-0000000000000", rt[0], rt[1], `{}`); code != 403 {
			t.Errorf("trigger key %s %s got %d want 403", rt[0], rt[1], code)
		}
	}

	// Role boundary checks.
	for _, tc := range []struct {
		role, key, method, path string
		want                    int
	}{
		{"operator", operator, "PUT", "/api/v1/channels/identities/slack/U1", 403},
		{"builder", builder, "PUT", "/api/v1/channels/identities/slack/U1", 403},
		{"approver", approver, "GET", "/api/v1/channels/identities", 403},
		{"reader", reader, "POST", "/api/v1/memories", 403},
		{"operator", operator, "POST", "/api/v1/memories", 403},
		{"approver", approver, "DELETE", "/api/v1/memories/m1", 403},
		{"builder", builder, "POST", "/api/v1/memories/prune", 403},
		{"reader", reader, "POST", "/api/v1/schedules", 403},
		{"builder", builder, "POST", "/api/v1/schedules", 403},
		{"approver", approver, "POST", "/api/v1/schedules/s1/pause", 403},
		{"reader", reader, "POST", "/api/v1/triggers", 403},
		{"builder", builder, "POST", "/api/v1/triggers", 403},
		{"approver", approver, "POST", "/api/v1/triggers/t1/renew", 403},
	} {
		if code := send(hA, tc.key, tc.method, tc.path, `{}`); code != tc.want {
			t.Errorf("%s %s %s got %d want %d", tc.role, tc.method, tc.path, code, tc.want)
		}
	}

	// Cross-workspace isolation: schedules/triggers created in A are invisible in B.
	if code := send(hA, "owner-a", "POST", "/api/v1/workflows", `{"id":"wf-iso","name":"Iso","tasks":[{"id":"t1","name":"file.create","input":{"name":"i.txt","mediaType":"text/plain","content":"x"}}]}`); code != 201 {
		t.Fatalf("create workflow in A got %d", code)
	}
	if code := send(hA, "owner-a", "POST", "/api/v1/schedules", `{"id":"sc-iso","workflowId":"wf-iso","kind":"interval","intervalSeconds":60,"enabled":true}`); code != 201 {
		t.Fatalf("create schedule in A got %d", code)
	}
	if code := send(hA, "owner-a", "POST", "/api/v1/triggers", `{"id":"tr-iso","source":"webhook","workflowId":"wf-iso","secretRef":"sec-iso","enabled":true}`); code != 201 {
		t.Fatalf("create trigger in A got %d", code)
	}
	if code := send(hB, "owner-b", "GET", "/api/v1/schedules/sc-iso", ""); code != 404 {
		t.Errorf("workspace B saw workspace A schedule: %d", code)
	}
	if code := send(hB, "owner-b", "GET", "/api/v1/triggers/tr-iso", ""); code != 404 {
		t.Errorf("workspace B saw workspace A trigger: %d", code)
	}
}
