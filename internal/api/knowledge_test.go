package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestKnowledgeAPIPermissionsCitationsStaleNoEvidenceAndTwoTenants(t *testing.T) {
	srvA, _ := testServer(t)
	srvA.apiKey = "owner-a"
	hA := srvA.Routes()
	srvB, _ := testServer(t)
	srvB.apiKey = "owner-b"
	hB := srvB.Routes()

	call := func(h httpHandlerLike, key, method, path, body string, want int) *httptest.ResponseRecorder {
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

	bRes := call(hA, "owner-a", "POST", "/api/v1/members", `{"id":"bd-k4","role":"builder","kind":"user"}`, 201)
	var bd struct{ Key string }
	_ = json.Unmarshal(bRes.Body.Bytes(), &bd)
	rRes := call(hA, "owner-a", "POST", "/api/v1/members", `{"id":"rd-k4","role":"reader","kind":"user"}`, 201)
	var rd struct{ Key string }
	_ = json.Unmarshal(rRes.Body.Bytes(), &rd)

	// Reader cannot index; builder indexes public doc and restricted doc.
	call(hA, rd.Key, "POST", "/api/v1/knowledge/documents", `{"sourceType":"docs","sourceId":"d1","text":"x"}`, 403)
	pubRes := call(hA, bd.Key, "POST", "/api/v1/knowledge/documents", `{"sourceType":"docs","sourceId":"d-pub","title":"SLA Policy","revision":"r3","text":"Production incidents receive acknowledgment within fifteen minutes."}`, 201)
	var pub store.KnowledgeDocument
	_ = json.Unmarshal(pubRes.Body.Bytes(), &pub)
	privRes := call(hA, bd.Key, "POST", "/api/v1/knowledge/documents", `{"sourceType":"artifact","sourceId":"a-priv","title":"Board Memo","allowedRoles":["owner"],"text":"Merger talks confidential."}`, 201)
	var priv store.KnowledgeDocument
	_ = json.Unmarshal(privRes.Body.Bytes(), &priv)

	// Reader searches and gets citation; restricted doc returns 403 on direct GET and omitted from search.
	sr := call(hA, rd.Key, "POST", "/api/v1/knowledge/search", `{"query":"incidents fifteen minutes"}`, 200)
	if !strings.Contains(sr.Body.String(), `"evidence":true`) || !strings.Contains(sr.Body.String(), "rev=r3") {
		t.Fatalf("unexpected search hit: %s", sr.Body)
	}
	unauth := call(hA, rd.Key, "POST", "/api/v1/knowledge/search", `{"query":"merger confidential"}`, 200)
	if !strings.Contains(unauth.Body.String(), `"evidence":false`) {
		t.Fatalf("reader leaked restricted doc in search: %s", unauth.Body)
	}
	call(hA, rd.Key, "GET", "/api/v1/knowledge/documents/"+priv.ID, "", 403)

	// Stale transition hides doc by default, surfaces stale=true when includeStale=true.
	call(hA, bd.Key, "POST", "/api/v1/knowledge/documents/"+pub.ID+"/status", `{"status":"STALE"}`, 200)
	if !strings.Contains(call(hA, rd.Key, "POST", "/api/v1/knowledge/search", `{"query":"incidents"}`, 200).Body.String(), `"evidence":false`) {
		t.Fatal("stale doc should be hidden by default")
	}
	stRes := call(hA, rd.Key, "POST", "/api/v1/knowledge/search", `{"query":"incidents","includeStale":true}`, 200)
	if !strings.Contains(stRes.Body.String(), `"stale":true`) {
		t.Fatalf("expected stale=true hit, got %s", stRes.Body)
	}

	// Two-tenant isolation.
	bSearch := call(hB, "owner-b", "POST", "/api/v1/knowledge/search", `{"query":"incidents","includeStale":true}`, 200)
	if !strings.Contains(bSearch.Body.String(), `"evidence":false`) {
		t.Fatalf("tenant B leaked tenant A knowledge: %s", bSearch.Body)
	}
	call(hB, "owner-b", "GET", "/api/v1/knowledge/documents/"+pub.ID, "", 404)

	// Delete removes document cleanly.
	call(hA, bd.Key, "DELETE", "/api/v1/knowledge/documents/"+pub.ID, "", 204)
	call(hA, rd.Key, "GET", "/api/v1/knowledge/documents/"+pub.ID, "", 404)
}

