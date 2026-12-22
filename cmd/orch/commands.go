package main

import (
	"context"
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
	"github.com/AniruthKarthik/llm-orchestrator/internal/dag"
	"github.com/AniruthKarthik/llm-orchestrator/internal/dsl"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
	"gopkg.in/yaml.v3"
)

const maxDefinitionBytes = 1 << 20

func loadWorkflow(path string) (*core.Workflow, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = f.Close()
	}()
	data, err := io.ReadAll(io.LimitReader(f, maxDefinitionBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxDefinitionBytes {
		return nil, errors.New("workflow definition exceeds 1 MiB")
	}
	var parser dsl.Parser = &dsl.YAMLParser{}
	if strings.EqualFold(filepath.Ext(path), ".json") {
		parser = &dsl.JSONParser{}
	}
	def, err := parser.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("parse workflow: %w", err)
	}
	return (&dsl.Compiler{}).Compile(def)
}

func runCommand(args []string, out, stderr io.Writer) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case "template":
		return true, runTemplateCommand(args[1:], out, stderr)
	case "lint":
		flags := flag.NewFlagSet("lint", flag.ContinueOnError)
		flags.SetOutput(stderr)
		planJSON := flags.Bool("json", false, "print the deterministic execution plan as JSON")
		if err := flags.Parse(args[1:]); err != nil {
			return true, err
		}
		if flags.NArg() != 1 {
			return true, errors.New("usage: orch lint [-json] <workflow.yaml|workflow.json>")
		}
		workflow, err := loadWorkflow(flags.Arg(0))
		if err != nil {
			return true, err
		}
		plan, err := dag.NewTopologicalPlanner().BuildExecutionPlan(workflow)
		if err != nil {
			return true, err
		}
		if *planJSON {
			return true, printJSON(out, plan)
		}
		_, err = fmt.Fprintf(out, "%s is valid (%d tasks, %d stages)\n", workflow.ID, len(workflow.Tasks), len(plan.Stages))
		return true, err
	case "scaffold":
		flags := flag.NewFlagSet("scaffold", flag.ContinueOnError)
		flags.SetOutput(stderr)
		id := flags.String("id", "example", "workflow ID")
		name := flags.String("name", "Example workflow", "workflow name")
		path := flags.String("o", "", "write a new file instead of printing YAML")
		if err := flags.Parse(args[1:]); err != nil {
			return true, err
		}
		if flags.NArg() != 0 {
			return true, errors.New("usage: orch scaffold [-id ID] [-name NAME] [-o FILE]")
		}
		return true, scaffold(out, *id, *name, *path)
	case "trace", "replay":
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		flags.SetOutput(stderr)
		endpoint := flags.String("api", "", "API base URL (defaults to ORCH_API_URL or http://127.0.0.1:8080/api/v1)")
		raw := flags.Bool("json", args[0] == "replay", "print the stored definition, execution, analytics, and events as JSON")
		if err := flags.Parse(args[1:]); err != nil {
			return true, err
		}
		if flags.NArg() != 1 || !dag.ValidID(flags.Arg(0)) {
			return true, fmt.Errorf("usage: orch %s [-api URL] [-json] <run-id>", args[0])
		}
		_ = config.Load()
		if *endpoint == "" {
			*endpoint = os.Getenv("ORCH_API_URL")
		}
		if *endpoint == "" {
			*endpoint = "http://127.0.0.1:8080/api/v1"
		}
		return true, inspectRun(out, *endpoint, flags.Arg(0), os.Getenv("API_KEY"), *raw, args[0] == "replay")
	}
	return false, nil
}

func scaffold(out io.Writer, id, name, path string) error {
	def := dsl.WorkflowDefinition{ID: id, Name: name, Tasks: []dsl.TaskDefinition{
		{ID: "summarize", Name: "Summarize", Provider: "openai", Model: "gpt-4.1-mini",
			Input: map[string]any{"prompt": "Summarize the topic in three key points."}},
	}}
	if err := (&dsl.Compiler{}).Validate(&def); err != nil {
		return err
	}
	encoder := yaml.NewEncoder(out)
	if path != "" {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if strings.EqualFold(filepath.Ext(path), ".json") {
			return errors.Join(printJSON(f, def), f.Close())
		}
		encoder = yaml.NewEncoder(f)
		encoder.SetIndent(2)
		return errors.Join(encoder.Encode(def), encoder.Close(), f.Close())
	}
	encoder.SetIndent(2)
	return errors.Join(encoder.Encode(def), encoder.Close())
}

func printJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

type replayPage struct {
	Execution json.RawMessage     `json:"execution,omitempty"`
	Analytics json.RawMessage     `json:"analytics,omitempty"`
	Events    []store.EventRecord `json:"events"`
	Next      string              `json:"next,omitempty"`
}

func inspectRun(out io.Writer, base, runID, key string, raw, requireTerminal bool) error {
	endpoint, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Host == "" ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return errors.New("API base URL must be an HTTP or HTTPS URL without credentials, query, or fragment")
	}
	endpoint.Path += "/executions/" + runID + "/trace"
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var document replayPage
	for after := ""; ; {
		if after != "" {
			endpoint.RawQuery = url.Values{"after": {after}}.Encode()
		}
		page, err := readTracePage(ctx, client, endpoint.String(), key)
		if err != nil {
			return err
		}
		if after == "" {
			if requireTerminal {
				var run struct{ Status string }
				if err := json.Unmarshal(page.Execution, &run); err != nil {
					return err
				}
				if run.Status == "QUEUED" || run.Status == "RUNNING" {
					return errors.New("execution is still active; use orch trace to inspect it")
				}
			}
			document.Execution, document.Analytics = page.Execution, page.Analytics
			document.Events = []store.EventRecord{}
		}
		document.Events = append(document.Events, page.Events...)
		if page.Next == "" {
			break
		}
		if page.Next == after {
			return errors.New("server returned a repeated trace cursor")
		}
		after = page.Next
	}
	if raw {
		return printJSON(out, document)
	}
	for _, event := range document.Events {
		if _, err := fmt.Fprintf(out, "%s\t%s\t%s\t%q\n", event.Timestamp.Format(time.RFC3339Nano), event.Type, event.TaskID, event.Message); err != nil {
			return err
		}
	}
	return nil
}

func readTracePage(ctx context.Context, client *http.Client, endpoint, key string) (replayPage, error) {
	var page replayPage
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return page, err
	}
	if key != "" {
		request.Header.Set("X-API-Key", key)
	}
	response, err := client.Do(request)
	if err != nil {
		return page, err
	}
	defer func() {
		_ = response.Body.Close()
	}()
	if response.StatusCode != http.StatusOK {
		return page, fmt.Errorf("read execution trace: HTTP %d", response.StatusCode)
	}
	err = json.NewDecoder(response.Body).Decode(&page)
	return page, err
}
