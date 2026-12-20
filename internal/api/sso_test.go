package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
	"github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
	"golang.org/x/oauth2"
)

func TestSSOSession(t *testing.T) {
	s, db := testServer(t)
	s.apiKey = "owner"
	s.allowedOrigin = "https://workspace.test"
	sso := &ssoClient{issuer: "https://issuer.test", oauth: oauth2.Config{ClientID: "app", Endpoint: oauth2.Endpoint{AuthURL: "https://issuer.test/login"}}}
	s.sso = sso
	h := s.Routes()
	start := httptest.NewRecorder()
	h.ServeHTTP(start, httptest.NewRequest("GET", "https://workspace.test/api/v1/sso/start", nil))
	auth, err := url.Parse(start.Header().Get("Location"))
	if err != nil || auth.Host != "issuer.test" || auth.Query().Get("code_challenge") == "" || auth.Query().Get("nonce") == "" {
		t.Fatal(auth, err)
	}
	state := auth.Query().Get("state")
	callback := func(value string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", "https://workspace.test/api/v1/sso/callback?code=ok&state="+value, nil)
		req.AddCookie(start.Result().Cookies()[0])
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("got %d, want %d", res.Code, want)
		}
		return res
	}
	sso.exchange = func(_ context.Context, code, verifier, nonce string) (string, error) {
		if code != "ok" || oauth2.S256ChallengeFromVerifier(verifier) != auth.Query().Get("code_challenge") || nonce != auth.Query().Get("nonce") {
			t.Fatal("invalid SSO challenge")
		}
		return "alice", nil
	}
	callback("wrong", 400)
	callback(state, 403)
	member := store.Member{ID: "alice", Role: "reader", Kind: "sso", KeyDigest: "session-id", SubjectDigest: sso.subject("alice")}
	if err := db.CreateMember(t.Context(), member); err != nil {
		t.Fatal(err)
	}
	start = httptest.NewRecorder()
	h.ServeHTTP(start, httptest.NewRequest("GET", "https://workspace.test/api/v1/sso/start", nil))
	auth, _ = url.Parse(start.Header().Get("Location"))
	state = auth.Query().Get("state")
	res := callback(state, 303)
	callback(state, 400)
	req := httptest.NewRequest("GET", "https://workspace.test/api/v1/workflows", nil)
	for _, c := range res.Result().Cookies() {
		if c.Name == sessionCookie {
			req.AddCookie(c)
		}
	}
	read := httptest.NewRecorder()
	h.ServeHTTP(read, req)
	if read.Code != http.StatusOK {
		t.Fatal(read.Code)
	}
	if err := db.DeleteMember(t.Context(), "alice"); err != nil {
		t.Fatal(err)
	}
	read = httptest.NewRecorder()
	h.ServeHTTP(read, req)
	if read.Code != 401 {
		t.Fatal("revoked session")
	}
}

func TestSSOVerifiesIdentityProvider(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var issuer, rawToken string
	idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/auth", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, Algorithm: "RS256", Use: "sig"}}})
		case "/token":
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			if r.Form.Get("code_verifier") != "pkce-value" {
				t.Error("missing PKCE verifier")
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "test-access", "token_type": "Bearer", "id_token": rawToken})
		default:
			http.NotFound(w, r)
		}
	}))
	defer idp.Close()
	issuer = idp.URL
	s, _ := testServer(t)
	s.apiKey = "owner"
	s.allowedOrigin = "https://workspace.test"
	ctx := oidc.ClientContext(t.Context(), idp.Client())
	if err := s.EnableSSO(ctx, issuer, "workspace-app", ""); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"valid", "wrong-audience", "wrong-issuer", "expired", "wrong-nonce", "unsigned"} {
		t.Run(name, func(t *testing.T) {
			claims := map[string]any{"iss": issuer, "sub": "alice", "aud": "workspace-app", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": "expected"}
			switch name {
			case "wrong-audience":
				claims["aud"] = "other-app"
			case "wrong-issuer":
				claims["iss"] = "https://other.test"
			case "expired":
				claims["exp"] = time.Now().Add(-time.Hour).Unix()
			case "wrong-nonce":
				claims["nonce"] = "other"
			}
			payload, err := json.Marshal(claims)
			if err != nil {
				t.Fatal(err)
			}
			signed, err := signer.Sign(payload)
			if err != nil {
				t.Fatal(err)
			}
			rawToken, err = signed.CompactSerialize()
			if err != nil {
				t.Fatal(err)
			}
			if name == "unsigned" {
				rawToken = "invalid-token"
			}
			subject, err := s.sso.exchange(ctx, "code", "pkce-value", "expected")
			if name == "valid" {
				if err != nil || subject != "alice" {
					t.Fatal(subject, err)
				}
			} else if err == nil {
				t.Fatal("accepted invalid identity")
			}
		})
	}
}
