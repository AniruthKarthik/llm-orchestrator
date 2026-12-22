package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const sessionCookie = "orch_session"
const sessionLifetime = 12 * time.Hour

func (s *Server) authMiddleware(routes *http.ServeMux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/sso/start", "/api/v1/sso/callback":
			if s.sso != nil && r.Method == http.MethodGet {
				next.ServeHTTP(w, r)
				return
			}
		case "/api/v1/connectors/callback":
			if r.Method == http.MethodGet {
				next.ServeHTTP(w, r)
				return
			}
		case "/api/v1/channels/slack/events":
			if r.Method == http.MethodPost {
				next.ServeHTTP(w, r)
				return
			}
		case "/api/v1/channels/discord/interactions":
			if r.Method == http.MethodPost {
				next.ServeHTTP(w, r)
				return
			}
		case "/api/v1/channels/whatsapp/webhook":
			if r.Method == http.MethodGet || r.Method == http.MethodPost {
				next.ServeHTTP(w, r)
				return
			}
		case "/api/v1/channels/voice/webhook":
			if r.Method == http.MethodPost {
				next.ServeHTTP(w, r)
				return
			}
		case "/api/v1/health", "/api/v1/ready", "/api/v1/session":
			if r.URL.Path == "/api/v1/session" && s.isAppCredential(r) {
				writeError(w, http.StatusForbidden, "app credential cannot access operator session")
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/triggers/") && strings.HasSuffix(r.URL.Path, "/events") {
			parts := strings.Split(r.URL.Path, "/")
			if len(parts) == 6 && parts[4] != "" {
				next.ServeHTTP(w, r)
				return
			}
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/apps/") {
			next.ServeHTTP(w, r)
			return
		}
		if s.apiKey == "" || !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		if s.isAppCredential(r) {
			writeError(w, http.StatusForbidden, "app credential cannot access operator APIs")
			return
		}
		if scoped, ok := s.triggerRequest(r); ok {
			_, pattern := routes.Handler(r)
			switch pattern {
			case executeWorkflowRoute, executionStatusRoute, mcpRoute:
				next.ServeHTTP(w, scoped.WithContext(executor.WithActor(scoped.Context(), "trigger:"+triggerWorkflow(scoped))))
			default:
				writeError(w, http.StatusForbidden, "workflow trigger credential does not allow this operation")
			}
			return
		}
		if workerReq, ok := s.workerRequest(r); ok {
			_, pattern := routes.Handler(r)
			switch pattern {
			case workerClaimRoute, workerResultRoute:
				next.ServeHTTP(w, workerReq)
			default:
				writeError(w, http.StatusForbidden, "external worker credential does not allow this operation")
			}
			return
		}
		_, routePattern := routes.Handler(r)
		if routePattern == workerClaimRoute || routePattern == workerResultRoute {
			writeError(w, http.StatusUnauthorized, "worker credential required")
			return
		}
		digest := ""
		if key := headerKey(r); key != "" {
			digest = s.credentialDigest(key)
		} else {
			csrf, sessionID := s.session(r)
			if csrf == "" {
				writeError(w, http.StatusUnauthorized, "authentication required")
				return
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead && (!sameOrigin(r) || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(csrf)) != 1) {
				writeError(w, http.StatusForbidden, "invalid request origin or CSRF token")
				return
			}
			digest = sessionID
		}
		member, err := s.identify(r.Context(), digest)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusUnauthorized, "authentication required")
			} else {
				s.writeStoreError(w, err)
			}
			return
		}
		_, route := routes.Handler(r)
		if !allowed(member.Role, route) {
			writeError(w, http.StatusForbidden, "role does not allow this operation")
			return
		}
		ctx := executor.WithActor(r.Context(), member.ID)
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, memberKey{}, member)))
	})
}

func (s *Server) credentialDigest(key string) string {
	if key != "" && keysMatch(key, s.apiKey) {
		return "owner"
	}
	return keyDigest(key)
}

func headerKey(r *http.Request) string {
	if key := r.Header.Get("X-API-Key"); key != "" {
		return key
	}
	scheme, key, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if ok && strings.EqualFold(scheme, "Bearer") {
		return key
	}
	return ""
}

