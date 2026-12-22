package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/jackc/pgx/v5"
)

const (
	DefaultToolMaxResponseBytes = 64 << 10 // 64 KiB
	MaxToolResponseBytes        = 1 << 20  // 1 MiB
	DefaultToolTimeoutMs        = 15_000
	MaxToolTimeoutMs            = 60_000
)

var ErrManagedTool = errors.New("workspace owner must manage credentialed tools")

var (
	toolNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
	headerPattern   = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
)

type ToolAction struct {
	Name             string           `json:"name"`
	Description      string           `json:"description,omitempty"`
	Method           string           `json:"method"`
	BaseURL          string           `json:"baseUrl"`
	PathTemplate     string           `json:"pathTemplate,omitempty"`
	AllowedHosts     []string         `json:"allowedHosts,omitempty"`
	InputSchema      core.FieldSchema `json:"inputSchema,omitempty"`
	OutputSchema     core.FieldSchema `json:"outputSchema,omitempty"`
	CredentialID     string           `json:"credentialId,omitempty"`
	AuthHeader       string           `json:"authHeader,omitempty"`
	AuthScheme       string           `json:"authScheme,omitempty"` // "Bearer" or "raw"
	SideEffect       bool             `json:"sideEffect,omitempty"`
	Category         string           `json:"category,omitempty"` // message, file, record, publish, spend
	AllowedAgents    []string         `json:"allowedAgents,omitempty"`
	MaxResponseBytes int              `json:"maxResponseBytes,omitempty"`
	TimeoutMs        int              `json:"timeoutMs,omitempty"`
	CreatedBy        string           `json:"createdBy,omitempty"`
	CreatedAt        time.Time        `json:"createdAt"`
	UpdatedAt        time.Time        `json:"updatedAt"`
	ActionRevision   string           `json:"actionRevision"`
}

type ToolStore interface {
	PutToolAction(context.Context, ToolAction) (ToolAction, error)
	EnrollToolCredential(ctx context.Context, name, revision string, credential CredentialRecord) error
	PutPublicToolAction(context.Context, ToolAction) (ToolAction, error)
	DeletePublicToolAction(context.Context, string) error
	GetToolAction(ctx context.Context, name string) (ToolAction, error)
	ListToolActions(context.Context) ([]ToolAction, error)
	DeleteToolAction(ctx context.Context, name string) error
}

