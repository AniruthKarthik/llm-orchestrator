package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const sessionCookie = "orch_session"
const sessionLifetime = 12 * time.Hour

func (s *Server) authMiddleware(routes *http.ServeMux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/health", "/api/v1/ready", "/api/v1/session":
			next.ServeHTTP(w, r)
			return
		}
		if s.apiKey == "" || !strings.HasPrefix(r.URL.Path, "/api/") || s.validHeaderKey(r) {
			next.ServeHTTP(w, r)
			return
		}
		if scoped, ok := s.triggerRequest(r); ok {
			_, pattern := routes.Handler(r)
			switch pattern {
			case executeWorkflowRoute, executionStatusRoute:
				next.ServeHTTP(w, scoped)
			default:
				writeError(w, http.StatusForbidden, "workflow trigger credential does not allow this operation")
			}
			return
		}
		csrf := s.sessionCSRF(r)
		if csrf == "" {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead &&
			(!sameOrigin(r) || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(csrf)) != 1) {
			writeError(w, http.StatusForbidden, "invalid request origin or CSRF token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) validHeaderKey(r *http.Request) bool {
	key := headerKey(r)
	return key != "" && keysMatch(key, s.apiKey)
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
	csrf := s.sessionCSRF(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": s.apiKey == "" || csrf != "",
		"csrfToken":     csrf,
	})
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
	if !keysMatch(body.APIKey, s.apiKey) {
		writeError(w, http.StatusUnauthorized, "invalid API key")
		return
	}
	csrf := rand.Text()
	expiry := time.Now().Add(sessionLifetime)
	payload := csrf + "." + strconv.FormatInt(expiry.Unix(), 10)
	origin, _ := url.Parse(r.Header.Get("Origin"))
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: payload + "." + s.signSession(payload),
		Path: "/api/v1", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: r.TLS != nil || origin.Scheme == "https", Expires: expiry,
	})
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true, "csrfToken": csrf})
}

func (s *Server) sessionCSRF(r *http.Request) string {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || len(s.sessionKey) == 0 {
		return ""
	}
	payload, signature, ok := cutLast(cookie.Value, ".")
	if !ok || !hmac.Equal([]byte(signature), []byte(s.signSession(payload))) {
		return ""
	}
	csrf, expires, ok := strings.Cut(payload, ".")
	expiry, err := strconv.ParseInt(expires, 10, 64)
	if !ok || err != nil || time.Now().Unix() >= expiry {
		return ""
	}
	return csrf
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
