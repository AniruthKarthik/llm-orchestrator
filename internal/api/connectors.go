package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
	"golang.org/x/oauth2"
)

const connectorCookie = "orch_conn_oauth"

type pendingConnectorOAuth struct {
	connectorID      string
	credentialID     string
	grantCreatedAt   time.Time
	wasRevoked       bool
	mailDestinations map[string]string
	verifier         string
	actor            string
	expiresAt        time.Time
}

type connectorHealthView struct {
	store.ConnectorGrant
	ComputedStatus  string   `json:"computedStatus"`
	MissingScopes   []string `json:"missingScopes,omitempty"`
	HasRefreshToken bool     `json:"hasRefreshToken"`
}

func (s *Server) callerRoleAndID(r *http.Request) (string, string) {
	if m, ok := r.Context().Value(memberKey{}).(store.Member); ok {
		return m.Role, m.ID
	}
	return "owner", executor.ActorFrom(r.Context())
}

func canAccessConnector(role, memberID string, g store.ConnectorGrant) bool {
	if role == "owner" || g.GrantType == store.GrantTeam {
		return true
	}
	return g.OwnerMemberID == memberID
}

func connectorHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New("OAuth token endpoint redirects are forbidden")
		},
	}
}

func (s *Server) connectorHealth(ctx context.Context, g store.ConnectorGrant) connectorHealthView {
	now := time.Now().UTC()
	status := store.ComputeConnectorStatus(g, now)
	hasRefresh := false
	if s.vault != nil && g.Status != store.ConnectorRevoked && g.Status != store.ConnectorPending && g.CredentialID != "" {
		bundle, err := s.vault.ResolveConnectorGrant(ctx, g.CredentialID, g.OwnerMemberID, g.Provider)
		if err != nil {
			status = store.ConnectorRevoked
			if g.HealthMessage == "" {
				g.HealthMessage = "stored credential unavailable or revoked"
			}
		} else {
			hasRefresh = bundle.RefreshToken != ""
			if !bundle.ExpiresAt.IsZero() && !now.Before(bundle.ExpiresAt) {
				status = store.ConnectorExpired
			}
			if g.Provider == "imap_smtp" && status == store.ConnectorConnected &&
				(len(g.MailDestinations) == 0 || !maps.Equal(g.MailDestinations, bundle.MailDestinations)) {
				g.HealthMessage = "mail credentials require reviewed endpoint enrollment"
			}

		}
	}
	return connectorHealthView{
		ConnectorGrant:  g,
		ComputedStatus:  status,
		MissingScopes:   store.MissingScopes(g.RequestedScopes, g.GrantedScopes),
		HasRefreshToken: hasRefresh,
	}
}

