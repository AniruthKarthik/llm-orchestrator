package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path/filepath"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

const maxSpeechInputChars = 4096

func audioExtensionForMIME(mediaType string) string {
	switch mediaType {
	case "audio/mpeg", "audio/mp3":
		return ".mp3"
	case "audio/wav", "audio/x-wav":
		return ".wav"
	case "audio/ogg":
		return ".ogg"
	case "audio/webm":
		return ".webm"
	case "audio/flac":
		return ".flac"
	case "audio/mp4", "audio/m4a":
		return ".m4a"
	default:
		return ".bin"
	}
}

func canonicalSpeechFormat(format string) (respFormat string, mediaType string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "mp3":
		return "mp3", "audio/mpeg", true
	case "wav":
		return "wav", "audio/wav", true
	case "opus":
		return "opus", "audio/ogg", true
	case "flac":
		return "flac", "audio/flac", true
	default:
		return "", "", false
	}
}

func isValidAudioMagic(mediaType string, data []byte) bool {
	if len(data) < 4 {
		return false
	}
	switch mediaType {
	case "audio/mpeg", "audio/mp3":
		return bytes.HasPrefix(data, []byte("ID3")) || (data[0] == 0xFF && (data[1]&0xE0) == 0xE0)
	case "audio/wav", "audio/x-wav":
		return len(data) >= 12 && bytes.HasPrefix(data, []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WAVE"))
	case "audio/ogg":
		return bytes.HasPrefix(data, []byte("OggS"))
	case "audio/flac":
		return bytes.HasPrefix(data, []byte("fLaC"))
	case "audio/webm":
		return bytes.HasPrefix(data, []byte{0x1A, 0x45, 0xDF, 0xA3})
	case "audio/mp4", "audio/m4a":
		return len(data) >= 8 && bytes.Equal(data[4:8], []byte("ftyp"))
	default:
		return false
	}
}

// TranscribeAudio sends audio bytes as multipart/form-data to /audio/transcriptions
// and returns transcript text, segment timestamps, and usage metadata.
func (p *OpenAIProvider) TranscribeAudio(ctx context.Context, req providers.AudioTranscribeRequest) (*providers.AudioTranscribeResponse, error) {
	if !p.caps.SupportsAudioTranscription || req.Model == "" || len(req.Data) == 0 {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.New("audio transcription requires a configured model and audio data")}
	}
	if len(req.Data) > providers.MaxAudioBytes {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: fmt.Errorf("audio exceeds %d bytes", providers.MaxAudioBytes)}
	}
	mediaType, _, err := mime.ParseMediaType(req.MIMEType)
	if err != nil {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.New("invalid audio MIME type")}
	}
	mediaType = strings.ToLower(mediaType)
	if !isValidAudioMagic(mediaType, req.Data) {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: fmt.Errorf("audio bytes do not match supported MIME type %q", mediaType)}
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fileName := filepath.Base(strings.TrimSpace(req.FileName))
	if fileName == "" || fileName == "." || fileName == "/" {
		fileName = "audio" + audioExtensionForMIME(mediaType)
	}
	partHeader := make(textproto.MIMEHeader)
	partHeader.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": fileName}))
	partHeader.Set("Content-Type", mediaType)
	fw, err := mw.CreatePart(partHeader)
	if err != nil {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: err}
	}
	if _, err := fw.Write(req.Data); err != nil {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: err}
	}
	fields := [][2]string{
		{"model", req.Model},
		{"response_format", "verbose_json"},
		{"timestamp_granularities[]", "segment"},
	}
	if lang := strings.TrimSpace(req.Language); lang != "" {
		fields = append(fields, [2]string{"language", lang})
	}
	if prompt := strings.TrimSpace(req.Prompt); prompt != "" {
		fields = append(fields, [2]string{"prompt", prompt})
	}
	for _, f := range fields {
		if err := mw.WriteField(f[0], f[1]); err != nil {
			return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: err}
		}
	}
	if err := mw.Close(); err != nil {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: err}
	}

	resp, err := p.imageClient.PostRaw(ctx, "/audio/transcriptions", nil, mw.FormDataContentType(), buf.Bytes())
	if err != nil {
		return nil, providers.RequestFailure(ctx, err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, providers.GenerationError(p.Name(), resp)
	}
	const maxRespBytes = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes+1))
	if err != nil {
		return nil, providers.DecodeFailure(ctx, err)
	}
	var parsed struct {
		Text     string  `json:"text"`
		Language string  `json:"language"`
		Duration float64 `json:"duration"`
		Segments []struct {
			Start   float64 `json:"start"`
			End     float64 `json:"end"`
			Text    string  `json:"text"`
			Speaker string  `json:"speaker"`
		} `json:"segments"`
		Usage struct {
			Input  int `json:"input_tokens"`
			Output int `json:"output_tokens"`
			Total  int `json:"total_tokens"`
		} `json:"usage"`
	}
	if len(raw) > maxRespBytes || json.Unmarshal(raw, &parsed) != nil {
		return nil, &providers.GenerationFailure{Kind: providers.FailureResponse, Err: errors.New("invalid or oversized transcription response")}
	}
	usage := providers.TokenUsage{PromptTokens: parsed.Usage.Input, CompletionTokens: parsed.Usage.Output, TotalTokens: parsed.Usage.Total}
	if strings.TrimSpace(parsed.Text) == "" && len(parsed.Segments) == 0 {
		return &providers.AudioTranscribeResponse{Model: req.Model, Usage: usage},
			&providers.GenerationFailure{Kind: providers.FailureResponse, Err: errors.New("transcription response contained no text or segments")}
	}
	segments := make([]providers.TranscriptSegment, 0, len(parsed.Segments))
	for _, s := range parsed.Segments {
		if s.Start < 0 || s.End < s.Start {
			return &providers.AudioTranscribeResponse{Model: req.Model, Usage: usage},
				&providers.GenerationFailure{Kind: providers.FailureResponse, Err: errors.New("transcription segment has invalid timestamps")}
		}
		segments = append(segments, providers.TranscriptSegment{
			StartSec: s.Start,
			EndSec:   s.End,
			Text:     strings.TrimSpace(s.Text),
			Speaker:  strings.TrimSpace(s.Speaker),
		})
	}
	if parsed.Duration < 0 {
		return &providers.AudioTranscribeResponse{Model: req.Model, Usage: usage},
			&providers.GenerationFailure{Kind: providers.FailureResponse, Err: errors.New("transcription duration must be non-negative")}
	}
	return &providers.AudioTranscribeResponse{
		Model:       req.Model,
		Text:        strings.TrimSpace(parsed.Text),
		Language:    strings.TrimSpace(parsed.Language),
		DurationSec: parsed.Duration,
		Segments:    segments,
		Usage:       usage,
	}, nil
}

