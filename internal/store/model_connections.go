package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	PrivacyStandard                = "standard"
	PrivacyEnterpriseZeroRetention = "enterprise_zero_retention"
	PrivacyLocalOnly               = "local_only"

	EntitlementUnverified  = "UNVERIFIED"
	EntitlementVerified    = "VERIFIED"
	EntitlementDenied      = "DENIED"
	EntitlementUnsupported = "UNSUPPORTED"
	EntitlementUnavailable = "UNAVAILABLE"

	AccountAPIKey        = "api_key"
	AccountEnterpriseSSO = "enterprise_sso"
	AccountLocal         = "local"
)

var (
	modelConnIDPattern  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	ErrUnsupportedModel = fmt.Errorf("%w: unsupported model account type", ErrInvalid)
)

type ModelCapabilities struct {
	Tools              bool `json:"tools,omitempty"`
	Vision             bool `json:"vision,omitempty"`
	Streaming          bool `json:"streaming,omitempty"`
	JSON               bool `json:"json,omitempty"`
	Local              bool `json:"local,omitempty"`
	ImageGeneration    bool `json:"imageGeneration,omitempty"`
	AudioTranscription bool `json:"audioTranscription,omitempty"`
	SpeechSynthesis    bool `json:"speechSynthesis,omitempty"`
}

func (c ModelCapabilities) Has(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "tools":
		return c.Tools
	case "vision":
		return c.Vision
	case "streaming":
		return c.Streaming
	case "json":
		return c.JSON
	case "local":
		return c.Local
	case "image_generation":
		return c.ImageGeneration
	case "audio_transcription":
		return c.AudioTranscription
	case "speech_synthesis":
		return c.SpeechSynthesis
	default:
		return false
	}
}

type ModelConnection struct {
	ID                 string            `json:"id"`
	Provider           string            `json:"provider"`
	AccountType        string            `json:"accountType"`
	Endpoint           string            `json:"endpoint,omitempty"`
	CredentialID       string            `json:"credentialId,omitempty"`
	Privacy            string            `json:"privacy"`
	Models             []string          `json:"models,omitempty"`
	Capabilities       ModelCapabilities `json:"capabilities"`
	MaxLatencyMs       int               `json:"maxLatencyMs,omitempty"`
	CostPer1kUSD       float64           `json:"costPer1kUsd,omitempty"`
	RateLimitRPS       float64           `json:"rateLimitRps,omitempty"`
	RateLimitBurst     int               `json:"rateLimitBurst,omitempty"`
	AllowedFallbacks   []string          `json:"allowedFallbacks,omitempty"`
	EntitlementStatus  string            `json:"entitlementStatus"`
	EntitlementMessage string            `json:"entitlementMessage,omitempty"`
	Enabled            bool              `json:"enabled"`
	CreatedAt          time.Time         `json:"createdAt"`
	UpdatedAt          time.Time         `json:"updatedAt"`
}

type ModelConnectionStore interface {
	PutModelConnection(context.Context, ModelConnection) (ModelConnection, error)
	GetModelConnection(ctx context.Context, id string) (ModelConnection, error)
	ListModelConnections(context.Context) ([]ModelConnection, error)
	DeleteModelConnection(ctx context.Context, id string) error
	UpdateModelEntitlement(ctx context.Context, id, status, message string, models []string) error
}

// PrivacyRank returns the strictness rank (higher = more private).
func PrivacyRank(privacy string) int {
	switch privacy {
	case PrivacyLocalOnly:
		return 3
	case PrivacyEnterpriseZeroRetention:
		return 2
	case PrivacyStandard:
		return 1
	default:
		return 0
	}
}

