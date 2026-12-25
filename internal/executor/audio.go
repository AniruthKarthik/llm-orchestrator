package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"path/filepath"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/elevenlabs"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	defaultAudioRetentionDays = 30
	maxAudioRetentionDays     = 366
	maxSpeechTextRunes        = 4096
)

type audioTranscribeParams struct {
	Provider      string
	Model         string
	Credential    string
	File          *core.FileHandle
	FileFromTask  string
	Language      string
	Prompt        string
	Name          string
	RetentionDays int
	Consent       map[string]any
}

type audioSynthesizeParams struct {
	Provider      string
	Model         string
	Credential    string
	Text          string
	TextFromTask  string
	Voice         string
	Format        string
	Speed         float64
	Name          string
	RetentionDays int
}

func parseRetentionDays(input map[string]any) (int, error) {
	raw, exists := input["retentionDays"]
	if !exists || raw == nil {
		return defaultAudioRetentionDays, nil
	}
	var days int
	switch v := raw.(type) {
	case int:
		days = v
	case int64:
		days = int(v)
	case float64:
		if v != float64(int(v)) {
			return 0, fmt.Errorf("%w: retentionDays must be an integer", ErrNotApplied)
		}
		days = int(v)
	default:
		return 0, fmt.Errorf("%w: retentionDays must be an integer", ErrNotApplied)
	}
	if days < 1 || days > maxAudioRetentionDays {
		return 0, fmt.Errorf("%w: retentionDays must be between 1 and %d", ErrNotApplied, maxAudioRetentionDays)
	}
	return days, nil
}

func parseFileHandleMap(raw any) (*core.FileHandle, error) {
	if raw == nil {
		return nil, nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid file handle", ErrNotApplied)
	}
	var fh core.FileHandle
	if err := json.Unmarshal(data, &fh); err != nil || fh.ID == "" || fh.Version < 1 {
		return nil, fmt.Errorf("%w: file handle requires id and version >= 1", ErrNotApplied)
	}
	return &fh, nil
}

func parseAudioTranscribeParams(input map[string]any, opts *core.ExecutionOptions) (audioTranscribeParams, error) {
	var p audioTranscribeParams
	p.Provider, _ = input["provider"].(string)
	p.Provider = strings.ToLower(strings.TrimSpace(p.Provider))
	p.Model, _ = input["model"].(string)
	p.Model = strings.TrimSpace(p.Model)
	p.Credential, _ = input["credential"].(string)
	p.Credential = strings.TrimSpace(p.Credential)
	if p.Credential == "" && opts != nil {
		p.Credential = strings.TrimSpace(opts.Credential)
	}
	p.FileFromTask, _ = input["fileFromTask"].(string)
	p.FileFromTask = strings.TrimSpace(p.FileFromTask)
	if rawFile, ok := input["file"]; ok && rawFile != nil {
		fh, err := parseFileHandleMap(rawFile)
		if err != nil {
			return p, err
		}
		p.File = fh
	}
	if p.File != nil && p.FileFromTask != "" {
		return p, fmt.Errorf("%w: specify either file or fileFromTask, not both", ErrNotApplied)
	}
	if p.File == nil && p.FileFromTask == "" {
		return p, fmt.Errorf("%w: audio.transcribe requires file or fileFromTask", ErrNotApplied)
	}
	p.Language, _ = input["language"].(string)
	p.Language = strings.TrimSpace(p.Language)
	if len(p.Language) > 16 {
		return p, fmt.Errorf("%w: language code too long", ErrNotApplied)
	}
	p.Prompt, _ = input["prompt"].(string)
	p.Prompt = strings.TrimSpace(p.Prompt)
	p.Name, _ = input["name"].(string)
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		p.Name = "transcript.json"
	}
	days, err := parseRetentionDays(input)
	if err != nil {
		return p, err
	}
	p.RetentionDays = days
	if consent, ok := input["consent"].(map[string]any); ok {
		p.Consent = core.DeepCopyMap(consent)
	}
	return p, nil
}

