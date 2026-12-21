package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestSchedulesAPIRBACLifecycleAndHistory(t *testing.T) {
	server, _ := testServer(t)
	server.apiKey = "owner-key"
	h := server.Routes()

	call := func(key, method, path, body string, want int) *httptest.ResponseRecorder {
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

	opRes := call("owner-key", "POST", "/api/v1/members", `{"id":"op-sc","role":"operator","kind":"user"}`, 201)
	var op struct{ Key string }
	_ = json.Unmarshal(opRes.Body.Bytes(), &op)
	rdRes := call("owner-key", "POST", "/api/v1/members", `{"id":"rd-sc","role":"reader","kind":"user"}`, 201)
	var rd struct{ Key string }
	_ = json.Unmarshal(rdRes.Body.Bytes(), &rd)

	call("owner-key", "POST", "/api/v1/workflows", `{"id":"wf-sc-1","name":"Scheduled","tasks":[{"id":"t1","name":"file.create","input":{"name":"x.txt","mediaType":"text/plain","content":"ok"}}]}`, 201)

	// Reader cannot create schedule; invalid cron/timezone rejected with 400.
	call(rd.Key, "POST", "/api/v1/schedules", `{"id":"s1","workflowId":"wf-sc-1","kind":"cron","cronExpr":"0 * * * *","timezone":"UTC","enabled":true}`, 403)
	call(op.Key, "POST", "/api/v1/schedules", `{"id":"s1","workflowId":"wf-sc-1","kind":"cron","cronExpr":"bad","timezone":"UTC","enabled":true}`, 400)
	call(op.Key, "POST", "/api/v1/schedules", `{"id":"s1","workflowId":"wf-sc-1","kind":"cron","cronExpr":"0 * * * *","timezone":"Mars/Phobos","enabled":true}`, 400)
	call(op.Key, "POST", "/api/v1/schedules", `{"id":"s1","workflowId":"missing","kind":"interval","intervalSeconds":60,"timezone":"UTC","enabled":true}`, 400)

	// Operator creates, pauses, resumes, triggers manually, reads history, and deletes.
	createdRes := call(op.Key, "POST", "/api/v1/schedules", `{"id":"s1","name":"Hourly","workflowId":"wf-sc-1","kind":"cron","cronExpr":"0 * * * *","timezone":"America/New_York","enabled":true,"missedPolicy":"catch_up_one","overlapPolicy":"skip"}`, 201)
	var created store.ScheduleRecord
	_ = json.Unmarshal(createdRes.Body.Bytes(), &created)
	if created.NextRunAt == nil || !created.Enabled {
		t.Fatalf("expected enabled schedule with nextRunAt, got %+v", created)
	}
	pRes := call(op.Key, "POST", "/api/v1/schedules/s1/pause", "", 200)
	if strings.Contains(pRes.Body.String(), `"enabled":true`) {
		t.Fatalf("expected paused schedule: %s", pRes.Body)
	}
	rRes := call(op.Key, "POST", "/api/v1/schedules/s1/resume", "", 200)
	if !strings.Contains(rRes.Body.String(), `"enabled":true`) {
		t.Fatalf("expected resumed schedule: %s", rRes.Body)
	}
	tRes := call(op.Key, "POST", "/api/v1/schedules/s1/trigger", "", 202)
	if !strings.Contains(tRes.Body.String(), `"COMPLETED"`) {
		t.Fatalf("expected completed manual trigger, got %s", tRes.Body)
	}
	hist := call(rd.Key, "GET", "/api/v1/schedules/s1/deliveries", "", 200)
	if !strings.Contains(hist.Body.String(), `"COMPLETED"`) {
		t.Fatalf("expected delivery history visible to reader, got %s", hist.Body)
	}
	call(op.Key, "DELETE", "/api/v1/schedules/s1", "", 204)
	call(rd.Key, "GET", "/api/v1/schedules/s1", "", 404)
}