// IsLocalHost returns true for loopback, RFC1918 private IPs, and .local hostnames.
func IsLocalHost(host string) bool {
	h := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if h == "localhost" || strings.HasSuffix(h, ".local") {
		return true
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

func cloneModelConnection(c ModelConnection) ModelConnection {
	c.Models = append([]string(nil), c.Models...)
	c.AllowedFallbacks = append([]string(nil), c.AllowedFallbacks...)
	return c
}

// ValidateModelConnection enforces supported providers, account types, privacy tiers, and local endpoint rules.
func ValidateModelConnection(c *ModelConnection) error {
	if !modelConnIDPattern.MatchString(c.ID) {
		return fmt.Errorf("%w: invalid model connection id", ErrInvalid)
	}
	c.Provider = strings.ToLower(strings.TrimSpace(c.Provider))
	switch c.Provider {
	case "openai", "anthropic", "gemini", "groq", "local", "elevenlabs":
	default:
		return fmt.Errorf("%w: unsupported provider %q", ErrInvalid, c.Provider)
	}

	c.AccountType = strings.ToLower(strings.TrimSpace(c.AccountType))
	if c.AccountType == "" {
		if c.Provider == "local" {
			c.AccountType = AccountLocal
		} else {
			c.AccountType = AccountAPIKey
		}
	}
	switch c.AccountType {
	case AccountAPIKey, AccountEnterpriseSSO, AccountLocal:
	default:
		return fmt.Errorf("%w: %q is not supported for workspace model connections (use api_key, enterprise_sso, or local)", ErrUnsupportedModel, c.AccountType)
	}
	if c.Provider == "local" && c.AccountType != AccountLocal && c.AccountType != AccountAPIKey {
		return fmt.Errorf("%w: local provider requires accountType local or api_key", ErrUnsupportedModel)
	}
	if c.Provider != "local" && c.AccountType == AccountLocal {
		return fmt.Errorf("%w: accountType local is only valid for the local provider", ErrUnsupportedModel)
	}

	c.Privacy = strings.ToLower(strings.TrimSpace(c.Privacy))
	if c.Privacy == "" {
		if c.Provider == "local" {
			c.Privacy = PrivacyLocalOnly
		} else {
			c.Privacy = PrivacyStandard
		}
	}
	if PrivacyRank(c.Privacy) == 0 {
		return fmt.Errorf("%w: invalid privacy tier %q", ErrInvalid, c.Privacy)
	}
	if c.Provider == "local" {
		c.Capabilities.Local = true
		if c.Privacy != PrivacyLocalOnly {
			return fmt.Errorf("%w: local provider connections must use local_only privacy", ErrInvalid)
		}
	} else if c.Privacy == PrivacyLocalOnly && c.Endpoint == "" {
		return fmt.Errorf("%w: cloud provider %q cannot claim local_only privacy without a local endpoint", ErrInvalid, c.Provider)
	}

	if c.Provider == "elevenlabs" {
		if c.AccountType != AccountAPIKey {
			return fmt.Errorf("%w: elevenlabs requires accountType api_key", ErrUnsupportedModel)
		}
		if c.Privacy != PrivacyStandard {
			return fmt.Errorf("%w: elevenlabs connections must use standard privacy", ErrInvalid)
		}
		if c.CredentialID == "" {
			return fmt.Errorf("%w: elevenlabs requires a vault credentialId", ErrInvalid)
		}
		if c.Capabilities.Tools || c.Capabilities.Vision || c.Capabilities.Streaming || c.Capabilities.JSON ||
			c.Capabilities.Local || c.Capabilities.ImageGeneration || c.Capabilities.AudioTranscription {
			return fmt.Errorf("%w: elevenlabs connections support speechSynthesis only", ErrInvalid)
		}
		c.Capabilities.SpeechSynthesis = true
	}
	c.Endpoint = strings.TrimSpace(c.Endpoint)
	if c.Provider == "local" && c.Endpoint == "" {
		return fmt.Errorf("%w: local provider requires an endpoint URL", ErrInvalid)
	}
	if c.Endpoint != "" {
		u, err := url.Parse(c.Endpoint)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("%w: invalid model endpoint URL", ErrInvalid)
		}
		if u.User != nil {
			return fmt.Errorf("%w: endpoint must not embed credentials", ErrInvalid)
		}
		if c.Provider == "elevenlabs" {
			if u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
				return fmt.Errorf("%w: elevenlabs endpoint must not include query or fragment", ErrInvalid)
			}
			if u.Scheme != "https" && !strings.EqualFold(u.Hostname(), "localhost") && !net.ParseIP(u.Hostname()).IsLoopback() {
				return fmt.Errorf("%w: elevenlabs remote endpoint must use HTTPS", ErrInvalid)
			}
		} else if c.Privacy == PrivacyLocalOnly || c.Provider == "local" {
			if !IsLocalHost(u.Hostname()) {
				return fmt.Errorf("%w: local_only endpoint host %q is not loopback or private", ErrInvalid, u.Hostname())
			}
		} else if u.Scheme != "https" && !IsLocalHost(u.Hostname()) {
			return fmt.Errorf("%w: remote model endpoint must use HTTPS", ErrInvalid)
		}
	}

	if strings.ContainsAny(c.CredentialID, " \r\n\t") || strings.HasPrefix(c.CredentialID, "sk-") {
		return fmt.Errorf("%w: credentialId must reference a vault entry ID, not a raw secret", ErrInvalid)
	}
	if c.MaxLatencyMs < 0 || c.CostPer1kUSD < 0 || c.RateLimitRPS < 0 || c.RateLimitBurst < 0 {
		return fmt.Errorf("%w: latency, cost, and rate limit values must be non-negative", ErrInvalid)
	}
	if c.RateLimitRPS > 0 && c.RateLimitBurst < 1 {
		c.RateLimitBurst = 1
	}
	for _, fb := range c.AllowedFallbacks {
		if fb == c.ID || !modelConnIDPattern.MatchString(fb) {
			return fmt.Errorf("%w: invalid allowedFallback %q", ErrInvalid, fb)
		}
	}
	if c.EntitlementStatus == "" {
		c.EntitlementStatus = EntitlementUnverified
	}
	return nil
}

