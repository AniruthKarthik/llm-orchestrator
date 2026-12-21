package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

func TestDomainMemoryAPIScopesConflictsRBACAndTwoTenants(t *testing.T) {
	srvA, _ := testServer(t)
	srvA.apiKey = "owner-a"
	hA := srvA.Routes()

	srvB, _ := testServer(t)
	srvB.apiKey = "owner-b"
	hB := srvB.Routes()

	doCall := func(h httpHandlerLike, key, method, path, body string, want int) *httptest.ResponseRecorder {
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

	// Create builder and reader in tenant A.
	bRes := doCall(hA, "owner-a", "POST", "/api/v1/members", `{"id":"builder-1","role":"builder","kind":"user"}`, 201)
	var bMem struct{ Key string }
	_ = json.Unmarshal(bRes.Body.Bytes(), &bMem)
	rRes := doCall(hA, "owner-a", "POST", "/api/v1/members", `{"id":"reader-1","role":"reader","kind":"user"}`, 201)
	var rMem struct{ Key string }
	_ = json.Unmarshal(rRes.Body.Bytes(), &rMem)

	// 1. Reader cannot write; builder creates workspace research record with secret redaction.
	doCall(hA, rMem.Key, "POST", "/api/v1/memories", `{"scope":"workspace","kind":"research","key":"lead:1","data":{"ok":true}}`, 403)
	cRes := doCall(hA, bMem.Key, "POST", "/api/v1/memories", `{"scope":"workspace","kind":"research","key":"lead:1","data":{"name":"Acme","token":"raw-secret"},"provenance":{"sourceUrl":"https://acme.test"}}`, 201)
	var created core.MemoryRecord
	_ = json.Unmarshal(cRes.Body.Bytes(), &created)
	if created.Version != 1 || created.Data["token"] != "[REDACTED]" || created.Provenance.Actor != "builder-1" {
		t.Fatalf("unexpected created memory: %+v", created)
	}

	// 2. Duplicate create -> 409; stale update -> 409; valid update -> 200 v2.
	doCall(hA, bMem.Key, "POST", "/api/v1/memories", `{"scope":"workspace","kind":"research","key":"lead:1","data":{"name":"Acme"}}`, 409)
	doCall(hA, bMem.Key, "PUT", "/api/v1/memories/"+created.ID, `{"expectedVersion":0,"data":{"name":"Acme2"}}`, 400)
	doCall(hA, bMem.Key, "PUT", "/api/v1/memories/"+created.ID, `{"expectedVersion":9,"data":{"name":"Acme2"}}`, 409)
	uRes := doCall(hA, bMem.Key, "PUT", "/api/v1/memories/"+created.ID, `{"expectedVersion":1,"data":{"name":"Acme Updated"}}`, 200)
	var updated core.MemoryRecord
	_ = json.Unmarshal(uRes.Body.Bytes(), &updated)
	if updated.Version != 2 {
		t.Fatalf("expected version 2, got %+v", updated)
	}

	// 3. Agent-private isolation: owner creates agent-x private memory; builder cannot read/write it.
	pRes := doCall(hA, "owner-a", "POST", "/api/v1/memories", `{"scope":"agent","scopeId":"agent-x","kind":"note","key":"secret","data":{"memo":"hidden"}}`, 201)
	var priv core.MemoryRecord
	_ = json.Unmarshal(pRes.Body.Bytes(), &priv)
	doCall(hA, bMem.Key, "GET", "/api/v1/memories/"+priv.ID, "", 403)
	doCall(hA, bMem.Key, "GET", "/api/v1/memories?scope=agent&scopeId=agent-x", "", 403)
	doCall(hA, bMem.Key, "POST", "/api/v1/memories", `{"scope":"agent","scopeId":"agent-x","kind":"note","key":"evil","data":{"x":1}}`, 403)

	// 4. Two-tenant isolation: tenant B cannot see or fetch tenant A's record.
	listB := doCall(hB, "owner-b", "GET", "/api/v1/memories", "", 200)
	if strings.TrimSpace(listB.Body.String()) != "[]" {
		t.Fatalf("tenant B leaked tenant A records: %s", listB.Body)
	}
	doCall(hB, "owner-b", "GET", "/api/v1/memories/"+created.ID, "", 404)

	// 5. Retention prune and explicit delete.
	doCall(hA, bMem.Key, "POST", "/api/v1/memories", fmt.Sprintf(`{"scope":"workspace","kind":"contact","key":"ttl:1","data":{"e":"a@b.test"},"ttlSeconds":1}`), 201)
	time.Sleep(1050 * time.Millisecond)
	pr := doCall(hA, "owner-a", "POST", "/api/v1/memories/prune", "", 200)
	if !strings.Contains(pr.Body.String(), `"deleted":1`) {
		t.Fatalf("expected 1 pruned record, got %s", pr.Body)
	}
	doCall(hA, bMem.Key, "DELETE", "/api/v1/memories/"+created.ID, "", 204)
	doCall(hA, rMem.Key, "GET", "/api/v1/memories/"+created.ID, "", 404)
}

type httpHandlerLike interface {
	ServeHTTP(http.ResponseWriter, *http.Request)
}
