package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWorkerClaimsAndSettlesSameLeaseWithoutRerunning(t *testing.T) {
	const key = "wrk-test-fixture"
	id := "asgn-" + strings.Repeat("b", 64)
	var mu sync.Mutex
	var receipts []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("request is missing worker authentication")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/worker/claim":
			if err := json.NewEncoder(w).Encode(map[string]any{
				"id": id, "leaseEpoch": 3, "actionType": "sandbox.run", "maxOutputBytes": 64,
				"deadline": time.Now().Add(5 * time.Second).UTC(),
				"input": map[string]any{"kind": " Script ", "operation": "json.keys",
					"allowedHosts": []string{" OFFLINE.INVALID "}, "input": map[string]any{"apple": true},
					"extra": "Do not forward the assignment envelope to the job."},
			}); err != nil {
				t.Error(err)
			}
		case "/api/v1/worker/assignments/" + id + "/result":
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			receipts = append(receipts, string(raw))
			if len(receipts) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, `{"status":"SUCCEEDED","duplicate":true}`)
		default:
			t.Errorf("unexpected request path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	calls := 0
	worker, err := newWorker(server.URL, key, server.Client().Transport, func(ctx context.Context, input json.RawMessage, limit int) ([]byte, error) {
		calls++
		if string(input) != `{"apple":true}` || limit != 64 {
			t.Errorf("incorrect job data or bound: %s, %d", input, limit)
		}
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 5*time.Second {
			t.Error("worker did not apply the assignment deadline")
		}
		return []byte(`{"keys":["apple"]}`), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if claimed, err := worker.poll(t.Context()); !claimed || err != nil {
		t.Fatalf("poll returned claimed=%t err=%v", claimed, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 || len(receipts) != 2 || receipts[0] != receipts[1] {
		t.Fatalf("calls=%d, receipts=%v", calls, receipts)
	}
	var receipt map[string]any
	if err := json.Unmarshal([]byte(receipts[0]), &receipt); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"leaseEpoch": float64(3), "status": "SUCCEEDED", "output": map[string]any{"keys": []any{"apple"}}}
	if !reflect.DeepEqual(receipt, want) {
		t.Errorf("unexpected receipt %v", receipt)
	}
}

func TestWorkerRejectsRedirectsAndInvalidOrigin(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("worker followed a redirect")
	}))
	defer target.Close()
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	run := func(context.Context, json.RawMessage, int) ([]byte, error) {
		t.Error("worker ran an invalid assignment")
		return nil, nil
	}
	for _, invalid := range []string{"http://localhost", origin.URL + "/api", origin.URL + "?redirect=true", "https://user@localhost", "https://localhost/#secret"} {
		if _, err := newWorker(invalid, "wrk-test-fixture", origin.Client().Transport, run); err == nil {
			t.Errorf("accepted invalid origin %q", invalid)
		}
	}
	worker, err := newWorker(origin.URL, "wrk-test-fixture", origin.Client().Transport, run)
	if err != nil {
		t.Fatal(err)
	}
	if claimed, err := worker.poll(t.Context()); claimed || err == nil {
		t.Fatalf("redirect returned claimed=%t err=%v", claimed, err)
	}
}

func TestWorkerValidatesOfflineAssignmentAndSerializedOutput(t *testing.T) {
	for _, tc := range []struct {
		name, operation, destination, input string
		maxOutput                           int
		wantCalls                           int
	}{
		{"unknown operation", "shell", "", `{"apple":1}`, 64, 0},
		{"network destination", "json.keys", "https://example.test", `{"apple":1}`, 64, 0},
		{"non-object input", "json.keys", "", `["apple"]`, 64, 0},
		{"excess input", "json.keys", "", `{"x":"` + strings.Repeat("x", 32768) + `"}`, 64, 0},
		{"JSON escaping exceeds cap", "json.keys", "", `{"apple":1}`, 20, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			worker := &worker{run: func(context.Context, json.RawMessage, int) ([]byte, error) {
				calls++
				return []byte(`{"keys":["<<<<"]}`), nil
			}}
			claimed := assignment{
				ID: "asgn-" + strings.Repeat("b", 64), LeaseEpoch: 1, Deadline: time.Now().Add(time.Second),
				ActionType: "sandbox.run", Destination: tc.destination, MaxOutputBytes: tc.maxOutput,
			}
			claimed.Input.Kind = "script"
			claimed.Input.Operation = tc.operation
			claimed.Input.AllowedHosts = []string{"offline.invalid"}
			claimed.Input.Data = json.RawMessage(tc.input)
			got := worker.execute(t.Context(), claimed)
			if calls != tc.wantCalls || got.LeaseEpoch != 1 || got.Status != "FAILED" || got.Error == "" || len(got.Output) != 0 {
				t.Errorf("worker calls=%d, receipt=%+v", calls, got)
			}
		})
	}
}
