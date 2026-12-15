package providers

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"
)

const (
	catalogTimeout = 3 * time.Second
	catalogTTL     = time.Minute
	catalogRetry   = 5 * time.Second
)

type catalogEntry struct {
	provider Provider
	mu       sync.Mutex
	models   []string
	failed   bool
	refresh  chan struct{}
	expires  time.Time
}

var (
	registry = make(map[string]*catalogEntry)
	mu       sync.RWMutex
)

// Register adds a provider to the global registry and resets its model catalog.
func Register(provider Provider) {
	name := provider.Name()
	mu.Lock()
	defer mu.Unlock()
	registry[name] = &catalogEntry{provider: provider}
}

func Get(name string) (Provider, error) {
	mu.RLock()
	defer mu.RUnlock()
	p, ok := registry[name]
	if !ok {
		return nil, fmt.Errorf("provider not found: %s", name)
	}
	return p.provider, nil
}

type ProviderInfo struct {
	Name         string   `json:"name"`
	Models       []string `json:"models"`
	CatalogError string   `json:"catalogError,omitempty"`
}

type namedCatalog struct {
	name  string
	entry *catalogEntry
}

func catalogSnapshot() []namedCatalog {
	mu.RLock()
	entries := make([]namedCatalog, 0, len(registry))
	for name, entry := range registry {
		entries = append(entries, namedCatalog{name, entry})
	}
	mu.RUnlock()
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	return entries
}

// List refreshes expired catalogs concurrently. Requests share one refresh per provider.
func List(ctx context.Context) []ProviderInfo {
	entries := catalogSnapshot()
	pending := make([]<-chan struct{}, len(entries))
	if ctx.Err() == nil {
		for i, named := range entries {
			pending[i] = named.entry.refreshIfExpired()
		}
	}
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	result := make([]ProviderInfo, 0, len(entries))
	for i, named := range entries {
		if done := pending[i]; done != nil {
			select {
			case <-done:
			case <-ctx.Done():
			}
		}
		info := named.info()
		if info.CatalogError == "" && pending[i] != nil {
			select {
			case <-pending[i]:
			default:
				info.CatalogError = "model discovery timed out"
			}
		}
		result = append(result, info)
	}
	return result
}

// CachedCatalog returns the last known models without starting provider requests.
func CachedCatalog() []ProviderInfo {
	entries := catalogSnapshot()
	result := make([]ProviderInfo, 0, len(entries))
	for _, named := range entries {
		result = append(result, named.info())
	}
	return result
}

func (n namedCatalog) info() ProviderInfo {
	n.entry.mu.Lock()
	defer n.entry.mu.Unlock()
	info := ProviderInfo{Name: n.name, Models: append([]string{}, n.entry.models...)}
	if n.entry.failed {
		info.CatalogError = "model discovery failed"
	}
	return info
}

func (p *catalogEntry) refreshIfExpired() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refresh != nil || time.Now().Before(p.expires) {
		return p.refresh
	}
	done := make(chan struct{})
	p.refresh = done
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), catalogTimeout)
		defer cancel()
		models, err := p.provider.ListModels(ctx)
		p.mu.Lock()
		defer p.mu.Unlock()
		p.failed = err != nil
		if err == nil {
			p.models = slices.Clone(models)
			p.expires = time.Now().Add(catalogTTL)
		} else {
			p.expires = time.Now().Add(catalogRetry)
		}
		p.refresh = nil
		close(done)
	}()
	return done
}

func Clear() {
	mu.Lock()
	defer mu.Unlock()
	registry = make(map[string]*catalogEntry)
}
