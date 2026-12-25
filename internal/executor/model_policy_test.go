package executor

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestModelPoolRoutingPoliciesCyclesAndCooldown(t *testing.T) {
	ctx := t.Context()
	s := store.NewMemoryStore()
	mustPut := func(c store.ModelConnection) {
		t.Helper()
		if _, err := s.PutModelConnection(ctx, c); err != nil {
			t.Fatal(err)
		}
	}

	mustPut(store.ModelConnection{
		ID: "fast-std", Provider: "openai", Privacy: store.PrivacyStandard,
		Capabilities: store.ModelCapabilities{Tools: true}, MaxLatencyMs: 100, CostPer1kUSD: 0.02,
		AllowedFallbacks: []string{"slow-ezr"}, Enabled: true,
	})
	mustPut(store.ModelConnection{
		ID: "slow-ezr", Provider: "anthropic", Privacy: store.PrivacyEnterpriseZeroRetention,
		Capabilities: store.ModelCapabilities{Tools: true}, MaxLatencyMs: 900, CostPer1kUSD: 0.005,
		AllowedFallbacks: []string{"fast-std"}, Enabled: true,
	})
	mustPut(store.ModelConnection{
		ID: "disabled", Provider: "groq", Privacy: store.PrivacyStandard,
		Capabilities: store.ModelCapabilities{Tools: true}, MaxLatencyMs: 10, CostPer1kUSD: 0.001,
		Enabled: false,
	})
	mustPut(store.ModelConnection{
		ID: "local-a", Provider: "local", Endpoint: "http://127.0.0.1:11434/v1",
		Capabilities: store.ModelCapabilities{Tools: true, Local: true}, MaxLatencyMs: 200, CostPer1kUSD: 0,
		AllowedFallbacks: []string{"local-b"}, Enabled: true,
	})
	mustPut(store.ModelConnection{
		ID: "local-b", Provider: "local", Endpoint: "http://127.0.0.1:11435/v1",
		Capabilities: store.ModelCapabilities{Tools: true, Local: true}, MaxLatencyMs: 250, CostPer1kUSD: 0,
		AllowedFallbacks: []string{"local-a"}, Enabled: true,
	})

	pool := NewModelPool(s)
	now := time.Now()
	pool.nowFn = func() time.Time { return now }

	// Prefer latency selects fast-std and skips disabled.
	lat, err := pool.Route(ctx, &core.ModelRoutingPolicy{RequiredCapabilities: []string{"tools"}, Prefer: "latency", AllowFallback: true})
	if err != nil || lat.Selected != "fast-std" || len(lat.Chain) != 2 || lat.Chain[1].ID != "slow-ezr" {
		t.Fatalf("unexpected latency route: %+v (%v)", lat, err)
	}

	// Prefer privacy selects local-a -> local-b (no cycle, no cloud).
	priv, err := pool.Route(ctx, &core.ModelRoutingPolicy{RequiredCapabilities: []string{"tools"}, Prefer: "privacy", AllowFallback: true})
	if err != nil || priv.Selected != "local-a" || len(priv.Chain) != 2 || priv.Chain[1].ID != "local-b" {
		t.Fatalf("unexpected privacy route: %+v (%v)", priv, err)
	}

	// Cost + latency cap excludes slow-ezr and picks fast-std.
	capped, err := pool.Route(ctx, &core.ModelRoutingPolicy{RequiredCapabilities: []string{"tools"}, MaxLatencyMs: 150, MaxCostPer1kUSD: 0.03, Prefer: "cost"})
	if err != nil || capped.Selected != "fast-std" {
		t.Fatalf("unexpected capped route: %+v (%v)", capped, err)
	}

	// Explicit outage cooldown skips primary and ResetHealth restores it.
	pool.RecordOutcome("local-a", errors.New("connection refused"))
	afterOutage, err := pool.Route(ctx, &core.ModelRoutingPolicy{ConnectionID: "local-a", AllowFallback: true})
	if err != nil || afterOutage.Selected != "local-b" {
		t.Fatalf("expected fallback to local-b during outage, got %+v (%v)", afterOutage, err)
	}
	pool.ResetHealth("local-a")
	afterReset, err := pool.Route(ctx, &core.ModelRoutingPolicy{ConnectionID: "local-a"})
	if err != nil || afterReset.Selected != "local-a" {
		t.Fatalf("expected local-a restored after ResetHealth, got %+v (%v)", afterReset, err)
	}
}

func TestToolUncertaintyKeepsProviderHealthy(t *testing.T) {
	pool := NewModelPool(store.NewMemoryStore())
	pool.RecordOutcome("healthy-model", store.ErrEffectUncertain)
	if !pool.isHealthy("healthy-model") {
		t.Fatal("tool uncertainty put the model connection in cooldown")
	}
}

