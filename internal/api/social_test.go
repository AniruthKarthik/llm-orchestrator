package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
)

func TestSocialCapabilitiesAPIAndRBAC(t *testing.T) {
	server, _ := testServer(t)
	server.apiKey = "owner-key"
	h := server.Routes()

	call := func(key string, want int) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "http://example.test/api/v1/social/capabilities", nil)
		r.Header.Set("Origin", "http://example.test")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("GET /api/v1/social/capabilities got %d want %d: %s", w.Code, want, w.Body)
		}
		return w
	}

	// Unauthenticated -> 401; reader -> 200 with all 4 platforms and verified unavailable reasons.
	call("", 401)
	rReq := httptest.NewRequest("POST", "http://example.test/api/v1/members", strings.NewReader(`{"id":"rd-soc","role":"reader","kind":"user"}`))
	rReq.Header.Set("Origin", "http://example.test")
	rReq.Header.Set("Authorization", "Bearer owner-key")
	rRec := httptest.NewRecorder()
	h.ServeHTTP(rRec, rReq)
	var rd struct{ Key string }
	_ = json.Unmarshal(rRec.Body.Bytes(), &rd)

	res := call(rd.Key, 200)
	var caps []executor.SocialCapability
	if err := json.Unmarshal(res.Body.Bytes(), &caps); err != nil {
		t.Fatal(err)
	}
	if len(caps) != 4 {
		t.Fatalf("expected 4 social platforms, got %d", len(caps))
	}
	for _, c := range caps {
		if len(c.UnavailableSurfaces) == 0 || !strings.Contains(c.UnavailableSurfaces[0].Reason, "no silent substitute") {
			t.Fatalf("platform %s missing explicit unavailable reason: %+v", c.Platform, c)
		}
	}
}

