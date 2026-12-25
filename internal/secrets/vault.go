package secrets

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/anthropic"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/elevenlabs"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/gemini"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/groq"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers/openai"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

var ErrDenied = errors.New("credential unavailable for this operation")

type Scope struct {
	AgentID        string `json:"agentId"`
	Provider       string `json:"provider"`
	Action         string `json:"action"`
	Destination    string `json:"destination,omitempty"`
	ActionRevision string `json:"actionRevision,omitempty"`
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

type OAuthTokenBundle struct {
	AccessToken      string            `json:"accessToken"`
	RefreshToken     string            `json:"refreshToken,omitempty"`
	TokenType        string            `json:"tokenType,omitempty"`
	ExpiresAt        time.Time         `json:"expiresAt,omitempty"`
	Scopes           []string          `json:"scopes,omitempty"`
	MailDestinations map[string]string `json:"mailDestinations,omitempty"`
}

type connectorGrantEnvelope struct {
	Scope  Scope            `json:"scope"`
	Bundle OAuthTokenBundle `json:"bundle"`
}

func (v *Vault) Put(ctx context.Context, id string, scope Scope, secret string, expiry time.Time) error {
	record, err := v.sealGrant(id, scope, secret, expiry)
	if err != nil {
		return err
	}
	return v.db.PutCredential(ctx, record)
}

// EnrollToolSecret stores an owner-reviewed tool grant only for the current action revision.
func (v *Vault) EnrollToolSecret(ctx context.Context, id string, scope Scope, secret string, expiry time.Time) error {
	if scope.Action != "tool.invoke" || scope.ActionRevision == "" || scope.Destination == "" {
		return ErrDenied
	}
	action, err := v.db.GetToolAction(ctx, scope.Provider)
	if err != nil {
		return err
	}
	target, err := url.Parse(action.BaseURL)
	if err != nil || action.CredentialID != id || action.ActionRevision != scope.ActionRevision ||
		store.HTTPOrigin(target) != scope.Destination {
		return store.ErrConflict
	}
	record, err := v.sealGrant(id, scope, secret, expiry)
	if err != nil {
		return err
	}
	return v.db.EnrollToolCredential(ctx, action.Name, scope.ActionRevision, record)
}

func (v *Vault) sealGrant(id string, scope Scope, secret string, expiry time.Time) (store.CredentialRecord, error) {
	if scope.AgentID == "" || id == "" || len(secret) > 8192 || secret == "" || strings.ContainsAny(secret, " \r\n\t") || !expiry.After(time.Now()) {
		return store.CredentialRecord{}, ErrDenied
	}
	switch scope.Action {
	case "generate":
		if scope.Provider != "local" {
			if _, err := Adapter(scope.Provider, secret); err != nil {
				return store.CredentialRecord{}, err
			}
		}
	case "tool.invoke", "connector.client":
		if scope.Provider == "" || len(scope.Provider) > 128 || strings.ContainsAny(scope.Provider, " \r\n\t") {
			return store.CredentialRecord{}, ErrDenied
		}
	default:
		return store.CredentialRecord{}, ErrDenied
	}
	data, err := json.Marshal(grant{scope, secret, expiry})
	if err != nil {
		return store.CredentialRecord{}, ErrDenied
	}
	encrypted := v.aead.Seal(nil, nil, data, v.binding(id))
	return store.CredentialRecord{ID: id, Ciphertext: encrypted}, nil
}

// PutConnectorGrant seals an OAuth token bundle bound to workspace, owner scope, and provider.
func (v *Vault) PutConnectorGrant(ctx context.Context, id, ownerMemberID, provider string, bundle OAuthTokenBundle) error {
	record, err := v.SealConnectorGrant(id, ownerMemberID, provider, bundle)
	if err != nil {
		return err
	}
	return v.db.PutCredential(ctx, record)
}

// SealConnectorGrant prepares a credential for atomic storage with its connector.
func (v *Vault) SealConnectorGrant(id, ownerMemberID, provider string, bundle OAuthTokenBundle) (store.CredentialRecord, error) {
	if id == "" || provider == "" || bundle.AccessToken == "" {
		return store.CredentialRecord{}, ErrDenied
	}
	ownerScope := ownerMemberID
	if ownerScope == "" {
		ownerScope = "team"
	}
	env := connectorGrantEnvelope{
		Scope:  Scope{AgentID: ownerScope, Provider: provider, Action: "connector.oauth"},
		Bundle: bundle,
	}
	data, err := json.Marshal(env)
	if err != nil {
		return store.CredentialRecord{}, ErrDenied
	}
	encrypted := v.aead.Seal(nil, nil, data, v.binding(id))
	return store.CredentialRecord{ID: id, Ciphertext: encrypted}, nil
}

// ResolveConnectorGrant decrypts an OAuth token bundle strictly bound to workspace, owner scope, and provider.
func (v *Vault) ResolveConnectorGrant(ctx context.Context, id, ownerMemberID, provider string) (OAuthTokenBundle, error) {
	if id == "" || provider == "" {
		return OAuthTokenBundle{}, ErrDenied
	}
	row, err := v.db.Credential(ctx, id)
	if err != nil {
		return OAuthTokenBundle{}, ErrDenied
	}
	data, err := v.aead.Open(nil, nil, row.Ciphertext, v.binding(id))
	if err != nil {
		return OAuthTokenBundle{}, ErrDenied
	}
	ownerScope := ownerMemberID
	if ownerScope == "" {
		ownerScope = "team"
	}
	want := Scope{AgentID: ownerScope, Provider: provider, Action: "connector.oauth"}
	var env connectorGrantEnvelope
	if json.Unmarshal(data, &env) != nil || env.Scope != want || env.Bundle.AccessToken == "" ||
		!store.AppConnectorTokenAllowed(ctx, id, env.Bundle.Scopes) {
		return OAuthTokenBundle{}, ErrDenied
	}
	return env.Bundle, nil
}

// ResolveConnectorClientSecret decrypts an OAuth client secret scoped to action "connector.client".
func (v *Vault) ResolveConnectorClientSecret(ctx context.Context, id, connectorID, provider string) (string, error) {
	return v.resolve(ctx, id, Scope{AgentID: "connector:" + connectorID, Provider: provider, Action: "connector.client"})
}

// ResolveBoundToolSecret requires the destination and exact registered action revision.
func (v *Vault) ResolveBoundToolSecret(ctx context.Context, id, agentID, toolName, destination, revision string) (string, error) {
	if destination == "" || revision == "" {
		return "", ErrDenied
	}
	return v.resolve(ctx, id, Scope{
		AgentID: agentID, Provider: toolName, Action: "tool.invoke", Destination: destination, ActionRevision: revision,
	})
}

// ResolveModelSecret resolves a model credential strictly scoped to (workspace, agentID, provider, "generate").
func (v *Vault) ResolveModelSecret(ctx context.Context, id, agentID, provider string) (string, error) {
	return v.resolve(ctx, id, Scope{AgentID: agentID, Provider: provider, Action: "generate"})
}

// WrapRedacted wraps a provider so its resolved secret is stripped from transport and response errors.
func WrapRedacted(p providers.Provider, secret string) providers.Provider {
	if secret == "" || p == nil {
		return p
	}
	wrapped := &scopedProvider{Provider: p, secret: secret}
	imgGen, hasImg := p.(providers.ImageGenerator)
	hasImg = hasImg && p.Capabilities().SupportsImageGeneration
	transcriber, hasSTT := p.(providers.AudioTranscriber)
	hasSTT = hasSTT && p.Capabilities().SupportsAudioTranscription
	synthesizer, hasTTS := p.(providers.SpeechSynthesizer)
	hasTTS = hasTTS && p.Capabilities().SupportsSpeechSynthesis
	if hasImg || hasSTT || hasTTS {
		mp := &scopedMediaProvider{scopedProvider: wrapped}
		if hasImg {
			mp.generator = imgGen
		}
		if hasSTT {
			mp.transcriber = transcriber
		}
		if hasTTS {
			mp.synthesizer = synthesizer
		}
		return mp
	}
	return wrapped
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
	secret, err := v.resolve(ctx, id, Scope{AgentID: agentID, Provider: provider, Action: "generate"})
	if err != nil {
		return nil, err
	}
	p, err := Adapter(provider, secret)
	if err != nil {
		return nil, err
	}
	return WrapRedacted(p, secret), nil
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
	case elevenlabs.Name:
		return elevenlabs.NewProvider(key, "")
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
		var inner = errors.New(msg)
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
		if result != nil {
			result = &providers.GenerateResponse{Usage: result.Usage}
		}
		return result, &redactedError{err, p.secret}
	}
	data, err := json.Marshal(result)
	if err != nil || strings.Contains(string(data), p.secret) {
		return nil, &providers.GenerationFailure{Kind: providers.FailureResponse, Err: errors.New("provider returned sensitive or invalid data")}
	}
	return result, nil
}