// SynthesizeSpeech sends text to /audio/speech and validates returned audio bytes.
func (p *OpenAIProvider) SynthesizeSpeech(ctx context.Context, req providers.SpeechSynthesizeRequest) (*providers.SpeechSynthesizeResponse, error) {
	text := strings.TrimSpace(req.Input)
	if !p.caps.SupportsSpeechSynthesis || req.Model == "" || text == "" {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.New("speech synthesis requires a configured model and input text")}
	}
	if len([]rune(text)) > maxSpeechInputChars {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: fmt.Errorf("speech input exceeds %d characters", maxSpeechInputChars)}
	}
	respFormat, mediaType, ok := canonicalSpeechFormat(req.Format)
	if !ok {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: fmt.Errorf("unsupported speech output format %q", req.Format)}
	}
	voice := strings.TrimSpace(req.Voice)
	if voice == "" {
		voice = "alloy"
	}
	body := map[string]any{
		"model":           req.Model,
		"input":           text,
		"voice":           voice,
		"response_format": respFormat,
	}
	if req.Speed != 0 {
		if req.Speed < 0.25 || req.Speed > 4.0 {
			return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.New("speech speed must be between 0.25 and 4.0")}
		}
		body["speed"] = req.Speed
	}
	resp, err := p.imageClient.Post(ctx, "/audio/speech", nil, body)
	if err != nil {
		return nil, providers.RequestFailure(ctx, err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, providers.GenerationError(p.Name(), resp)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, providers.MaxAudioBytes+1))
	if err != nil {
		return nil, providers.DecodeFailure(ctx, err)
	}
	if len(data) == 0 || len(data) > providers.MaxAudioBytes {
		return nil, &providers.GenerationFailure{Kind: providers.FailureResponse, Err: errors.New("empty or oversized synthesized audio")}
	}
	if !isValidAudioMagic(mediaType, data) {
		return nil, &providers.GenerationFailure{Kind: providers.FailureResponse, Err: fmt.Errorf("synthesized bytes do not match expected audio format %s", mediaType)}
	}
	return &providers.SpeechSynthesizeResponse{
		Model:    req.Model,
		MIMEType: mediaType,
		Data:     data,
	}, nil
}
