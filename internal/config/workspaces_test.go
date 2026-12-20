package config

import (
	"encoding/json"
	"testing"
)

func TestSharedWorkspaceConfiguration(t *testing.T) {
	t.Setenv("DEPLOYMENT_MODE", "production")
	t.Setenv("ENABLE_COMPOSE_EDITING", "false")
	t.Setenv("ALLOW_MEMORY_FALLBACK", "false")
	base := Workspace{ID: "red", Origin: "https://red.test", APIKey: "red-test-owner-key-at-least-32-bytes", DatabaseURL: "postgres://localhost/red"}
	configure := func(specs []Workspace) {
		t.Helper()
		raw, err := json.Marshal(specs)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("WORKSPACES_JSON", string(raw))
	}
	configure([]Workspace{base})
	if err := Load().Validate(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"http", "wildcard", "missing-database", "short-key", "duplicate-id", "duplicate-host", "duplicate-key"} {
		t.Run(name, func(t *testing.T) {
			candidate := base
			specs := []Workspace{}
			switch name {
			case "http":
				candidate.Origin = "http://red.test"
			case "wildcard":
				candidate.Origin = "https://*.test"
			case "missing-database":
				candidate.DatabaseURL = ""
			case "short-key":
				candidate.APIKey = "weak"
			case "duplicate-id":
				candidate.Origin = "https://blue.test"
				candidate.APIKey = "blue-test-owner-key-at-least-32-bytes"
				specs = append(specs, base)
			case "duplicate-host":
				candidate.ID = "blue"
				candidate.APIKey = "blue-test-owner-key-at-least-32-bytes"
				specs = append(specs, base)
			case "duplicate-key":
				candidate.ID = "blue"
				candidate.Origin = "https://blue.test"
				specs = append(specs, base)
			}
			configure(append(specs, candidate))
			if err := Load().Validate(); err == nil {
				t.Fatal("accepted invalid configuration")
			}
		})
	}
}