func parseAudioSynthesizeParams(input map[string]any, opts *core.ExecutionOptions) (audioSynthesizeParams, error) {
	var p audioSynthesizeParams
	p.Provider, _ = input["provider"].(string)
	p.Provider = strings.ToLower(strings.TrimSpace(p.Provider))
	p.Model, _ = input["model"].(string)
	p.Model = strings.TrimSpace(p.Model)
	p.Credential, _ = input["credential"].(string)
	p.Credential = strings.TrimSpace(p.Credential)
	if p.Credential == "" && opts != nil {
		p.Credential = strings.TrimSpace(opts.Credential)
	}
	p.Text, _ = input["text"].(string)
	p.Text = strings.TrimSpace(p.Text)
	p.TextFromTask, _ = input["textFromTask"].(string)
	p.TextFromTask = strings.TrimSpace(p.TextFromTask)
	if p.Text == "" && p.TextFromTask == "" {
		return p, fmt.Errorf("%w: audio.synthesize requires text or textFromTask", ErrNotApplied)
	}
	if len([]rune(p.Text)) > maxSpeechTextRunes {
		return p, fmt.Errorf("%w: speech text exceeds %d characters", ErrNotApplied, maxSpeechTextRunes)
	}
	p.Voice, _ = input["voice"].(string)
	p.Voice = strings.TrimSpace(p.Voice)
	p.Format, _ = input["format"].(string)
	p.Format = strings.ToLower(strings.TrimSpace(p.Format))
	if p.Format == "" {
		p.Format = "mp3"
	}
	switch p.Format {
	case "mp3", "wav", "opus", "flac":
	default:
		return p, fmt.Errorf("%w: unsupported speech format %q (allowed: mp3, wav, opus, flac)", ErrNotApplied, p.Format)
	}
	if rawSpeed, ok := input["speed"]; ok && rawSpeed != nil {
		switch s := rawSpeed.(type) {
		case float64:
			p.Speed = s
		case int:
			p.Speed = float64(s)
		default:
			return p, fmt.Errorf("%w: speed must be a number", ErrNotApplied)
		}
		if p.Speed < 0.25 || p.Speed > 4.0 {
			return p, fmt.Errorf("%w: speed must be between 0.25 and 4.0", ErrNotApplied)
		}
	}
	p.Name, _ = input["name"].(string)
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		ext := ".mp3"
		switch p.Format {
		case "wav":
			ext = ".wav"
		case "opus":
			ext = ".ogg"
		case "flac":
			ext = ".flac"
		}
		p.Name = "speech" + ext
	}
	days, err := parseRetentionDays(input)
	if err != nil {
		return p, err
	}
	p.RetentionDays = days
	return p, nil
}

