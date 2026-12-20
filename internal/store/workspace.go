package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
)

const DefaultWorkspace = "default"

var ErrWorkspace = errors.New("invalid or mismatched workspace")
var workspaceName = regexp.MustCompile("^[a-z][a-z0-9_-]{0,62}$")

func (m *MemoryStore) WorkspaceID() string   { return m.workspace }
func (s *PostgresStore) WorkspaceID() string { return s.workspace }

func NewMemoryWorkspace(id string) (*MemoryStore, error) {
	if !workspaceName.MatchString(id) {
		return nil, ErrWorkspace
	}
	m := NewMemoryStore()
	m.workspace = id
	return m, nil
}

// OpenWorkspace binds a schema on first use. Each runtime gets its own pool,
// executor and event bus. Requests cannot change the binding.
func OpenWorkspace(ctx context.Context, dsn, migrations, id string) (*PostgresStore, error) {
	if !workspaceName.MatchString(id) {
		return nil, ErrWorkspace
	}
	s, err := openPostgres(ctx, dsn, migrations)
	if err != nil {
		return nil, err
	}
	if err := s.bind(ctx, id); err != nil {
		s.Close()
		return nil, err
	}
	s.workspace = id
	return s, nil
}

func (s *PostgresStore) bind(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, "INSERT INTO workspace_binding (workspace_id) VALUES ($1) ON CONFLICT DO NOTHING", id)
	if err != nil {
		return fmt.Errorf("bind workspace: %w", err)
	}
	var owner string
	if err := s.pool.QueryRow(ctx, "SELECT workspace_id FROM workspace_binding").Scan(&owner); err != nil {
		return fmt.Errorf("read workspace: %w", err)
	}
	if owner != id {
		return ErrWorkspace
	}
	return nil
}
