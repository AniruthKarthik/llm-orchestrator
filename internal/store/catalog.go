package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/jackc/pgx/v5"
)

const (
	VersionDraft     = "DRAFT"
	VersionPublished = "PUBLISHED"
)

type SkillVersion struct {
	ID          string         `json:"id"`
	Version     int            `json:"version"`
	Status      string         `json:"status"`
	Spec        core.SkillSpec `json:"spec"`
	CreatedBy   string         `json:"createdBy,omitempty"`
	CreatedAt   time.Time      `json:"createdAt"`
	PublishedAt *time.Time     `json:"publishedAt,omitempty"`
}

type AgentVersion struct {
	ID          string         `json:"id"`
	Version     int            `json:"version"`
	Status      string         `json:"status"`
	Spec        core.AgentSpec `json:"spec"`
	CreatedBy   string         `json:"createdBy,omitempty"`
	CreatedAt   time.Time      `json:"createdAt"`
	PublishedAt *time.Time     `json:"publishedAt,omitempty"`
}

type CatalogStore interface {
	SaveSkillVersion(context.Context, core.SkillSpec, string) (SkillVersion, error)
	PublishSkillVersion(ctx context.Context, id string, version int) (SkillVersion, error)
	GetSkillVersion(ctx context.Context, id string, version int) (SkillVersion, error)
	ListSkillVersions(ctx context.Context, id string) ([]SkillVersion, error)
	SaveAgentVersion(context.Context, core.AgentSpec, string) (AgentVersion, error)
	PublishAgentVersion(ctx context.Context, id string, version int) (AgentVersion, error)
	GetAgentVersion(ctx context.Context, id string, version int) (AgentVersion, error)
	ListAgentVersions(ctx context.Context, id string) ([]AgentVersion, error)
}

func cloneSkillVersion(v SkillVersion) SkillVersion {
	raw, _ := json.Marshal(v)
	var out SkillVersion
	_ = json.Unmarshal(raw, &out)
	return out
}

func cloneAgentVersion(v AgentVersion) AgentVersion {
	raw, _ := json.Marshal(v)
	var out AgentVersion
	_ = json.Unmarshal(raw, &out)
	return out
}

func (m *MemoryStore) SaveSkillVersion(ctx context.Context, spec core.SkillSpec, createdBy string) (SkillVersion, error) {
	if err := spec.Validate(); err != nil {
		return SkillVersion{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return SkillVersion{}, err
	}
	list := m.skillVersions[spec.ID]
	v := SkillVersion{
		ID: spec.ID, Version: len(list) + 1, Status: VersionDraft,
		Spec: spec, CreatedBy: createdBy, CreatedAt: time.Now().UTC(),
	}
	m.skillVersions[spec.ID] = append(list, cloneSkillVersion(v))
	return cloneSkillVersion(v), nil
}

func (m *MemoryStore) PublishSkillVersion(ctx context.Context, id string, version int) (SkillVersion, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return SkillVersion{}, err
	}
	list := m.skillVersions[id]
	if version < 1 || version > len(list) {
		return SkillVersion{}, ErrNotFound
	}
	now := time.Now().UTC()
	v := list[version-1]
	v.Status = VersionPublished
	v.PublishedAt = &now
	list[version-1] = v
	m.skillHeads[id] = version
	return cloneSkillVersion(v), nil
}

func (m *MemoryStore) GetSkillVersion(ctx context.Context, id string, version int) (SkillVersion, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return SkillVersion{}, err
	}
	if version == 0 {
		head, ok := m.skillHeads[id]
		if !ok {
			return SkillVersion{}, ErrNotFound
		}
		version = head
	}
	list := m.skillVersions[id]
	if version < 1 || version > len(list) {
		return SkillVersion{}, ErrNotFound
	}
	return cloneSkillVersion(list[version-1]), nil
}