func isLoopbackHost(host string) bool {
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func normalizeToolAction(t ToolAction) (ToolAction, error) {
	if !toolNamePattern.MatchString(t.Name) {
		return ToolAction{}, fmt.Errorf("%w: invalid tool name %q", ErrInvalid, t.Name)
	}
	t.Method = strings.ToUpper(strings.TrimSpace(t.Method))
	switch t.Method {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
	default:
		return ToolAction{}, fmt.Errorf("%w: unsupported HTTP method %q", ErrInvalid, t.Method)
	}
	u, err := url.Parse(strings.TrimSpace(t.BaseURL))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ToolAction{}, fmt.Errorf("%w: invalid baseUrl", ErrInvalid)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return ToolAction{}, fmt.Errorf("%w: non-loopback tool URLs must use HTTPS", ErrInvalid)
		}
	default:
		return ToolAction{}, fmt.Errorf("%w: tool baseUrl must use HTTPS", ErrInvalid)
	}
	t.BaseURL = strings.TrimRight(u.String(), "/")
	if strings.ContainsAny(t.PathTemplate, "\r\n\x00?#") || len(t.PathTemplate) > 256 {
		return ToolAction{}, fmt.Errorf("%w: invalid pathTemplate", ErrInvalid)
	}
	if len(t.Description) > 1024 || strings.IndexFunc(t.Description, unicode.IsControl) >= 0 {
		return ToolAction{}, fmt.Errorf("%w: invalid tool description", ErrInvalid)
	}
	if len(t.AllowedHosts) == 0 {
		t.AllowedHosts = []string{strings.ToLower(u.Host)}
	} else {
		hosts := make([]string, len(t.AllowedHosts))
		for i, h := range t.AllowedHosts {
			h = strings.ToLower(strings.TrimSpace(h))
			if h == "" || strings.ContainsAny(h, "/?#\\ \r\n\t") {
				return ToolAction{}, fmt.Errorf("%w: invalid allowed host %q", ErrInvalid, h)
			}
			hosts[i] = h
		}
		t.AllowedHosts = hosts
	}
	if err := t.InputSchema.Validate(); err != nil {
		return ToolAction{}, fmt.Errorf("%w: inputSchema: %v", ErrInvalid, err)
	}
	if err := t.OutputSchema.Validate(); err != nil {
		return ToolAction{}, fmt.Errorf("%w: outputSchema: %v", ErrInvalid, err)
	}
	if t.CredentialID != "" && !toolNamePattern.MatchString(t.CredentialID) {
		return ToolAction{}, fmt.Errorf("%w: credentialId must be a credential reference ID", ErrInvalid)
	}
	if t.AuthHeader == "" {
		t.AuthHeader = "Authorization"
	}
	if !headerPattern.MatchString(t.AuthHeader) {
		return ToolAction{}, fmt.Errorf("%w: invalid authHeader", ErrInvalid)
	}
	if t.AuthScheme == "" {
		t.AuthScheme = "Bearer"
	}
	if t.AuthScheme != "Bearer" && t.AuthScheme != "raw" {
		return ToolAction{}, fmt.Errorf("%w: authScheme must be Bearer or raw", ErrInvalid)
	}
	if t.SideEffect {
		if !validateActionCategory(t.Category) {
			return ToolAction{}, fmt.Errorf("%w: side-effect tool requires category (message, file, record, publish or spend)", ErrInvalid)
		}
	} else if t.Category != "" && !validateActionCategory(t.Category) {
		return ToolAction{}, fmt.Errorf("%w: invalid category %q", ErrInvalid, t.Category)
	}
	if t.AllowedAgents == nil {
		t.AllowedAgents = []string{}
	}
	for _, ag := range t.AllowedAgents {
		if ag != "*" && !toolNamePattern.MatchString(ag) {
			return ToolAction{}, fmt.Errorf("%w: invalid allowed agent ID %q", ErrInvalid, ag)
		}
	}
	if t.MaxResponseBytes == 0 {
		t.MaxResponseBytes = DefaultToolMaxResponseBytes
	}
	if t.MaxResponseBytes < 1 || t.MaxResponseBytes > MaxToolResponseBytes {
		return ToolAction{}, fmt.Errorf("%w: maxResponseBytes out of bounds", ErrInvalid)
	}
	if t.TimeoutMs == 0 {
		t.TimeoutMs = DefaultToolTimeoutMs
	}
	if t.TimeoutMs < 100 || t.TimeoutMs > MaxToolTimeoutMs {
		return ToolAction{}, fmt.Errorf("%w: timeoutMs out of bounds", ErrInvalid)
	}
	return t, nil
}

func cloneToolAction(t ToolAction) ToolAction {
	raw, _ := json.Marshal(t)
	var out ToolAction
	_ = json.Unmarshal(raw, &out)
	return out
}

func (m *MemoryStore) PutToolAction(ctx context.Context, t ToolAction) (ToolAction, error) {
	return m.putToolAction(ctx, t, false)
}
func (m *MemoryStore) PutPublicToolAction(ctx context.Context, t ToolAction) (ToolAction, error) {
	return m.putToolAction(ctx, t, true)
}
func (m *MemoryStore) putToolAction(ctx context.Context, t ToolAction, publicOnly bool) (ToolAction, error) {
	t, err := normalizeToolAction(t)
	if err != nil {
		return ToolAction{}, err
	}
	if publicOnly && t.CredentialID != "" {
		return ToolAction{}, ErrManagedTool
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return ToolAction{}, err
	}
	now := time.Now().UTC()
	if prev, ok := m.tools[t.Name]; ok {
		if publicOnly && prev.CredentialID != "" {
			return ToolAction{}, ErrManagedTool
		}
		t.CreatedAt = prev.CreatedAt
	} else {
		t.CreatedAt = now
	}
	t.UpdatedAt = now
	t.ActionRevision = core.NewID()
	m.tools[t.Name] = cloneToolAction(t)
	return cloneToolAction(t), nil
}

