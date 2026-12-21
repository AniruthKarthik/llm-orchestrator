package executor

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestM01ManagedImageGenerationAndVisionRouting(t *testing.T) {
	image := makeTestPNG(t, 12, 16)
	ctx := t.Context()
	db := store.NewMemoryStore()
	const key = "image-fixture-key"
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model    string
			Prompt   string
			Messages []struct{ Content json.RawMessage }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Header.Get("Authorization") != "Bearer "+key {
			t.Errorf("invalid fixture provider request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/images/generations":
			if body.Model != "gpt-image-1" || body.Prompt != "A diagram" {
				t.Errorf("image request did not retain model and prompt: %+v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"b64_json": base64.StdEncoding.EncodeToString(image)}}})
		case "/chat/completions":
			if body.Model != "fixture-vision" || len(body.Messages) == 0 ||
				!bytes.Contains(body.Messages[len(body.Messages)-1].Content, []byte(base64.StdEncoding.EncodeToString(image))) {
				t.Errorf("vision request did not receive the generated image")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "diagram inspected"}}}})
		default:
			t.Errorf("unexpected provider route %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer backend.Close()

	vault, err := secrets.NewVault(db, base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	e := newLifecycleExecutor(db, nil)
	e.SetProviderResolver(vault)
	e.SetModelSecretResolver(vault)
	for _, conn := range []store.ModelConnection{
		{ID: "image", Models: []string{"gpt-image-1"}, Capabilities: store.ModelCapabilities{ImageGeneration: true}},
		{ID: "a-text", Models: []string{"fixture-text"}},
		{ID: "b-vision", Models: []string{"fixture-vision"}, Capabilities: store.ModelCapabilities{Vision: true}},
	} {
		actor := "inspect"
		if conn.ID == "image" {
			actor = "generate"
		}
		conn.Provider, conn.Endpoint, conn.AccountType, conn.Enabled = "openai", backend.URL, store.AccountAPIKey, true
		conn.CredentialID = "key-" + conn.ID
		if err := vault.Put(ctx, conn.CredentialID, secrets.Scope{Provider: conn.Provider, AgentID: actor, Action: "generate"}, key, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.PutModelConnection(ctx, conn); err != nil {
			t.Fatal(err)
		}
	}

	wf := testWorkflow(t, "image-policy")
	gen := core.NewTask("generate", wf.ID, "image.generate", "", map[string]any{"prompt": "A diagram"}, nil)
	gen.Options = &core.ExecutionOptions{ModelPolicy: &core.ModelRoutingPolicy{ConnectionID: "image"}}
	read := core.NewTask("inspect", wf.ID, "Inspect image", "", map[string]any{"prompt": "Describe this", "imageFromTask": "generate"}, []string{"generate"})
	read.Provider, read.Model = "openai", "fixture-vision"
	read.Options = &core.ExecutionOptions{Credential: "key-b-vision", ModelPolicy: &core.ModelRoutingPolicy{}}
	for _, task := range []*core.Task{gen, read} {
		if err := wf.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Execute(ctx, wf); err != nil {
		t.Fatal(err)
	}
	handle, ok := gen.Output["file"].(core.FileHandle)
	if !ok {
		t.Fatalf("image worker did not produce a file handle: %v", gen.Output)
	}
	file, err := db.ReadFile(ctx, handle)
	if err != nil || file.RunID != wf.RunID || file.TaskID != gen.ID || !bytes.Equal(file.Data, image) {
		t.Fatalf("generated file bytes or provenance differ: %+v %v", file.Handle, err)
	}
}
