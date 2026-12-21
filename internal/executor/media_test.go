package executor

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type fakeMediaProvider struct {
	name      string
	caps      providers.Capabilities
	genBytes  []byte
	genMIME   string
	sawImages int
	sawMIME   string
}

func (f *fakeMediaProvider) Name() string                         { return f.name }
func (f *fakeMediaProvider) Capabilities() providers.Capabilities { return f.caps }
func (f *fakeMediaProvider) ListModels(context.Context) ([]string, error) {
	return []string{"m-vision"}, nil
}
func (f *fakeMediaProvider) Generate(_ context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	for _, m := range req.Messages {
		f.sawImages += len(m.Images)
		if len(m.Images) > 0 {
			f.sawMIME = m.Images[0].MIMEType
		}
	}
	return &providers.GenerateResponse{Model: req.Model, Content: `{"response":"analyzed image ok"}`}, nil
}

type fakeImageGenProvider struct {
	*fakeMediaProvider
}

func (g *fakeImageGenProvider) GenerateImage(_ context.Context, req providers.ImageGenerateRequest) (*providers.ImageGenerateResponse, error) {
	return &providers.ImageGenerateResponse{
		Model: req.Model, MIMEType: g.genMIME, Data: g.genBytes,
	}, nil
}

type fakeMediaResolver struct {
	prov providers.Provider
}

func (r fakeMediaResolver) Provider(_ context.Context, _, _, _ string) (providers.Provider, error) {
	return r.prov, nil
}

