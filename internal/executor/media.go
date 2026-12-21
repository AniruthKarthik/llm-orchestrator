package executor

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type imageGenerateParams struct {
	Provider   string
	Model      string
	Prompt     string
	Name       string
	Size       string
	MIMEType   string
	Credential string
}

func parseImageGenerateParams(input map[string]any, opts *core.ExecutionOptions) (imageGenerateParams, error) {
	var p imageGenerateParams
	p.Provider, _ = input["provider"].(string)
	p.Provider = strings.ToLower(strings.TrimSpace(p.Provider))
	p.Model, _ = input["model"].(string)
	p.Model = strings.TrimSpace(p.Model)
	p.Prompt, _ = input["prompt"].(string)
	p.Prompt = strings.TrimSpace(p.Prompt)
	p.Name, _ = input["name"].(string)
	p.Name = strings.TrimSpace(p.Name)
	p.Size, _ = input["size"].(string)
	p.Size = strings.TrimSpace(p.Size)
	p.MIMEType, _ = input["mimeType"].(string)
	p.MIMEType = strings.ToLower(strings.TrimSpace(p.MIMEType))
	p.Credential, _ = input["credential"].(string)
	p.Credential = strings.TrimSpace(p.Credential)
	if p.Credential == "" && opts != nil {
		p.Credential = strings.TrimSpace(opts.Credential)
	}
	if p.Prompt == "" {
		return p, fmt.Errorf("%w: prompt is required for image.generate", ErrNotApplied)
	}
	if p.Size != "" {
		widthText, heightText, _ := strings.Cut(p.Size, "x")
		width, widthErr := strconv.Atoi(widthText)
		height, heightErr := strconv.Atoi(heightText)
		if widthErr != nil || heightErr != nil || width < 1 || height < 1 || width > core.MaxImageDimension || height > core.MaxImageDimension {
			return p, fmt.Errorf("%w: image size must be WIDTHxHEIGHT with dimensions between 1 and %d", ErrNotApplied, core.MaxImageDimension)
		}
	}
	if p.MIMEType == "" {
		p.MIMEType = "image/png"
	}
	if p.MIMEType != "image/png" && p.MIMEType != "image/jpeg" {
		return p, fmt.Errorf("%w: unsupported image mimeType %q (allowed: image/png, image/jpeg)", ErrNotApplied, p.MIMEType)
	}
	if p.Name == "" {
		ext := ".png"
		if p.MIMEType == "image/jpeg" {
			ext = ".jpg"
		}
		p.Name = "generated-image" + ext
	}
	return p, nil
}

