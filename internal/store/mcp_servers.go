package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	MCPTransportHTTP           = "http"
	MCPTransportSSE            = "sse"
	MCPTransportStreamableHTTP = "streamable_http"
	MCPTransportStdio          = "stdio"

	DefaultMCPProtocolVersion = "2025-03-26"
	DefaultMCPTimeoutMs       = 15_000
	MaxMCPTimeoutMs           = 60_000
)

var (
	mcpServerIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
	mcpEnvKeyPattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	mcpBadCmdChars     = regexp.MustCompile(`[;&|$` + "`" + `\r\n\x00]`)
)

// MCPServer stores a reusable external MCP server definition with allowlists and credential binding.
type MCPServer struct {
	ID                string    `json:"id"`
	Transport         string    `json:"transport"`
	Endpoint          string    `json:"endpoint,omitempty"`
	Command           string    `json:"command,omitempty"`
	Args              []string  `json:"args,omitempty"`
	AllowedHosts      []string  `json:"allowedHosts,omitempty"`
	AllowedCommands   []string  `json:"allowedCommands,omitempty"`
	EnvAllowlist      []string  `json:"envAllowlist,omitempty"`
	CredentialID      string    `json:"credentialId,omitempty"`
	ProtocolVersion   string    `json:"protocolVersion,omitempty"`
	TimeoutMs         int       `json:"timeoutMs,omitempty"`
	DefaultSideEffect bool      `json:"defaultSideEffect"`
	ReadOnlyTools     []string  `json:"readOnlyTools,omitempty"`
	Enabled           bool      `json:"enabled"`
	CreatedBy         string    `json:"createdBy,omitempty"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
	Revision          string    `json:"revision"`
}

// MCPServerStore manages persistent workspace-scoped MCP server registrations.
type MCPServerStore interface {
	PutMCPServer(context.Context, MCPServer) (MCPServer, error)
	GetMCPServer(ctx context.Context, id string) (MCPServer, error)
	ListMCPServers(context.Context) ([]MCPServer, error)
	DeleteMCPServer(ctx context.Context, id string) error
}

func cloneMCPServer(s MCPServer) MCPServer {
	s.Args = append([]string(nil), s.Args...)
	s.AllowedHosts = append([]string(nil), s.AllowedHosts...)
	s.AllowedCommands = append([]string(nil), s.AllowedCommands...)
	s.EnvAllowlist = append([]string(nil), s.EnvAllowlist...)
	s.ReadOnlyTools = append([]string(nil), s.ReadOnlyTools...)
	return s
}

func mcpServerHostAllowed(u *url.URL, allowed []string) bool {
	if len(allowed) == 0 {
		return false
	}
	host := strings.ToLower(u.Host)
	hostname := strings.ToLower(u.Hostname())
	for _, raw := range allowed {
		entry := strings.ToLower(strings.TrimSpace(raw))
		if entry == "" {
			continue
		}
		if entry == host || entry == hostname {
			return true
		}
	}
	return false
}

func isForbiddenMCPEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if strings.HasPrefix(upper, "LD_") || strings.HasPrefix(upper, "DYLD_") || strings.HasPrefix(upper, "BASH_FUNC_") {
		return true
	}
	switch upper {
	case "IFS", "ENV", "BASH_ENV", "ZDOTDIR", "NODE_OPTIONS", "PYTHONPATH", "RUBYOPT", "PERL5OPT", "GOFLAGS":
		return true
	}
	return false
}

func computeMCPServerRevision(s MCPServer) string {
	b, _ := json.Marshal(struct {
		ID                string
		Transport         string
		Endpoint          string
		Command           string
		Args              []string
		AllowedHosts      []string
		AllowedCommands   []string
		EnvAllowlist      []string
		CredentialID      string
		ProtocolVersion   string
		TimeoutMs         int
		DefaultSideEffect bool
		ReadOnlyTools     []string
	}{
		ID: s.ID, Transport: s.Transport, Endpoint: s.Endpoint, Command: s.Command,
		Args: s.Args, AllowedHosts: s.AllowedHosts, AllowedCommands: s.AllowedCommands,
		EnvAllowlist: s.EnvAllowlist, CredentialID: s.CredentialID, ProtocolVersion: s.ProtocolVersion,
		TimeoutMs: s.TimeoutMs, DefaultSideEffect: s.DefaultSideEffect, ReadOnlyTools: s.ReadOnlyTools,
	})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

// ValidateMCPServer normalizes defaults and enforces transport, SSRF, and stdio allowlist constraints.
func ValidateMCPServer(s *MCPServer) error {
	if !mcpServerIDPattern.MatchString(s.ID) {
		return fmt.Errorf("%w: invalid mcp server id %q", ErrInvalid, s.ID)
	}
	s.Transport = strings.ToLower(strings.TrimSpace(s.Transport))
	if s.Transport == "" {
		s.Transport = MCPTransportHTTP
	}
	switch s.Transport {
	case MCPTransportHTTP, MCPTransportSSE, MCPTransportStreamableHTTP, MCPTransportStdio:
	default:
		return fmt.Errorf("%w: unsupported MCP transport %q", ErrInvalid, s.Transport)
	}

	s.ProtocolVersion = strings.TrimSpace(s.ProtocolVersion)
	if s.ProtocolVersion == "" {
		s.ProtocolVersion = DefaultMCPProtocolVersion
	}
	if s.ProtocolVersion != "2025-03-26" && s.ProtocolVersion != "2024-11-05" {
		return fmt.Errorf("%w: unsupported MCP protocolVersion %q", ErrInvalid, s.ProtocolVersion)
	}
	if s.TimeoutMs == 0 {
		s.TimeoutMs = DefaultMCPTimeoutMs
	}
	if s.TimeoutMs < 50 || s.TimeoutMs > MaxMCPTimeoutMs {
		return fmt.Errorf("%w: timeoutMs must be between 50 and %d", ErrInvalid, MaxMCPTimeoutMs)
	}
	s.CredentialID = strings.TrimSpace(s.CredentialID)
	if strings.ContainsAny(s.CredentialID, " \r\n\t") || strings.HasPrefix(s.CredentialID, "sk-") {
		return fmt.Errorf("%w: credentialId must reference a vault entry ID, not a raw secret", ErrInvalid)
	}

	if s.Transport == MCPTransportStdio {
		if s.Endpoint != "" {
			return fmt.Errorf("%w: stdio MCP server must not define endpoint", ErrInvalid)
		}
		if s.CredentialID != "" {
			return fmt.Errorf("%w: stdio MCP server must not bind an HTTP credentialId", ErrInvalid)
		}
		s.Command = strings.TrimSpace(s.Command)
		if s.Command == "" || mcpBadCmdChars.MatchString(s.Command) || strings.Contains(s.Command, "..") {
			return fmt.Errorf("%w: invalid stdio MCP command", ErrInvalid)
		}
		if len(s.AllowedCommands) == 0 {
			return fmt.Errorf("%w: stdio MCP server requires non-empty allowedCommands allowlist", ErrInvalid)
		}
		allowed := false
		for _, cand := range s.AllowedCommands {
			c := strings.TrimSpace(cand)
			if c == s.Command || (filepath.IsAbs(c) && c == s.Command) {
				allowed = true
			}
		}
		if !allowed {
			return fmt.Errorf("%w: stdio command %q is not in allowedCommands", ErrInvalid, s.Command)
		}
		for _, arg := range s.Args {
			if strings.ContainsRune(arg, 0) {
				return fmt.Errorf("%w: stdio args must not contain NUL bytes", ErrInvalid)
			}
		}
		for _, key := range s.EnvAllowlist {
			if !mcpEnvKeyPattern.MatchString(key) || isForbiddenMCPEnvKey(key) {
				return fmt.Errorf("%w: forbidden or invalid envAllowlist key %q", ErrInvalid, key)
			}
		}
	} else {
		if s.Command != "" {
			return fmt.Errorf("%w: HTTP/SSE MCP server must not define command", ErrInvalid)
		}
		s.Endpoint = strings.TrimSpace(s.Endpoint)
		u, err := url.Parse(s.Endpoint)
		if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
			return fmt.Errorf("%w: invalid MCP server endpoint URL", ErrInvalid)
		}
		if u.Scheme != "https" && (u.Scheme != "http" || !isLoopbackHost(u.Hostname())) {
			return fmt.Errorf("%w: non-loopback MCP server endpoints must use HTTPS", ErrInvalid)
		}
		if len(s.AllowedHosts) == 0 {
			s.AllowedHosts = []string{strings.ToLower(u.Host)}
		}
		if !mcpServerHostAllowed(u, s.AllowedHosts) {
			return fmt.Errorf("%w: MCP server host %q is not in allowedHosts", ErrInvalid, u.Host)
		}
	}

	s.ReadOnlyTools = slices.DeleteFunc(append([]string(nil), s.ReadOnlyTools...), func(v string) bool {
		return strings.TrimSpace(v) == ""
	})
	s.Revision = computeMCPServerRevision(*s)
	return nil
}

func (m *MemoryStore) PutMCPServer(ctx context.Context, s MCPServer) (MCPServer, error) {
	if err := ValidateMCPServer(&s); err != nil {
		return MCPServer{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return MCPServer{}, err
	}
	now := time.Now().UTC()
	if prev, ok := m.mcpServers[s.ID]; ok {
		s.CreatedAt = prev.CreatedAt
		if s.CreatedBy == "" {
			s.CreatedBy = prev.CreatedBy
		}
	} else {
		s.CreatedAt = now
	}
	s.UpdatedAt = now
	m.mcpServers[s.ID] = cloneMCPServer(s)
	return cloneMCPServer(s), nil
}

func (m *MemoryStore) GetMCPServer(ctx context.Context, id string) (MCPServer, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return MCPServer{}, err
	}
	s, ok := m.mcpServers[id]
	if !ok {
		return MCPServer{}, ErrNotFound
	}
	return cloneMCPServer(s), nil
}

func (m *MemoryStore) ListMCPServers(ctx context.Context) ([]MCPServer, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]MCPServer, 0, len(m.mcpServers))
	for _, s := range m.mcpServers {
		out = append(out, cloneMCPServer(s))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *MemoryStore) DeleteMCPServer(ctx context.Context, id string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := m.mcpServers[id]; !ok {
		return ErrNotFound
	}
	delete(m.mcpServers, id)
	return nil
}

func scanMCPServer(row pgx.Row) (MCPServer, error) {
	var (
		s                                          MCPServer
		args, hosts, cmds, envAllow, readOnlyTools []byte
	)
	if err := row.Scan(
		&s.ID, &s.Transport, &s.Endpoint, &s.Command,
		&args, &hosts, &cmds, &envAllow,
		&s.CredentialID, &s.ProtocolVersion, &s.TimeoutMs,
		&s.DefaultSideEffect, &readOnlyTools, &s.Enabled,
		&s.CreatedBy, &s.CreatedAt, &s.UpdatedAt, &s.Revision,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return MCPServer{}, ErrNotFound
		}
		return MCPServer{}, err
	}
	_ = json.Unmarshal(args, &s.Args)
	_ = json.Unmarshal(hosts, &s.AllowedHosts)
	_ = json.Unmarshal(cmds, &s.AllowedCommands)
	_ = json.Unmarshal(envAllow, &s.EnvAllowlist)
	_ = json.Unmarshal(readOnlyTools, &s.ReadOnlyTools)
	return s, nil
}

func (p *PostgresStore) PutMCPServer(ctx context.Context, s MCPServer) (MCPServer, error) {
	if err := ValidateMCPServer(&s); err != nil {
		return MCPServer{}, err
	}
	args, _ := json.Marshal(nonNilStrings(s.Args))
	hosts, _ := json.Marshal(nonNilStrings(s.AllowedHosts))
	cmds, _ := json.Marshal(nonNilStrings(s.AllowedCommands))
	envAllow, _ := json.Marshal(nonNilStrings(s.EnvAllowlist))
	roTools, _ := json.Marshal(nonNilStrings(s.ReadOnlyTools))
	row := p.pool.QueryRow(ctx, `
		INSERT INTO mcp_servers (
			id, transport, endpoint, command, args, allowed_hosts, allowed_commands,
			env_allowlist, credential_id, protocol_version, timeout_ms, default_side_effect,
			read_only_tools, enabled, created_by, revision
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
		ON CONFLICT (id) DO UPDATE SET
			transport = EXCLUDED.transport,
			endpoint = EXCLUDED.endpoint,
			command = EXCLUDED.command,
			args = EXCLUDED.args,
			allowed_hosts = EXCLUDED.allowed_hosts,
			allowed_commands = EXCLUDED.allowed_commands,
			env_allowlist = EXCLUDED.env_allowlist,
			credential_id = EXCLUDED.credential_id,
			protocol_version = EXCLUDED.protocol_version,
			timeout_ms = EXCLUDED.timeout_ms,
			default_side_effect = EXCLUDED.default_side_effect,
			read_only_tools = EXCLUDED.read_only_tools,
			enabled = EXCLUDED.enabled,
			updated_at = now(),
			revision = EXCLUDED.revision
		RETURNING id, transport, endpoint, command, args, allowed_hosts, allowed_commands,
			env_allowlist, credential_id, protocol_version, timeout_ms, default_side_effect,
			read_only_tools, enabled, created_by, created_at, updated_at, revision
	`, s.ID, s.Transport, s.Endpoint, s.Command, args, hosts, cmds, envAllow,
		s.CredentialID, s.ProtocolVersion, s.TimeoutMs, s.DefaultSideEffect, roTools, s.Enabled, s.CreatedBy, s.Revision)
	return scanMCPServer(row)
}

func (p *PostgresStore) GetMCPServer(ctx context.Context, id string) (MCPServer, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT id, transport, endpoint, command, args, allowed_hosts, allowed_commands,
			env_allowlist, credential_id, protocol_version, timeout_ms, default_side_effect,
			read_only_tools, enabled, created_by, created_at, updated_at, revision
		FROM mcp_servers WHERE id = $1
	`, id)
	return scanMCPServer(row)
}

func (p *PostgresStore) ListMCPServers(ctx context.Context) ([]MCPServer, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT id, transport, endpoint, command, args, allowed_hosts, allowed_commands,
			env_allowlist, credential_id, protocol_version, timeout_ms, default_side_effect,
			read_only_tools, enabled, created_by, created_at, updated_at, revision
		FROM mcp_servers ORDER BY id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPServer
	for rows.Next() {
		s, err := scanMCPServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (p *PostgresStore) DeleteMCPServer(ctx context.Context, id string) error {
	tag, err := p.pool.Exec(ctx, `DELETE FROM mcp_servers WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
