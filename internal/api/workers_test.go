package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestExternalWorkerIsolationAuthAndWorkspaceSeparation(t *testing.T) {
	serverA, storeA := testServer(t)
	serverA.apiKey = "owner-a"
	serverB, _ := testServer(t)
	serverB.apiKey = "owner-b"

	send := func(srv *Server, key, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test/api/v1"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		srv.Routes().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}

	// Non-owner cannot register workers.
	mRes := send(serverA, "owner-a", "POST", "/members", `{"id":"op-a","role":"operator","kind":"user"}`, 201)
	var opGrant struct{ Key string }
	_ = json.Unmarshal(mRes.Body.Bytes(), &opGrant)
	send(serverA, opGrant.Key, "POST", "/workers", `{"id":"w1","actionType":"remote.echo"}`, 403)

	// Owner registers worker A.
	wRes := send(serverA, "owner-a", "POST", "/workers", `{
		"id":"w-a","actionType":"remote.echo","allowedDestinations":["https://api.example.com/v1"],"maxOutputBytes":128,"maxTimeoutMs":5000
	}`, 201)
	var registered struct {
		Worker    store.ExternalWorker `json:"worker"`
		WorkerKey string               `json:"workerKey"`
	}
	if err := json.Unmarshal(wRes.Body.Bytes(), &registered); err != nil || registered.WorkerKey == "" {
		t.Fatalf("missing worker key: %s (%v)", wRes.Body, err)
	}
	// Listing omits worker key.
	listRes := send(serverA, "owner-a", "GET", "/workers", "", 200)
	if strings.Contains(listRes.Body.String(), registered.WorkerKey) {
		t.Fatal("worker listing leaked key")
	}

	// Worker key cannot touch any control-plane or credential route, nor another workspace!
	for _, blocked := range []string{"/workflows", "/files", "/members", "/budget", "/workers"} {
		send(serverA, registered.WorkerKey, "GET", blocked, "", 403)
	}
	send(serverA, registered.WorkerKey, "POST", "/worker/claim", "", 204)
	send(serverB, registered.WorkerKey, "POST", "/worker/claim", "", 401)
	// Owner key cannot impersonate a worker endpoint.
	send(serverA, "owner-a", "POST", "/worker/claim", "", 401)

	// Enqueue assignment in workspace A, claim and submit idempotently.
	if _, err := storeA.EnqueueAssignment(t.Context(), store.WorkerAssignment{
		ID: "asgn-1", ActionType: "remote.echo", ScratchScope: "ws:default/assignment:asgn-1",
		Input: map[string]any{"x": 1}, Deadline: time.Now().UTC().Add(5 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	claimRes := send(serverA, registered.WorkerKey, "POST", "/worker/claim", "", 200)
	var claimed struct {
		ID         string `json:"id"`
		LeaseEpoch int    `json:"leaseEpoch"`
	}
	_ = json.Unmarshal(claimRes.Body.Bytes(), &claimed)
	// Stale lease -> 409, oversized -> 413, valid -> 200, duplicate -> 200 duplicate:true.
	send(serverA, registered.WorkerKey, "POST", "/worker/assignments/"+claimed.ID+"/result", `{"leaseEpoch":0,"status":"SUCCEEDED","output":{"ok":true}}`, 409)
	send(serverA, registered.WorkerKey, "POST", "/worker/assignments/"+claimed.ID+"/result", `{"leaseEpoch":1,"status":"SUCCEEDED","output":{"big":"`+strings.Repeat("a", 256)+`"}}`, 413)
	res1 := send(serverA, registered.WorkerKey, "POST", "/worker/assignments/"+claimed.ID+"/result", `{"leaseEpoch":1,"status":"SUCCEEDED","output":{"ok":true}}`, 200)
	if strings.Contains(res1.Body.String(), `"duplicate":true`) {
		t.Fatalf("first submit marked duplicate: %s", res1.Body)
	}
	res2 := send(serverA, registered.WorkerKey, "POST", "/worker/assignments/"+claimed.ID+"/result", `{"leaseEpoch":1,"status":"SUCCEEDED","output":{"ok":true}}`, 200)
	if !strings.Contains(res2.Body.String(), `"duplicate":true`) {
		t.Fatalf("duplicate submit not marked duplicate: %s", res2.Body)
	}

	// Revoking worker immediately blocks access with 401.
	send(serverA, "owner-a", "DELETE", "/workers/w-a", "", 204)
	send(serverA, registered.WorkerKey, "POST", "/worker/claim", "", 401)
}
