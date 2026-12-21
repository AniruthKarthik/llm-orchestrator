package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

func TestTemplateCLICommands(t *testing.T) {
	dir := t.TempDir()
	spec := core.WorkflowTemplateSpec{
		ID:   "cli-tpl",
		Name: "CLI Template",
		RequiredConnections: []core.TemplateConnectionRequirement{
			{Alias: "drive", Provider: "google_workspace", Scopes: []string{"drive.readonly"}},
		},
		Workflow: core.TemplateWorkflowDef{
			Name:  "CLI Workflow",
			Tasks: []core.TemplateTaskDef{{ID: "t1", Name: "Step 1", ConnectionAlias: "drive"}},
		},
	}
	sum, err := core.ComputeTemplateChecksum(spec)
	if err != nil {
		t.Fatal(err)
	}
	bundle := core.TemplateBundle{
		Format: core.TemplateBundleFormat, ID: spec.ID, Version: 1, Status: "PUBLISHED", Checksum: sum, Spec: spec,
	}
	bundlePath := filepath.Join(dir, "bundle.json")
	raw, _ := json.MarshalIndent(bundle, "", "  ")
	if err := os.WriteFile(bundlePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	// Validate valid bundle.
	var out, errBuf bytes.Buffer
	if err := runTemplateCommand([]string{"validate", bundlePath}, &out, &errBuf); err != nil {
		t.Fatalf("validate bundle: %v (%s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), "bundle cli-tpl@1 is valid") {
		t.Fatalf("unexpected validate output: %q", out.String())
	}

	// Validate tampered bundle fails.
	badPath := filepath.Join(dir, "bad.json")
	bad := bundle
	bad.Checksum = "bad"
	badRaw, _ := json.Marshal(bad)
	_ = os.WriteFile(badPath, badRaw, 0o600)
	if err := runTemplateCommand([]string{"validate", badPath}, &out, &errBuf); err == nil {
		t.Fatal("expected tampered bundle validate error")
	}

	// Export, import, and instantiate against stub API server.
	var sawImport, sawInstantiate bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/templates/cli-tpl/versions/1/export":
			_, _ = w.Write(raw)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/templates/import":
			sawImport = true
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"cli-tpl","version":1,"status":"PUBLISHED"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/templates/cli-tpl/instantiate":
			sawInstantiate = true
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			bindings, _ := payload["connectionBindings"].(map[string]any)
			if bindings["drive"] != "ws-b-drive" {
				t.Errorf("expected drive=ws-b-drive binding, got %+v", payload)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"instance":{"id":"ti-1","templateVersion":1},"workflow":{"id":"wf-b"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()
	apiURL := ts.URL + "/api/v1"

	exportedPath := filepath.Join(dir, "exported.json")
	out.Reset()
	if err := runTemplateCommand([]string{"export", "-api", apiURL, "-id", "cli-tpl", "-version", "1", "-o", exportedPath}, &out, &errBuf); err != nil {
		t.Fatalf("export: %v", err)
	}
	out.Reset()
	if err := runTemplateCommand([]string{"import", "-api", apiURL, exportedPath}, &out, &errBuf); err != nil {
		t.Fatalf("import: %v", err)
	}
	out.Reset()
	if err := runTemplateCommand([]string{"instantiate", "-api", apiURL, "-id", "cli-tpl", "-version", "1", "-workflow", "wf-b", "-bind", "drive=ws-b-drive"}, &out, &errBuf); err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	if !sawImport || !sawInstantiate {
		t.Fatalf("expected import and instantiate calls, got import=%v instantiate=%v", sawImport, sawInstantiate)
	}
}

