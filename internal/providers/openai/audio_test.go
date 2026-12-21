package openai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

func testWAVBytes() []byte {
	return []byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x44\xac\x00\x00\x88\x58\x01\x00\x02\x00\x10\x00data\x00\x00\x00\x00")
}

func testMP3Bytes() []byte {
	return []byte("ID3\x03\x00\x00\x00\x00\x00\x00\xff\xfb\x90\x64\x00\x00\x00\x00")
}

func TestOpenAIAudioTranscriptionAndSynthesis(t *testing.T) {
	var seenMultipartCT string
	var seenModel, seenFormat string
	var seenAudioLen int
	var seenSpeechBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/audio/transcriptions":
			seenMultipartCT = r.Header.Get("Content-Type")
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("parse multipart: %v", err)
				http.Error(w, "bad multipart", http.StatusBadRequest)
				return
			}
			seenModel = r.FormValue("model")
			seenFormat = r.FormValue("response_format")
			f, _, err := r.FormFile("file")
			if err != nil {
				http.Error(w, "missing file", http.StatusBadRequest)
				return
			}
			raw, _ := io.ReadAll(f)
			_ = f.Close()
			seenAudioLen = len(raw)
			if r.FormValue("prompt") == "bad-timestamps" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"text":     "oops",
					"duration": 2.0,
					"segments": []map[string]any{{"start": 3.0, "end": 1.0, "text": "invalid"}},
					"usage":    map[string]int{"input_tokens": 11, "output_tokens": 9, "total_tokens": 20},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"text":     "Hello world.",
				"language": "en",
				"duration": 2.5,
				"segments": []map[string]any{
					{"start": 0.0, "end": 1.2, "text": "Hello", "speaker": "spk_0"},
					{"start": 1.2, "end": 2.5, "text": "world.", "speaker": "spk_1"},
				},
				"usage": map[string]int{"input_tokens": 15, "output_tokens": 10, "total_tokens": 25},
			})
		case "/audio/speech":
			_ = json.NewDecoder(r.Body).Decode(&seenSpeechBody)
			if seenSpeechBody["input"] == "html-spoof" {
				w.Header().Set("Content-Type", "audio/mpeg")
				_, _ = w.Write([]byte("<html>not audio</html>"))
				return
			}
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write(testMP3Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := NewCompatibleProvider("openai", srv.URL, "sk-test-audio", providers.Capabilities{
		SupportsAudioTranscription: true,
		SupportsSpeechSynthesis:    true,
	}, true)

	// Valid transcription
	tr, err := p.TranscribeAudio(context.Background(), providers.AudioTranscribeRequest{
		Model:    "whisper-1",
		FileName: "sample.wav",
		MIMEType: "audio/wav",
		Data:     testWAVBytes(),
		Language: "en",
	})
	if err != nil {
		t.Fatalf("TranscribeAudio failed: %v", err)
	}
	if !strings.HasPrefix(seenMultipartCT, "multipart/form-data;") || seenModel != "whisper-1" || seenFormat != "verbose_json" || seenAudioLen != len(testWAVBytes()) {
		t.Fatalf("unexpected multipart fields: ct=%q model=%q fmt=%q len=%d", seenMultipartCT, seenModel, seenFormat, seenAudioLen)
	}
	if tr.Text != "Hello world." || tr.Language != "en" || len(tr.Segments) != 2 || tr.Segments[1].Speaker != "spk_1" || tr.Usage.TotalTokens != 25 {
		t.Fatalf("unexpected transcript response: %+v", tr)
	}

	// Invalid timestamps preserve usage alongside FailureResponse
	badTr, err := p.TranscribeAudio(context.Background(), providers.AudioTranscribeRequest{
		Model:    "whisper-1",
		FileName: "sample.wav",
		MIMEType: "audio/wav",
		Data:     testWAVBytes(),
		Prompt:   "bad-timestamps",
	})
	var gf *providers.GenerationFailure
	if !errors.As(err, &gf) || gf.Kind != providers.FailureResponse || badTr == nil || badTr.Usage.TotalTokens != 20 {
		t.Fatalf("expected FailureResponse preserving usage=20, got resp=%+v err=%v", badTr, err)
	}

	// Magic-byte mismatch rejected before HTTP call
	if _, err := p.TranscribeAudio(context.Background(), providers.AudioTranscribeRequest{
		Model: "whisper-1", MIMEType: "audio/wav", Data: []byte("<script>alert(1)</script>"),
	}); !errors.As(err, &gf) || gf.Kind != providers.FailureConfiguration {
		t.Fatalf("expected FailureConfiguration for spoofed audio, got %v", err)
	}

	// Valid synthesis
	synth, err := p.SynthesizeSpeech(context.Background(), providers.SpeechSynthesizeRequest{
		Model: "gpt-4o-mini-tts", Input: "Report ready.", Voice: "alloy", Format: "mp3", Speed: 1.1,
	})
	if err != nil {
		t.Fatalf("SynthesizeSpeech failed: %v", err)
	}
	if synth.MIMEType != "audio/mpeg" || string(synth.Data) != string(testMP3Bytes()) || seenSpeechBody["voice"] != "alloy" {
		t.Fatalf("unexpected speech response: %+v body=%+v", synth, seenSpeechBody)
	}

	// HTML spoof rejected on synthesis
	if _, err := p.SynthesizeSpeech(context.Background(), providers.SpeechSynthesizeRequest{
		Model: "gpt-4o-mini-tts", Input: "html-spoof", Format: "mp3",
	}); !errors.As(err, &gf) || gf.Kind != providers.FailureResponse {
		t.Fatalf("expected FailureResponse for spoofed synthesized bytes, got %v", err)
	}

	// Bad speed rejected pre-call
	if _, err := p.SynthesizeSpeech(context.Background(), providers.SpeechSynthesizeRequest{
		Model: "gpt-4o-mini-tts", Input: "hi", Format: "mp3", Speed: 9.0,
	}); !errors.As(err, &gf) || gf.Kind != providers.FailureConfiguration {
		t.Fatalf("expected FailureConfiguration for invalid speed, got %v", err)
	}
}