func validateRasterImageBytes(raw []byte, expectedMIME string) (string, int, int, error) {
	if len(raw) == 0 || len(raw) > core.MaxImageFileBytes {
		return "", 0, 0, fmt.Errorf("image size must be between 1 and %d bytes (received %d)", core.MaxImageFileBytes, len(raw))
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return "", 0, 0, fmt.Errorf("invalid or unsupported image data: %w", err)
	}
	detectedMIME := "image/" + format
	if detectedMIME != "image/png" && detectedMIME != "image/jpeg" {
		return "", 0, 0, fmt.Errorf("unsupported image format %q (allowed: image/png, image/jpeg)", detectedMIME)
	}
	if expectedMIME != "" && detectedMIME != expectedMIME {
		return "", 0, 0, fmt.Errorf("image bytes (%s) do not match declared MIME type (%s)", detectedMIME, expectedMIME)
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > core.MaxImageDimension || cfg.Height > core.MaxImageDimension {
		return "", 0, 0, fmt.Errorf("image dimensions %dx%d exceed limit (%dpx)", cfg.Width, cfg.Height, core.MaxImageDimension)
	}
	return detectedMIME, cfg.Width, cfg.Height, nil
}

func resolveImageHandleToInline(ctx context.Context, st store.Store, handle core.FileHandle, declaredMIME string) (core.ImageInput, error) {
	if st == nil {
		return core.ImageInput{}, fmt.Errorf("%w: file store unavailable for image handle", ErrNotApplied)
	}
	if handle.WorkspaceID != "" && handle.WorkspaceID != st.WorkspaceID() {
		return core.ImageInput{}, fmt.Errorf("%w: image handle belongs to another workspace", ErrNotApplied)
	}
	if handle.WorkspaceID == "" {
		handle.WorkspaceID = st.WorkspaceID()
	}
	rec, err := st.ReadFile(ctx, handle)
	if err != nil {
		return core.ImageInput{}, fmt.Errorf("%w: unable to read image handle %s@v%d: %v", ErrNotApplied, handle.ID, handle.Version, err)
	}
	expected := strings.ToLower(strings.TrimSpace(declaredMIME))
	mimeType, _, _, err := validateRasterImageBytes(rec.Data, expected)
	if err != nil {
		return core.ImageInput{}, fmt.Errorf("%w: %v", ErrNotApplied, err)
	}
	return core.ImageInput{
		MIMEType: mimeType,
		Base64:   base64.StdEncoding.EncodeToString(rec.Data),
	}, nil
}

// hydrateTaskImageHandles resolves any F05 file handles in task.Options.Images
// or task.Input["imageFromTask"] into strict inline ImageInput payloads on a
// task-local runtime copy without mutating the persisted task definition.
func hydrateTaskImageHandles(ctx context.Context, st store.Store, task *core.Task) (*core.Task, error) {
	hasHandle := false
	if task.Options != nil {
		for _, img := range task.Options.Images {
			if img.File != nil {
				hasHandle = true
				break
			}
		}
	}
	fromTask, _ := task.Input["imageFromTask"].(string)
	fromTask = strings.TrimSpace(fromTask)
	if !hasHandle && fromTask == "" {
		return task, nil
	}

	cloned := task.Snapshot()
	opts := task.Options.Clone()
	if opts == nil {
		opts = &core.ExecutionOptions{}
	}
	resolved := make([]core.ImageInput, 0, len(opts.Images)+1)
	for i, img := range opts.Images {
		if img.File != nil {
			in, err := resolveImageHandleToInline(ctx, st, *img.File, img.MIMEType)
			if err != nil {
				return nil, fmt.Errorf("image %d: %w", i+1, err)
			}
			resolved = append(resolved, in)
		} else {
			resolved = append(resolved, img)
		}
	}
	if fromTask != "" {
		deps, _ := task.Input["dep_outputs"].(map[string]any)
		depOut, ok := deps[fromTask].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: imageFromTask %q did not complete or has no output", ErrNotApplied, fromTask)
		}
		rawHandle, err := json.Marshal(depOut["file"])
		if err != nil {
			return nil, fmt.Errorf("%w: imageFromTask %q has invalid file handle", ErrNotApplied, fromTask)
		}
		var handle core.FileHandle
		if err := json.Unmarshal(rawHandle, &handle); err != nil || handle.ID == "" || handle.Version < 1 {
			return nil, fmt.Errorf("%w: imageFromTask %q output contains no valid file handle", ErrNotApplied, fromTask)
		}
		declaredMIME, _ := depOut["mediaType"].(string)
		in, err := resolveImageHandleToInline(ctx, st, handle, declaredMIME)
		if err != nil {
			return nil, fmt.Errorf("imageFromTask %q: %w", fromTask, err)
		}
		resolved = append(resolved, in)
	}
	if len(resolved) > core.MaxImages {
		return nil, fmt.Errorf("%w: at most %d images are allowed per model request", ErrNotApplied, core.MaxImages)
	}
	opts.Images = resolved
	cloned.Options = opts
	return cloned, nil
}

type imageGenerateWorker struct {
	executor *Executor
}

