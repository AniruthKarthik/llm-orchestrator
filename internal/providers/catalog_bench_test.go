package providers

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

type measuredCatalog struct {
	mockProvider
	calls *atomic.Int64
}

func (p *measuredCatalog) ListModels(ctx context.Context) ([]string, error) {
	p.calls.Add(1)
	timer := time.NewTimer(2 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return []string{"local-model"}, nil
	}
}

func BenchmarkCatalogPolling(b *testing.B) {
	for _, scenario := range []struct {
		name     string
		uncached bool
	}{
		{"repeated", false},
		{"cold", true},
	} {
		b.Run(scenario.name, func(b *testing.B) {
			Clear()
			b.Cleanup(Clear)
			var calls atomic.Int64
			providers := make([]*measuredCatalog, 4)
			for i := range providers {
				providers[i] = &measuredCatalog{mockProvider: mockProvider{name: fmt.Sprintf("fake-%d", i)}, calls: &calls}
				Register(providers[i])
			}
			ctx := context.Background()
			List(ctx)
			calls.Store(0)

			b.ReportAllocs()
			for b.Loop() {
				if scenario.uncached {
					b.StopTimer()
					for _, provider := range providers {
						Register(provider)
					}
					b.StartTimer()
				}
				if entries := List(ctx); len(entries) != len(providers) {
					b.Fatalf("catalog returned %d providers", len(entries))
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "discoveries/op")
		})
	}
}
