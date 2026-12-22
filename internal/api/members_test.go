package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestWorkspaceRoles(t *testing.T) {
	server, _ := testServer(t)
	server.apiKey = "admin"
	h := server.Routes()
	const prefix = "/api/v1"
	request := func(key, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://example.test"+prefix+path, strings.NewReader(body))
		req.Header.Set("Origin", "http://example.test")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s got %d, want %d: %s", method, path, rec.Code, want, rec.Body)
		}
		return rec
	}
	keys := map[string]string{}
	for _, role := range []string{"reader", "operator", "builder", "approver"} {
		res := request("admin", "POST", "/members", `{"id":"`+role+`","role":"`+role+`","kind":"user"}`, 201)
		var grant struct{ Key string }
		if err := json.Unmarshal(res.Body.Bytes(), &grant); err != nil || grant.Key == "" {
			t.Fatal("missing issued key", err)
		}
		keys[role] = grant.Key
		request(grant.Key, "GET", "/workflows?limit=2", "", 200)
		request(grant.Key, "GET", "/executions/absent/trace", "", 404)
		request(grant.Key, "GET", "/members", "", 403)
		request(grant.Key, "POST", "/members", `{}`, 403)
		if role != "builder" {
			request(grant.Key, "POST", "/workflows", `{"name":"Draft"}`, 403)
		}
		if role != "approver" {
			request(grant.Key, "POST", "/workflows/test/tasks/test/approve", `{}`, 403)
		}
		if role != "operator" {
			request(grant.Key, "POST", "/workflows/test/execute", "", 403)
		}
	}
	request(keys["builder"], "POST", "/workflows", `{"id":"draft","name":"Draft"}`, 201)
	request(keys["operator"], "POST", "/workflows/draft/execute", "", 400)
	request(keys["approver"], "POST", "/workflows/test/tasks/test/approve", `{}`, 400)
	rec := request("admin", "GET", "/members", "", 200)
	if strings.Contains(rec.Body.String(), keys["reader"]) {
		t.Fatal("member listing leaked key")
	}
	login := request("", "POST", "/session", `{"apiKey":"`+keys["reader"]+`"}`, 200)
	cookie := login.Result().Cookies()[0]
	readCookie := func(want int) {
		req := httptest.NewRequest("GET", prefix+"/workflows", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("cookie got %d want %d", rec.Code, want)
		}
	}
	readCookie(200)
	request("admin", "PUT", "/members/reader", `{"role":"builder"}`, 200)
	request(keys["reader"], "POST", "/workflows", `{"name":"Granted"}`, 201)
	srv := httptest.NewServer(h)
	defer srv.Close()
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+prefix+"/ws", http.Header{"Cookie": {cookie.String()}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = ws.Close()
	}()
	request("admin", "DELETE", "/members/reader", "", 204)
	readCookie(401)
	request(keys["reader"], "GET", "/workflows", "", 401)
	if err := ws.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ws.ReadMessage(); err == nil || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("revoked socket remained open: %v", err)
	}
	svc := request("admin", "POST", "/members", `{"id":"ci","role":"operator","kind":"service"}`, 201)
	var grant struct{ Key string }
	if err := json.Unmarshal(svc.Body.Bytes(), &grant); err != nil {
		t.Fatal(err)
	}
	request(grant.Key, "GET", "/events?cursor=latest", "", 200)
	request("", "POST", "/session", `{"apiKey":"`+grant.Key+`"}`, 401)
}
