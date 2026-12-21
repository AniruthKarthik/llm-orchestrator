package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurityMatrixK04AndB03Endpoints(t *testing.T) {
	srvA, _ := testServer(t)
	srvA.apiKey = "owner-a"
	srvB, _ := testServer(t)
	srvB.apiKey = "owner-b"
	trigKeys, err := ParseWorkflowTriggerKeys(`{"wf-1":"trigger-kb-secret-value-000000000000"}`, srvA.apiKey)
	if err != nil {
		t.Fatal(err)
	}
	srvA.SetWorkflowTriggerKeys(trigKeys)
	hA, hB := srvA.Routes(), srvB.Routes()

	send := func(h http.Handler, key, method, path, body string) int {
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

	reader := issue("rd-kb", "reader")
	operator := issue("op-kb", "operator")
	approver := issue("ap-kb", "approver")

	wReq := httptest.NewRequest("POST", "http://example.test/api/v1/workers", strings.NewReader(`{"id":"wk-kb","actionType":"remote.kb"}`))
	wReq.Header.Set("Origin", "http://example.test")
	wReq.Header.Set("Authorization", "Bearer owner-a")
	wRec := httptest.NewRecorder()
	hA.ServeHTTP(wRec, wReq)
	var wk struct{ WorkerKey string `json:"workerKey"` }
	_ = json.Unmarshal(wRec.Body.Bytes(), &wk)

	routes := [][2]string{
		{"GET", "/api/v1/knowledge/documents"},
		{"POST", "/api/v1/knowledge/documents"},
		{"POST", "/api/v1/knowledge/documents/d1/status"},
		{"DELETE", "/api/v1/knowledge/documents/d1"},
		{"POST", "/api/v1/knowledge/search"},
		{"GET", "/api/v1/social/capabilities"},
	}
	for _, rt := range routes {
		if code := send(hA, "", rt[0], rt[1], `{}`); code != 401 {
			t.Errorf("unauth %s %s got %d want 401", rt[0], rt[1], code)
		}
		if code := send(hA, wk.WorkerKey, rt[0], rt[1], `{}`); code != 403 {
			t.Errorf("worker %s %s got %d want 403", rt[0], rt[1], code)
		}
		if code := send(hA, "trigger-kb-secret-value-000000000000", rt[0], rt[1], `{}`); code != 403 {
			t.Errorf("trigger %s %s got %d want 403", rt[0], rt[1], code)
		}
	}

	for _, tc := range []struct {
		key, method, path string
		want              int
	}{
		{reader, "POST", "/api/v1/knowledge/documents", 403},
		{operator, "POST", "/api/v1/knowledge/documents", 403},
		{approver, "DELETE", "/api/v1/knowledge/documents/d1", 403},
		{reader, "POST", "/api/v1/knowledge/documents/d1/status", 403},
		{operator, "POST", "/api/v1/knowledge/documents/d1/status", 403},
	} {
		if code := send(hA, tc.key, tc.method, tc.path, `{}`); code != tc.want {
			t.Errorf("%s %s got %d want %d", tc.method, tc.path, code, tc.want)
		}
	}

	// Cross-workspace knowledge isolation.
	if code := send(hA, "owner-a", "POST", "/api/v1/knowledge/documents", `{"sourceType":"manual","sourceId":"m-iso","text":"alpha secret tenant a"}`); code != 201 {
		t.Fatalf("index in tenant A got %d", code)
	}
	if code := send(hB, "owner-b", "POST", "/api/v1/knowledge/search", `{"query":"alpha secret"}`); code != 200 {
		t.Fatalf("search in tenant B got %d", code)
	}
	r := httptest.NewRequest("POST", "http://example.test/api/v1/knowledge/search", strings.NewReader(`{"query":"alpha secret"}`))
	r.Header.Set("Origin", "http://example.test")
	r.Header.Set("Authorization", "Bearer owner-b")
	w := httptest.NewRecorder()
	hB.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), `"evidence":false`) {
		t.Fatalf("tenant B leaked tenant A knowledge: %s", w.Body)
	}
}

