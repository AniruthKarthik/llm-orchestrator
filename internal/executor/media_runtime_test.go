package executor

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestM01ManagedImageGenerationAndVisionRouting(t *testing.T) {
	var encoded bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&encoded, image.NewNRGBA(image.Rect(0, 0, 512, 512))); err != nil {
		t.Fatal(err)
	}
	imageBytes := encoded.Bytes()
	if len(imageBytes) <= core.MaxImageBytes {
		t.Fatal("fixture must exceed the inline image limit")
	}
	ctx := t.Context()
	db := store.NewMemoryStore()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model    string
			Prompt   string
			Messages []struct{ Content json.RawMessage }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("invalid fixture provider request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/images/generations":
			if r.Header.Get("Authorization") != "Bearer fixture-image" {
				t.Error("image request used an unexpected credential")
			}
			result := imageBytes
			switch body.Prompt {
			case "Rejected diagram":
				w.WriteHeader(http.StatusBadRequest)
				return
			case "Malformed diagram":
				result = imageBytes[:len(imageBytes)-12]
			case "Corrupt image payload":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data":  []map[string]string{{"b64_json": "not-base64"}},
					"usage": map[string]int{"input_tokens": 20, "output_tokens": 130, "total_tokens": 150},
				})
				return
			case "A diagram":
			default:
				t.Errorf("unexpected prompt %q", body.Prompt)
			}
			if body.Model != "gpt-image-1" {
				t.Errorf("image request used model %q", body.Model)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"b64_json": base64.StdEncoding.EncodeToString(result)}}})
		case "/chat/completions":
			if r.Header.Get("Authorization") != "Bearer fixture-b-vision" || body.Model != "fixture-vision" || len(body.Messages) == 0 ||
				!bytes.Contains(body.Messages[len(body.Messages)-1].Content, []byte(base64.StdEncoding.EncodeToString(imageBytes))) {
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
	e.RequireManagedProviders()
	e.SetProviderResolver(vault)
	e.SetModelSecretResolver(vault)
	for _, conn := range []store.ModelConnection{
		{ID: "image", Models: []string{"gpt-image-1"}, Capabilities: store.ModelCapabilities{ImageGeneration: true}},
		{ID: "a-text", Models: []string{"fixture-text"}},
		{ID: "a-vision", Models: []string{"another-vision-model"}, Capabilities: store.ModelCapabilities{Vision: true}},
		{ID: "b-vision", Models: []string{"fixture-vision"}, Capabilities: store.ModelCapabilities{Vision: true}},
	} {
		actor := "inspect"
		if conn.ID == "image" {
			actor = "generate"
		}
		conn.Provider, conn.Endpoint, conn.AccountType, conn.Enabled = "openai", backend.URL, store.AccountAPIKey, true
		conn.CredentialID = "key-" + conn.ID
		if err := vault.Put(ctx, conn.CredentialID, secrets.Scope{Provider: conn.Provider, AgentID: actor, Action: "generate"}, "fixture-"+conn.ID, time.Now().Add(time.Hour)); err != nil {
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
	if err != nil || file.RunID != wf.RunID || file.TaskID != gen.ID || !bytes.Equal(file.Data, imageBytes) {
		t.Fatalf("generated file bytes or provenance differ: %+v %v", file.Handle, err)
	}

	beforeFailures, err := db.GetBudgetSummary(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, prompt string
		want       error
	}{
		{"image-rejected", "Rejected diagram", ErrNotApplied},
		{"image-malformed", "Malformed diagram", store.ErrEffectUncertain},
		{"image-corrupt", "Corrupt image payload", store.ErrEffectUncertain},
	} {
		wf := testWorkflow(t, tc.id)
		gen := core.NewTask("generate", wf.ID, "image.generate", "", map[string]any{"prompt": tc.prompt}, nil)
		gen.Options = &core.ExecutionOptions{ModelPolicy: &core.ModelRoutingPolicy{ConnectionID: "image"}}
		if err := wf.AddTask(gen); err != nil {
			t.Fatal(err)
		}
		if err := e.Execute(ctx, wf); !errors.Is(err, tc.want) || gen.Output["file"] != nil {
			t.Fatalf("%s: want %v without a file handle, got %v", tc.id, tc.want, err)
		}
	}
	summary, err := db.GetBudgetSummary(ctx, time.Now())
	if err != nil || summary.UsedTokens-beforeFailures.UsedTokens != 150 {
		t.Fatalf("corrupt image discarded the provider's usage: %+v (%v)", summary, err)
	}
}

func TestImageGenerationRejectsUnsupportedDimensions(t *testing.T) {
	for _, size := range []string{"1024x1536", "0x1024", "1024px", "-512x1024"} {
		if _, err := parseImageGenerateParams(map[string]any{"prompt": "A diagram", "size": size}, nil); err == nil {
			t.Errorf("accepted unsupported image dimensions %q", size)
		}
	}
}
