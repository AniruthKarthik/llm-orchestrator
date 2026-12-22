package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	defaultVideoFrames   = 3
	maxVideoFrames       = 8
	maxVideoDecodePixels = 8192 * 4320
)

type videoFrameInfo struct {
	Index        int             `json:"index"`
	TimestampSec float64         `json:"timestampSec"`
	Location     string          `json:"location"`
	File         core.FileHandle `json:"file"`
	Width        int             `json:"width"`
	Height       int             `json:"height"`
}

func validateVideoMagic(mediaType string, data []byte) (string, error) {
	if len(data) < 12 || len(data) > store.MaxFileBytes() {
		return "", fmt.Errorf("video size must be between 12 and %d bytes (received %d)", store.MaxFileBytes(), len(data))
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	switch mt {
	case "video/mp4", "video/quicktime":
		if !bytes.Equal(data[4:8], []byte("ftyp")) {
			return "", fmt.Errorf("video bytes do not match %s container header", mt)
		}
		return mt, nil
	case "video/webm":
		if !bytes.HasPrefix(data, []byte{0x1A, 0x45, 0xDF, 0xA3}) {
			return "", fmt.Errorf("video bytes do not match WebM container header")
		}
		return mt, nil
	default:
		return "", fmt.Errorf("unsupported video MIME type %q (allowed: video/mp4, video/webm, video/quicktime)", mt)
	}
}

type ffprobeResult struct {
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
	Streams []struct {
		CodecType string `json:"codec_type"`
		Width     int    `json:"width"`
		Height    int    `json:"height"`
	} `json:"streams"`
}

type videoProcessWorker struct{ executor *Executor }

func (w videoProcessWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	rec, err := resolveDocumentFile(ctx, w.executor, task.Input)
	if err != nil {
		return nil, err
	}
	canonMIME, err := validateVideoMagic(rec.MediaType, rec.Data)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotApplied, err)
	}
	maxFrames := defaultVideoFrames
	if raw, ok := task.Input["maxFrames"]; ok && raw != nil {
		switch v := raw.(type) {
		case int:
			maxFrames = v
		case float64:
			maxFrames = int(v)
		}
	}
	if maxFrames < 1 || maxFrames > maxVideoFrames {
		return nil, fmt.Errorf("%w: maxFrames must be between 1 and %d", ErrNotApplied, maxVideoFrames)
	}
	extractAudio := true
	if ea, ok := task.Input["extractAudio"].(bool); ok {
		extractAudio = ea
	}
	transcribe, _ := task.Input["transcribe"].(bool)
	days, err := parseRetentionDays(task.Input)
	if err != nil {
		return nil, err
	}

	scratch, err := os.MkdirTemp("", "orch-video-*")
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = os.RemoveAll(scratch)
	}()
	ext := ".mp4"
	switch canonMIME {
	case "video/webm":
		ext = ".webm"
	case "video/quicktime":
		ext = ".mov"
	}
	inPath := filepath.Join(scratch, "input"+ext)
	if err := os.WriteFile(inPath, rec.Data, 0o600); err != nil {
		return nil, err
	}

	mediaCtx, stopMedia := context.WithTimeout(ctx, 2*mediaCmdTimeout)
	defer stopMedia()
	probeOut, err := runMediaCommand(mediaCtx, scratch, 1<<20, "ffprobe",
		"-v", "error", "-protocol_whitelist", "file,pipe",
		"-max_pixels", strconv.Itoa(maxVideoDecodePixels), "-threads", "2",
		"-print_format", "json", "-show_format", "-show_streams", inPath)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid or unreadable video: %v", ErrNotApplied, err)
	}
	var probe ffprobeResult
	if err := json.Unmarshal(probeOut, &probe); err != nil {
		return nil, fmt.Errorf("%w: invalid ffprobe output: %v", ErrNotApplied, err)
	}
	durationSec, _ := strconv.ParseFloat(strings.TrimSpace(probe.Format.Duration), 64)
	if math.IsNaN(durationSec) || math.IsInf(durationSec, 0) || durationSec < 0 {
		return nil, fmt.Errorf("%w: video duration is invalid", ErrNotApplied)
	}
	var width, height int
	var hasVideo, hasAudio bool
	for _, s := range probe.Streams {
		switch s.CodecType {
		case "video":
			if s.Width < 1 || s.Height < 1 || s.Width > maxVideoDecodePixels/s.Height {
				return nil, fmt.Errorf("%w: video stream exceeds the supported decode dimensions or has no dimensions", ErrNotApplied)
			}
			hasVideo = true
			if width == 0 {
				width, height = s.Width, s.Height
			}
		case "audio":
			hasAudio = true
		}
	}
	if !hasVideo {
		return nil, fmt.Errorf("%w: video file contains no video stream", ErrNotApplied)
	}

	// Extract bounded keyframes into scratch and validate all before publishing to F05.
	type pendingFrame struct {
		idx int
		ts  float64
		raw []byte
		w   int
		h   int
	}
	var pending []pendingFrame
	for i := range maxFrames {
		ts := 0.0
		if durationSec > 0 {
			ts = durationSec * float64(i) / float64(maxFrames)
		}
		raw, err := runMediaCommand(mediaCtx, scratch, core.MaxImageFileBytes, "ffmpeg",
			"-nostdin", "-v", "error", "-protocol_whitelist", "file,pipe",
			"-max_pixels", strconv.Itoa(maxVideoDecodePixels), "-threads", "2",
			"-ss", fmt.Sprintf("%.3f", ts), "-i", inPath,
			"-frames:v", "1", "-filter_threads", "2", "-vf", "scale='min(1024,iw)':'min(1024,ih)':force_original_aspect_ratio=decrease",
			"-q:v", "4", "-threads", "2", "-c:v", "mjpeg", "-f", "image2pipe", "pipe:1")
		if err != nil && mediaCtx.Err() != nil {
			return nil, mediaCtx.Err()
		}
		if err != nil || len(raw) == 0 {
			continue
		}
		_, fw, fh, err := validateRasterImageBytes(raw, "image/jpeg")
		if err != nil {
			continue
		}
		pending = append(pending, pendingFrame{idx: i + 1, ts: ts, raw: raw, w: fw, h: fh})
		if durationSec <= 0 {
			break
		}
	}
	if len(pending) == 0 {
		return nil, fmt.Errorf("%w: could not extract any valid video keyframes", ErrNotApplied)
	}

	var audioWAV []byte
	if extractAudio && hasAudio {
		audioLimit := min(store.MaxFileBytes(), providers.MaxAudioBytes)
		const wavName = "audio.wav"
		if _, err := runMediaCommand(mediaCtx, scratch, 4096, "ffmpeg",
			"-y", "-nostdin", "-v", "error", "-protocol_whitelist", "file,pipe",
			"-max_pixels", strconv.Itoa(maxVideoDecodePixels), "-threads", "2", "-i", inPath, "-vn", "-ac", "1", "-ar", "16000",
			"-fs", strconv.Itoa(audioLimit+1), "-f", "wav", filepath.Join(scratch, wavName),
		); err != nil {
			return nil, fmt.Errorf("%w: video audio extraction failed: %v", ErrNotApplied, err)
		}
		raw, err := readMediaFile(scratch, wavName, audioLimit)
		if err != nil {
			return nil, fmt.Errorf("%w: read extracted audio: %v", ErrNotApplied, err)
		}
		if _, err := validateAudioBytes("audio/wav", raw); err != nil {
			return nil, fmt.Errorf("%w: invalid extracted audio: %v", ErrNotApplied, err)
		}
		audioWAV = raw
	}

	actor := ActorFrom(ctx)
	if execCtx != nil && execCtx.requestedBy != "" {
		actor = execCtx.requestedBy
	}
	if actor == "" {
		actor = "system"
	}
	expiresAt := time.Now().UTC().Add(time.Duration(days) * 24 * time.Hour)

	frames := make([]videoFrameInfo, 0, len(pending))
	chunks := make([]extractedChunk, 0, len(pending))
	for _, pf := range pending {
		fRec, err := w.executor.store.PutFile(ctx, store.FileRecord{
			Handle:     core.FileHandle{ID: "frm-" + core.NewID(), WorkspaceID: w.executor.store.WorkspaceID()},
			SourceFile: &rec.Handle,
			Name:       filepath.Base(fmt.Sprintf("%s-frame-%d.jpg", strings.TrimSuffix(rec.Name, filepath.Ext(rec.Name)), pf.idx)),
			MediaType:  "image/jpeg",
			Data:       pf.raw,
			CreatedBy:  actor,
			RunID:      task.RunID,
			TaskID:     task.ID,
			ExpiresAt:  expiresAt,
		}, 0)
		if err != nil {
			return nil, fmt.Errorf("%w: store video frame: %v", ErrOutcomeUncertain, err)
		}
		loc := fmt.Sprintf("frame:%d@t=%.2fs", pf.idx, pf.ts)
		frames = append(frames, videoFrameInfo{Index: pf.idx, TimestampSec: pf.ts, Location: loc, File: fRec.Handle, Width: pf.w, Height: pf.h})
		chunks = append(chunks, extractedChunk{Location: loc, Text: fmt.Sprintf("Video %s frame %d captured at %.2fs (%dx%d)", rec.Name, pf.idx, pf.ts, pf.w, pf.h)})
	}

	var audioHandle *core.FileHandle
	var transcriptText string
	var segments []providers.TranscriptSegment
	if len(audioWAV) > 0 {
		aRec, err := w.executor.store.PutFile(ctx, store.FileRecord{
			Handle:     core.FileHandle{ID: "aud-" + core.NewID(), WorkspaceID: w.executor.store.WorkspaceID()},
			SourceFile: &rec.Handle,
			Name:       filepath.Base(strings.TrimSuffix(rec.Name, filepath.Ext(rec.Name)) + "-audio.wav"),
			MediaType:  "audio/wav",
			Data:       audioWAV,
			CreatedBy:  actor,
			RunID:      task.RunID,
			TaskID:     task.ID,
			ExpiresAt:  expiresAt,
		}, 0)
		if err != nil {
			return nil, fmt.Errorf("%w: store extracted video audio: %v", ErrOutcomeUncertain, err)
		}
		h := aRec.Handle
		audioHandle = &h

		if transcribe {
			provName, _ := task.Input["provider"].(string)
			modelName, _ := task.Input["model"].(string)
			cred, _ := task.Input["credential"].(string)
			if cred == "" && task.Options != nil {
				cred = task.Options.Credential
			}
			prov, resolvedProv, resolvedModel, rErr := w.executor.resolveAudioProvider(ctx, task, "audio_transcription", strings.ToLower(strings.TrimSpace(provName)), strings.TrimSpace(modelName), strings.TrimSpace(cred))
			if rErr != nil {
				return nil, rErr
			}
			transcriber, ok := prov.(providers.AudioTranscriber)
			if !ok || !prov.Capabilities().SupportsAudioTranscription {
				return nil, fmt.Errorf("%w: provider %q does not support audio transcription", ErrNotApplied, resolvedProv)
			}
			hook := executorBudgetHook{executor: w.executor, actor: actor}
			reservation, bErr := hook.reserve(ctx, task, resolvedProv, resolvedModel, w.executor.audioBudgetEstimate(resolvedProv, resolvedModel))
			if bErr != nil {
				return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.Join(ErrNotApplied, bErr)}
			}
			started := time.Now()
			trResp, tErr := transcriber.TranscribeAudio(ctx, providers.AudioTranscribeRequest{
				Model: resolvedModel, FileName: aRec.Name, MIMEType: "audio/wav", Data: audioWAV,
			})
			latency := time.Since(started)
			rejected := providerRequestRejected(tErr)
			var inTok, outTok, totTok int64
			if trResp != nil && !rejected {
				inTok, outTok, totTok = usageTokens(trResp.Usage)
			}
			if settleErr := hook.finishProviderUsage(ctx, reservation, totTok, reservation.ReservedUSDMicros, tErr); settleErr != nil {
				return nil, fmt.Errorf("%w: persist video transcription usage: %v", ErrOutcomeUncertain, settleErr)
			}
			w.executor.emitAudioUsage(ctx, task, "audio.transcribe", resolvedProv, resolvedModel, actor, latency, inTok, outTok, totTok, reservation, rejected)
			if tErr != nil {
				outcome := ErrOutcomeUncertain
				if rejected {
					outcome = ErrNotApplied
				}
				return nil, fmt.Errorf("%w: video transcription failed: %s", outcome, observer.RedactString(tErr.Error()))
			}
			transcriptText = observer.RedactString(strings.TrimSpace(trResp.Text))
			for _, seg := range trResp.Segments {
				if seg.StartSec < 0 || seg.EndSec < seg.StartSec {
					continue
				}
				clean := providers.TranscriptSegment{
					StartSec: seg.StartSec, EndSec: seg.EndSec,
					Text: observer.RedactString(seg.Text), Speaker: observer.RedactString(seg.Speaker),
				}
				segments = append(segments, clean)
				chunks = append(chunks, extractedChunk{
					Location: fmt.Sprintf("video:t=%.2fs-%.2fs", seg.StartSec, seg.EndSec),
					Text:     clean.Text,
				})
			}
			if len(trResp.Segments) == 0 && transcriptText != "" {
				chunks = append(chunks, extractedChunk{Location: "video:transcript", Text: transcriptText})
			}
		}
	}

	manifest := map[string]any{
		"sourceFile":   rec.Handle,
		"sourceSha256": rec.SHA256,
		"mediaType":    canonMIME,
		"durationSec":  durationSec,
		"width":        width,
		"height":       height,
		"hasAudio":     hasAudio,
		"frames":       frames,
		"audioFile":    audioHandle,
		"transcript":   transcriptText,
		"segments":     segments,
	}
	rawJSON, _ := json.MarshalIndent(manifest, "", "  ")
	derived, err := w.executor.store.PutFile(ctx, store.FileRecord{
		Handle:     core.FileHandle{ID: "vid-" + core.NewID(), WorkspaceID: w.executor.store.WorkspaceID()},
		SourceFile: &rec.Handle,
		Name:       filepath.Base(strings.TrimSuffix(rec.Name, filepath.Ext(rec.Name)) + "-manifest.json"),
		MediaType:  "application/json",
		Data:       rawJSON,
		CreatedBy:  actor,
		RunID:      task.RunID,
		TaskID:     task.ID,
		ExpiresAt:  expiresAt,
	}, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: store video manifest: %v", ErrOutcomeUncertain, err)
	}
	res := map[string]any{
		"file":         derived.Handle,
		"sourceFile":   rec.Handle,
		"sourceSha256": rec.SHA256,
		"durationSec":  durationSec,
		"width":        width,
		"height":       height,
		"hasAudio":     hasAudio,
		"frames":       frames,
		"audioFile":    audioHandle,
		"transcript":   transcriptText,
		"segments":     segments,
		"externalRef":  fmt.Sprintf("%s@v%d", derived.Handle.ID, derived.Handle.Version),
	}
	if kRes, kErr := indexDerivedKnowledge(ctx, w.executor, task.Input, "file", derived.Handle.ID, rec.Name, fmt.Sprintf("v%d", derived.Handle.Version), rec.Handle, chunks); kErr != nil {
		return nil, kErr
	} else if kRes != nil {
		res["knowledge"] = kRes
	}
	return res, nil
}