func (w imageGenerateWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	params, err := parseImageGenerateParams(task.Input, task.Options)
	if err != nil {
		return nil, err
	}

	var prov providers.Provider
	providerName, modelName := params.Provider, params.Model
	if task.Options != nil && task.Options.ModelPolicy != nil {
		policy := *task.Options.ModelPolicy
		hasImgCap := false
		for _, c := range policy.RequiredCapabilities {
			if strings.EqualFold(c, "image_generation") {
				hasImgCap = true
				break
			}
		}
		if !hasImgCap {
			policy.RequiredCapabilities = append(append([]string(nil), policy.RequiredCapabilities...), "image_generation")
		}
		decision, rErr := w.executor.modelPool.routeForModel(ctx, &policy, modelName)
		if rErr != nil {
			return nil, fmt.Errorf("%w: model policy denied image.generate: %v", ErrNotApplied, rErr)
		}
		conn := decision.Chain[0]
		w.executor.mu.RLock()
		resolver := w.executor.modelSecretResolver
		w.executor.mu.RUnlock()
		agentID := task.AgentID
		if agentID == "" {
			agentID = task.ID
		}
		if !w.executor.modelPool.Acquire(conn) {
			return nil, fmt.Errorf("%w: image connection rate limit reached", ErrNotApplied)
		}
		prov, err = w.executor.modelPool.ResolveProvider(ctx, conn, agentID, resolver)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrNotApplied, err)
		}
		providerName = conn.Provider
		if modelName == "" && len(conn.Models) > 0 {
			modelName = conn.Models[0]
		}
	} else {
		if providerName == "" {
			return nil, fmt.Errorf("%w: provider (or options.modelPolicy) is required for image.generate", ErrNotApplied)
		}
		if params.Credential != "" {
			w.executor.mu.RLock()
			resolver := w.executor.providerResolver
			w.executor.mu.RUnlock()
			if resolver == nil {
				return nil, fmt.Errorf("%w: credential vault is disabled", ErrNotApplied)
			}
			prov, err = resolver.Provider(ctx, params.Credential, task.ID, providerName)
		} else if w.executor.managedProviders {
			return nil, fmt.Errorf("%w: workspace requires a scoped provider credential", ErrNotApplied)
		} else {
			prov, err = providers.Get(providerName)
		}
		if err != nil {
			return nil, fmt.Errorf("%w: resolve image provider %q: %v", ErrNotApplied, providerName, err)
		}
	}

	if !prov.Capabilities().SupportsImageGeneration {
		return nil, fmt.Errorf("%w: provider %q does not support image generation", ErrNotApplied, providerName)
	}
	gen, ok := prov.(providers.ImageGenerator)
	if !ok {
		return nil, fmt.Errorf("%w: provider %q does not implement ImageGenerator", ErrNotApplied, providerName)
	}

	actor := ActorFrom(ctx)
	if execCtx != nil && execCtx.requestedBy != "" {
		actor = execCtx.requestedBy
	}
	hook := executorBudgetHook{executor: w.executor, actor: actor}
	estimate := store.UsageReservation{UnknownTokenBound: true, RetainOnFailure: true}
	if rate := w.executor.ModelPricing()[providerName+"/"+modelName].Image; rate != nil {
		if rate.USDMicrosPerRequest != nil {
			estimate.Priced, estimate.ReservedUSDMicros = true, *rate.USDMicrosPerRequest
		}
		if rate.MaxTokens != nil {
			estimate.UnknownTokenBound, estimate.ReservedTokens = false, *rate.MaxTokens
		}
	}
	reservation, err := hook.reserve(ctx, task, providerName, modelName, estimate)
	if err != nil {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.Join(ErrNotApplied, err)}
	}

	started := time.Now()
	resp, err := gen.GenerateImage(ctx, providers.ImageGenerateRequest{
		Model:    modelName,
		Prompt:   params.Prompt,
		Size:     params.Size,
		MIMEType: params.MIMEType,
		Metadata: map[string]any{"workflowId": task.WorkflowID, "taskId": task.ID},
	})
	latency := time.Since(started)
	rejected := providerRequestRejected(err)
	var input, output, total int64
	if resp != nil && !rejected {
		input, output, total = usageTokens(resp.Usage)
	}
	if settleErr := hook.finishProviderUsage(ctx, reservation, total, reservation.ReservedUSDMicros, err); settleErr != nil {
		return nil, fmt.Errorf("%w: persist image usage: %v", ErrOutcomeUncertain, settleErr)
	}
	if task.RunID != "" && !rejected {
		payload := map[string]any{
			"operation": "image.generate", "provider": providerName, "model": modelName, "actor": actor, "attempt": task.Attempt,
			"latency_ms": float64(latency) / float64(time.Millisecond),
		}
		if total > 0 {
			payload["prompt_tokens"], payload["completion_tokens"], payload["total_tokens"] = int(input), int(output), int(total)
		}
		if reservation.Priced {
			payload["estimated_usd_micros"] = reservation.ReservedUSDMicros
		}
		ev := events.NewEvent(events.TaskTokenUsage, task.WorkflowID, task.ID, payload)
		ev.RunID = task.RunID
		w.executor.publishEvent(ctx, ev)
	}
	if err != nil {
		outcome := ErrOutcomeUncertain
		if rejected {
			outcome = ErrNotApplied
		}
		return nil, fmt.Errorf("%w: image generation failed: %s", outcome, observer.RedactString(err.Error()))
	}
	if resp == nil || len(resp.Data) == 0 {
		return nil, fmt.Errorf("%w: image generator returned empty output", ErrOutcomeUncertain)
	}
	mimeType, width, height, err := validateRasterImageBytes(resp.Data, resp.MIMEType)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid generated image: %v", ErrOutcomeUncertain, err)
	}
	if _, _, err := image.Decode(bytes.NewReader(resp.Data)); err != nil {
		return nil, fmt.Errorf("%w: failed to decode generated image: %v", ErrOutcomeUncertain, err)
	}
	if actor == "" {
		actor = "system"
	}
	name := filepath.Base(params.Name)
	rec, err := w.executor.store.PutFile(ctx, store.FileRecord{
		Handle:    core.FileHandle{ID: "img-" + core.NewID(), WorkspaceID: w.executor.store.WorkspaceID()},
		Name:      name,
		MediaType: mimeType,
		Data:      resp.Data,
		CreatedBy: actor,
		RunID:     task.RunID,
		TaskID:    task.ID,
		ExpiresAt: time.Now().UTC().Add(30 * 24 * time.Hour),
	}, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: store generated image: %v", ErrOutcomeUncertain, err)
	}
	return map[string]any{
		"file":      rec.Handle,
		"name":      rec.Name,
		"mediaType": rec.MediaType,
		"width":     width,
		"height":    height,
		"size":      rec.Size,
		"provider":  providerName,
		"model":     modelName,
	}, nil
}
