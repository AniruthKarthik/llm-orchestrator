// Package elevenlabs adapts the native ElevenLabs speech API.
package elevenlabs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AniruthKarthik/llm-orchestrator/internal/httpclient"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

const (
	Name              = "elevenlabs"
	defaultEndpoint   = "https://api.elevenlabs.io/v1"
	maxModelListBytes = 1 << 20
	maxSpeechRunes    = 4096
)

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

type Provider struct {
	key  string
	http *httpclient.Client
}

var (
	_ providers.Provider          = (*Provider)(nil)
	_ providers.SpeechSynthesizer = (*Provider)(nil)
)

func NewProvider(key, endpoint string) (*Provider, error) {
	if key == "" || strings.ContainsAny(key, " \r\n\t") {
		return nil, errors.New("ElevenLabs requires an API key")
	}
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		endpoint = defaultEndpoint
	}
	base, err := url.Parse(endpoint)
	if err != nil || base.Hostname() == "" || base.User != nil || base.ForceQuery || base.RawQuery != "" || base.Fragment != "" ||
		(base.Scheme != "https" && (base.Scheme != "http" || !loopback(base.Hostname()))) {
		return nil, errors.New("ElevenLabs endpoint must be an HTTPS URL or an HTTP loopback URL without credentials, query or fragment")
	}
	client := &http.Client{
		Timeout: 90 * time.Second,
		// net/http can forward custom authentication headers across redirects.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Provider{
		key:  key,
		http: httpclient.NewClientWithHTTP("", strings.TrimRight(endpoint, "/"), client),
	}, nil
}

func loopback(host string) bool {
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

func (*Provider) Name() string { return Name }

func (*Provider) Capabilities() providers.Capabilities {
	return providers.Capabilities{SupportsSpeechSynthesis: true}
}

func (*Provider) Generate(context.Context, providers.GenerateRequest) (*providers.GenerateResponse, error) {
	return nil, failure(providers.FailureConfiguration, "ElevenLabs supports speech synthesis only")
}

func (p *Provider) ListModels(ctx context.Context) ([]string, error) {
	resp, err := p.http.Get(ctx, "/models", map[string]string{"xi-api-key": p.key, "Accept": "application/json"})
	if err != nil {
		return nil, providers.RequestFailure(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, providers.GenerationError(Name, resp)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxModelListBytes+1))
	if err != nil {
		return nil, providers.DecodeFailure(ctx, err)
	}
	var records []struct {
		ID             string `json:"model_id"`
		SupportsSpeech bool   `json:"can_do_text_to_speech"`
	}
	if len(data) > maxModelListBytes || json.Unmarshal(data, &records) != nil {
		return nil, failure(providers.FailureResponse, "invalid ElevenLabs model list")
	}
	models := make([]string, 0, len(records))
	for _, item := range records {
		if item.SupportsSpeech && identifier.MatchString(item.ID) {
			models = append(models, item.ID)
		}
	}
	if len(models) == 0 {
		return nil, failure(providers.FailureResponse, "ElevenLabs returned no speech synthesis models")
	}
	slices.Sort(models)
	return slices.Compact(models), nil
}

func (p *Provider) SynthesizeSpeech(ctx context.Context, req providers.SpeechSynthesizeRequest) (*providers.SpeechSynthesizeResponse, error) {
	text := strings.TrimSpace(req.Input)
	if text == "" || utf8.RuneCountInString(text) > maxSpeechRunes || !utf8.ValidString(text) {
		return nil, failure(providers.FailureConfiguration, "ElevenLabs requires valid speech text of up to 4096 characters")
	}
	if !identifier.MatchString(req.Model) || !identifier.MatchString(req.Voice) {
		return nil, failure(providers.FailureConfiguration, "ElevenLabs requires a model ID and an explicit voice ID")
	}
	if req.Format != "" && !strings.EqualFold(req.Format, "mp3") {
		return nil, failure(providers.FailureConfiguration, "ElevenLabs supports MP3 output in this adapter")
	}
	body := map[string]any{"text": text, "model_id": req.Model}
	if req.Speed != 0 {
		if math.IsNaN(req.Speed) || req.Speed < 0.7 || req.Speed > 1.2 {
			return nil, failure(providers.FailureConfiguration, "ElevenLabs speech speed must be between 0.7 and 1.2")
		}
		body["voice_settings"] = map[string]float64{"speed": req.Speed}
	}

	const audioType = "audio/mpeg"
	resp, err := p.http.Post(ctx, "/text-to-speech/"+req.Voice+"?output_format=mp3_44100_128",
		map[string]string{"xi-api-key": p.key, "Accept": audioType}, body)
	if err != nil {
		return nil, providers.RequestFailure(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, providers.GenerationError(Name, resp)
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || (mediaType != audioType && mediaType != "audio/mp3" && mediaType != "application/octet-stream") {
		return nil, failure(providers.FailureResponse, "ElevenLabs did not return an MP3 response")
	}
	if resp.ContentLength > providers.MaxAudioBytes {
		return nil, failure(providers.FailureResponse, "ElevenLabs audio exceeds the response size limit")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, providers.MaxAudioBytes+1))
	if err != nil {
		return nil, providers.DecodeFailure(ctx, err)
	}
	if len(data) < 4 || len(data) > providers.MaxAudioBytes ||
		(!bytes.HasPrefix(data, []byte("ID3")) && (data[0] != 0xff || data[1]&0xe0 != 0xe0)) {
		return nil, failure(providers.FailureResponse, "ElevenLabs returned invalid or oversized MP3 audio")
	}
	return &providers.SpeechSynthesizeResponse{Model: req.Model, MIMEType: audioType, Data: data}, nil
}

func failure(kind providers.FailureKind, message string) error {
	return &providers.GenerationFailure{Kind: kind, Err: errors.New(message)}
}