func TestM01ImageHandlesGenerationChainingPoliciesAndGovernance(t *testing.T) {
	pngBytes := makeTestPNG(t, 16, 12)
	b64PNG := base64.StdEncoding.EncodeToString(pngBytes)

	// Inline-image fixture compatibility + handle-vs-inline mutual exclusivity.
	inlineOpt := &core.ExecutionOptions{Images: []core.ImageInput{{MIMEType: "image/png", Base64: b64PNG}}}
	if err := inlineOpt.Validate(nil); err != nil {
		t.Fatalf("inline image fixture broke: %v", err)
	}
	handleOpt := &core.ExecutionOptions{Images: []core.ImageInput{{File: &core.FileHandle{ID: "f1", Version: 1, WorkspaceID: "default"}}}}
	if err := handleOpt.Validate(nil); err != nil {
		t.Fatalf("file handle image option rejected: %v", err)
	}
	bothOpt := &core.ExecutionOptions{Images: []core.ImageInput{{MIMEType: "image/png", Base64: b64PNG, File: &core.FileHandle{ID: "f1", Version: 1}}}}
	if err := bothOpt.Validate(nil); err == nil {
		t.Fatal("expected error when both base64 and file handle are set")
	}
	svgOpt := &core.ExecutionOptions{Images: []core.ImageInput{{MIMEType: "image/svg+xml", File: &core.FileHandle{ID: "f1", Version: 1}}}}
	if err := svgOpt.Validate(nil); err == nil {
		t.Fatal("expected error for unsupported SVG mime type")
	}

	ctx := t.Context()
	st := store.NewMemoryStore()
	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), st)

	genProv := &fakeImageGenProvider{fakeMediaProvider: &fakeMediaProvider{
		name:     "m01-gen",
		caps:     providers.Capabilities{SupportsVision: true, SupportsImageGeneration: true},
		genBytes: pngBytes,
		genMIME:  "image/png",
	}}
	exec.SetProviderResolver(fakeMediaResolver{prov: genProv})

	// 1. Chain: image.generate -> F05 file handle -> vision analysis via imageFromTask.
	tGen := core.NewTask("gen", "wf-m01", "image.generate", "", map[string]any{
		"provider": "m01-gen", "model": "img-1", "prompt": "Draw a diagram Bearer secret-prompt-tok",
		"name": "arch.png", "credential": "cred-img",
	}, nil)
	tGen.Options = &core.ExecutionOptions{Credential: "cred-img"}

	// Governance descriptor check & prompt redaction.
	desc, err := exec.describeAction(ctx, nil, testWorkflow(t, "wf-m01", tGen), tGen, tGen.Input, nil)
	if err != nil || !desc.Governed || desc.Category != "file" || desc.Operation != "image.generate" {
		t.Fatalf("unexpected image.generate descriptor: %+v err=%v", desc, err)
	}
	if strings.Contains(desc.Preview, "secret-prompt-tok") || !strings.Contains(desc.Preview, "[REDACTED]") {
		t.Fatalf("expected prompt secret redacted in preview, got %s", desc.Preview)
	}

	tAnalyze := core.NewTask("analyze", "wf-m01", "Analyze", "", map[string]any{
		"prompt": "Describe this diagram", "imageFromTask": "gen",
	}, []string{"gen"})
	tAnalyze.Provider = "m01-gen"
	tAnalyze.Model = "m-vision"
	tAnalyze.Options = &core.ExecutionOptions{Credential: "cred-img"}

	wf := core.NewWorkflow("wf-m01", "M01 Chain", "")
	_ = wf.AddTask(tGen)
	_ = wf.AddTask(tAnalyze)
	if err := exec.Execute(ctx, wf); err != nil {
		t.Fatalf("M01 generate->analyze chain failed: %v", err)
	}
	if genProv.sawImages != 1 || genProv.sawMIME != "image/png" {
		t.Fatalf("expected downstream vision model to receive 1 image/png, got count=%d mime=%q", genProv.sawImages, genProv.sawMIME)
	}
	fhRaw, ok := tGen.Output["file"].(core.FileHandle)
	if !ok || fhRaw.ID == "" || tGen.Output["width"] != 16 || tGen.Output["height"] != 12 {
		t.Fatalf("unexpected image.generate output: %#v", tGen.Output)
	}

	// 2. Direct options.images file handle attachment + ParamDigest sensitivity to file version.
	tDirect := core.NewTask("d1", "wf-m01-d", "Direct", "", map[string]any{"prompt": "Check"}, nil)
	tDirect.Provider, tDirect.Model = "m01-gen", "m-vision"
	tDirect.Options = &core.ExecutionOptions{Credential: "cred-img", Images: []core.ImageInput{{File: &fhRaw}}}
	d1, _ := exec.describeAction(ctx, nil, testWorkflow(t, "wf-m01-d", tDirect), tDirect, tDirect.Input, nil)
	fhV2 := fhRaw
	fhV2.Version = 2
	tDirect2 := tDirect.Snapshot()
	tDirect2.Options = &core.ExecutionOptions{Credential: "cred-img", Images: []core.ImageInput{{File: &fhV2}}}
	d2, _ := exec.describeAction(ctx, nil, testWorkflow(t, "wf-m01-d", tDirect2), tDirect2, tDirect2.Input, nil)
	if d1.ParamDigest == d2.ParamDigest {
		t.Fatal("expected ParamDigest to change when image file handle version changes")
	}
	genProv.sawImages = 0
	if err := exec.Execute(ctx, testWorkflow(t, "wf-m01-d", tDirect)); err != nil || genProv.sawImages != 1 {
		t.Fatalf("direct image file handle task failed: err=%v sawImages=%d", err, genProv.sawImages)
	}

	// 3. Unsupported inputs fail visibly: non-image file, cross-workspace handle, non-generator provider, non-vision provider, bad generator bytes.
	textFile, _ := st.PutFile(ctx, store.FileRecord{
		Handle: core.FileHandle{ID: "txt-1", WorkspaceID: st.WorkspaceID()},
		Name: "notes.txt", MediaType: "text/plain", Data: []byte("not an image"), CreatedBy: "u", ExpiresAt: time.Now().Add(time.Hour),
	}, 0)
	tBadFile := core.NewTask("bf", "wf-bf", "Bad", "", map[string]any{"prompt": "look"}, nil)
	tBadFile.Provider, tBadFile.Model = "m01-gen", "m-vision"
	tBadFile.Options = &core.ExecutionOptions{Credential: "cred-img", Images: []core.ImageInput{{File: &textFile.Handle}}}
	if err := exec.Execute(ctx, testWorkflow(t, "wf-bf", tBadFile)); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected ErrNotApplied for non-image file handle, got %v", err)
	}

	crossWS := core.FileHandle{ID: "x", Version: 1, WorkspaceID: "other-tenant"}
	tCross := core.NewTask("cw", "wf-cw", "Cross", "", map[string]any{"prompt": "look"}, nil)
	tCross.Provider, tCross.Model = "m01-gen", "m-vision"
	tCross.Options = &core.ExecutionOptions{Credential: "cred-img", Images: []core.ImageInput{{File: &crossWS}}}
	if err := exec.Execute(ctx, testWorkflow(t, "wf-cw", tCross)); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected ErrNotApplied for cross-workspace image handle, got %v", err)
	}

	noGen := &fakeMediaProvider{name: "no-gen", caps: providers.Capabilities{SupportsVision: false, SupportsImageGeneration: false}}
	exec.SetProviderResolver(fakeMediaResolver{prov: noGen})
	tNoGen := core.NewTask("ng", "wf-ng", "image.generate", "", map[string]any{"provider": "no-gen", "prompt": "cat", "credential": "c"}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-ng", tNoGen)); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected ErrNotApplied for provider without image generation, got %v", err)
	}

	tNoVis := core.NewTask("nv", "wf-nv", "NoVis", "", map[string]any{"prompt": "look"}, nil)
	tNoVis.Provider, tNoVis.Model = "no-gen", "m1"
	tNoVis.Options = &core.ExecutionOptions{Credential: "c", Images: []core.ImageInput{{File: &fhRaw}}}
	if err := exec.Execute(ctx, testWorkflow(t, "wf-nv", tNoVis)); err == nil || !strings.Contains(err.Error(), "does not support image inputs") {
		t.Fatalf("expected visible vision-capability error, got %v", err)
	}

	// 4. Restricted model policy (local_only) denies standard cloud image generator visibly.
	_, _ = st.PutModelConnection(ctx, store.ModelConnection{
		ID: "cloud-img", Provider: "openai", AccountType: store.AccountAPIKey,
		Privacy: store.PrivacyStandard, Models: []string{"img-1"},
		Capabilities: store.ModelCapabilities{ImageGeneration: true}, Enabled: true,
		EntitlementStatus: store.EntitlementVerified,
	})
	tPolicy := core.NewTask("mp", "wf-mp", "image.generate", "", map[string]any{"prompt": "cat"}, nil)
	tPolicy.Options = &core.ExecutionOptions{ModelPolicy: &core.ModelRoutingPolicy{Privacy: store.PrivacyLocalOnly}}
	if err := exec.Execute(ctx, testWorkflow(t, "wf-mp", tPolicy)); !errors.Is(err, ErrNotApplied) || !strings.Contains(err.Error(), "privacy") {
		t.Fatalf("expected ErrNotApplied privacy policy error, got %v", err)
	}
}