func keysMatch(a, b string) bool {
	aHash, bHash := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(aHash[:], bHash[:]) == 1
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	csrf, digest := s.session(r)
	if s.apiKey == "" {
		digest = "owner"
	}
	if digest != "" {
		member, err := s.identify(r.Context(), digest)
		if err == nil && (member.Kind == "user" || member.Kind == "sso") {
			s.writeSession(w, member, csrf)
			return
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.writeStoreError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ssoEnabled": s.sso != nil, "authenticated": false, "csrfToken": ""})
}

func (s *Server) writeSession(w http.ResponseWriter, member store.Member, csrf string) {
	writeJSON(w, http.StatusOK, map[string]any{"ssoEnabled": s.sso != nil, "authenticated": true, "csrfToken": csrf, "workspaceId": s.store.WorkspaceID(), "memberId": member.ID, "role": member.Role, "membersEnabled": s.apiKey != "", "composeEditing": s.composeEditing && member.Role == "owner"})
}

func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.apiKey == "" {
		s.handleGetSession(w, r)
		return
	}
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "invalid request origin")
		return
	}
	var body struct {
		APIKey string `json:"apiKey"`
	}
	if !decodeRequest(w, r, &body) {
		return
	}
	member, err := s.identify(r.Context(), s.credentialDigest(body.APIKey))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.writeStoreError(w, err)
		return
	}
	if err != nil || member.Kind != "user" {
		writeError(w, http.StatusUnauthorized, "invalid API key")
		return
	}
	s.writeSession(w, member, s.issueSession(w, r, member))
}

func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.apiKey != "" {
		csrf, digest := s.session(r)
		if digest != "" {
			if !sameOrigin(r) {
				writeError(w, http.StatusForbidden, "invalid request origin")
				return
			}
			gotCSRF := r.Header.Get("X-CSRF-Token")
			if csrf == "" || subtle.ConstantTimeCompare([]byte(gotCSRF), []byte(csrf)) != 1 {
				writeError(w, http.StatusForbidden, "invalid CSRF token")
				return
			}
		}
	}
	origin, _ := url.Parse(r.Header.Get("Origin"))
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/api/v1",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil || strings.HasPrefix(s.allowedOrigin, "https://") || (origin != nil && origin.Scheme == "https"),
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": false, "csrfToken": ""})
}

func (s *Server) issueSession(w http.ResponseWriter, r *http.Request, member store.Member) string {
	csrf := rand.Text()
	expiry := time.Now().Add(sessionLifetime)
	payload := member.KeyDigest + "." + csrf + "." + strconv.FormatInt(expiry.Unix(), 10)
	origin, _ := url.Parse(r.Header.Get("Origin"))
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: payload + "." + s.signSession(payload),
		Path: "/api/v1", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: r.TLS != nil || strings.HasPrefix(s.allowedOrigin, "https://") || (origin != nil && origin.Scheme == "https"), Expires: expiry,
	})
	return csrf
}

func (s *Server) session(r *http.Request) (string, string) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || len(s.sessionKey) == 0 {
		return "", ""
	}
	payload, signature, ok := cutLast(cookie.Value, ".")
	if !ok || !hmac.Equal([]byte(signature), []byte(s.signSession(payload))) {
		return "", ""
	}
	digest, rest, _ := strings.Cut(payload, ".")
	csrf, expires, ok := strings.Cut(rest, ".")
	expiry, err := strconv.ParseInt(expires, 10, 64)
	if !ok || err != nil || time.Now().Unix() >= expiry {
		return "", ""
	}
	return csrf, digest
}

func cutLast(value, sep string) (string, string, bool) {
	i := strings.LastIndex(value, sep)
	if i < 0 {
		return "", "", false
	}
	return value[:i], value[i+len(sep):], true
}

func (s *Server) signSession(payload string) string {
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func sameOrigin(r *http.Request) bool {
	origin, err := url.Parse(r.Header.Get("Origin"))
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return err == nil && origin.Scheme == scheme &&
		strings.EqualFold(origin.Host, r.Host) && origin.User == nil &&
		origin.Path == "" && origin.RawQuery == "" && origin.Fragment == ""
}