func validateFallbackPrivacy(c ModelConnection, existing map[string]ModelConnection) error {
	if c.Privacy != PrivacyLocalOnly {
		return nil
	}
	for _, fbID := range c.AllowedFallbacks {
		if fb, ok := existing[fbID]; ok && fb.Privacy != PrivacyLocalOnly {
			return fmt.Errorf("%w: local_only connection %q cannot fall back to %q (privacy %s)", ErrInvalid, c.ID, fbID, fb.Privacy)
		}
	}
	return nil
}

func (m *MemoryStore) PutModelConnection(ctx context.Context, c ModelConnection) (ModelConnection, error) {
	if err := ValidateModelConnection(&c); err != nil {
		return ModelConnection{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return ModelConnection{}, err
	}
	if err := validateFallbackPrivacy(c, m.modelConns); err != nil {
		return ModelConnection{}, err
	}
	now := time.Now().UTC()
	if prev, ok := m.modelConns[c.ID]; ok {
		c.CreatedAt = prev.CreatedAt
		if c.EntitlementStatus == EntitlementUnverified && prev.EntitlementStatus != "" && prev.Endpoint == c.Endpoint && prev.CredentialID == c.CredentialID && prev.AccountType == c.AccountType {
			c.EntitlementStatus = prev.EntitlementStatus
			c.EntitlementMessage = prev.EntitlementMessage
		}
	} else {
		c.CreatedAt = now
	}
	c.UpdatedAt = now
	m.modelConns[c.ID] = cloneModelConnection(c)
	return cloneModelConnection(c), nil
}

func (m *MemoryStore) GetModelConnection(ctx context.Context, id string) (ModelConnection, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return ModelConnection{}, err
	}
	c, ok := m.modelConns[id]
	if !ok {
		return ModelConnection{}, ErrNotFound
	}
	return cloneModelConnection(c), nil
}

func (m *MemoryStore) ListModelConnections(ctx context.Context) ([]ModelConnection, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]ModelConnection, 0, len(m.modelConns))
	for _, c := range m.modelConns {
		out = append(out, cloneModelConnection(c))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *MemoryStore) DeleteModelConnection(ctx context.Context, id string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := m.modelConns[id]; !ok {
		return ErrNotFound
	}
	delete(m.modelConns, id)
	return nil
}

func (m *MemoryStore) UpdateModelEntitlement(ctx context.Context, id, status, message string, models []string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	c, ok := m.modelConns[id]
	if !ok {
		return ErrNotFound
	}
	c.EntitlementStatus = status
	c.EntitlementMessage = message
	if len(models) > 0 {
		c.Models = append([]string(nil), models...)
	}
	c.UpdatedAt = time.Now().UTC()
	m.modelConns[id] = cloneModelConnection(c)
	return nil
}

func scanModelConnection(row pgx.Row) (ModelConnection, error) {
	var c ModelConnection
	var modelsRaw, capsRaw, fbRaw []byte
	if err := row.Scan(
		&c.ID, &c.Provider, &c.AccountType, &c.Endpoint, &c.CredentialID, &c.Privacy,
		&modelsRaw, &capsRaw, &c.MaxLatencyMs, &c.CostPer1kUSD, &c.RateLimitRPS, &c.RateLimitBurst,
		&fbRaw, &c.EntitlementStatus, &c.EntitlementMessage, &c.Enabled, &c.CreatedAt, &c.UpdatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ModelConnection{}, ErrNotFound
		}
		return ModelConnection{}, err
	}
	if len(modelsRaw) > 0 {
		_ = json.Unmarshal(modelsRaw, &c.Models)
	}
	if len(capsRaw) > 0 {
		_ = json.Unmarshal(capsRaw, &c.Capabilities)
	}
	if len(fbRaw) > 0 {
		_ = json.Unmarshal(fbRaw, &c.AllowedFallbacks)
	}
	return c, nil
}

const modelConnColumns = `id, provider, account_type, endpoint, credential_id, privacy, models, capabilities, max_latency_ms, cost_per_1k_usd, rate_limit_rps, rate_limit_burst, allowed_fallbacks, entitlement_status, entitlement_message, enabled, created_at, updated_at`

