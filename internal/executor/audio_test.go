package executor

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func testMP3Fixture() []byte {
	return []byte("ID3\x03\x00\x00\x00\x00\x00\x00\xff\xfb\x90\x64\x00\x00\x00\x00")
}

func TestM02AudioSynthesizeTranscribeBudgetsAndRouting(t *testing.T) {
	ctx := t.Context()
	secretKey := "sk-audio-vault-secret-value-1234"
	var sawAuth []string

	audioSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = append(sawAuth, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/audio/speech":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["input"] == "reject-me" {
				http.Error(w, "bad input", http.StatusBadRequest)
				return
			}
			if body["input"] == "corrupt-bytes" {
				w.Header().Set("Content-Type", "audio/mpeg")
				_, _ = w.Write([]byte("<html>oops</html>"))
				return
			}
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write(testMP3Fixture())
		case "/audio/transcriptions":
			_ = r.ParseMultipartForm(1 << 20)
			if r.FormValue("prompt") == "leak-secret" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"text":     "leaked " + secretKey,
					"language": "en",
					"duration": 1.0,
					"segments": []map[string]any{{"start": 0.0, "end": 1.0, "text": "ok"}},
					"usage":    map[string]int{"input_tokens": 5, "output_tokens": 5, "total_tokens": 10},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"text":     "Quarterly report approved.",
				"language": "en",
				"duration": 3.2,
				"segments": []map[string]any{
					{"start": 0.0, "end": 1.5, "text": "Quarterly report", "speaker": "spk_0"},
					{"start": 1.5, "end": 3.2, "text": "approved.", "speaker": "spk_0"},
				},
				"usage": map[string]int{"input_tokens": 12, "output_tokens": 8, "total_tokens": 20},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer audioSrv.Close()

	db := store.NewMemoryStore()
	vault, err := secrets.NewVault(db, "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	for _, agentID := range []string{"synth", "transcribe", "deny", "leak", "corrupt"} {
		if err := vault.Put(ctx, "cred-audio-"+agentID, secrets.Scope{AgentID: agentID, Provider: "local", Action: "generate"}, secretKey, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.PutModelConnection(ctx, store.ModelConnection{
		ID:           "local-audio",
		Provider:     "local",
		AccountType:  store.AccountLocal,
		Endpoint:     audioSrv.URL,
		CredentialID: "cred-audio-synth",
		Privacy:      store.PrivacyLocalOnly,
		Models:       []string{"tts-local"},
		Capabilities: store.ModelCapabilities{Local: true, SpeechSynthesis: true},
		Enabled:      true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutModelConnection(ctx, store.ModelConnection{
		ID:           "local-stt",
		Provider:     "local",
		AccountType:  store.AccountLocal,
		Endpoint:     audioSrv.URL,
		CredentialID: "cred-audio-transcribe",
		Privacy:      store.PrivacyLocalOnly,
		Models:       []string{"stt-local"},
		Capabilities: store.ModelCapabilities{Local: true, AudioTranscription: true},
		Enabled:      true,
	}); err != nil {
		t.Fatal(err)
	}

	e := newLifecycleExecutor(db, nil)
	e.RequireManagedProviders()
	e.SetModelSecretResolver(vault)
	rates, err := observer.ParseModelPricing(`{
		"local/tts-local": {"audio": {"usdMicrosPerRequest": 150, "maxTokens": 40}},
		"local/stt-local": {"audio": {"usdMicrosPerRequest": 200, "maxTokens": 60}}
	}`)
	if err != nil {
		t.Fatal(err)
	}
	e.SetModelPricing(rates)
	if _, priced := e.textModelRate("local", "tts-local"); priced {
		t.Fatal("audio-only rate must not price text generation")
	}

	// End-to-end synthesize -> transcribe chain with provenance & consent
	synthTask := core.NewTask("synth", "wf-audio", "audio.synthesize", "", map[string]any{
		"text": "Quarterly report approved.", "model": "tts-local", "format": "mp3", "voice": "alloy", "name": "report.mp3", "retentionDays": 14,
	}, nil)
	synthTask.Options = &core.ExecutionOptions{ModelPolicy: &core.ModelRoutingPolicy{ConnectionID: "local-audio", Privacy: "local_only"}}

	sttTask := core.NewTask("transcribe", "wf-audio", "audio.transcribe", "", map[string]any{
		"fileFromTask": "synth", "model": "stt-local", "language": "en", "name": "report-transcript.json", "retentionDays": 7,
		"consent": map[string]any{"recorded": true, "basis": "explicit_test_fixture"},
	}, []string{"synth"})
	sttTask.Options = &core.ExecutionOptions{ModelPolicy: &core.ModelRoutingPolicy{ConnectionID: "local-stt", Privacy: "local_only"}}

	wf := testWorkflow(t, "wf-audio", synthTask, sttTask)
	if err := e.Execute(ctx, wf); err != nil {
		t.Fatalf("audio chain failed: %v", err)
	}

	if len(sawAuth) != 2 || sawAuth[0] != "Bearer "+secretKey || sawAuth[1] != "Bearer "+secretKey {
		t.Fatalf("expected scoped vault bearer auth on both calls, got %d calls", len(sawAuth))
	}

	synthOut := wf.Tasks["synth"].GetOutput()
	audioHandle, ok := synthOut["file"].(core.FileHandle)
	if !ok || audioHandle.ID == "" {
		t.Fatalf("missing synthesized audio handle: %+v", synthOut)
	}
	audioFile, err := db.ReadFile(ctx, audioHandle)
	if err != nil || audioFile.MediaType != "audio/mpeg" || string(audioFile.Data) != string(testMP3Fixture()) {
		t.Fatalf("unexpected stored audio file: %+v (%v)", audioFile, err)
	}

	sttOut := wf.Tasks["transcribe"].GetOutput()
	trHandle, ok := sttOut["file"].(core.FileHandle)
	if !ok || trHandle.ID == "" {
		t.Fatalf("missing transcript file handle: %+v", sttOut)
	}
	trFile, err := db.ReadFile(ctx, trHandle)
	if err != nil || trFile.MediaType != "application/json" {
		t.Fatalf("unexpected transcript file: %+v (%v)", trFile, err)
	}
	var trDoc map[string]any
	if err := json.Unmarshal(trFile.Data, &trDoc); err != nil {
		t.Fatal(err)
	}
	if trDoc["text"] != "Quarterly report approved." || trDoc["sourceSha256"] != audioFile.SHA256 || trDoc["consent"] == nil {
		t.Fatalf("transcript provenance missing fields: %+v", trDoc)
	}
	entries, err := db.ReadTrace(ctx, wf.RunID, "", 20, true)
	if err != nil {
		t.Fatal(err)
	}
	analytics := observer.ModelUsage(store.RunDetail{}, entries, nil)
	if analytics.PricedCalls != 2 || analytics.EstimatedUSD == nil || *analytics.EstimatedUSD != 0.00035 {
		t.Fatalf("audio pricing missing from analytics: %+v", analytics)
	}

	// Cross-workspace handle denied
	crossTask := core.NewTask("cross", "wf-cross", "audio.transcribe", "", map[string]any{
		"file": map[string]any{"id": audioHandle.ID, "version": audioHandle.Version, "workspaceId": "other-workspace"},
	}, nil)
	if err := e.Execute(ctx, testWorkflow(t, "wf-cross", crossTask)); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected ErrNotApplied for cross-workspace file handle, got %v", err)
	}

	// Missing capability denied by ModelPool
	capDenyTask := core.NewTask("deny", "wf-cap-deny", "audio.transcribe", "", map[string]any{
		"file": map[string]any{"id": audioHandle.ID, "version": audioHandle.Version, "workspaceId": db.WorkspaceID()},
	}, nil)
	capDenyTask.Options = &core.ExecutionOptions{ModelPolicy: &core.ModelRoutingPolicy{ConnectionID: "local-audio", Privacy: "local_only"}}
	if err := e.Execute(ctx, testWorkflow(t, "wf-cap-deny", capDenyTask)); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected capability denial, got %v", err)
	}

	// Spend cap denies unpriced audio call pre-dispatch; known rejection releases; corrupt bytes settle estimate
	e.SetModelPricing(nil)
	if _, err := db.SetBudget(ctx, store.BudgetPolicy{MaxSpendUSDMicros: 500, MaxTokensPerDay: 500}); err != nil {
		t.Fatal(err)
	}
	beforeCalls := len(sawAuth)
	unpricedTask := core.NewTask("synth", "wf-unpriced", "audio.synthesize", "", map[string]any{"text": "hello", "model": "tts-local"}, nil)
	unpricedTask.Options = &core.ExecutionOptions{ModelPolicy: &core.ModelRoutingPolicy{ConnectionID: "local-audio", Privacy: "local_only"}}
	if err := e.Execute(ctx, testWorkflow(t, "wf-unpriced", unpricedTask)); !errors.Is(err, store.ErrBudgetExhausted) || len(sawAuth) != beforeCalls {
		t.Fatalf("expected pre-call budget denial, calls=%d->%d err=%v", beforeCalls, len(sawAuth), err)
	}

	e.SetModelPricing(rates)
	rejectTask := core.NewTask("synth", "wf-reject", "audio.synthesize", "", map[string]any{"text": "reject-me", "model": "tts-local"}, nil)
	rejectTask.Options = &core.ExecutionOptions{ModelPolicy: &core.ModelRoutingPolicy{ConnectionID: "local-audio", Privacy: "local_only"}}
	if err := e.Execute(ctx, testWorkflow(t, "wf-reject", rejectTask)); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected ErrNotApplied on HTTP 400, got %v", err)
	}
	summary, _ := db.GetBudgetSummary(ctx, time.Now())
	if summary.UsedUSDMicros != 350 || summary.UsedTokens != 60 {
		t.Fatalf("HTTP 400 rejection must release audio reservation, got %+v", summary)
	}

	// Approval preview redacts secrets in text/prompt
	desc, err := e.describeAction(ctx, nil, wf, core.NewTask("s", "wf-audio", "audio.synthesize", "", map[string]any{"text": "token=" + secretKey}, nil), nil, nil)
	if err != nil || strings.Contains(desc.Preview, secretKey) {
		t.Fatalf("preview leaked secret or failed: %q (%v)", desc.Preview, err)
	}

	// Secret-echoing transcription rejected by vault wrapper
	if _, err := db.SetBudget(ctx, store.BudgetPolicy{MaxSpendUSDMicros: 1000, MaxTokensPerDay: 500}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutModelConnection(ctx, store.ModelConnection{
		ID: "local-stt-leak", Provider: "local", AccountType: store.AccountLocal, Endpoint: audioSrv.URL,
		CredentialID: "cred-audio-leak", Privacy: store.PrivacyLocalOnly, Models: []string{"stt-local"},
		Capabilities: store.ModelCapabilities{Local: true, AudioTranscription: true}, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	leakTask := core.NewTask("leak", "wf-leak", "audio.transcribe", "", map[string]any{
		"file": map[string]any{"id": audioHandle.ID, "version": audioHandle.Version, "workspaceId": db.WorkspaceID()},
		"model": "stt-local", "prompt": "leak-secret",
	}, nil)
	leakTask.Options = &core.ExecutionOptions{ModelPolicy: &core.ModelRoutingPolicy{ConnectionID: "local-stt-leak", Privacy: "local_only"}}
	if err := e.Execute(ctx, testWorkflow(t, "wf-leak", leakTask)); err == nil || strings.Contains(err.Error(), secretKey) {
		t.Fatalf("expected secret-echo error without leaking secret, got %v", err)
	}

	// Corrupt audio bytes fail as uncertain while settling reserved estimate
	if _, err := db.PutModelConnection(ctx, store.ModelConnection{
		ID: "local-audio-corrupt", Provider: "local", AccountType: store.AccountLocal, Endpoint: audioSrv.URL,
		CredentialID: "cred-audio-corrupt", Privacy: store.PrivacyLocalOnly, Models: []string{"tts-local"},
		Capabilities: store.ModelCapabilities{Local: true, SpeechSynthesis: true}, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	corruptTask := core.NewTask("corrupt", "wf-corrupt", "audio.synthesize", "", map[string]any{"text": "corrupt-bytes", "model": "tts-local"}, nil)
	corruptTask.Options = &core.ExecutionOptions{ModelPolicy: &core.ModelRoutingPolicy{ConnectionID: "local-audio-corrupt", Privacy: "local_only"}}
	if err := e.Execute(ctx, testWorkflow(t, "wf-corrupt", corruptTask)); !errors.Is(err, store.ErrEffectUncertain) {
		t.Fatalf("expected ErrEffectUncertain on corrupt audio, got %v", err)
	}
	summary, _ = db.GetBudgetSummary(ctx, time.Now())
	if summary.UsedUSDMicros != 700 { // 350 prior + 200 leak + 150 corrupt
		t.Fatalf("expected settled estimates on uncertain calls (700), got %+v", summary)
	}
}