func (m *MemoryStore) GetToolAction(ctx context.Context, name string) (ToolAction, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return ToolAction{}, err
	}
	t, ok := m.tools[name]
	if !ok {
		return ToolAction{}, ErrNotFound
	}
	return cloneToolAction(t), nil
}

func (m *MemoryStore) ListToolActions(ctx context.Context) ([]ToolAction, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]ToolAction, 0, len(m.tools))
	for _, t := range m.tools {
		out = append(out, cloneToolAction(t))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *MemoryStore) DeleteToolAction(ctx context.Context, name string) error {
	return m.deleteToolAction(ctx, name, false)
}
func (m *MemoryStore) DeletePublicToolAction(ctx context.Context, name string) error {
	return m.deleteToolAction(ctx, name, true)
}
func (m *MemoryStore) deleteToolAction(ctx context.Context, name string, publicOnly bool) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	existing, ok := m.tools[name]
	if !ok {
		return ErrNotFound
	}
	if publicOnly && existing.CredentialID != "" {
		return ErrManagedTool
	}
	delete(m.tools, name)
	return nil
}

const toolColumns = `name, description, method, base_url, path_template, allowed_hosts, input_schema, output_schema, credential_id, auth_header, auth_scheme, side_effect, category, allowed_agents, max_response_bytes, timeout_ms, created_by, created_at, updated_at, action_revision`

func scanToolAction(row pgx.Row) (ToolAction, error) {
	var t ToolAction
	var hostsRaw, inRaw, outRaw, agentsRaw []byte
	if err := row.Scan(
		&t.Name, &t.Description, &t.Method, &t.BaseURL, &t.PathTemplate,
		&hostsRaw, &inRaw, &outRaw, &t.CredentialID, &t.AuthHeader, &t.AuthScheme,
		&t.SideEffect, &t.Category, &agentsRaw, &t.MaxResponseBytes, &t.TimeoutMs,
		&t.CreatedBy, &t.CreatedAt, &t.UpdatedAt, &t.ActionRevision,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ToolAction{}, ErrNotFound
		}
		return ToolAction{}, err
	}
	if err := decodeJSONFields(
		jsonField{hostsRaw, &t.AllowedHosts},
		jsonField{inRaw, &t.InputSchema},
		jsonField{outRaw, &t.OutputSchema},
		jsonField{agentsRaw, &t.AllowedAgents},
	); err != nil {
		return ToolAction{}, err
	}
	return t, nil
}

