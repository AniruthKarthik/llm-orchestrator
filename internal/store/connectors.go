package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	GrantTeam          = "team"
	GrantDelegatedUser = "delegated_user"

	ConnectorPending            = "PENDING"
	ConnectorConnected          = "CONNECTED"
	ConnectorInsufficientScopes = "INSUFFICIENT_SCOPES"
	ConnectorExpired            = "EXPIRED"
	ConnectorRevoked            = "REVOKED"
	ConnectorError              = "ERROR"
)

type ConnectorGrant struct {
	ID              string     `json:"id"`
	Provider        string     `json:"provider"`
	GrantType       string     `json:"grantType"`
	OwnerMemberID   string     `json:"ownerMemberId,omitempty"`
	AccountLabel    string     `json:"accountLabel,omitempty"`
	AuthURL         string     `json:"authUrl"`
	TokenURL        string     `json:"tokenUrl"`
	ClientID        string     `json:"clientId"`
	ClientSecretRef string     `json:"clientSecretRef,omitempty"`
	CredentialID    string     `json:"credentialId,omitempty"`
	RequestedScopes []string   `json:"requestedScopes"`
	GrantedScopes   []string   `json:"grantedScopes,omitempty"`
	Status          string     `json:"status"`
	HealthMessage   string     `json:"healthMessage,omitempty"`
	ExpiresAt       *time.Time `json:"expiresAt,omitempty"`
	LastRefreshedAt *time.Time `json:"lastRefreshedAt,omitempty"`
	LastCheckedAt   *time.Time `json:"lastCheckedAt,omitempty"`
	CreatedBy       string     `json:"createdBy,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

type ConnectorStore interface {
	CreateConnectorGrant(context.Context, ConnectorGrant) (ConnectorGrant, error)
	PutConnectorGrant(context.Context, ConnectorGrant) (ConnectorGrant, error)
	GetConnectorGrant(ctx context.Context, id string) (ConnectorGrant, error)
	ListConnectorGrants(context.Context) ([]ConnectorGrant, error)
	DeleteConnectorGrant(ctx context.Context, id string) error
}

func cloneConnectorGrant(g ConnectorGrant) ConnectorGrant {
	g.RequestedScopes = append([]string(nil), g.RequestedScopes...)
	g.GrantedScopes = append([]string(nil), g.GrantedScopes...)
	g.ExpiresAt = copyTime(g.ExpiresAt)
	g.LastRefreshedAt = copyTime(g.LastRefreshedAt)
	g.LastCheckedAt = copyTime(g.LastCheckedAt)
	return g
}

// MissingScopes returns requested scopes absent from granted scopes in sorted order.
func MissingScopes(requested, granted []string) []string {
	have := make(map[string]bool, len(granted))
	for _, s := range granted {
		have[strings.TrimSpace(s)] = true
	}
	var missing []string
	for _, r := range requested {
		if !have[strings.TrimSpace(r)] {
			missing = append(missing, r)
		}
	}
	sort.Strings(missing)
	return missing
}

// ComputeConnectorStatus derives current connection health without revealing credentials.
func ComputeConnectorStatus(g ConnectorGrant, now time.Time) string {
	switch g.Status {
	case ConnectorRevoked, ConnectorPending, ConnectorError, ConnectorExpired:
		return g.Status
	}
	if g.ExpiresAt != nil && !now.Before(*g.ExpiresAt) {
		return ConnectorExpired
	}
	if len(MissingScopes(g.RequestedScopes, g.GrantedScopes)) > 0 {
		return ConnectorInsufficientScopes
	}
	return ConnectorConnected
}

func ValidateConnectorGrant(g *ConnectorGrant) error {
	if !modelConnIDPattern.MatchString(g.ID) {
		return fmt.Errorf("%w: invalid connector id", ErrInvalid)
	}
	g.Provider = strings.ToLower(strings.TrimSpace(g.Provider))
	switch g.Provider {
	case "google_workspace", "slack", "discord", "whatsapp", "imap_smtp", "generic_oauth":
	default:
		return fmt.Errorf("%w: unsupported connector provider %q", ErrInvalid, g.Provider)
	}
	g.GrantType = strings.ToLower(strings.TrimSpace(g.GrantType))
	switch g.GrantType {
	case GrantTeam:
		g.OwnerMemberID = ""
	case GrantDelegatedUser:
		g.OwnerMemberID = strings.TrimSpace(g.OwnerMemberID)
		if g.OwnerMemberID == "" {
			return fmt.Errorf("%w: delegated_user grant requires ownerMemberId", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: grantType must be team or delegated_user", ErrInvalid)
	}
	for label, rawURL := range map[string]string{"authUrl": g.AuthURL, "tokenUrl": g.TokenURL} {
		u, err := url.Parse(strings.TrimSpace(rawURL))
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
			return fmt.Errorf("%w: invalid %s", ErrInvalid, label)
		}
		if u.Scheme != "https" && !IsLocalHost(u.Hostname()) {
			return fmt.Errorf("%w: %s must use HTTPS for non-local hosts", ErrInvalid, label)
		}
	}
	g.AuthURL = strings.TrimSpace(g.AuthURL)
	g.TokenURL = strings.TrimSpace(g.TokenURL)
	g.ClientID = strings.TrimSpace(g.ClientID)
	if g.ClientID == "" || strings.ContainsAny(g.ClientID, " \r\n\t") {
		return fmt.Errorf("%w: valid clientId is required", ErrInvalid)
	}
	if strings.ContainsAny(g.ClientSecretRef, " \r\n\t") || strings.HasPrefix(g.ClientSecretRef, "sk-") {
		return fmt.Errorf("%w: clientSecretRef must reference a vault ID, not a raw secret", ErrInvalid)
	}
	if len(g.RequestedScopes) == 0 || len(g.RequestedScopes) > 64 {
		return fmt.Errorf("%w: requestedScopes must contain 1 to 64 scopes", ErrInvalid)
	}
	seen := make(map[string]bool, len(g.RequestedScopes))
	clean := make([]string, 0, len(g.RequestedScopes))
	for _, s := range g.RequestedScopes {
		s = strings.TrimSpace(s)
		if s == "" || strings.ContainsAny(s, " \r\n\t") || seen[s] {
			return fmt.Errorf("%w: invalid or duplicate scope %q", ErrInvalid, s)
		}
		seen[s] = true
		clean = append(clean, s)
	}
	sort.Strings(clean)
	g.RequestedScopes = clean
	if g.Status == "" {
		g.Status = ConnectorPending
	}
	if g.CredentialID == "" {
		g.CredentialID = "conn-" + g.ID
	}
	return nil
}

func (m *MemoryStore) PutConnectorGrant(ctx context.Context, g ConnectorGrant) (ConnectorGrant, error) {
	return m.putConnectorGrant(ctx, g, false)
}
func (m *MemoryStore) CreateConnectorGrant(ctx context.Context, g ConnectorGrant) (ConnectorGrant, error) {
	return m.putConnectorGrant(ctx, g, true)
}
func (m *MemoryStore) putConnectorGrant(ctx context.Context, g ConnectorGrant, createOnly bool) (ConnectorGrant, error) {
	if err := ValidateConnectorGrant(&g); err != nil {
		return ConnectorGrant{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return ConnectorGrant{}, err
	}
	now := time.Now().UTC()
	if prev, ok := m.connectors[g.ID]; ok {
		if createOnly {
			return ConnectorGrant{}, ErrConflict
		}
		g.CreatedAt = prev.CreatedAt
		if g.CreatedBy == "" {
			g.CreatedBy = prev.CreatedBy
		}
	} else {
		g.CreatedAt = now
	}
	g.UpdatedAt = now
	m.connectors[g.ID] = cloneConnectorGrant(g)
	return cloneConnectorGrant(g), nil
}

func (m *MemoryStore) GetConnectorGrant(ctx context.Context, id string) (ConnectorGrant, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return ConnectorGrant{}, err
	}
	g, ok := m.connectors[id]
	if !ok {
		return ConnectorGrant{}, ErrNotFound
	}
	return cloneConnectorGrant(g), nil
}

func (m *MemoryStore) ListConnectorGrants(ctx context.Context) ([]ConnectorGrant, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]ConnectorGrant, 0, len(m.connectors))
	for _, g := range m.connectors {
		out = append(out, cloneConnectorGrant(g))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *MemoryStore) DeleteConnectorGrant(ctx context.Context, id string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := m.connectors[id]; !ok {
		return ErrNotFound
	}
	delete(m.connectors, id)
	return nil
}

const connectorColumns = `id, provider, grant_type, owner_member_id, account_label, auth_url, token_url, client_id, client_secret_ref, credential_id, requested_scopes, granted_scopes, status, health_message, expires_at, last_refreshed_at, last_checked_at, created_by, created_at, updated_at`

func scanConnectorGrant(row pgx.Row) (ConnectorGrant, error) {
	var g ConnectorGrant
	var reqRaw, grRaw []byte
	if err := row.Scan(
		&g.ID, &g.Provider, &g.GrantType, &g.OwnerMemberID, &g.AccountLabel,
		&g.AuthURL, &g.TokenURL, &g.ClientID, &g.ClientSecretRef, &g.CredentialID,
		&reqRaw, &grRaw, &g.Status, &g.HealthMessage, &g.ExpiresAt,
		&g.LastRefreshedAt, &g.LastCheckedAt, &g.CreatedBy, &g.CreatedAt, &g.UpdatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ConnectorGrant{}, ErrNotFound
		}
		return ConnectorGrant{}, err
	}
	_ = json.Unmarshal(reqRaw, &g.RequestedScopes)
	_ = json.Unmarshal(grRaw, &g.GrantedScopes)
	return g, nil
}

func (s *PostgresStore) PutConnectorGrant(ctx context.Context, g ConnectorGrant) (ConnectorGrant, error) {
	return s.putConnectorGrant(ctx, g, false)
}
func (s *PostgresStore) CreateConnectorGrant(ctx context.Context, g ConnectorGrant) (ConnectorGrant, error) {
	return s.putConnectorGrant(ctx, g, true)
}
func (s *PostgresStore) putConnectorGrant(ctx context.Context, g ConnectorGrant, createOnly bool) (_ ConnectorGrant, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if err := ValidateConnectorGrant(&g); err != nil {
		return ConnectorGrant{}, err
	}
	reqRaw, _ := json.Marshal(nonNilStrings(g.RequestedScopes))
	grRaw, _ := json.Marshal(nonNilStrings(g.GrantedScopes))
	now := time.Now().UTC()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var saved ConnectorGrant
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		var err error
		saved, err = scanConnectorGrant(tx.QueryRow(ctx, `INSERT INTO connector_grants
			(id, provider, grant_type, owner_member_id, account_label, auth_url, token_url, client_id, client_secret_ref, credential_id, requested_scopes, granted_scopes, status, health_message, expires_at, last_refreshed_at, last_checked_at, created_by, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11::jsonb,$12::jsonb,$13,$14,$15,$16,$17,$18,$19,$19)
			ON CONFLICT (id) DO UPDATE SET
				provider=EXCLUDED.provider,
				grant_type=EXCLUDED.grant_type,
				owner_member_id=EXCLUDED.owner_member_id,
				account_label=EXCLUDED.account_label,
				auth_url=EXCLUDED.auth_url,
				token_url=EXCLUDED.token_url,
				client_id=EXCLUDED.client_id,
				client_secret_ref=EXCLUDED.client_secret_ref,
				credential_id=EXCLUDED.credential_id,
				requested_scopes=EXCLUDED.requested_scopes,
				granted_scopes=EXCLUDED.granted_scopes,
				status=EXCLUDED.status,
				health_message=EXCLUDED.health_message,
				expires_at=EXCLUDED.expires_at,
				last_refreshed_at=EXCLUDED.last_refreshed_at,
				last_checked_at=EXCLUDED.last_checked_at,
				updated_at=EXCLUDED.updated_at
 WHERE NOT $20::boolean
 RETURNING `+connectorColumns,
			g.ID, g.Provider, g.GrantType, g.OwnerMemberID, g.AccountLabel,
			g.AuthURL, g.TokenURL, g.ClientID, g.ClientSecretRef, g.CredentialID,
			reqRaw, grRaw, g.Status, g.HealthMessage, g.ExpiresAt,
			g.LastRefreshedAt, g.LastCheckedAt, g.CreatedBy, now, createOnly))
		if createOnly && errors.Is(err, ErrNotFound) {
			return ErrConflict
		}
		return err
	})
	return saved, err
}

func (s *PostgresStore) GetConnectorGrant(ctx context.Context, id string) (_ ConnectorGrant, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanConnectorGrant(s.pool.QueryRow(ctx, "SELECT "+connectorColumns+" FROM connector_grants WHERE id=$1", id))
}

func (s *PostgresStore) ListConnectorGrants(ctx context.Context) (_ []ConnectorGrant, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, "SELECT "+connectorColumns+" FROM connector_grants ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConnectorGrant{}
	for rows.Next() {
		g, err := scanConnectorGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *PostgresStore) DeleteConnectorGrant(ctx context.Context, id string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "DELETE FROM connector_grants WHERE id=$1", id)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}