func (m *MemoryStore) ListSkillVersions(ctx context.Context, id string) ([]SkillVersion, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := []SkillVersion{}
	if id != "" {
		for _, v := range m.skillVersions[id] {
			out = append(out, cloneSkillVersion(v))
		}
		return out, nil
	}
	for sid, head := range m.skillHeads {
		out = append(out, cloneSkillVersion(m.skillVersions[sid][head-1]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *MemoryStore) SaveAgentVersion(ctx context.Context, spec core.AgentSpec, createdBy string) (AgentVersion, error) {
	if err := spec.Validate(); err != nil {
		return AgentVersion{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return AgentVersion{}, err
	}
	for _, ref := range spec.SkillRefs {
		if ref.Version == 0 {
			if _, ok := m.skillHeads[ref.ID]; !ok {
				return AgentVersion{}, fmt.Errorf("%w: skill %q has no published version", ErrInvalid, ref.ID)
			}
		} else if list := m.skillVersions[ref.ID]; ref.Version > len(list) {
			return AgentVersion{}, fmt.Errorf("%w: skill %q version %d not found", ErrInvalid, ref.ID, ref.Version)
		}
	}
	list := m.agentVersions[spec.ID]
	v := AgentVersion{
		ID: spec.ID, Version: len(list) + 1, Status: VersionDraft,
		Spec: spec, CreatedBy: createdBy, CreatedAt: time.Now().UTC(),
	}
	m.agentVersions[spec.ID] = append(list, cloneAgentVersion(v))
	return cloneAgentVersion(v), nil
}

func agentVersionToRecord(v AgentVersion) AgentRecord {
	cfg := map[string]any{
		"version":         v.Version,
		"capabilities":    v.Spec.Capabilities,
		"credentialScope": v.Spec.CredentialScope,
		"skillRefs":       v.Spec.SkillRefs,
	}
	var tools []string
	if len(v.Spec.Capabilities) > 0 {
		tools = append([]string(nil), v.Spec.Capabilities...)
	}
	return AgentRecord{
		ID: v.Spec.ID, Name: v.Spec.Name, Description: v.Spec.Description,
		Role: v.Spec.Role, SystemPrompt: v.Spec.SystemPrompt,
		Model: v.Spec.Model, Provider: v.Spec.Provider, Tools: tools, Config: cfg,
	}
}

func (m *MemoryStore) PublishAgentVersion(ctx context.Context, id string, version int) (AgentVersion, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return AgentVersion{}, err
	}
	list := m.agentVersions[id]
	if version < 1 || version > len(list) {
		return AgentVersion{}, ErrNotFound
	}
	now := time.Now().UTC()
	v := list[version-1]
	v.Status = VersionPublished
	v.PublishedAt = &now
	list[version-1] = v
	m.agentHeads[id] = version
	m.agents[id] = agentVersionToRecord(v)
	return cloneAgentVersion(v), nil
}

func (m *MemoryStore) GetAgentVersion(ctx context.Context, id string, version int) (AgentVersion, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return AgentVersion{}, err
	}
	if version == 0 {
		head, ok := m.agentHeads[id]
		if !ok {
			return AgentVersion{}, ErrNotFound
		}
		version = head
	}
	list := m.agentVersions[id]
	if version < 1 || version > len(list) {
		return AgentVersion{}, ErrNotFound
	}
	return cloneAgentVersion(list[version-1]), nil
}

func (m *MemoryStore) ListAgentVersions(ctx context.Context, id string) ([]AgentVersion, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := []AgentVersion{}
	if id != "" {
		for _, v := range m.agentVersions[id] {
			out = append(out, cloneAgentVersion(v))
		}
		return out, nil
	}
	for aid, head := range m.agentHeads {
		out = append(out, cloneAgentVersion(m.agentVersions[aid][head-1]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func scanSkillVersion(row pgx.Row) (SkillVersion, error) {
	var v SkillVersion
	var raw []byte
	if err := row.Scan(&v.ID, &v.Version, &v.Status, &raw, &v.CreatedBy, &v.CreatedAt, &v.PublishedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SkillVersion{}, ErrNotFound
		}
		return SkillVersion{}, err
	}
	return v, json.Unmarshal(raw, &v.Spec)
}

func scanAgentVersion(row pgx.Row) (AgentVersion, error) {
	var v AgentVersion
	var raw []byte
	if err := row.Scan(&v.ID, &v.Version, &v.Status, &raw, &v.CreatedBy, &v.CreatedAt, &v.PublishedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AgentVersion{}, ErrNotFound
		}
		return AgentVersion{}, err
	}
	return v, json.Unmarshal(raw, &v.Spec)
}

type catalogQuery interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type transactionCatalog struct {
	tx pgx.Tx
}

// Serializing catalog writers per workspace keeps version allocation and
// multi-entry template materialization consistent across connections.
func lockCatalogWriter(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('catalog-writer:' || current_schema(), 0))")
	return err
}

func (s *PostgresStore) writeCatalogTx(ctx context.Context, write func(transactionCatalog) error) error {
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		if err := lockCatalogWriter(ctx, tx); err != nil {
			return err
		}
		return write(transactionCatalog{tx: tx})
	})
}

func (s *PostgresStore) SaveSkillVersion(ctx context.Context, spec core.SkillSpec, createdBy string) (out SkillVersion, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.writeCatalogTx(ctx, func(c transactionCatalog) error {
		var err error
		out, err = c.SaveSkillVersion(ctx, spec, createdBy)
		return err
	})
	return out, err
}

func (c transactionCatalog) SaveSkillVersion(ctx context.Context, spec core.SkillSpec, createdBy string) (SkillVersion, error) {
	if err := spec.Validate(); err != nil {
		return SkillVersion{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return SkillVersion{}, err
	}
	var next int
	if err := c.tx.QueryRow(ctx, "SELECT COALESCE(max(version),0)+1 FROM skill_versions WHERE id=$1", spec.ID).Scan(&next); err != nil {
		return SkillVersion{}, err
	}
	return scanSkillVersion(c.tx.QueryRow(ctx, `INSERT INTO skill_versions (id,version,status,spec,created_by,created_at)
		VALUES ($1,$2,'DRAFT',$3,$4,$5)
		RETURNING id,version,status,spec,created_by,created_at,published_at`,
		spec.ID, next, raw, createdBy, time.Now().UTC()))
}

func (s *PostgresStore) PublishSkillVersion(ctx context.Context, id string, version int) (out SkillVersion, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.writeCatalogTx(ctx, func(c transactionCatalog) error {
		var err error
		out, err = c.PublishSkillVersion(ctx, id, version)
		return err
	})
	return out, err
}

func (c transactionCatalog) PublishSkillVersion(ctx context.Context, id string, version int) (SkillVersion, error) {
	out, err := scanSkillVersion(c.tx.QueryRow(ctx, `UPDATE skill_versions SET status='PUBLISHED', published_at=COALESCE(published_at,$3)
		WHERE id=$1 AND version=$2
		RETURNING id,version,status,spec,created_by,created_at,published_at`, id, version, time.Now().UTC()))
	if err != nil {
		return SkillVersion{}, err
	}
	_, err = c.tx.Exec(ctx, `INSERT INTO skill_heads (id,published_version) VALUES ($1,$2)
		ON CONFLICT (id) DO UPDATE SET published_version=EXCLUDED.published_version`, id, version)
	return out, err
}

func (s *PostgresStore) GetSkillVersion(ctx context.Context, id string, version int) (_ SkillVersion, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return getSkillVersion(ctx, s.pool, id, version)
}

func (c transactionCatalog) GetSkillVersion(ctx context.Context, id string, version int) (SkillVersion, error) {
	return getSkillVersion(ctx, c.tx, id, version)
}

func getSkillVersion(ctx context.Context, query catalogQuery, id string, version int) (SkillVersion, error) {
	if version == 0 {
		return scanSkillVersion(query.QueryRow(ctx, `SELECT v.id,v.version,v.status,v.spec,v.created_by,v.created_at,v.published_at
			FROM skill_versions v JOIN skill_heads h ON h.id=v.id AND h.published_version=v.version
			WHERE v.id=$1`, id))
	}
	return scanSkillVersion(query.QueryRow(ctx, `SELECT id,version,status,spec,created_by,created_at,published_at
		FROM skill_versions WHERE id=$1 AND version=$2`, id, version))
}

func (s *PostgresStore) ListSkillVersions(ctx context.Context, id string) (_ []SkillVersion, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var rows pgx.Rows
	var err error
	if id != "" {
		rows, err = s.pool.Query(ctx, `SELECT id,version,status,spec,created_by,created_at,published_at
			FROM skill_versions WHERE id=$1 ORDER BY version`, id)
	} else {
		rows, err = s.pool.Query(ctx, `SELECT v.id,v.version,v.status,v.spec,v.created_by,v.created_at,v.published_at
			FROM skill_versions v JOIN skill_heads h ON h.id=v.id AND h.published_version=v.version
			ORDER BY v.id`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SkillVersion{}
	for rows.Next() {
		v, err := scanSkillVersion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *PostgresStore) SaveAgentVersion(ctx context.Context, spec core.AgentSpec, createdBy string) (out AgentVersion, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.writeCatalogTx(ctx, func(c transactionCatalog) error {
		var err error
		out, err = c.SaveAgentVersion(ctx, spec, createdBy)
		return err
	})
	return out, err
}

func (c transactionCatalog) SaveAgentVersion(ctx context.Context, spec core.AgentSpec, createdBy string) (AgentVersion, error) {
	if err := spec.Validate(); err != nil {
		return AgentVersion{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return AgentVersion{}, err
	}
	for _, ref := range spec.SkillRefs {
		var exists bool
		var err error
		if ref.Version == 0 {
			err = c.tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM skill_heads WHERE id=$1)", ref.ID).Scan(&exists)
		} else {
			err = c.tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM skill_versions WHERE id=$1 AND version=$2)", ref.ID, ref.Version).Scan(&exists)
		}
		if err != nil {
			return AgentVersion{}, err
		}
		if !exists {
			return AgentVersion{}, fmt.Errorf("%w: referenced skill %q not found", ErrInvalid, ref.ID)
		}
	}
	var next int
	if err := c.tx.QueryRow(ctx, "SELECT COALESCE(max(version),0)+1 FROM agent_versions WHERE id=$1", spec.ID).Scan(&next); err != nil {
		return AgentVersion{}, err
	}
	return scanAgentVersion(c.tx.QueryRow(ctx, `INSERT INTO agent_versions (id,version,status,spec,created_by,created_at)
		VALUES ($1,$2,'DRAFT',$3,$4,$5)
		RETURNING id,version,status,spec,created_by,created_at,published_at`,
		spec.ID, next, raw, createdBy, time.Now().UTC()))
}

func (s *PostgresStore) PublishAgentVersion(ctx context.Context, id string, version int) (out AgentVersion, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.writeCatalogTx(ctx, func(c transactionCatalog) error {
		var err error
		out, err = c.PublishAgentVersion(ctx, id, version)
		return err
	})
	return out, err
}

func (c transactionCatalog) PublishAgentVersion(ctx context.Context, id string, version int) (AgentVersion, error) {
	out, err := scanAgentVersion(c.tx.QueryRow(ctx, `UPDATE agent_versions SET status='PUBLISHED', published_at=COALESCE(published_at,$3)
		WHERE id=$1 AND version=$2
		RETURNING id,version,status,spec,created_by,created_at,published_at`, id, version, time.Now().UTC()))
	if err != nil {
		return AgentVersion{}, err
	}
	if _, err := c.tx.Exec(ctx, `INSERT INTO agent_heads (id,published_version) VALUES ($1,$2)
		ON CONFLICT (id) DO UPDATE SET published_version=EXCLUDED.published_version`, id, version); err != nil {
		return AgentVersion{}, err
	}
	return out, saveAgent(ctx, c.tx, agentVersionToRecord(out))
}

func (s *PostgresStore) GetAgentVersion(ctx context.Context, id string, version int) (_ AgentVersion, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return getAgentVersion(ctx, s.pool, id, version)
}

func (c transactionCatalog) GetAgentVersion(ctx context.Context, id string, version int) (AgentVersion, error) {
	return getAgentVersion(ctx, c.tx, id, version)
}

func getAgentVersion(ctx context.Context, query catalogQuery, id string, version int) (AgentVersion, error) {
	if version == 0 {
		return scanAgentVersion(query.QueryRow(ctx, `SELECT v.id,v.version,v.status,v.spec,v.created_by,v.created_at,v.published_at
			FROM agent_versions v JOIN agent_heads h ON h.id=v.id AND h.published_version=v.version
			WHERE v.id=$1`, id))
	}
	return scanAgentVersion(query.QueryRow(ctx, `SELECT id,version,status,spec,created_by,created_at,published_at
		FROM agent_versions WHERE id=$1 AND version=$2`, id, version))
}

func (s *PostgresStore) ListAgentVersions(ctx context.Context, id string) (_ []AgentVersion, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var rows pgx.Rows
	var err error
	if id != "" {
		rows, err = s.pool.Query(ctx, `SELECT id,version,status,spec,created_by,created_at,published_at
			FROM agent_versions WHERE id=$1 ORDER BY version`, id)
	} else {
		rows, err = s.pool.Query(ctx, `SELECT v.id,v.version,v.status,v.spec,v.created_by,v.created_at,v.published_at
			FROM agent_versions v JOIN agent_heads h ON h.id=v.id AND h.published_version=v.version
			ORDER BY v.id`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentVersion{}
	for rows.Next() {
		v, err := scanAgentVersion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
