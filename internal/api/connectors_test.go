package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestConnectorConsentHealthRefreshRevokeAndIsolation(t *testing.T) {
	var mode atomic.Int32 // 0=partial scopes, 1=full scopes, 2=refresh invalid_grant, 3=short expiry
	var lastChallenge atomic.Value
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		grantType := r.FormValue("grant_type")
		if r.FormValue("client_secret") != "client-secret-topsecret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"bad client-secret-topsecret"}`))
			return
		}
		if grantType == "authorization_code" {
			verifier := r.FormValue("code_verifier")
			sum := sha256.Sum256([]byte(verifier))
			gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
			if want, _ := lastChallenge.Load().(string); want != gotChallenge {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"pkce mismatch"}`))
				return
			}
			switch mode.Load() {
			case 0:
				_, _ = w.Write([]byte(`{"access_token":"access-secret-1","refresh_token":"refresh-secret-1","token_type":"Bearer","expires_in":3600,"scope":"drive.readonly"}`))
			case 1:
				_, _ = w.Write([]byte(`{"access_token":"access-secret-2","refresh_token":"refresh-secret-2","token_type":"Bearer","expires_in":3600,"scope":"drive.readonly gmail.send"}`))
			case 3:
				_, _ = w.Write([]byte(`{"access_token":"access-secret-3","refresh_token":"refresh-secret-3","token_type":"Bearer","expires_in":1,"scope":"drive.readonly gmail.send"}`))
			}
			return
		}
		if grantType == "refresh_token" {
			if mode.Load() == 2 {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"refresh-secret-2 expired"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"access-secret-refreshed","refresh_token":"refresh-secret-3","token_type":"Bearer","expires_in":3600,"scope":"drive.readonly gmail.send"}`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer tokenSrv.Close()

	server, _ := testServer(t)
	server.apiKey = "owner-key"
	if err := server.EnableVault(testVaultKey(t)); err != nil {
		t.Fatal(err)
	}
	h := server.Routes()

	call := func(key, method, path, body string, cookies []*http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body)
		}
		// Ensure zero credential leakage in any HTTP response.
		for _, secret := range []string{"client-secret-topsecret", "access-secret-", "refresh-secret-"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatalf("%s %s leaked secret substring %q: %s", method, path, secret, w.Body)
			}
		}
		return w
	}

	op1Res := call("owner-key", "POST", "/api/v1/members", `{"id":"op-1","role":"operator","kind":"user"}`, nil, 201)
	op2Res := call("owner-key", "POST", "/api/v1/members", `{"id":"op-2","role":"operator","kind":"user"}`, nil, 201)
	rdRes := call("owner-key", "POST", "/api/v1/members", `{"id":"rd-1","role":"reader","kind":"user"}`, nil, 201)
	var op1, op2, rd struct{ Key string }
	_ = json.Unmarshal(op1Res.Body.Bytes(), &op1)
	_ = json.Unmarshal(op2Res.Body.Bytes(), &op2)
	_ = json.Unmarshal(rdRes.Body.Bytes(), &rd)

	// Store OAuth client secret strictly in vault under connector.client scope.
	exp := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	call("owner-key", "PUT", "/api/v1/credentials/gws-cs", fmt.Sprintf(`{"scope":{"agentId":"connector:gws-team","provider":"google_workspace","action":"connector.client"},"secret":"client-secret-topsecret","expiresAt":%q}`, exp), nil, 204)
	call("owner-key", "PUT", "/api/v1/credentials/gws-cs-u", fmt.Sprintf(`{"scope":{"agentId":"connector:gws-u1","provider":"google_workspace","action":"connector.client"},"secret":"client-secret-topsecret","expiresAt":%q}`, exp), nil, 204)

	// Register team grant and delegated grant.
	teamBody := fmt.Sprintf(`{"id":"gws-team","provider":"google_workspace","grantType":"team","accountLabel":"ops@example.com","authUrl":"https://accounts.google.com/o/oauth2/v2/auth","tokenUrl":%q,"clientId":"cid-1","clientSecretRef":"gws-cs","requestedScopes":["drive.readonly","gmail.send"]}`, tokenSrv.URL)
	call(op1.Key, "POST", "/api/v1/connectors", teamBody, nil, 201)
	teamGrant, err := server.store.GetConnectorGrant(t.Context(), "gws-team")
	if err != nil || teamGrant.CredentialID == "" {
		t.Fatalf("expected server-assigned credential ID: %v", err)
	}
	delBody := fmt.Sprintf(`{"id":"gws-u1","provider":"google_workspace","grantType":"delegated_user","accountLabel":"op1@example.com","authUrl":"https://accounts.google.com/o/oauth2/v2/auth","tokenUrl":%q,"clientId":"cid-2","clientSecretRef":"gws-cs-u","requestedScopes":["drive.readonly"]}`, tokenSrv.URL)
	call(op1.Key, "POST", "/api/v1/connectors", delBody, nil, 201)
	call(op2.Key, "POST", "/api/v1/connectors", teamBody, nil, 409)
	manualCredential := strings.Replace(teamBody, `"id":"gws-team"`, `"id":"new-connector","credentialId":"operator-supplied"`, 1)
	call(op2.Key, "POST", "/api/v1/connectors", manualCredential, nil, 400)

	// RBAC & team vs delegated-user isolation.
	call(rd.Key, "POST", "/api/v1/connectors", teamBody, nil, 403)
	call(op2.Key, "GET", "/api/v1/connectors/gws-u1", "", nil, 403)
	call(op2.Key, "POST", "/api/v1/connectors/gws-u1/connect", "", nil, 403)
	call(op2.Key, "POST", "/api/v1/connectors/gws-u1/revoke", "", nil, 403)
	listOp2 := call(op2.Key, "GET", "/api/v1/connectors", "", nil, 200)
	if !strings.Contains(listOp2.Body.String(), "gws-team") || strings.Contains(listOp2.Body.String(), "gws-u1") {
		t.Fatalf("op-2 saw wrong connector visibility: %s", listOp2.Body)
	}
	listOwner := call("owner-key", "GET", "/api/v1/connectors", "", nil, 200)
	if !strings.Contains(listOwner.Body.String(), "gws-team") || !strings.Contains(listOwner.Body.String(), "gws-u1") {
		t.Fatalf("owner expected both grants: %s", listOwner.Body)
	}

	startConnect := func(key, id string) (string, []*http.Cookie) {
		res := call(key, "POST", "/api/v1/connectors/"+id+"/connect", "", nil, 200)
		var out struct {
			State            string `json:"state"`
			AuthorizationURL string `json:"authorizationUrl"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		parsed, err := url.Parse(out.AuthorizationURL)
		if err != nil {
			t.Fatal(err)
		}
		if parsed.Query().Get("code_challenge_method") != "S256" {
			t.Fatalf("expected PKCE S256, got %s", out.AuthorizationURL)
		}
		lastChallenge.Store(parsed.Query().Get("code_challenge"))
		return out.State, res.Result().Cookies()
	}

	// 1. Invalid callbacks: missing cookie, state mismatch, provider denial.
	call("", "GET", "/api/v1/connectors/callback?state=bad&code=abc", "", nil, 400)
	state, cookies := startConnect(op1.Key, "gws-team")
	call("", "GET", "/api/v1/connectors/callback?state=wrong&code=abc", "", cookies, 400)
	call("", "GET", "/api/v1/connectors/callback?state="+state+"&error=access_denied", "", cookies, 400)
	// Replay of consumed state fails.
	call("", "GET", "/api/v1/connectors/callback?state="+state+"&code=abc", "", cookies, 400)

	// 2. Partial consent -> INSUFFICIENT_SCOPES.
	mode.Store(0)
	state, cookies = startConnect(op1.Key, "gws-team")
	cbPartial := call("", "GET", "/api/v1/connectors/callback?state="+state+"&code=ok", "", cookies, 200)
	if !strings.Contains(cbPartial.Body.String(), `"INSUFFICIENT_SCOPES"`) || !strings.Contains(cbPartial.Body.String(), `"gmail.send"`) {
		t.Fatalf("expected INSUFFICIENT_SCOPES missing gmail.send, got %s", cbPartial.Body)
	}

	var initial connectorHealthView
	if err := json.Unmarshal(cbPartial.Body.Bytes(), &initial); err != nil {
		t.Fatal(err)
	}

	// 3. Reconnect with full consent -> CONNECTED + hasRefreshToken.
	mode.Store(1)
	state, cookies = startConnect(op1.Key, "gws-team")
	cbFull := call("", "GET", "/api/v1/connectors/callback?state="+state+"&code=ok", "", cookies, 200)
	if !strings.Contains(cbFull.Body.String(), `"CONNECTED"`) || !strings.Contains(cbFull.Body.String(), `"hasRefreshToken":true`) {
		t.Fatalf("expected CONNECTED with refresh token, got %s", cbFull.Body)
	}

	var consented connectorHealthView
	if err := json.Unmarshal(cbFull.Body.Bytes(), &consented); err != nil {
		t.Fatal(err)
	}
	if consented.CredentialID == "" || consented.CredentialID == initial.CredentialID {
		t.Fatal("fresh consent must use a new connector credential identity")
	}
	if _, err := server.vault.ResolveConnectorGrant(t.Context(), initial.CredentialID, "", "google_workspace"); err != secrets.ErrDenied {
		t.Fatalf("superseded connector credential remained usable: %v", err)
	}
	teamGrant = consented.ConnectorGrant

	// 4. Refresh succeeds and rotates stored vault token.
	refOk := call(op1.Key, "POST", "/api/v1/connectors/gws-team/refresh", "", nil, 200)
	if !strings.Contains(refOk.Body.String(), `"token refreshed"`) {
		t.Fatalf("expected refreshed message, got %s", refOk.Body)
	}
	bundle, err := server.vault.ResolveConnectorGrant(t.Context(), teamGrant.CredentialID, "", "google_workspace")
	if err != nil || bundle.AccessToken != "access-secret-refreshed" {
		t.Fatalf("expected rotated bundle in vault, err=%v", err)
	}
	// Wrong owner scope cannot decrypt team bundle.
	if _, err := server.vault.ResolveConnectorGrant(t.Context(), teamGrant.CredentialID, "op-1", "google_workspace"); err != secrets.ErrDenied {
		t.Fatalf("expected ErrDenied for mismatched owner scope, got %v", err)
	}

	// 5. Refresh invalid_grant marks EXPIRED cleanly without leaking secrets.
	mode.Store(2)
	refFail := call(op1.Key, "POST", "/api/v1/connectors/gws-team/refresh", "", nil, 409)
	if !strings.Contains(refFail.Body.String(), `"EXPIRED"`) {
		t.Fatalf("expected EXPIRED on invalid_grant refresh, got %s", refFail.Body)
	}

	// 6. Expiry detection via health endpoint.
	mode.Store(3)
	state, cookies = startConnect(op1.Key, "gws-team")
	call("", "GET", "/api/v1/connectors/callback?state="+state+"&code=ok", "", cookies, 200)
	time.Sleep(1100 * time.Millisecond)
	healthExp := call(rd.Key, "GET", "/api/v1/connectors/gws-team/health", "", nil, 200)
	if !strings.Contains(healthExp.Body.String(), `"computedStatus":"EXPIRED"`) {
		t.Fatalf("expected EXPIRED health after TTL, got %s", healthExp.Body)
	}

	if err := json.Unmarshal(healthExp.Body.Bytes(), &consented); err != nil {
		t.Fatal(err)
	}
	teamGrant = consented.ConnectorGrant

	// 7. Revoke deletes vault secret and transitions to REVOKED.
	rev := call(op1.Key, "POST", "/api/v1/connectors/gws-team/revoke", "", nil, 200)
	if !strings.Contains(rev.Body.String(), `"REVOKED"`) {
		t.Fatalf("expected REVOKED status, got %s", rev.Body)
	}
	if _, err := server.vault.ResolveConnectorGrant(t.Context(), teamGrant.CredentialID, "", "google_workspace"); err != secrets.ErrDenied {
		t.Fatalf("expected revoked credential removed from vault, got %v", err)
	}
	call(op1.Key, "POST", "/api/v1/connectors/gws-team/refresh", "", nil, 409)

	// Unused import guard for store constants.
	_ = store.ConnectorRevoked
}

func TestConnectorBadTokenResponsesAndDeleteRemovesSecret(t *testing.T) {
	var respMode atomic.Int32 // 0=invalid JSON, 1=missing access_token, 2=redirect, 3=valid
	tokSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch respMode.Load() {
		case 0:
			_, _ = w.Write([]byte(`not-json`))
		case 1:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token_type":"Bearer","scope":"drive.readonly"}`))
		case 2:
			http.Redirect(w, r, "https://evil.example.com/token", http.StatusFound)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"del-test-secret","token_type":"Bearer","expires_in":3600,"scope":"drive.readonly"}`))
		}
	}))
	defer tokSrv.Close()

	server, _ := testServer(t)
	server.apiKey = "owner"
	if err := server.EnableVault(testVaultKey(t)); err != nil {
		t.Fatal(err)
	}
	h := server.Routes()

	send := func(method, path, body string, cookies []*http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		if cookies == nil {
			r.Header.Set("Authorization", "Bearer owner")
		}
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}

	send("POST", "/api/v1/connectors", fmt.Sprintf(`{"id":"gws-err","provider":"google_workspace","grantType":"team","authUrl":"https://accounts.google.com/o/oauth2/v2/auth","tokenUrl":%q,"clientId":"cid","requestedScopes":["drive.readonly"]}`, tokSrv.URL), nil, 201)

	connectAndCallback := func(mode int32, want int) {
		t.Helper()
		respMode.Store(mode)
		c := send("POST", "/api/v1/connectors/gws-err/connect", "", nil, 200)
		var out struct {
			State string `json:"state"`
		}
		_ = json.Unmarshal(c.Body.Bytes(), &out)
		send("GET", "/api/v1/connectors/callback?state="+out.State+"&code=x", "", c.Result().Cookies(), want)
	}

	connectAndCallback(0, 502) // invalid JSON
	connectAndCallback(1, 502) // omitted access_token
	connectAndCallback(2, 502) // redirect rejected
	connectAndCallback(3, 200) // valid
	grant, err := server.store.GetConnectorGrant(t.Context(), "gws-err")
	if err != nil || grant.CredentialID == "" {
		t.Fatalf("expected server-assigned credential ID: %v", err)
	}

	if _, err := server.vault.ResolveConnectorGrant(t.Context(), grant.CredentialID, "", "google_workspace"); err != nil {
		t.Fatalf("expected vault grant present before delete, got %v", err)
	}
	send("DELETE", "/api/v1/connectors/gws-err", "", nil, 204)
	if _, err := server.vault.ResolveConnectorGrant(t.Context(), grant.CredentialID, "", "google_workspace"); err != secrets.ErrDenied {
		t.Fatalf("expected vault grant deleted on connector DELETE, got %v", err)
	}
}

func TestMailboxConsentBindsApprovedTransport(t *testing.T) {
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"fixture-token","refresh_token":"fixture-refresh","scope":"imap.read"}`))
	}))
	defer tokenServer.Close()
	server, db := testServer(t)
	server.apiKey = "owner"
	if err := server.EnableVault(testVaultKey(t)); err != nil {
		t.Fatal(err)
	}
	handler := server.Routes()
	legacy, err := db.CreateConnectorGrant(t.Context(), store.ConnectorGrant{
		ID: "inbox", Provider: "imap_smtp", GrantType: store.GrantTeam, Status: store.ConnectorConnected,
		AuthURL: "https://fixture.test/authorize", TokenURL: tokenServer.URL, ClientID: "fixture",
		RequestedScopes: []string{"imap.read"}, GrantedScopes: []string{"imap.read"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := server.vault.PutConnectorGrant(t.Context(), legacy.CredentialID, "", legacy.Provider, secrets.OAuthTokenBundle{
		AccessToken: "legacy-fixture-token", Scopes: legacy.GrantedScopes,
	}); err != nil {
		t.Fatal(err)
	}
	health := appDo(t, handler, http.MethodGet, "/api/v1/connectors/inbox/health", server.apiKey, nil)
	if health.Code != http.StatusOK || !strings.Contains(health.Body.String(), "endpoint enrollment") {
		t.Fatalf("legacy mail health = %d %s", health.Code, health.Body)
	}

	post := func(path, token, payload string, want int) *httptest.ResponseRecorder {
		t.Helper()
		resp := appDo(t, handler, http.MethodPost, path, token, json.RawMessage(payload))
		if resp.Code != want {
			t.Fatalf("%s returned %d, want %d: %s", path, resp.Code, want, resp.Body)
		}
		return resp
	}
	member := post("/api/v1/members", server.apiKey, `{"id":"operator","kind":"user","role":"operator"}`, http.StatusCreated)
	var operator struct{ Key string }
	if err := json.Unmarshal(member.Body.Bytes(), &operator); err != nil {
		t.Fatal(err)
	}
	const connect = "/api/v1/connectors/inbox/connect"
	const body = `{"mailDestinations":{"imap.poll":"imaps://mail.fixture.test:993"}}`
	post(connect, server.apiKey, `{}`, http.StatusBadRequest)
	post(connect, operator.Key, body, http.StatusForbidden)
	consent := post(connect, server.apiKey, body, http.StatusOK)
	var state struct{ State string }
	if err := json.Unmarshal(consent.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	callback := httptest.NewRequest(http.MethodGet, "/api/v1/connectors/callback?state="+url.QueryEscape(state.State)+"&code=fixture", nil)
	for _, cookie := range consent.Result().Cookies() {
		callback.AddCookie(cookie)
	}
	done := httptest.NewRecorder()
	handler.ServeHTTP(done, callback)
	if done.Code != http.StatusOK {
		t.Fatalf("consent callback = %d %s", done.Code, done.Body)
	}
	grant, err := db.GetConnectorGrant(t.Context(), "inbox")
	if err != nil || grant.MailDestinations["imap.poll"] != "imaps://mail.fixture.test:993" {
		t.Fatalf("approved destinations = %+v, err = %v", grant.MailDestinations, err)
	}
	bundle, err := server.vault.ResolveConnectorGrant(t.Context(), grant.CredentialID, "", grant.Provider)
	if err != nil || bundle.MailDestinations["imap.poll"] != grant.MailDestinations["imap.poll"] {
		t.Fatalf("credential and connector destinations differ: %v", err)
	}
	post("/api/v1/connectors/inbox/refresh", operator.Key, `{}`, http.StatusOK)
	refreshed, err := db.GetConnectorGrant(t.Context(), "inbox")
	if err != nil || refreshed.CredentialID != grant.CredentialID || refreshed.MailDestinations["imap.poll"] != grant.MailDestinations["imap.poll"] {
		t.Fatalf("refresh changed the approved connector: %v", err)
	}
	bundle, err = server.vault.ResolveConnectorGrant(t.Context(), refreshed.CredentialID, "", refreshed.Provider)
	if err != nil || bundle.MailDestinations["imap.poll"] != grant.MailDestinations["imap.poll"] {
		t.Fatalf("refresh changed sealed destination: %v", err)
	}

}