type scopedMediaProvider struct {
	*scopedProvider
	generator   providers.ImageGenerator
	transcriber providers.AudioTranscriber
	synthesizer providers.SpeechSynthesizer
}

func (p *scopedMediaProvider) GenerateImage(ctx context.Context, req providers.ImageGenerateRequest) (*providers.ImageGenerateResponse, error) {
	if p.generator == nil {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.New("provider does not support image generation")}
	}
	result, err := p.generator.GenerateImage(ctx, req)
	if err != nil {
		var usageOnly *providers.ImageGenerateResponse
		if result != nil && (result.Usage.TotalTokens > 0 || result.Usage.PromptTokens > 0 || result.Usage.CompletionTokens > 0) {
			usageOnly = &providers.ImageGenerateResponse{Usage: result.Usage}
		}
		return usageOnly, &redactedError{err, p.secret}
	}
	if result != nil && (bytes.Contains(result.Data, []byte(p.secret)) || strings.Contains(result.Model, p.secret) || strings.Contains(result.MIMEType, p.secret)) {
		return nil, &providers.GenerationFailure{Kind: providers.FailureResponse, Err: errors.New("provider returned sensitive image data")}
	}
	return result, nil
}

func (p *scopedMediaProvider) TranscribeAudio(ctx context.Context, req providers.AudioTranscribeRequest) (*providers.AudioTranscribeResponse, error) {
	if p.transcriber == nil {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.New("provider does not support audio transcription")}
	}
	result, err := p.transcriber.TranscribeAudio(ctx, req)
	if err != nil {
		var usageOnly *providers.AudioTranscribeResponse
		if result != nil && (result.Usage.TotalTokens > 0 || result.Usage.PromptTokens > 0 || result.Usage.CompletionTokens > 0) {
			usageOnly = &providers.AudioTranscribeResponse{Usage: result.Usage}
		}
		return usageOnly, &redactedError{err, p.secret}
	}
	data, mErr := json.Marshal(result)
	if mErr != nil || strings.Contains(string(data), p.secret) {
		return nil, &providers.GenerationFailure{Kind: providers.FailureResponse, Err: errors.New("provider returned sensitive or invalid transcription data")}
	}
	return result, nil
}

func (p *scopedMediaProvider) SynthesizeSpeech(ctx context.Context, req providers.SpeechSynthesizeRequest) (*providers.SpeechSynthesizeResponse, error) {
	if p.synthesizer == nil {
		return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.New("provider does not support speech synthesis")}
	}
	result, err := p.synthesizer.SynthesizeSpeech(ctx, req)
	if err != nil {
		var usageOnly *providers.SpeechSynthesizeResponse
		if result != nil && (result.Usage.TotalTokens > 0 || result.Usage.PromptTokens > 0 || result.Usage.CompletionTokens > 0) {
			usageOnly = &providers.SpeechSynthesizeResponse{Usage: result.Usage}
		}
		return usageOnly, &redactedError{err, p.secret}
	}
	if result != nil && (bytes.Contains(result.Data, []byte(p.secret)) || strings.Contains(result.Model, p.secret) || strings.Contains(result.MIMEType, p.secret)) {
		return nil, &providers.GenerationFailure{Kind: providers.FailureResponse, Err: errors.New("provider returned sensitive audio data")}
	}
	return result, nil
}
