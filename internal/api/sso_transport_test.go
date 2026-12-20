package api

import (
	"github.com/coreos/go-oidc/v3/oidc"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestRejectInsecureJWKS(t *testing.T) {
	s, _ := testServer(t)
	s.apiKey = "owner"
	s.allowedOrigin = "https://workspace.test"
	client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"issuer":"https://issuer.test","authorization_endpoint":"https://issuer.test/auth","token_endpoint":"https://issuer.test/token","jwks_uri":"http://keys.test/keys","id_token_signing_alg_values_supported":["RS256"]}`))}, nil
	})}
	ctx := oidc.ClientContext(t.Context(), client)
	if err := s.EnableSSO(ctx, "https://issuer.test", "app", ""); err == nil {
		t.Fatal("SSO accepted HTTP verification-key endpoint")
	}
}
