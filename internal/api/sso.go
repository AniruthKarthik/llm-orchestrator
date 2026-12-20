package api

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const ssoCookie = "orch_sso"

type ssoClient struct {
	issuer   string
	oauth    oauth2.Config
	exchange func(context.Context, string, string, string) (string, error)
	mu       sync.Mutex
	attempts map[string]time.Time
}

// EnableSSO uses the configured issuer's discovery, token verification and keys.
// Membership binds the issuer and subject, never a caller-supplied email address.
func (s *Server) EnableSSO(ctx context.Context, issuer, clientID, secret string) error {
	if issuer == "" && clientID == "" && secret == "" {
		return nil
	}
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || clientID == "" || s.apiKey == "" || !strings.HasPrefix(s.allowedOrigin, "https://") {
		return errors.New("SSO requires an HTTPS issuer, client ID, authenticated workspace and HTTPS origin")
	}
	client := http.DefaultClient
	if configured, ok := ctx.Value(oauth2.HTTPClient).(*http.Client); ok {
		client = configured
	}
	guarded := *client
	transport := guarded.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	guarded.Transport = httpsOnlyTransport{transport}
	ctx = oidc.ClientContext(ctx, &guarded)
	p, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return errors.New("SSO issuer discovery failed")
	}
	c := &ssoClient{issuer: issuer, oauth: oauth2.Config{ClientID: clientID, ClientSecret: secret, Endpoint: p.Endpoint(), RedirectURL: s.allowedOrigin + "/api/v1/sso/callback", Scopes: []string{oidc.ScopeOpenID}}}
	var discovery struct {
		Keys string `json:"jwks_uri"`
	}
	if err := p.Claims(&discovery); err != nil {
		return errors.New("invalid SSO discovery")
	}
	for _, endpoint := range []string{c.oauth.Endpoint.AuthURL, c.oauth.Endpoint.TokenURL, discovery.Keys} {
		u, err := url.Parse(endpoint)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return errors.New("SSO requires HTTPS authorization, token and verification-key endpoints")
		}
	}
	verifier := p.Verifier(&oidc.Config{ClientID: clientID})
	c.exchange = func(ctx context.Context, code, pkce, nonce string) (string, error) {
		token, err := c.oauth.Exchange(oidc.ClientContext(ctx, &guarded), code, oauth2.VerifierOption(pkce))
		if err != nil {
			return "", errors.New("SSO code exchange failed")
		}
		raw, ok := token.Extra("id_token").(string)
		if !ok {
			return "", errors.New("SSO response missing identity")
		}
		id, err := verifier.Verify(ctx, raw)
		if err != nil || id.Nonce != nonce || id.Subject == "" {
			return "", errors.New("SSO identity verification failed")
		}
		return id.Subject, nil
	}
	s.sso = c
	return nil
}

func (c *ssoClient) subject(subject string) string { return keyDigest(c.issuer + "\x00" + subject) }

func (s *Server) startSSO(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	c := s.sso
	verifier := oauth2.GenerateVerifier()
	state := rand.Text()
	expiry := time.Now().Add(5 * time.Minute)
	c.mu.Lock()
	if c.attempts == nil {
		c.attempts = make(map[string]time.Time)
	}
	for key, expires := range c.attempts {
		if !time.Now().Before(expires) {
			delete(c.attempts, key)
		}
	}
	if len(c.attempts) >= 1024 {
		c.mu.Unlock()
		writeError(w, 429, "too many pending sign-ins")
		return
	}
	c.attempts[state] = expiry
	c.mu.Unlock()
	payload := state + "." + verifier + "." + strconv.FormatInt(expiry.Unix(), 10)
	http.SetCookie(w, &http.Cookie{Name: ssoCookie, Value: payload + "." + s.signSession(payload), Path: "/api/v1/sso", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, Expires: expiry})
	http.Redirect(w, r, c.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oidc.Nonce(s.signSession("nonce."+verifier))), http.StatusSeeOther)
}

func (s *Server) finishSSO(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	http.SetCookie(w, &http.Cookie{Name: ssoCookie, Path: "/api/v1/sso", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1})
	cookie, err := r.Cookie(ssoCookie)
	if err != nil {
		writeError(w, 400, "invalid SSO state")
		return
	}
	payload, signature, ok := cutLast(cookie.Value, ".")
	parts := strings.Split(payload, ".")
	if !ok || !keysMatch(signature, s.signSession(payload)) || len(parts) != 3 || parts[0] != r.URL.Query().Get("state") || r.URL.Query().Get("code") == "" {
		writeError(w, 400, "invalid SSO state")
		return
	}
	expires, err := strconv.ParseInt(parts[2], 10, 64)
	c := s.sso
	c.mu.Lock()
	deadline, exists := c.attempts[parts[0]]
	delete(c.attempts, parts[0])
	c.mu.Unlock()
	if err != nil || !exists || time.Now().Unix() >= expires || !time.Now().Before(deadline) {
		writeError(w, 400, "expired SSO state")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	subject, err := c.exchange(ctx, r.URL.Query().Get("code"), parts[1], s.signSession("nonce."+parts[1]))
	if err != nil {
		writeError(w, 401, "SSO sign-in failed")
		return
	}
	member, err := s.store.MemberBySubject(r.Context(), c.subject(subject))
	if err != nil {
		writeError(w, 403, "SSO identity has no workspace membership")
		return
	}
	s.issueSession(w, r, member)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ConfigureWorkspace is called before exposing routes in a shared service.
func (s *Server) ConfigureWorkspace(key, origin string) {
	s.shared = true
	s.executor.RequireManagedProviders()
	s.apiKey = key
	s.allowedOrigin = origin
	s.composeEditing = false
}

type httpsOnlyTransport struct{ base http.RoundTripper }

func (t httpsOnlyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" {
		return nil, errors.New("SSO transport requires HTTPS")
	}
	return t.base.RoundTrip(r)
}