func (s *PostgresStore) PutToolAction(ctx context.Context, t ToolAction) (ToolAction, error) {
	return s.putToolAction(ctx, t, false)
}
func (s *PostgresStore) PutPublicToolAction(ctx context.Context, t ToolAction) (ToolAction, error) {
	return s.putToolAction(ctx, t, true)
}
func (s *PostgresStore) putToolAction(ctx context.Context, t ToolAction, publicOnly bool) (out ToolAction, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	t, err := normalizeToolAction(t)
	if err != nil {
		return ToolAction{}, err
	}
	if publicOnly && t.CredentialID != "" {
		return ToolAction{}, ErrManagedTool
	}
	hostsRaw, err := json.Marshal(t.AllowedHosts)
	if err != nil {
		return ToolAction{}, err
	}
	inRaw, err := json.Marshal(t.InputSchema)
	if err != nil {
		return ToolAction{}, err
	}
	if string(inRaw) == "null" {
		inRaw = []byte("{}")
	}
	outRaw, err := json.Marshal(t.OutputSchema)
	if err != nil {
		return ToolAction{}, err
	}
	if string(outRaw) == "null" {
		outRaw = []byte("{}")
	}
	agentsRaw, err := json.Marshal(t.AllowedAgents)
	if err != nil {
		return ToolAction{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = s.writeTx(ctx, func(tx pgx.Tx) error {
		now := time.Now().UTC()
		var scanErr error
		out, scanErr = scanToolAction(tx.QueryRow(ctx, `INSERT INTO tool_actions
			(name, description, method, base_url, path_template, allowed_hosts, input_schema, output_schema, credential_id, auth_header, auth_scheme, side_effect, category, allowed_agents, max_response_bytes, timeout_ms, created_by, created_at, updated_at, action_revision)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$18,$19)
			ON CONFLICT (name) DO UPDATE SET
				description=EXCLUDED.description, method=EXCLUDED.method, base_url=EXCLUDED.base_url,
				path_template=EXCLUDED.path_template, allowed_hosts=EXCLUDED.allowed_hosts,
				input_schema=EXCLUDED.input_schema, output_schema=EXCLUDED.output_schema,
				credential_id=EXCLUDED.credential_id, auth_header=EXCLUDED.auth_header, auth_scheme=EXCLUDED.auth_scheme,
				side_effect=EXCLUDED.side_effect, category=EXCLUDED.category, allowed_agents=EXCLUDED.allowed_agents,
				max_response_bytes=EXCLUDED.max_response_bytes, timeout_ms=EXCLUDED.timeout_ms,
				updated_at=EXCLUDED.updated_at, action_revision=EXCLUDED.action_revision
			WHERE NOT $20::boolean OR tool_actions.credential_id=''
			RETURNING `+toolColumns,
			t.Name, t.Description, t.Method, t.BaseURL, t.PathTemplate,
			hostsRaw, inRaw, outRaw, t.CredentialID, t.AuthHeader, t.AuthScheme,
			t.SideEffect, t.Category, agentsRaw, t.MaxResponseBytes, t.TimeoutMs, t.CreatedBy, now, core.NewID(), publicOnly))
		if publicOnly && errors.Is(scanErr, ErrNotFound) {
			return ErrManagedTool
		}
		return scanErr
	})
	return out, err
}

func (s *PostgresStore) GetToolAction(ctx context.Context, name string) (_ ToolAction, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanToolAction(s.pool.QueryRow(ctx, "SELECT "+toolColumns+" FROM tool_actions WHERE name=$1", name))
}

func (s *PostgresStore) ListToolActions(ctx context.Context) (_ []ToolAction, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, "SELECT "+toolColumns+" FROM tool_actions ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ToolAction{}
	for rows.Next() {
		t, err := scanToolAction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *PostgresStore) DeleteToolAction(ctx context.Context, name string) error {
	return s.deleteToolAction(ctx, name, false)
}
func (s *PostgresStore) DeletePublicToolAction(ctx context.Context, name string) error {
	return s.deleteToolAction(ctx, name, true)
}
func (s *PostgresStore) deleteToolAction(ctx context.Context, name string, publicOnly bool) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "DELETE FROM tool_actions WHERE name=$1 AND (NOT $2::boolean OR credential_id='')", name, publicOnly)
		if err == nil && tag.RowsAffected() == 0 {
			if publicOnly {
				var exists bool
				if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM tool_actions WHERE name=$1)", name).Scan(&exists); err != nil {
					return err
				}
				if exists {
					return ErrManagedTool
				}
			}
			return ErrNotFound
		}
		return err
	})
}

// HTTPOrigin gives the scheme and authority used for outbound authorization.
func HTTPOrigin(u *url.URL) string {
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func (m *MemoryStore) EnrollToolCredential(ctx context.Context, name, revision string, credential CredentialRecord) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	action, exists := m.tools[name]
	if !exists || action.ActionRevision != revision || action.CredentialID != credential.ID {
		return ErrConflict
	}
	m.credentials[credential.ID] = bytes.Clone(credential.Ciphertext)
	return nil
}

func (s *PostgresStore) EnrollToolCredential(ctx context.Context, name, revision string, credential CredentialRecord) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		var storedID, storedRevision string
		err := tx.QueryRow(ctx, "SELECT credential_id,action_revision FROM tool_actions WHERE name=$1 FOR SHARE", name).Scan(&storedID, &storedRevision)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if storedID != credential.ID || storedRevision != revision {
			return ErrConflict
		}
		_, err = tx.Exec(ctx, `INSERT INTO credentials (id,ciphertext) VALUES ($1,$2)
			ON CONFLICT (id) DO UPDATE SET ciphertext=EXCLUDED.ciphertext`, credential.ID, credential.Ciphertext)
		return err
	})
}
