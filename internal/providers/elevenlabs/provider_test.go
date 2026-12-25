package elevenlabs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

const fixtureVoice = "JBFqnCBsd6RMkjVDRZzb"
const fixtureSecret = "elevenlabs-test-fixture-credential"
const fixtureModel = "eleven_multilingual_v2"
const fixtureMP3 = "ID3\x03\x00\x00\x00\x00\x00\x00\xff\xfb\x90\x64\x00\x00\x00\x00"

func speechRequest() providers.SpeechSynthesizeRequest {
	return providers.SpeechSynthesizeRequest{
		Model: fixtureModel, Input: "Welcome to the report.", Voice: fixtureVoice, Format: "mp3", Speed: 1.1,
		Metadata: map[string]any{"workflowId": "inside-the-workspace"},
	}
}

func TestNativeSpeechAndModelDiscovery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("xi-api-key") != fixtureSecret || r.Header.Get("Authorization") != "" {
			t.Error("native API authentication is incorrect")
		}
		switch r.URL.Path {
		case "/v1/models":
			if r.Method != http.MethodGet {
				t.Errorf("discovery used %s", r.Method)
			}
			_, _ = io.WriteString(w, `[{"model_id":"unsupported","can_do_text_to_speech":false},{"model_id":"eleven_multilingual_v2","can_do_text_to_speech":true},{"model_id":"eleven_flash_v2_5","can_do_text_to_speech":true},{"model_id":"eleven_multilingual_v2","can_do_text_to_speech":true}]`)
		case "/v1/text-to-speech/" + fixtureVoice:
			if r.Method != http.MethodPost || r.URL.Query().Get("output_format") != "mp3_44100_128" ||
				r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != "audio/mpeg" {
				t.Errorf("speech request has incorrect method, format or content negotiation")
			}
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if len(body) != 3 || string(body["text"]) != `"Welcome to the report."` ||
				string(body["model_id"]) != `"eleven_multilingual_v2"` || string(body["voice_settings"]) != `{"speed":1.1}` {
				t.Error("speech request did not preserve just the native generation parameters")
			}
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = io.WriteString(w, fixtureMP3)
		default:
			t.Errorf("unexpected ElevenLabs endpoint %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter, err := NewProvider(fixtureSecret, server.URL+"/v1")
	if err != nil {
		t.Fatal(err)
	}
	models, err := adapter.ListModels(t.Context())
	if err != nil || !slices.Equal(models, []string{"eleven_flash_v2_5", fixtureModel}) {
		t.Fatalf("unexpected synthesis models %v: %v", models, err)
	}
	resp, err := adapter.SynthesizeSpeech(t.Context(), speechRequest())
	if err != nil || resp.MIMEType != "audio/mpeg" || resp.Model != fixtureModel || string(resp.Data) != fixtureMP3 || resp.Usage != (providers.TokenUsage{}) {
		t.Fatalf("unexpected speech response %+v: %v", resp, err)
	}
	if !adapter.Capabilities().SupportsSpeechSynthesis || adapter.Capabilities().SupportsAudioTranscription {
		t.Fatal("native adapter did not advertise speech-only capabilities")
	}
	if _, err := adapter.Generate(t.Context(), providers.GenerateRequest{}); err == nil {
		t.Fatal("speech-only adapter accepted text generation")
	}
}

func TestSpeechRejectsInvalidInputsBeforeProviderCall(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	adapter, err := NewProvider(fixtureSecret, server.URL)
	if err != nil {
		t.Fatal(err)
	}

	for _, mutate := range []func(*providers.SpeechSynthesizeRequest){
		func(r *providers.SpeechSynthesizeRequest) { r.Voice = "" },
		func(r *providers.SpeechSynthesizeRequest) { r.Voice = "../another-operation" },
		func(r *providers.SpeechSynthesizeRequest) { r.Model = "" },
		func(r *providers.SpeechSynthesizeRequest) { r.Format = "wav" },
		func(r *providers.SpeechSynthesizeRequest) { r.Speed = 1.25 },
		func(r *providers.SpeechSynthesizeRequest) { r.Speed = math.NaN() },
		func(r *providers.SpeechSynthesizeRequest) { r.Input = strings.Repeat("é", 4097) },
	} {
		req := speechRequest()
		mutate(&req)
		var failure *providers.GenerationFailure
		if _, err := adapter.SynthesizeSpeech(t.Context(), req); !errors.As(err, &failure) || failure.Kind != providers.FailureConfiguration {
			t.Fatalf("expected a configuration failure, got %v", err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid requests reached the provider %d times", calls.Load())
	}
}

func TestSpeechRefusesRedirectsWithoutForwardingKey(t *testing.T) {
	var redirected atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Add(1) }))
	defer sink.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, sink.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	adapter, err := NewProvider(fixtureSecret, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	var status *providers.ResponseError
	if _, err := adapter.SynthesizeSpeech(t.Context(), speechRequest()); !errors.As(err, &status) || status.Status != http.StatusTemporaryRedirect {
		t.Fatalf("unexpected redirect error: %v", err)
	}
	if _, err := adapter.ListModels(t.Context()); !errors.As(err, &status) || status.Status != http.StatusTemporaryRedirect {
		t.Fatalf("unexpected model discovery redirect error: %v", err)
	}
	if redirected.Load() != 0 {
		t.Fatal("native client followed a credential-bearing redirect")
	}
}

func TestSpeechRejectsCorruptAndOversizedResponses(t *testing.T) {
	for _, test := range []struct{ name, mime, body string }{
		{"wrong MIME", "text/html", fixtureMP3},
		{"invalid bytes", "audio/mpeg", "<html>invalid audio</html>"},
		{"stream exceeds cap", "audio/mpeg", fixtureMP3 + strings.Repeat("a", providers.MaxAudioBytes)},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", test.mime)
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()
			adapter, err := NewProvider(fixtureSecret, server.URL)
			if err != nil {
				t.Fatal(err)
			}
			var failure *providers.GenerationFailure
			if result, err := adapter.SynthesizeSpeech(t.Context(), speechRequest()); result != nil ||
				!errors.As(err, &failure) || failure.Kind != providers.FailureResponse {
				t.Fatalf("invalid success response was not rejected: %v", err)
			}
		})
	}
}

func TestSpeechCancellationInterruptsTheHTTPCall(t *testing.T) {
	dispatched := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Flush a successful response header and wait for the read to be canceled.
		w.Header().Set("Content-Type", "audio/mpeg")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(dispatched)
		<-r.Context().Done()
	}))
	defer server.Close()
	adapter, err := NewProvider(fixtureSecret, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := adapter.SynthesizeSpeech(ctx, speechRequest())
		done <- err
	}()
	select {
	case <-dispatched:
	case <-ctx.Done():
		t.Fatal("request did not reach fixture")
	}
	cancel()
	var failure *providers.GenerationFailure
	if err := <-done; !errors.Is(err, context.Canceled) || !errors.As(err, &failure) || failure.Kind != providers.FailureCanceled {
		t.Fatalf("expected canceled provider result, got %v", err)
	}
}
