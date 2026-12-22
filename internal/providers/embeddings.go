package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var (
	// ErrEmbeddingPrivacyViolation signals an attempted non-local embedding call under local_only.
	ErrEmbeddingPrivacyViolation = errors.New("embedding privacy policy blocks non-local provider")

	embedBearerPattern = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]+`)
	embedSecretPattern = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{12,}|gsk_[A-Za-z0-9_-]{12,}|AIza[A-Za-z0-9_-]{20,}|xox[baprs]-[A-Za-z0-9-]{12,}|ghp_[A-Za-z0-9]{20,})\b`)
	embedEmailPattern  = regexp.MustCompile(`(?i)\b[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}\b`)
	embedSSNPattern    = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	embedCardPattern   = regexp.MustCompile(`\b(?:\d[ -]*?){13,16}\b`)
)

func redactEmbedSecrets(input string) string {
	out := embedBearerPattern.ReplaceAllString(input, "Bearer [REDACTED]")
	return embedSecretPattern.ReplaceAllString(out, "[REDACTED]")
}

// EmbeddingProvider produces dense vector embeddings for hybrid RAG retrieval.
type EmbeddingProvider interface {
	Name() string
	IsLocal() bool
	Model() string
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// RedactEmbeddingText masks secrets and common PII before chunks leave the host.
func RedactEmbeddingText(input string) string {
	out := redactEmbedSecrets(input)
	out = embedEmailPattern.ReplaceAllString(out, "[REDACTED_EMAIL]")
	out = embedSSNPattern.ReplaceAllString(out, "[REDACTED_SSN]")
	out = embedCardPattern.ReplaceAllString(out, "[REDACTED_CARD]")
	return out
}

// CheckEmbeddingPrivacy enforces local_only ceilings for embedding providers.
func CheckEmbeddingPrivacy(p EmbeddingProvider, requiredPrivacy string) error {
	if p == nil {
		return nil
	}
	if requiredPrivacy == "local_only" && !p.IsLocal() {
		return fmt.Errorf("%w: embedding provider %q is not local", ErrEmbeddingPrivacyViolation, p.Name())
	}
	return nil
}

// HTTPEmbeddingConfig configures an OpenAI-compatible /embeddings provider (Ollama, OpenAI, vLLM, etc.).
type HTTPEmbeddingConfig struct {
	Name      string
	BaseURL   string
	APIKey    string
	Model     string
	LocalOnly bool
	Timeout   time.Duration
}

// HTTPEmbeddingProvider calls an OpenAI-compatible POST /embeddings endpoint.
type HTTPEmbeddingProvider struct {
	name    string
	url     string
	apiKey  string
	model   string
	isLocal bool
	client  *http.Client
}

func isLocalEmbeddingHost(host string) bool {
	h := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || strings.HasSuffix(h, ".local")
}

// NewHTTPEmbeddingProvider validates the embedding endpoint and constructs a hardened client.
func NewHTTPEmbeddingProvider(cfg HTTPEmbeddingConfig) (*HTTPEmbeddingProvider, error) {
	u, err := url.Parse(strings.TrimSpace(cfg.BaseURL))
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("invalid embedding base URL")
	}
	isLocal := isLocalEmbeddingHost(u.Hostname())
	if cfg.LocalOnly && !isLocal {
		return nil, fmt.Errorf("%w: local_only embedding host %q is not local", ErrEmbeddingPrivacyViolation, u.Hostname())
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLocal) {
		return nil, errors.New("non-local embedding endpoints must use HTTPS")
	}
	endpoint := strings.TrimRight(u.String(), "/")
	if !strings.HasSuffix(endpoint, "/embeddings") {
		endpoint += "/embeddings"
	}
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		if isLocal {
			name = "local-embeddings"
		} else {
			name = "http-embeddings"
		}
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &HTTPEmbeddingProvider{
		name:    name,
		url:     endpoint,
		apiKey:  strings.TrimSpace(cfg.APIKey),
		model:   strings.TrimSpace(cfg.Model),
		isLocal: isLocal,
		client:  &http.Client{Timeout: timeout},
	}, nil
}

func (p *HTTPEmbeddingProvider) Name() string  { return p.name }
func (p *HTTPEmbeddingProvider) IsLocal() bool { return p.isLocal }
func (p *HTTPEmbeddingProvider) Model() string { return p.model }

func (p *HTTPEmbeddingProvider) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	sanitized := make([]string, len(texts))
	for i, t := range texts {
		if p.isLocal {
			sanitized[i] = t
		} else {
			sanitized[i] = RedactEmbeddingText(t)
		}
	}
	body, err := json.Marshal(map[string]any{
		"model": p.model,
		"input": sanitized,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embedding request failed: %s", redactEmbedSecrets(err.Error()))
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read embedding response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("embedding HTTP %d: %s", resp.StatusCode, redactEmbedSecrets(strings.TrimSpace(string(raw))))
	}
	var envelope struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
			Index     int       `json:"index"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("invalid embedding response JSON: %w", err)
	}
	if len(envelope.Data) != len(texts) {
		return nil, fmt.Errorf("embedding count mismatch: got %d want %d", len(envelope.Data), len(texts))
	}
	out := make([][]float32, len(texts))
	for i, item := range envelope.Data {
		idx := item.Index
		if idx < 0 || idx >= len(texts) {
			idx = i
		}
		out[idx] = item.Embedding
	}
	return out, nil
}