func validateAudioBytes(mediaType string, data []byte) (string, error) {
	parsed, _, err := mime.ParseMediaType(mediaType)
	if err != nil {
		return "", fmt.Errorf("invalid audio media type %q", mediaType)
	}
	parsed = strings.ToLower(parsed)
	if len(data) < 4 || len(data) > providers.MaxAudioBytes {
		return "", fmt.Errorf("audio size must be between 4 and %d bytes (received %d)", providers.MaxAudioBytes, len(data))
	}
	ok := false
	switch parsed {
	case "audio/mpeg", "audio/mp3":
		parsed = "audio/mpeg"
		ok = bytes.HasPrefix(data, []byte("ID3")) || (data[0] == 0xFF && (data[1]&0xE0) == 0xE0)
	case "audio/wav", "audio/x-wav":
		parsed = "audio/wav"
		ok = len(data) >= 12 && bytes.HasPrefix(data, []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WAVE"))
	case "audio/ogg":
		ok = bytes.HasPrefix(data, []byte("OggS"))
	case "audio/flac":
		ok = bytes.HasPrefix(data, []byte("fLaC"))
	case "audio/webm":
		ok = bytes.HasPrefix(data, []byte{0x1A, 0x45, 0xDF, 0xA3})
	case "audio/mp4", "audio/m4a":
		parsed = "audio/mp4"
		ok = len(data) >= 8 && bytes.Equal(data[4:8], []byte("ftyp"))
	default:
		return "", fmt.Errorf("unsupported audio MIME type %q", parsed)
	}
	if !ok {
		return "", fmt.Errorf("audio bytes do not match declared MIME type %q", parsed)
	}
	return parsed, nil
}

func (e *Executor) resolveAudioProvider(ctx context.Context, task *core.Task, capability, providerName, modelName, credential string) (providers.Provider, string, string, error) {
	if task.Options != nil && task.Options.ModelPolicy != nil {
		policy := *task.Options.ModelPolicy
		hasCap := false
		for _, c := range policy.RequiredCapabilities {
			if strings.EqualFold(c, capability) {
				hasCap = true
				break
			}
		}
		if !hasCap {
			policy.RequiredCapabilities = append(append([]string(nil), policy.RequiredCapabilities...), capability)
		}
		decision, rErr := e.modelPool.routeForModel(ctx, &policy, modelName)
		if rErr != nil {
			return nil, "", "", fmt.Errorf("%w: model policy denied %s: %v", ErrNotApplied, capability, rErr)
		}
		conn := decision.Chain[0]
		e.mu.RLock()
		resolver := e.modelSecretResolver
		e.mu.RUnlock()
		agentID := task.AgentID
		if agentID == "" {
			agentID = task.ID
		}
		if !e.modelPool.Acquire(conn) {
			return nil, "", "", fmt.Errorf("%w: audio connection rate limit reached", ErrNotApplied)
		}
		prov, err := e.modelPool.ResolveProvider(ctx, conn, agentID, resolver)
		if err != nil {
			return nil, "", "", fmt.Errorf("%w: %v", ErrNotApplied, err)
		}
		providerName = conn.Provider
		if modelName == "" && len(conn.Models) > 0 {
			modelName = conn.Models[0]
		}
		return prov, providerName, modelName, nil
	}

	if providerName == "" {
		return nil, "", "", fmt.Errorf("%w: provider (or options.modelPolicy) is required", ErrNotApplied)
	}
	var prov providers.Provider
	var err error
	if credential != "" {
		e.mu.RLock()
		resolver := e.providerResolver
		e.mu.RUnlock()
		if resolver == nil {
			return nil, "", "", fmt.Errorf("%w: credential vault is disabled", ErrNotApplied)
		}
		prov, err = resolver.Provider(ctx, credential, task.ID, providerName)
	} else if e.managedProviders {
		return nil, "", "", fmt.Errorf("%w: workspace requires a scoped provider credential", ErrNotApplied)
	} else {
		prov, err = providers.Get(providerName)
	}
	if err != nil {
		return nil, "", "", fmt.Errorf("%w: resolve audio provider %q: %v", ErrNotApplied, providerName, err)
	}
	return prov, providerName, modelName, nil
}

func (e *Executor) audioBudgetEstimate(providerName, modelName string) store.UsageReservation {
	estimate := store.UsageReservation{UnknownTokenBound: true, RetainOnFailure: true}
	if rate := e.ModelPricing()[providerName+"/"+modelName].Audio; rate != nil {
		if rate.USDMicrosPerRequest != nil {
			estimate.Priced, estimate.ReservedUSDMicros = true, *rate.USDMicrosPerRequest
		}
		if rate.MaxTokens != nil {
			estimate.UnknownTokenBound, estimate.ReservedTokens = false, *rate.MaxTokens
		}
	}
	return estimate
}

func (e *Executor) emitAudioUsage(ctx context.Context, task *core.Task, operation, providerName, modelName, actor string, latency time.Duration, input, output, total int64, reservation store.UsageReservation, rejected bool) {
	if task.RunID == "" || rejected {
		return
	}
	payload := map[string]any{
		"operation":  operation,
		"provider":   providerName,
		"model":      modelName,
		"actor":      actor,
		"attempt":    task.Attempt,
		"latency_ms": float64(latency) / float64(time.Millisecond),
	}
	if total > 0 {
		payload["prompt_tokens"], payload["completion_tokens"], payload["total_tokens"] = input, output, total
	}
	if reservation.Priced {
		payload["estimated_usd_micros"] = reservation.ReservedUSDMicros
	}
	ev := events.NewEvent(events.TaskTokenUsage, task.WorkflowID, task.ID, payload)
	ev.RunID = task.RunID
	e.publishEvent(ctx, ev)
}

func resolveTaskFileHandle(input map[string]any, direct *core.FileHandle, fromTask, ws string) (core.FileHandle, error) {
	var fh core.FileHandle
	if direct != nil {
		fh = *direct
	} else {
		deps, _ := input["dep_outputs"].(map[string]any)
		depOut, ok := deps[fromTask].(map[string]any)
		if !ok {
			return core.FileHandle{}, fmt.Errorf("%w: fileFromTask %q did not complete or has no output", ErrNotApplied, fromTask)
		}
		parsed, err := parseFileHandleMap(depOut["file"])
		if err != nil {
			return core.FileHandle{}, fmt.Errorf("fileFromTask %q: %w", fromTask, err)
		}
		fh = *parsed
	}
	if fh.WorkspaceID != "" && fh.WorkspaceID != ws {
		return core.FileHandle{}, fmt.Errorf("%w: file handle belongs to another workspace", ErrNotApplied)
	}
	if fh.WorkspaceID == "" {
		fh.WorkspaceID = ws
	}
	return fh, nil
}

type audioTranscribeWorker struct {
	executor *Executor
}

func (w audioTranscribeWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	params, err := parseAudioTranscribeParams(task.Input, task.Options)
	if err != nil {
		return nil, err
	}
	fh, err := resolveTaskFileHandle(task.Input, params.File, params.FileFromTask, w.executor.store.WorkspaceID())
	if err != nil {
		return nil, err
	}
	audioFile, err := w.executor.store.ReadFile(ctx, fh)
	if err != nil {
		return nil, fmt.Errorf("%w: unable to read audio file %s@v%d: %v", ErrNotApplied, fh.ID, fh.Version, err)
	}
	canonicalMIME, err := validateAudioBytes(audioFile.MediaType, audioFile.Data)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotApplied, err)
	}

	prov, providerName, modelName, err := w.executor.resolveAudioProvider(ctx, task, "audio_transcription", params.Provider, params.Model, params.Credential)
	if err != nil {
		return nil, err
	}
	if !prov.Capabilities().SupportsAudioTranscription {
		return nil, fmt.Errorf("%w: provider %q does not support audio transcription", ErrNotApplied, providerName)
	}
	transcriber, ok := prov.(providers.AudioTranscriber)
	if !ok {
		return nil, fmt.Errorf("%w: provider %q does not implement AudioTranscriber", ErrNotApplied, providerName)
	}

	actor := ActorFrom(ctx)
	if execCtx != nil && execCtx.requestedBy != "" {
		actor = execCtx.requestedBy
	}
	hook := executorBudgetHook{executor: w.executor, actor: actor}
	reservation, err := hook.reserve(ctx, task, providerName, modelName, w.executor.audioBudgetEstimate(providerName, modelName))
	if err != nil {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.Join(ErrNotApplied, err)}
	}

	started := time.Now()
	resp, err := transcriber.TranscribeAudio(ctx, providers.AudioTranscribeRequest{
		Model:    modelName,
		FileName: audioFile.Name,
		MIMEType: canonicalMIME,
		Data:     audioFile.Data,
		Language: params.Language,
		Prompt:   params.Prompt,
		Metadata: map[string]any{"workflowId": task.WorkflowID, "taskId": task.ID},
	})
	latency := time.Since(started)
	rejected := providerRequestRejected(err)
	var inputTok, outputTok, totalTok int64
	if resp != nil && !rejected {
		inputTok, outputTok, totalTok = usageTokens(resp.Usage)
	}
	if settleErr := hook.finishProviderUsage(ctx, reservation, totalTok, reservation.ReservedUSDMicros, err); settleErr != nil {
		return nil, fmt.Errorf("%w: persist transcription usage: %v", ErrOutcomeUncertain, settleErr)
	}
	w.executor.emitAudioUsage(ctx, task, "audio.transcribe", providerName, modelName, actor, latency, inputTok, outputTok, totalTok, reservation, rejected)
	if err != nil {
		outcome := ErrOutcomeUncertain
		if rejected {
			outcome = ErrNotApplied
		}
		return nil, fmt.Errorf("%w: audio transcription failed: %s", outcome, observer.RedactString(err.Error()))
	}
	if resp == nil || (strings.TrimSpace(resp.Text) == "" && len(resp.Segments) == 0) {
		return nil, fmt.Errorf("%w: transcriber returned empty transcript", ErrOutcomeUncertain)
	}
	cleanSegments := make([]providers.TranscriptSegment, 0, len(resp.Segments))
	for _, s := range resp.Segments {
		if s.StartSec < 0 || s.EndSec < s.StartSec {
			return nil, fmt.Errorf("%w: transcript segment has invalid timestamps", ErrOutcomeUncertain)
		}
		cleanSegments = append(cleanSegments, providers.TranscriptSegment{
			StartSec: s.StartSec,
			EndSec:   s.EndSec,
			Text:     observer.RedactString(s.Text),
			Speaker:  observer.RedactString(s.Speaker),
		})
	}
	cleanText := observer.RedactString(strings.TrimSpace(resp.Text))
	if actor == "" {
		actor = "system"
	}
	transcriptDoc := map[string]any{
		"sourceFile":   audioFile.Handle,
		"sourceSha256": audioFile.SHA256,
		"text":         cleanText,
		"language":     resp.Language,
		"durationSec":  resp.DurationSec,
		"segments":     cleanSegments,
		"provider":     providerName,
		"model":        modelName,
		"runId":        task.RunID,
		"taskId":       task.ID,
		"createdBy":    actor,
	}
	if len(params.Consent) > 0 {
		transcriptDoc["consent"] = params.Consent
	}
	rawJSON, err := json.MarshalIndent(transcriptDoc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("%w: encode transcript: %v", ErrOutcomeUncertain, err)
	}
	name := filepath.Base(params.Name)
	if !strings.HasSuffix(strings.ToLower(name), ".json") {
		name += ".json"
	}
	rec, err := w.executor.store.PutFile(ctx, store.FileRecord{
		Handle:     core.FileHandle{ID: "tr-" + core.NewID(), WorkspaceID: w.executor.store.WorkspaceID()},
		SourceFile: &audioFile.Handle,
		Name:       name,
		MediaType:  "application/json",
		Data:       rawJSON,
		CreatedBy:  actor,
		RunID:      task.RunID,
		TaskID:     task.ID,
		ExpiresAt:  time.Now().UTC().Add(time.Duration(params.RetentionDays) * 24 * time.Hour),
	}, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: store transcript file: %v", ErrOutcomeUncertain, err)
	}
	return map[string]any{
		"file":         rec.Handle,
		"sourceFile":   audioFile.Handle,
		"sourceSha256": audioFile.SHA256,
		"name":         rec.Name,
		"mediaType":    rec.MediaType,
		"text":         cleanText,
		"language":     resp.Language,
		"durationSec":  resp.DurationSec,
		"segments":     cleanSegments,
		"provider":     providerName,
		"model":        modelName,
		"externalRef":  fmt.Sprintf("%s@v%d", rec.Handle.ID, rec.Handle.Version),
	}, nil
}