func (s *Server) handleConnectors(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	role, callerID := s.callerRoleAndID(r)
	id := r.PathValue("id")

	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if id != "" {
			g, err := s.store.GetConnectorGrant(ctx, id)
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
			if !canAccessConnector(role, callerID, g) {
				writeError(w, http.StatusForbidden, "cannot access another member's delegated grant")
				return
			}
			writeJSON(w, http.StatusOK, s.connectorHealth(ctx, g))
			return
		}
		all, err := s.store.ListConnectorGrants(ctx)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		out := make([]connectorHealthView, 0, len(all))
		for _, g := range all {
			if canAccessConnector(role, callerID, g) {
				out = append(out, s.connectorHealth(ctx, g))
			}
		}
		writeJSON(w, http.StatusOK, out)

	case http.MethodPost:
		if s.vault == nil {
			writeError(w, http.StatusServiceUnavailable, "vault must be enabled to manage connector grants")
			return
		}
		var req store.ConnectorGrant
		if !decodeRequest(w, r, &req) {
			return
		}
		if req.GrantType == store.GrantDelegatedUser && req.OwnerMemberID == "" {
			req.OwnerMemberID = callerID
		}
		if req.GrantType == store.GrantDelegatedUser && role != "owner" && req.OwnerMemberID != callerID {
			writeError(w, http.StatusForbidden, "cannot create a delegated grant for another member")
			return
		}
		if len(req.MailDestinations) > 0 && role != "owner" {
			writeError(w, http.StatusForbidden, "mail endpoints require owner enrollment")
			return
		}
		if req.CredentialID != "" {
			writeError(w, http.StatusBadRequest, "connector credential ID is assigned by the server")
			return
		}
		req.CredentialID = "conn-" + core.NewID()
		req.CreatedBy = callerID
		req.Status = store.ConnectorPending
		req.GrantedScopes = nil
		req.ExpiresAt = nil
		req.LastRefreshedAt = nil
		req.HealthMessage = "awaiting OAuth consent"
		saved, err := s.store.CreateConnectorGrant(ctx, req)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, s.connectorHealth(ctx, saved))

	case http.MethodDelete:
		g, err := s.store.GetConnectorGrant(ctx, id)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		if !canAccessConnector(role, callerID, g) {
			writeError(w, http.StatusForbidden, "cannot delete another member's delegated grant")
			return
		}
		if g.CredentialID != "" {
			_ = s.store.DeleteCredential(ctx, g.CredentialID)
		}
		if err := s.store.DeleteConnectorGrant(ctx, id); err != nil {
			s.writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) handleConnectorConnect(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "vault must be enabled to connect accounts")
		return
	}
	id := r.PathValue("id")
	role, callerID := s.callerRoleAndID(r)
	g, err := s.store.GetConnectorGrant(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !canAccessConnector(role, callerID, g) {
		writeError(w, http.StatusForbidden, "cannot connect another member's delegated grant")
		return
	}

	destinations := g.MailDestinations
	if r.ContentLength != 0 {
		var request struct {
			MailDestinations map[string]string `json:"mailDestinations"`
		}
		if !decodeRequest(w, r, &request) {
			return
		}
		if request.MailDestinations != nil {
			if g.Provider != "imap_smtp" {
				writeError(w, http.StatusBadRequest, "mailDestinations requires an imap_smtp connector")
				return
			}
			if role != "owner" {
				writeError(w, http.StatusForbidden, "mail endpoints require owner enrollment")
				return
			}
			destinations, err = store.NormalizeMailDestinations(request.MailDestinations)
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
		}
	}
	if g.Provider == "imap_smtp" && len(destinations) == 0 {
		writeError(w, http.StatusBadRequest, "mail consent requires at least one owner-approved endpoint")
		return
	}
	verifier := oauth2.GenerateVerifier()
	state := rand.Text()
	expiry := time.Now().UTC().Add(5 * time.Minute)
	s.connOAuthMu.Lock()
	if s.connOAuthStates == nil {
		s.connOAuthStates = make(map[string]pendingConnectorOAuth)
	}
	for k, v := range s.connOAuthStates {
		if !time.Now().Before(v.expiresAt) {
			delete(s.connOAuthStates, k)
		}
	}
	if len(s.connOAuthStates) >= 1024 {
		s.connOAuthMu.Unlock()
		writeError(w, http.StatusTooManyRequests, "too many pending connector consents")
		return
	}
	s.connOAuthStates[state] = pendingConnectorOAuth{
		connectorID: g.ID, credentialID: g.CredentialID, grantCreatedAt: g.CreatedAt,
		wasRevoked: g.Status == store.ConnectorRevoked, mailDestinations: destinations, verifier: verifier, actor: callerID, expiresAt: expiry,
	}
	s.connOAuthMu.Unlock()

	redirectBase := s.allowedOrigin
	if redirectBase == "" || redirectBase == "*" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		redirectBase = scheme + "://" + r.Host
	}
	oauthCfg := oauth2.Config{
		ClientID:    g.ClientID,
		Endpoint:    oauth2.Endpoint{AuthURL: g.AuthURL, TokenURL: g.TokenURL},
		RedirectURL: strings.TrimRight(redirectBase, "/") + "/api/v1/connectors/callback",
		Scopes:      g.RequestedScopes,
	}
	payload := state + "." + verifier + "." + g.ID + "." + strconv.FormatInt(expiry.Unix(), 10)
	http.SetCookie(w, &http.Cookie{
		Name:     connectorCookie,
		Value:    payload + "." + s.signSession(payload),
		Path:     "/api/v1/connectors",
		Secure:   strings.HasPrefix(redirectBase, "https://"),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Expires:  expiry,
	})
	authURL := oauthCfg.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.S256ChallengeOption(verifier))
	writeJSON(w, http.StatusOK, map[string]any{
		"id":               g.ID,
		"state":            state,
		"authorizationUrl": authURL,
		"redirectUrl":      oauthCfg.RedirectURL,
		"expiresAt":        expiry,
	})
}

