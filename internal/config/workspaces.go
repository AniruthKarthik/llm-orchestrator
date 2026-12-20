package config

import (
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
)

type Workspace struct {
	OverlapPolicies  map[string]string `json:"workflowOverlap"`
	ID               string            `json:"id"`
	Origin           string            `json:"origin"`
	APIKey           string            `json:"apiKey"`
	DatabaseURL      string            `json:"databaseUrl"`
	VaultKey         string            `json:"vaultKey"`
	OIDCIssuer       string            `json:"oidcIssuer"`
	OIDCClientID     string            `json:"oidcClientId"`
	OIDCClientSecret string            `json:"oidcClientSecret"`
}

func httpsOrigin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && !strings.Contains(u.Host, "*") && u.User == nil && u.Path == "" && u.RawQuery == "" && u.Fragment == ""
}

// Workspaces validates the full manifest before any store is opened.
func (c *Config) Workspaces() ([]Workspace, error) {
	raw := os.Getenv("WORKSPACES_JSON")
	if raw == "" {
		var policies map[string]string
		if value := os.Getenv("WORKFLOW_OVERLAP_JSON"); value != "" {
			if json.Unmarshal([]byte(value), &policies) != nil {
				return nil, errors.New("invalid WORKFLOW_OVERLAP_JSON")
			}
		}
		return []Workspace{{OverlapPolicies: policies, ID: c.WorkspaceID, Origin: os.Getenv("ALLOWED_ORIGIN"), APIKey: os.Getenv("API_KEY"), DatabaseURL: c.Database.URL, VaultKey: os.Getenv("VAULT_KEY"), OIDCIssuer: os.Getenv("OIDC_ISSUER"), OIDCClientID: os.Getenv("OIDC_CLIENT_ID"), OIDCClientSecret: os.Getenv("OIDC_CLIENT_SECRET")}}, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var specs []Workspace
	if decoder.Decode(&specs) != nil || decoder.Decode(new(any)) != io.EOF || len(specs) == 0 || len(specs) > 100 {
		return nil, errors.New("invalid WORKSPACES_JSON manifest")
	}
	ids, hosts, keys := map[string]bool{}, map[string]bool{}, map[string]bool{}
	validID := regexp.MustCompile("^[a-z][a-z0-9_-]{0,62}$")
	for _, spec := range specs {
		if !validID.MatchString(spec.ID) || !httpsOrigin(spec.Origin) || len(spec.APIKey) < 32 || strings.ContainsAny(spec.APIKey, " \r\n\t") || ids[spec.ID] || hosts[strings.ToLower(spec.Origin)] || keys[spec.APIKey] {
			return nil, errors.New("shared workspaces require unique IDs, HTTPS origins and distinct owner keys of at least 32 non-space characters")
		}
		if os.Getenv("DEPLOYMENT_MODE") == "production" && (spec.DatabaseURL == "" || c.Database.AllowMemoryFallback || os.Getenv("ENABLE_COMPOSE_EDITING") == "true") {
			return nil, errors.New("production shared workspaces require PostgreSQL and disabled memory fallback and Compose editing")
		}
		ids[spec.ID], hosts[strings.ToLower(spec.Origin)], keys[spec.APIKey] = true, true, true
	}
	return specs, nil
}