func (s *PostgresStore) PutModelConnection(ctx context.Context, c ModelConnection) (_ ModelConnection, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if err := ValidateModelConnection(&c); err != nil {
		return ModelConnection{}, err
	}
	modelsRaw, _ := json.Marshal(nonNilStrings(c.Models))
	capsRaw, _ := json.Marshal(c.Capabilities)
	fbRaw, _ := json.Marshal(nonNilStrings(c.AllowedFallbacks))
	now := time.Now().UTC()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var saved ModelConnection
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		if c.Privacy == PrivacyLocalOnly && len(c.AllowedFallbacks) > 0 {
			rows, err := tx.Query(ctx, `SELECT id, privacy FROM model_connections WHERE id = ANY($1)`, c.AllowedFallbacks)
			if err != nil {
				return err
			}
			for rows.Next() {
				var fbID, fbPrivacy string
				if err := rows.Scan(&fbID, &fbPrivacy); err != nil {
					rows.Close()
					return err
				}
				if fbPrivacy != PrivacyLocalOnly {
					rows.Close()
					return fmt.Errorf("%w: local_only connection %q cannot fall back to %q (privacy %s)", ErrInvalid, c.ID, fbID, fbPrivacy)
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		var err error
		saved, err = scanModelConnection(tx.QueryRow(ctx, `INSERT INTO model_connections
			(id, provider, account_type, endpoint, credential_id, privacy, models, capabilities, max_latency_ms, cost_per_1k_usd, rate_limit_rps, rate_limit_burst, allowed_fallbacks, entitlement_status, entitlement_message, enabled, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb,$8::jsonb,$9,$10,$11,$12,$13::jsonb,$14,$15,$16,$17,$17)
			ON CONFLICT (id) DO UPDATE SET
				provider=EXCLUDED.provider,
				account_type=EXCLUDED.account_type,
				endpoint=EXCLUDED.endpoint,
				credential_id=EXCLUDED.credential_id,
				privacy=EXCLUDED.privacy,
				models=EXCLUDED.models,
				capabilities=EXCLUDED.capabilities,
				max_latency_ms=EXCLUDED.max_latency_ms,
				cost_per_1k_usd=EXCLUDED.cost_per_1k_usd,
				rate_limit_rps=EXCLUDED.rate_limit_rps,
				rate_limit_burst=EXCLUDED.rate_limit_burst,
				allowed_fallbacks=EXCLUDED.allowed_fallbacks,
				entitlement_status=CASE
					WHEN model_connections.endpoint=EXCLUDED.endpoint AND model_connections.credential_id=EXCLUDED.credential_id AND model_connections.account_type=EXCLUDED.account_type
					THEN model_connections.entitlement_status ELSE EXCLUDED.entitlement_status END,
				entitlement_message=CASE
					WHEN model_connections.endpoint=EXCLUDED.endpoint AND model_connections.credential_id=EXCLUDED.credential_id AND model_connections.account_type=EXCLUDED.account_type
					THEN model_connections.entitlement_message ELSE EXCLUDED.entitlement_message END,
				enabled=EXCLUDED.enabled,
				updated_at=EXCLUDED.updated_at
			RETURNING `+modelConnColumns,
			c.ID, c.Provider, c.AccountType, c.Endpoint, c.CredentialID, c.Privacy,
			modelsRaw, capsRaw, c.MaxLatencyMs, c.CostPer1kUSD, c.RateLimitRPS, c.RateLimitBurst,
			fbRaw, c.EntitlementStatus, c.EntitlementMessage, c.Enabled, now))
		return err
	})
	return saved, err
}

func (s *PostgresStore) GetModelConnection(ctx context.Context, id string) (_ ModelConnection, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanModelConnection(s.pool.QueryRow(ctx, "SELECT "+modelConnColumns+" FROM model_connections WHERE id=$1", id))
}

func (s *PostgresStore) ListModelConnections(ctx context.Context) (_ []ModelConnection, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, "SELECT "+modelConnColumns+" FROM model_connections ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ModelConnection{}
	for rows.Next() {
		c, err := scanModelConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *PostgresStore) DeleteModelConnection(ctx context.Context, id string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "DELETE FROM model_connections WHERE id=$1", id)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

func (s *PostgresStore) UpdateModelEntitlement(ctx context.Context, id, status, message string, models []string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		var tagRows int64
		if len(models) > 0 {
			raw, _ := json.Marshal(models)
			tag, err := tx.Exec(ctx, `UPDATE model_connections SET entitlement_status=$2, entitlement_message=$3, models=$4::jsonb, updated_at=$5 WHERE id=$1`,
				id, status, message, raw, time.Now().UTC())
			if err != nil {
				return err
			}
			tagRows = tag.RowsAffected()
		} else {
			tag, err := tx.Exec(ctx, `UPDATE model_connections SET entitlement_status=$2, entitlement_message=$3, updated_at=$4 WHERE id=$1`,
				id, status, message, time.Now().UTC())
			if err != nil {
				return err
			}
			tagRows = tag.RowsAffected()
		}
		if tagRows == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