type oauthTokenResponse struct {
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	TokenType        string `json:"token_type"`
	ExpiresIn        int64  `json:"expires_in"`
	Scope            string `json:"scope"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

func (s *Server) postOAuthToken(ctx context.Context, g store.ConnectorGrant, form url.Values) (oauthTokenResponse, int, error) {
	if g.ClientSecretRef != "" {
		secret, err := s.vault.ResolveConnectorClientSecret(ctx, g.ClientSecretRef, g.ID, g.Provider)
		if err != nil {
			return oauthTokenResponse{}, http.StatusForbidden, errors.New("connector client secret unavailable in vault")
		}
		form.Set("client_secret", secret)
	}
	form.Set("client_id", g.ClientID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return oauthTokenResponse{}, http.StatusBadGateway, errors.New("invalid token endpoint request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := connectorHTTPClient().Do(req)
	if err != nil {
		return oauthTokenResponse{}, http.StatusBadGateway, errors.New("token exchange transport failed")
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return oauthTokenResponse{}, http.StatusBadGateway, errors.New("failed to read token response")
	}
	var tok oauthTokenResponse
	if err := json.Unmarshal(body, &tok); err != nil {
		return oauthTokenResponse{}, resp.StatusCode, fmt.Errorf("token endpoint returned invalid JSON (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || tok.Error != "" {
		msg := tok.Error
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		// Never forward raw error_description (may echo tokens); also redact request/response secrets.
		for _, secret := range []string{
			tok.AccessToken, tok.RefreshToken,
			form.Get("client_secret"), form.Get("refresh_token"), form.Get("code"), form.Get("code_verifier"),
		} {
			if secret != "" {
				msg = strings.ReplaceAll(msg, secret, "[REDACTED]")
			}
		}
		return tok, resp.StatusCode, errors.New(msg)
	}
	if tok.AccessToken == "" {
		return tok, resp.StatusCode, errors.New("token endpoint omitted access_token")
	}
	return tok, resp.StatusCode, nil
}

func parseScopesField(raw string) []string {
	raw = strings.ReplaceAll(raw, ",", " ")
	fields := strings.Fields(raw)
	seen := make(map[string]bool, len(fields))
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

func (s *Server) handleConnectorCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	http.SetCookie(w, &http.Cookie{Name: connectorCookie, Path: "/api/v1/connectors", HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1})
	if s.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "vault is disabled")
		return
	}
	cookie, err := r.Cookie(connectorCookie)
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing OAuth consent state cookie")
		return
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 5 {
		writeError(w, http.StatusBadRequest, "malformed OAuth consent state cookie")
		return
	}
	payload := strings.Join(parts[:4], ".")
	if subtle.ConstantTimeCompare([]byte(parts[4]), []byte(s.signSession(payload))) != 1 {
		writeError(w, http.StatusBadRequest, "invalid OAuth state signature")
		return
	}
	state, verifier, connID, expStr := parts[0], parts[1], parts[2], parts[3]
	expUnix, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || time.Now().Unix() > expUnix {
		writeError(w, http.StatusBadRequest, "OAuth consent state expired")
		return
	}
	qState := r.URL.Query().Get("state")
	if qState == "" || subtle.ConstantTimeCompare([]byte(qState), []byte(state)) != 1 {
		writeError(w, http.StatusBadRequest, "OAuth state mismatch")
		return
	}
	s.connOAuthMu.Lock()
	pending, exists := s.connOAuthStates[state]
	delete(s.connOAuthStates, state)
	s.connOAuthMu.Unlock()
	if !exists || pending.connectorID != connID || pending.verifier != verifier || !time.Now().Before(pending.expiresAt) {
		writeError(w, http.StatusBadRequest, "OAuth consent state already used or expired")
		return
	}

	g, err := s.store.GetConnectorGrant(r.Context(), connID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if g.CredentialID != pending.credentialID || !g.CreatedAt.Equal(pending.grantCreatedAt) ||
		(g.Status == store.ConnectorRevoked && !pending.wasRevoked) {
		writeError(w, http.StatusConflict, "connector authorization changed during consent")
		return
	}
	now := time.Now().UTC()
	g.LastCheckedAt = &now
	if oauthErr := r.URL.Query().Get("error"); oauthErr != "" {
		g.Status = store.ConnectorError
		g.HealthMessage = observer.RedactString("consent denied: " + oauthErr)
		_, _ = s.store.UpdateConnectorGrant(r.Context(), g)
		writeError(w, http.StatusBadRequest, g.HealthMessage)
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		writeError(w, http.StatusBadRequest, "missing authorization code")
		return
	}

	redirectBase := s.allowedOrigin
	if redirectBase == "" || redirectBase == "*" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		redirectBase = scheme + "://" + r.Host
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {strings.TrimRight(redirectBase, "/") + "/api/v1/connectors/callback"},
	}
	tok, _, err := s.postOAuthToken(r.Context(), g, form)
	if err != nil {
		g.Status = store.ConnectorError
		g.HealthMessage = observer.RedactString(err.Error())
		_, _ = s.store.UpdateConnectorGrant(r.Context(), g)
		writeError(w, http.StatusBadGateway, g.HealthMessage)
		return
	}

	var expiresAt time.Time
	if tok.ExpiresIn > 0 {
		expiresAt = now.Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	granted := parseScopesField(tok.Scope)
	bundle := secrets.OAuthTokenBundle{
		AccessToken:      tok.AccessToken,
		RefreshToken:     tok.RefreshToken,
		TokenType:        tok.TokenType,
		ExpiresAt:        expiresAt,
		Scopes:           granted,
		MailDestinations: pending.mailDestinations,
	}
	g.MailDestinations = pending.mailDestinations
	g.CredentialID = "conn-" + core.NewID()
	credential, err := s.vault.SealConnectorGrant(g.CredentialID, g.OwnerMemberID, g.Provider, bundle)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to seal connector credentials")
		return
	}

	g.GrantedScopes = granted
	if !expiresAt.IsZero() {
		g.ExpiresAt = &expiresAt
	} else {
		g.ExpiresAt = nil
	}
	g.LastRefreshedAt = &now
	missing := store.MissingScopes(g.RequestedScopes, g.GrantedScopes)
	if len(missing) > 0 {
		g.Status = store.ConnectorInsufficientScopes
		g.HealthMessage = "missing required scopes: " + strings.Join(missing, ", ")
	} else {
		g.Status = store.ConnectorConnected
		g.HealthMessage = "all requested scopes granted"
	}
	s.connOAuthMu.Lock()
	saved, err := s.store.UpdateConnectorAuthorization(r.Context(), g, &credential)
	s.connOAuthMu.Unlock()
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "text/html") {
		http.Redirect(w, r, "/config?connector="+url.QueryEscape(saved.ID)+"&status="+url.QueryEscape(saved.Status), http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, s.connectorHealth(r.Context(), saved))
}

func (s *Server) handleConnectorHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	role, callerID := s.callerRoleAndID(r)
	g, err := s.store.GetConnectorGrant(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !canAccessConnector(role, callerID, g) {
		writeError(w, http.StatusForbidden, "cannot inspect another member's delegated grant")
		return
	}
	now := time.Now().UTC()
	g.LastCheckedAt = &now
	view := s.connectorHealth(r.Context(), g)
	if g.Status != view.ComputedStatus {
		g.Status = view.ComputedStatus
		if _, err := s.store.UpdateConnectorGrant(r.Context(), g); err != nil && !errors.Is(err, store.ErrConflict) {
			s.writeStoreError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleConnectorRefresh(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "vault must be enabled to refresh connector tokens")
		return
	}
	id := r.PathValue("id")
	role, callerID := s.callerRoleAndID(r)
	g, err := s.store.GetConnectorGrant(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !canAccessConnector(role, callerID, g) {
		writeError(w, http.StatusForbidden, "cannot refresh another member's delegated grant")
		return
	}
	if g.Status == store.ConnectorPending {
		writeError(w, http.StatusConflict, "connector must complete consent before refreshing")
		return
	}
	if g.Status == store.ConnectorRevoked {
		writeError(w, http.StatusConflict, "connector grant is revoked; reconnect required")
		return
	}
	bundle, err := s.vault.ResolveConnectorGrant(r.Context(), g.CredentialID, g.OwnerMemberID, g.Provider)
	if err != nil {
		g.Status = store.ConnectorRevoked
		g.HealthMessage = "stored credential unavailable or revoked"
		_, _ = s.store.UpdateConnectorGrant(r.Context(), g)
		writeError(w, http.StatusConflict, g.HealthMessage)
		return
	}
	if bundle.RefreshToken == "" {
		writeError(w, http.StatusConflict, "connector has no refresh token; reconnect required")
		return
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {bundle.RefreshToken},
	}
	tok, status, err := s.postOAuthToken(r.Context(), g, form)
	now := time.Now().UTC()
	g.LastCheckedAt = &now
	if err != nil {
		if status == http.StatusUnauthorized || status == http.StatusForbidden || strings.Contains(err.Error(), "invalid_grant") {
			g.Status = store.ConnectorExpired
		} else {
			g.Status = store.ConnectorError
		}
		g.HealthMessage = observer.RedactString(err.Error())
		_, _ = s.store.UpdateConnectorGrant(r.Context(), g)
		code := http.StatusBadGateway
		if g.Status == store.ConnectorExpired {
			code = http.StatusConflict
		}
		writeJSON(w, code, map[string]any{"error": g.HealthMessage, "connector": s.connectorHealth(r.Context(), g)})
		return
	}
	nextRefresh := tok.RefreshToken
	if nextRefresh == "" {
		nextRefresh = bundle.RefreshToken
	}
	granted := bundle.Scopes
	if tok.Scope != "" {
		granted = parseScopesField(tok.Scope)
	}
	var expiresAt time.Time
	if tok.ExpiresIn > 0 {
		expiresAt = now.Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	newBundle := secrets.OAuthTokenBundle{
		AccessToken:      tok.AccessToken,
		RefreshToken:     nextRefresh,
		TokenType:        tok.TokenType,
		ExpiresAt:        expiresAt,
		Scopes:           granted,
		MailDestinations: bundle.MailDestinations,
	}
	s.connOAuthMu.Lock()
	cur, curErr := s.store.GetConnectorGrant(r.Context(), id)
	if curErr != nil || cur.Status == store.ConnectorRevoked || cur.CredentialID != g.CredentialID {
		s.connOAuthMu.Unlock()
		writeError(w, http.StatusConflict, "connector grant was revoked or replaced during refresh")
		return
	}
	credential, err := s.vault.SealConnectorGrant(g.CredentialID, g.OwnerMemberID, g.Provider, newBundle)
	if err != nil {
		s.connOAuthMu.Unlock()
		writeError(w, http.StatusInternalServerError, "failed to rotate connector credentials")
		return
	}
	g.GrantedScopes = granted
	if !expiresAt.IsZero() {
		g.ExpiresAt = &expiresAt
	} else {
		g.ExpiresAt = nil
	}
	g.LastRefreshedAt = &now
	missing := store.MissingScopes(g.RequestedScopes, g.GrantedScopes)
	if len(missing) > 0 {
		g.Status = store.ConnectorInsufficientScopes
		g.HealthMessage = "missing required scopes: " + strings.Join(missing, ", ")
	} else {
		g.Status = store.ConnectorConnected
		g.HealthMessage = "token refreshed"
	}
	saved, err := s.store.UpdateConnectorAuthorization(r.Context(), g, &credential)
	s.connOAuthMu.Unlock()
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.connectorHealth(r.Context(), saved))
}

func (s *Server) handleConnectorRevoke(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	role, callerID := s.callerRoleAndID(r)
	g, err := s.store.GetConnectorGrant(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !canAccessConnector(role, callerID, g) {
		writeError(w, http.StatusForbidden, "cannot revoke another member's delegated grant")
		return
	}
	s.connOAuthMu.Lock()
	defer s.connOAuthMu.Unlock()
	now := time.Now().UTC()
	g.Status = store.ConnectorRevoked
	g.GrantedScopes = nil
	g.ExpiresAt = nil
	g.LastCheckedAt = &now
	g.HealthMessage = "revoked by " + callerID
	saved, err := s.store.UpdateConnectorAuthorization(r.Context(), g, nil)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.connectorHealth(r.Context(), saved))
}
