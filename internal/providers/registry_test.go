package providers

import (
	"context"
	"testing"
	"time"
)

type mockProvider struct {
	name string
}

func (m *mockProvider) Name() string { return m.name }
func (m *mockProvider) Generate(ctx context.Context, req GenerateRequest) (*GenerateResponse, error) {
	return nil, nil
}
func (m *mockProvider) Stream(ctx context.Context, req GenerateRequest) (<-chan StreamChunk, <-chan error) {
	return nil, nil
}
func (m *mockProvider) Capabilities() Capabilities {
	return Capabilities{SupportsTools: true}
}
func (m *mockProvider) ListModels(ctx context.Context) ([]string, error) {
	return []string{}, nil
}

func TestRegistry(t *testing.T) {
	Clear()

	p1 := &mockProvider{name: "p1"}
	p2 := &mockProvider{name: "p2"}

	Register(p1)
	Register(p2)

	// Test List
	list := List(context.Background())
	if len(list) != 2 {
		t.Errorf("expected 2 providers, got %d", len(list))
	}

	// Test Get
	got, err := Get("p1")
	if err != nil {
		t.Fatalf("failed to get p1: %v", err)
	}
	if got.Name() != "p1" {
		t.Errorf("expected p1, got %s", got.Name())
	}

	if got.Capabilities().SupportsTools != true {
		t.Errorf("expected p1 to support tools")
	}

	// Test Not Found
	_, err = Get("missing")
	if err == nil {
		t.Error("expected error for missing provider, got nil")
	}

	// Test Clear
	Clear()
	if len(List(context.Background())) != 0 {
		t.Error("expected empty registry after clear")
	}
}

type blockedCatalog struct {
	mockProvider
	started chan struct{}
	release chan struct{}
}

func (p *blockedCatalog) ListModels(ctx context.Context) ([]string, error) {
	p.started <- struct{}{}
	select {
	case <-p.release:
		return []string{"fresh-model"}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestCatalogSharesRefreshWithoutLockingRegistry(t *testing.T) {
	Clear()
	t.Cleanup(Clear)
	provider := &blockedCatalog{
		mockProvider: mockProvider{name: "blocked"},
		started:      make(chan struct{}, 2),
		release:      make(chan struct{}),
	}
	Register(provider)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	first := make(chan []ProviderInfo, 1)
	go func() { first <- List(ctx) }()
	select {
	case <-provider.started:
	case <-ctx.Done():
		t.Fatal("provider discovery never started")
	}
	second := make(chan []ProviderInfo, 1)
	go func() { second <- List(ctx) }()
	get := make(chan error, 1)
	go func() {
		_, err := Get("blocked")
		get <- err
	}()
	select {
	case err := <-get:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("provider discovery held the registry lock")
	}
	close(provider.release)
	for _, pending := range []chan []ProviderInfo{first, second} {
		select {
		case result := <-pending:
			if len(result) != 1 || len(result[0].Models) != 1 || result[0].Models[0] != "fresh-model" {
				t.Fatalf("catalog: %+v", result)
			}
			result[0].Models[0] = "mutated"
		case <-ctx.Done():
			t.Fatal("model catalog request did not finish")
		}
	}
	if len(provider.started) != 0 || CachedCatalog()[0].Models[0] != "fresh-model" {
		t.Fatal("unexpected second refresh or shared mutable result")
	}
}