type audioSynthesizeWorker struct {
	executor *Executor
}

func (w audioSynthesizeWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	params, err := parseAudioSynthesizeParams(task.Input, task.Options)
	if err != nil {
		return nil, err
	}
	text := params.Text
	if text == "" && params.TextFromTask != "" {
		deps, _ := task.Input["dep_outputs"].(map[string]any)
		depOut, ok := deps[params.TextFromTask].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: textFromTask %q did not complete or has no output", ErrNotApplied, params.TextFromTask)
		}
		for _, field := range []string{"text", "response", "output", "summary"} {
			if s, ok := depOut[field].(string); ok && strings.TrimSpace(s) != "" {
				text = strings.TrimSpace(s)
				break
			}
		}
		if text == "" {
			return nil, fmt.Errorf("%w: textFromTask %q output contained no text", ErrNotApplied, params.TextFromTask)
		}
		if len([]rune(text)) > maxSpeechTextRunes {
			return nil, fmt.Errorf("%w: speech text exceeds %d characters", ErrNotApplied, maxSpeechTextRunes)
		}
	}

	prov, providerName, modelName, err := w.executor.resolveAudioProvider(ctx, task, "speech_synthesis", params.Provider, params.Model, params.Credential)
	if err != nil {
		return nil, err
	}
	if !prov.Capabilities().SupportsSpeechSynthesis {
		return nil, fmt.Errorf("%w: provider %q does not support speech synthesis", ErrNotApplied, providerName)
	}
	synth, ok := prov.(providers.SpeechSynthesizer)
	if !ok {
		return nil, fmt.Errorf("%w: provider %q does not implement SpeechSynthesizer", ErrNotApplied, providerName)
	}
	voice := params.Voice
	if voice == "" {
		if providerName == elevenlabs.Name {
			return nil, fmt.Errorf("%w: elevenlabs requires an explicit voice ID", ErrNotApplied)
		}
		voice = "alloy"
	}
	if providerName == elevenlabs.Name {
		if params.Format != "mp3" {
			return nil, fmt.Errorf("%w: elevenlabs supports mp3 output only", ErrNotApplied)
		}
		if params.Speed != 0 && (params.Speed < 0.7 || params.Speed > 1.2) {
			return nil, fmt.Errorf("%w: elevenlabs speech speed must be between 0.7 and 1.2", ErrNotApplied)
		}
	}

	actor := ActorFrom(ctx)
	if execCtx != nil && execCtx.requestedBy != "" {
		actor = execCtx.requestedBy
	}
	hook := executorBudgetHook{executor: w.executor, actor: actor}
	reservation, err := hook.reserve(ctx, task, providerName, modelName, w.executor.audioBudgetEstimate(providerName, modelName))
	if err != nil {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.Join(ErrNotApplied, err)}
	}

	started := time.Now()
	resp, err := synth.SynthesizeSpeech(ctx, providers.SpeechSynthesizeRequest{
		Model:    modelName,
		Input:    text,
		Voice:    voice,
		Format:   params.Format,
		Speed:    params.Speed,
		Metadata: map[string]any{"workflowId": task.WorkflowID, "taskId": task.ID},
	})
	latency := time.Since(started)
	rejected := providerRequestRejected(err)
	var inputTok, outputTok, totalTok int64
	if resp != nil && !rejected {
		inputTok, outputTok, totalTok = usageTokens(resp.Usage)
	}
	if settleErr := hook.finishProviderUsage(ctx, reservation, totalTok, reservation.ReservedUSDMicros, err); settleErr != nil {
		return nil, fmt.Errorf("%w: persist synthesis usage: %v", ErrOutcomeUncertain, settleErr)
	}
	w.executor.emitAudioUsage(ctx, task, "audio.synthesize", providerName, modelName, actor, latency, inputTok, outputTok, totalTok, reservation, rejected)
	if err != nil {
		outcome := ErrOutcomeUncertain
		if rejected {
			outcome = ErrNotApplied
		}
		return nil, fmt.Errorf("%w: speech synthesis failed: %s", outcome, observer.RedactString(err.Error()))
	}
	if resp == nil || len(resp.Data) == 0 {
		return nil, fmt.Errorf("%w: synthesizer returned empty audio", ErrOutcomeUncertain)
	}
	canonicalMIME, err := validateAudioBytes(resp.MIMEType, resp.Data)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid synthesized audio: %v", ErrOutcomeUncertain, err)
	}
	if actor == "" {
		actor = "system"
	}
	name := filepath.Base(params.Name)
	rec, err := w.executor.store.PutFile(ctx, store.FileRecord{
		Handle:    core.FileHandle{ID: "aud-" + core.NewID(), WorkspaceID: w.executor.store.WorkspaceID()},
		Name:      name,
		MediaType: canonicalMIME,
		Data:      resp.Data,
		CreatedBy: actor,
		RunID:     task.RunID,
		TaskID:    task.ID,
		ExpiresAt: time.Now().UTC().Add(time.Duration(params.RetentionDays) * 24 * time.Hour),
	}, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: store synthesized audio: %v", ErrOutcomeUncertain, err)
	}
	return map[string]any{
		"file":        rec.Handle,
		"name":        rec.Name,
		"mediaType":   rec.MediaType,
		"size":        rec.Size,
		"format":      params.Format,
		"voice":       voice,
		"durationSec": resp.DurationSec,
		"provider":    providerName,
		"model":       modelName,
		"externalRef": fmt.Sprintf("%s@v%d", rec.Handle.ID, rec.Handle.Version),
	}, nil
}
