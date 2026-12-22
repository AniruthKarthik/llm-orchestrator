package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/config"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"gopkg.in/yaml.v3"
)

type bindingFlags map[string]string

func (b bindingFlags) String() string {
	parts := make([]string, 0, len(b))
	for k, v := range b {
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, ",")
}

func (b bindingFlags) Set(raw string) error {
	k, v, ok := strings.Cut(raw, "=")
	k, v = strings.TrimSpace(k), strings.TrimSpace(v)
	if !ok || k == "" || v == "" {
		return fmt.Errorf("binding must be alias=connectorId, got %q", raw)
	}
	b[k] = v
	return nil
}

func defaultAPIEndpoint(endpoint string) string {
	_ = config.Load()
	if endpoint == "" {
		endpoint = os.Getenv("ORCH_API_URL")
	}
	if endpoint == "" {
		endpoint = "http://127.0.0.1:8080/api/v1"
	}
	return strings.TrimRight(endpoint, "/")
}

func templateHTTP(method, fullURL, apiKey string, body any) ([]byte, int, error) {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, fullURL, rdr)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	data, err := io.ReadAll(io.LimitReader(resp.Body, core.MaxTemplateBytes+65536))
	return data, resp.StatusCode, err
}

func runTemplateCommand(args []string, out, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: orch template <validate|export|import|instantiate> [arguments]")
	}
	switch args[0] {
	case "validate":
		flags := flag.NewFlagSet("template validate", flag.ContinueOnError)
		flags.SetOutput(stderr)
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 1 {
			return errors.New("usage: orch template validate <template.json|template.yaml>")
		}
		raw, err := os.ReadFile(flags.Arg(0))
		if err != nil {
			return err
		}
		if len(raw) > core.MaxTemplateBytes+65536 {
			return errors.New("template file exceeds size limit")
		}
		isYAML := strings.EqualFold(filepath.Ext(flags.Arg(0)), ".yaml") || strings.EqualFold(filepath.Ext(flags.Arg(0)), ".yml")
		var probe map[string]any
		if isYAML {
			if err := yaml.Unmarshal(raw, &probe); err != nil {
				return err
			}
		} else {
			if err := json.Unmarshal(raw, &probe); err != nil {
				return err
			}
		}
		if _, isBundle := probe["format"]; isBundle {
			var bundle core.TemplateBundle
			if isYAML {
				if err := yaml.Unmarshal(raw, &bundle); err != nil {
					return err
				}
			} else {
				if err := json.Unmarshal(raw, &bundle); err != nil {
					return err
				}
			}
			if err := bundle.Validate(); err != nil {
				return err
			}
			_, err = fmt.Fprintf(out, "bundle %s@%d is valid (%d tasks, %d agents, %d connections)\n",
				bundle.Spec.ID, bundle.Version, len(bundle.Spec.Workflow.Tasks), len(bundle.Spec.Agents), len(bundle.Spec.RequiredConnections))
			return err
		}
		var spec core.WorkflowTemplateSpec
		if isYAML {
			if err := yaml.Unmarshal(raw, &spec); err != nil {
				return err
			}
		} else {
			if err := json.Unmarshal(raw, &spec); err != nil {
				return err
			}
		}
		if err := spec.Validate(); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "template %s is valid (%d tasks, %d agents, %d connections)\n",
			spec.ID, len(spec.Workflow.Tasks), len(spec.Agents), len(spec.RequiredConnections))
		return err

	case "export":
		flags := flag.NewFlagSet("template export", flag.ContinueOnError)
		flags.SetOutput(stderr)
		endpoint := flags.String("api", "", "API base URL")
		id := flags.String("id", "", "template ID")
		version := flags.Int("version", 0, "published version (0 = current head)")
		output := flags.String("o", "", "output file path (default stdout)")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if strings.TrimSpace(*id) == "" {
			return errors.New("usage: orch template export -id ID [-version N] [-api URL] [-o FILE]")
		}
		fullURL := fmt.Sprintf("%s/templates/%s/versions/%d/export", defaultAPIEndpoint(*endpoint), url.PathEscape(*id), *version)
		data, status, err := templateHTTP(http.MethodGet, fullURL, os.Getenv("API_KEY"), nil)
		if err != nil {
			return err
		}
		if status >= 400 {
			return fmt.Errorf("export failed (%d): %s", status, strings.TrimSpace(string(data)))
		}
		if *output != "" {
			return os.WriteFile(*output, data, 0o600)
		}
		_, err = out.Write(data)
		return err

	case "import":
		flags := flag.NewFlagSet("template import", flag.ContinueOnError)
		flags.SetOutput(stderr)
		endpoint := flags.String("api", "", "API base URL")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 1 {
			return errors.New("usage: orch template import [-api URL] <bundle.json>")
		}
		raw, err := os.ReadFile(flags.Arg(0))
		if err != nil {
			return err
		}
		var bundle core.TemplateBundle
		if err := json.Unmarshal(raw, &bundle); err != nil {
			return err
		}
		if err := bundle.Validate(); err != nil {
			return err
		}
		fullURL := defaultAPIEndpoint(*endpoint) + "/templates/import"
		data, status, err := templateHTTP(http.MethodPost, fullURL, os.Getenv("API_KEY"), bundle)
		if err != nil {
			return err
		}
		if status >= 400 {
			return fmt.Errorf("import failed (%d): %s", status, strings.TrimSpace(string(data)))
		}
		_, err = out.Write(data)
		return err

	case "instantiate":
		flags := flag.NewFlagSet("template instantiate", flag.ContinueOnError)
		flags.SetOutput(stderr)
		endpoint := flags.String("api", "", "API base URL")
		id := flags.String("id", "", "template ID")
		version := flags.Int("version", 0, "template version (0 = current head)")
		wfID := flags.String("workflow", "", "target workflow ID")
		wfName := flags.String("name", "", "target workflow name")
		unpinned := flags.Bool("unpinned", false, "do not pin the instance to the chosen version")
		bindings := bindingFlags{}
		flags.Var(bindings, "bind", "connection binding as alias=connectorId (repeatable)")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if strings.TrimSpace(*id) == "" {
			return errors.New("usage: orch template instantiate -id ID [-version N] [-workflow WF_ID] [-name NAME] [-bind alias=connectorId]... [-unpinned] [-api URL]")
		}
		pinned := !*unpinned
		payload := map[string]any{
			"version":            *version,
			"workflowId":         *wfID,
			"workflowName":       *wfName,
			"connectionBindings": map[string]string(bindings),
			"pinned":             pinned,
		}
		fullURL := fmt.Sprintf("%s/templates/%s/instantiate", defaultAPIEndpoint(*endpoint), url.PathEscape(*id))
		data, status, err := templateHTTP(http.MethodPost, fullURL, os.Getenv("API_KEY"), payload)
		if err != nil {
			return err
		}
		if status >= 400 {
			return fmt.Errorf("instantiate failed (%d): %s", status, strings.TrimSpace(string(data)))
		}
		_, err = out.Write(data)
		return err

	default:
		return fmt.Errorf("unknown template subcommand %q (expected validate, export, import, or instantiate)", args[0])
	}
}
