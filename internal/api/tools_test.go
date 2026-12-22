package api

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestToolsAPIRBACAndValidation(t *testing.T) {
	server, _ := testServer(t)
	server.apiKey = "owner-key"
	if err := server.EnableVault("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="); err != nil {
		t.Fatal(err)
	}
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

	bRes := req("owner-key", "POST", "/members", `{"id":"builder-1","role":"builder","kind":"user"}`, 201)
	rRes := req("owner-key", "POST", "/members", `{"id":"reader-1","role":"reader","kind":"user"}`, 201)
	var bKey, rKey string
	for _, pair := range []struct {
		body string
		dst  *string
	}{{bRes.Body.String(), &bKey}, {rRes.Body.String(), &rKey}} {
		i := strings.Index(pair.body, `"key":"`) + 7
		j := strings.Index(pair.body[i:], `"`)
		*pair.dst = pair.body[i : i+j]
	}

	// Reader cannot create tools; non-loopback HTTP is rejected.
	req(rKey, "PUT", "/tools/crm.get", `{"method":"GET","baseUrl":"https://api.example.com"}`, 403)
	req(bKey, "PUT", "/tools/crm.bad", `{"method":"GET","baseUrl":"http://169.254.169.254/latest"}`, 400)

	// The owner binds credentials to an approved tool destination.
	managed := `{
		"description":"Fetch CRM record",
		"method":"GET",
		"baseUrl":"https://api.example.com/v1",
		"pathTemplate":"/contacts/{id}",
		"inputSchema":{"id":{"type":"string","required":true}},
		"credentialId":"crm-token",
		"allowedAgents":["analyst"]
	}`
	req(bKey, "PUT", "/tools/crm.get", managed, 403)
	configured := req("owner-key", "PUT", "/tools/crm.get", managed, 200)
	var action struct{ ActionRevision string }
	if err := json.Unmarshal(configured.Body.Bytes(), &action); err != nil || action.ActionRevision == "" {
		t.Fatalf("tool revision missing: %v", err)
	}
	enroll := func(destination, revision string, want int) {
		body := fmt.Sprintf(`{"scope":{"agentId":"analyst","provider":"crm.get","action":"tool.invoke","destination":%q,"actionRevision":%q},"secret":"tok-abc","expiresAt":"2030-01-01T00:00:00Z"}`, destination, revision)
		req("owner-key", "PUT", "/credentials/crm-token", body, want)
	}
	enroll("", "", 400)
	enroll("https://another.example.com", action.ActionRevision, 409)
	enroll("https://api.example.com", "old", 409)
	enroll("https://api.example.com", action.ActionRevision, 204)

	listRes := req(rKey, "GET", "/tools", "", 200)
	if strings.Contains(listRes.Body.String(), "tok-abc") || !strings.Contains(listRes.Body.String(), "crm.get") {
		t.Fatalf("unexpected tools list: %s", listRes.Body)
	}
	req(bKey, "PUT", "/tools/crm.get", `{"method":"GET","baseUrl":"https://api.example.com/v2"}`, 403)
	req(bKey, "DELETE", "/tools/crm.get", "", 403)
	req("owner-key", "DELETE", "/tools/crm.get", "", 204)
	req(rKey, "GET", "/tools/crm.get", "", 404)
	req(bKey, "PUT", "/tools/public.get", `{"method":"GET","baseUrl":"https://api.example.com"}`, 200)
	req(bKey, "DELETE", "/tools/public.get", "", 204)
}