func TestModelTelemetryRollingWindowAndBoundedConnections(t *testing.T) {
	pool := NewModelPool(store.NewMemoryStore())
	pool.recordModelSample("evicted", time.Millisecond, nil)

	var writers sync.WaitGroup
	for range 100 {
		writers.Go(func() {
			pool.recordModelSample("active", time.Millisecond, nil)
			_, _ = pool.ConnectionTelemetry("active")
		})
	}
	writers.Wait()

	for range 32 {
		pool.recordModelSample("active", 3*time.Millisecond, errors.New("test provider error"))
	}
	pool.recordModelSample("active", time.Second, context.Canceled)
	metrics, ok := pool.ConnectionTelemetry("active")
	if !ok || metrics.SampleCount != 64 || metrics.SuccessCount != 32 || metrics.ErrorCount != 32 ||
		metrics.AverageLatencyMs != 2 || metrics.LastLatencyMs != 3 || metrics.LastObservedAt.IsZero() {
		t.Fatalf("unexpected rolling telemetry: %+v", metrics)
	}
	for i := range 255 {
		pool.recordModelSample(fmt.Sprintf("connection-%d", i), time.Millisecond, nil)
	}
	if _, ok := pool.ConnectionTelemetry("evicted"); ok || len(pool.telemetry) != 256 {
		t.Fatalf("expected oldest of 257 histories to be evicted, got %d histories", len(pool.telemetry))
	}
}

func TestSpeechOnlyConnectionExcludedFromTextAndLocalOnlyRoutes(t *testing.T) {
	ctx := t.Context()
	s := store.NewMemoryStore()
	if _, err := s.PutModelConnection(ctx, store.ModelConnection{
		ID: "a-elevenlabs", Provider: "elevenlabs", CredentialID: "el-key",
		Models: []string{"eleven_multilingual_v2"}, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutModelConnection(ctx, store.ModelConnection{
		ID: "z-text", Provider: "openai", CredentialID: "oa-key",
		Capabilities: store.ModelCapabilities{Tools: true}, AllowedFallbacks: []string{"a-elevenlabs"}, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	pool := NewModelPool(s)

	// Unqualified route selects text connection, never speech-only.
	if decision, err := pool.Route(ctx, &core.ModelRoutingPolicy{}); err != nil || decision.Selected != "z-text" {
		t.Fatalf("unqualified route selected speech-only connection: %+v (%v)", decision, err)
	}
	// Text fallback chain must not include speech-only connection.
	if decision, err := pool.Route(ctx, &core.ModelRoutingPolicy{ConnectionID: "z-text", AllowFallback: true}); err != nil || len(decision.Chain) != 1 || decision.Chain[0].ID != "z-text" {
		t.Fatalf("text fallback included speech-only connection: %+v (%v)", decision, err)
	}
	// Explicit speech-only ConnectionID without speech_synthesis capability fails.
	if _, err := pool.Route(ctx, &core.ModelRoutingPolicy{ConnectionID: "a-elevenlabs"}); !errors.Is(err, ErrMissingCapability) {
		t.Fatalf("explicit text route to speech-only connection expected ErrMissingCapability, got %v", err)
	}
	// Explicit transcription route fails.
	if _, err := pool.Route(ctx, &core.ModelRoutingPolicy{ConnectionID: "a-elevenlabs", RequiredCapabilities: []string{"audio_transcription"}}); !errors.Is(err, ErrMissingCapability) {
		t.Fatalf("transcription route to speech-only connection expected ErrMissingCapability, got %v", err)
	}
	// local_only route fails even with speech_synthesis capability.
	if _, err := pool.Route(ctx, &core.ModelRoutingPolicy{ConnectionID: "a-elevenlabs", RequiredCapabilities: []string{"speech_synthesis"}, Privacy: store.PrivacyLocalOnly}); !errors.Is(err, ErrPrivacyViolation) {
		t.Fatalf("local_only speech route expected ErrPrivacyViolation, got %v", err)
	}
	// Explicit speech_synthesis route at standard privacy succeeds.
	if decision, err := pool.Route(ctx, &core.ModelRoutingPolicy{ConnectionID: "a-elevenlabs", RequiredCapabilities: []string{"speech_synthesis"}, Privacy: store.PrivacyStandard}); err != nil || decision.Selected != "a-elevenlabs" {
		t.Fatalf("explicit speech route failed: %+v (%v)", decision, err)
	}
	// Planner cannot select speech-only connection even when model matches.
	planner := workspaceGoalPlanner{pool: pool, provider: "elevenlabs", model: "eleven_multilingual_v2"}
	if _, err := planner.Plan(ctx, GoalPlannerRequest{Goal: "Read summary", Provider: "elevenlabs", Model: "eleven_multilingual_v2"}); !errors.Is(err, ErrGoalPlannerUnavailable) {
		t.Fatalf("planner expected ErrGoalPlannerUnavailable for speech-only connection, got %v", err)
	}
}
