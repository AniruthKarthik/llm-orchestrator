package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/anthropic"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/gemini"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/groq"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/openai"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

var ErrDenied = errors.New("credential unavailable for this operation")

type Scope struct {
	AgentID  string `json:"agentId"`
	Provider string `json:"provider"`
	Action   string `json:"action"`
}

type grant struct {
	Scope     Scope
	Secret    string
	ExpiresAt time.Time
}

type Vault struct {
	db   store.Store
	aead cipher.AEAD
}

func NewVault(db store.Store, encoded string) (*Vault, error) {
	key, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(key) != 32 {
		return nil, errors.New("VAULT_KEY must encode 32 bytes in base64")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Vault{db: db, aead: aead}, nil
}

func (v *Vault) binding(id string) []byte {
	return []byte(v.db.WorkspaceID() + "\x00" + id)
}

func (v *Vault) Put(ctx context.Context, id string, scope Scope, secret string, expiry time.Time) error {
	if scope.AgentID == "" || scope.Action != "generate" || id == "" || len(secret) > 8192 || secret == "" || strings.ContainsAny(secret, " \r\n\t") || !expiry.After(time.Now()) {
		return ErrDenied
	}
	if _, err := Adapter(scope.Provider, secret); err != nil {
		return err
	}
	data, err := json.Marshal(grant{scope, secret, expiry})
	if err != nil {
		return ErrDenied
	}
	encrypted := v.aead.Seal(nil, nil, data, v.binding(id))
	return v.db.PutCredential(ctx, store.CredentialRecord{ID: id, Ciphertext: encrypted})
}

func (v *Vault) resolve(ctx context.Context, id string, scope Scope) (string, error) {
	row, err := v.db.Credential(ctx, id)
	if err != nil {
		return "", ErrDenied
	}
	data, err := v.aead.Open(nil, nil, row.Ciphertext, v.binding(id))
	if err != nil {
		return "", ErrDenied
	}
	var g grant
	if json.Unmarshal(data, &g) != nil || g.Scope != scope || !time.Now().Before(g.ExpiresAt) {
		return "", ErrDenied
	}
	return g.Secret, nil
}

// Provider resolves a grant at each attempt. Only the adapter receives the key.
func (v *Vault) Provider(ctx context.Context, id, agentID, provider string) (providers.Provider, error) {
	secret, err := v.resolve(ctx, id, Scope{agentID, provider, "generate"})
	if err != nil {
		return nil, err
	}
	p, err := Adapter(provider, secret)
	if err != nil {
		return nil, err
	}
	return &scopedProvider{Provider: p, secret: secret}, nil
}

func Adapter(provider, key string) (providers.Provider, error) {
	switch provider {
	case "groq":
		return groq.NewGroqProvider(key), nil
	case "openai":
		return openai.NewOpenAIProvider(key), nil
	case "anthropic":
		return anthropic.NewAnthropicProvider(key), nil
	case "gemini":
		return gemini.NewGeminiProvider(key), nil
	default:
		return nil, ErrDenied
	}
}

// Keep the resolved credential out of responses and transport errors.
type scopedProvider struct {
	providers.Provider
	secret string
}
type redactedError struct {
	err    error
	secret string
}

func (e *redactedError) Error() string {
	return strings.ReplaceAll(e.err.Error(), e.secret, "[REDACTED]")
}
func (e *redactedError) Unwrap() error {
	var resp *providers.ResponseError
	if errors.As(e.err, &resp) {
		return resp
	}
	var gf *providers.GenerationFailure
	if errors.As(e.err, &gf) {
		msg := strings.ReplaceAll(gf.Error(), e.secret, "[REDACTED]")
		var inner error = errors.New(msg)
		if errors.Is(e.err, context.Canceled) {
			inner = context.Canceled
		} else if errors.Is(e.err, context.DeadlineExceeded) {
			inner = context.DeadlineExceeded
		}
		return &providers.GenerationFailure{Kind: gf.Kind, Err: inner}
	}
	if errors.Is(e.err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(e.err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return nil
}
func (p *scopedProvider) Generate(ctx context.Context, req providers.GenerateRequest) (*providers.GenerateResponse, error) {
	result, err := p.Provider.Generate(ctx, req)
	if err != nil {
		return nil, &redactedError{err, p.secret}
	}
	data, err := json.Marshal(result)
	if err != nil || strings.Contains(string(data), p.secret) {
		return nil, &providers.GenerationFailure{Kind: providers.FailureResponse, Err: errors.New("provider returned sensitive or invalid data")}
	}
	return result, nil
}
