package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type capturePromptProvider struct {
	prompts chan string
}

func (p *capturePromptProvider) Name() string { return "catalog-fake" }
func (p *capturePromptProvider) Capabilities() providers.Capabilities {
	return providers.Capabilities{}
}
func (p *capturePromptProvider) ListModels(context.Context) ([]string, error) {
	return []string{"m1"}, nil
}
func (p *capturePromptProvider) GenerateStream(context.Context, providers.GenerateRequest) (<-chan providers.StreamChunk, error) {
	return nil, nil
}
func (p *capturePromptProvider) Generate(_ context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	var all strings.Builder
	for _, m := range req.Messages {
		all.WriteString(m.Content)
		all.WriteString("\n")
	}
	p.prompts <- all.String()
	return &providers.GenerateResponse{Model: req.Model, Content: `{"response":"done"}`}, nil
}

func TestVersionedCatalogRBACPinningAndRunInputs(t *testing.T) {
	capProv := &capturePromptProvider{prompts: make(chan string, 4)}
	providers.Register(capProv)
	defer providers.Clear()

	server, storage := testServer(t)
	server.apiKey = "owner-key"
	h := server.Routes()

	req := func(key, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test/api/v1"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}

	bRes := req("owner-key", "POST", "/members", `{"id":"builder-1","role":"builder","kind":"user"}`, 201)
	oRes := req("owner-key", "POST", "/members", `{"id":"op-1","role":"operator","kind":"user"}`, 201)
	rRes := req("owner-key", "POST", "/members", `{"id":"reader-1","role":"reader","kind":"user"}`, 201)
	var bGrant, oGrant, rGrant struct{ Key string }
	_ = json.Unmarshal(bRes.Body.Bytes(), &bGrant)
	_ = json.Unmarshal(oRes.Body.Bytes(), &oGrant)
	_ = json.Unmarshal(rRes.Body.Bytes(), &rGrant)

	// Readers/operators cannot author or publish skills/agents.
	req(rGrant.Key, "POST", "/catalog/skills", `{"id":"s1","name":"S1","instructions":"do it"}`, 403)
	req(oGrant.Key, "POST", "/catalog/agents", `{"id":"a1","name":"A1","role":"EXECUTOR"}`, 403)

	// Builder creates & publishes skill v1, agent v1, and workflow referencing agentId.
	req(bGrant.Key, "POST", "/catalog/skills", `{"id":"brief","name":"Brief","instructions":"PINNED_V1_SKILL","inputSchema":{"topic":{"type":"string","required":true}}}`, 201)
	req(bGrant.Key, "POST", "/catalog/skills/brief/versions/1/publish", "", 200)
	req(bGrant.Key, "POST", "/catalog/agents", `{"id":"analyst","name":"Analyst","role":"EXECUTOR","provider":"catalog-fake","model":"m1","systemPrompt":"AGENT_V1","skillRefs":[{"id":"brief"}]}`, 201)
	req(bGrant.Key, "POST", "/catalog/agents/analyst/versions/1/publish", "", 200)
	req(bGrant.Key, "POST", "/workflows", `{"id":"wf-cat","name":"Cat WF","tasks":[{"id":"t1","name":"Analyze","agentId":"analyst","input":{"prompt":"Run task"}}]}`, 201)

	// Upload a workspace file for typed RunInput.
	fRec, err := storage.PutFile(t.Context(), store.FileRecord{
		Handle: core.FileHandle{WorkspaceID: storage.WorkspaceID(), ID: "input-doc"},
		Name:   "brief.txt", MediaType: "text/plain", Data: []byte("source"),
		CreatedBy: "builder-1", ExpiresAt: time.Now().Add(time.Hour),
	}, 0)
	if err != nil {
		t.Fatal(err)
	}

	// Cross-workspace input file handle fails closed with 400.
	req(oGrant.Key, "POST", "/workflows/wf-cat/execute", `{"input":{"goal":"bad","files":[{"workspaceId":"other","id":"input-doc","version":1}]}}`, 400)

	// Operator executes with valid typed RunInput.
	execRes := req(oGrant.Key, "POST", "/workflows/wf-cat/execute", `{"input":{"goal":"Q4_GOAL","event":{"type":"cron"},"files":[{"workspaceId":"default","id":"input-doc","version":1}],"params":{"quarter":"Q4"}}}`, 202)
	var accepted struct{ RunID string }
	_ = json.Unmarshal(execRes.Body.Bytes(), &accepted)
	if err := server.executor.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	prompt1 := <-capProv.prompts
	for _, want := range []string{"AGENT_V1", "PINNED_V1_SKILL", "Q4_GOAL", "input-doc", "Q4"} {
		if !strings.Contains(prompt1, want) {
			t.Fatalf("run prompt missing %q:\n%s", want, prompt1)
		}
	}

	// Later publish of skill v2 and agent v2 does NOT alter historical run's pinned definition!
	req(bGrant.Key, "POST", "/catalog/skills", `{"id":"brief","name":"Brief","instructions":"NEW_V2_SKILL"}`, 201)
	req(bGrant.Key, "POST", "/catalog/skills/brief/versions/2/publish", "", 200)
	req(bGrant.Key, "POST", "/catalog/agents", `{"id":"analyst","name":"Analyst","role":"EXECUTOR","provider":"catalog-fake","model":"m1","systemPrompt":"AGENT_V2","skillRefs":[{"id":"brief"}]}`, 201)
	req(bGrant.Key, "POST", "/catalog/agents/analyst/versions/2/publish", "", 200)

	hist, err := storage.GetRun(t.Context(), accepted.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist.Definition.Skills) != 1 || hist.Definition.Skills[0].Version != 1 || hist.Definition.Skills[0].Spec.Instructions != "PINNED_V1_SKILL" {
		t.Fatalf("historical run lost pinned skill v1: %+v", hist.Definition.Skills)
	}
	if hist.Definition.RunInput == nil || hist.Definition.RunInput.Goal != "Q4_GOAL" || len(hist.Definition.RunInput.Files) != 1 || hist.Definition.RunInput.Files[0].ID != fRec.Handle.ID {
		t.Fatalf("historical run lost typed RunInput: %+v", hist.Definition.RunInput)
	}

	// Reader can inspect published catalog versions.
	req(rGrant.Key, "GET", "/catalog/skills/brief/versions", "", 200)
	req(rGrant.Key, "GET", "/catalog/agents/analyst/versions/1", "", 200)
}

