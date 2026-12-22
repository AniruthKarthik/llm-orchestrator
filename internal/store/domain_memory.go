package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/jackc/pgx/v5"
)

const MaxMemoryDataBytes = 64 << 10

var ErrMemoryExists = fmt.Errorf("%w: memory key in use", ErrConflict)

type DomainMemoryStore interface {
	PutMemory(ctx context.Context, rec core.MemoryRecord, expectedVersion int) (core.MemoryRecord, error)
	GetMemory(ctx context.Context, id string) (core.MemoryRecord, error)
	ListMemories(ctx context.Context, q core.MemoryQuery) ([]core.MemoryRecord, error)
	DeleteMemory(ctx context.Context, id string) error
	PruneExpiredMemories(ctx context.Context, now time.Time) (int, error)
}

func validateMemoryRecord(rec *core.MemoryRecord, workspace string, expectedVersion int, now time.Time) ([]byte, []byte, []byte, error) {
	rec.Scope = strings.ToLower(strings.TrimSpace(rec.Scope))
	switch rec.Scope {
	case core.MemoryScopeWorkspace:
		rec.ScopeID = ""
	case core.MemoryScopeAgent:
		rec.ScopeID = strings.TrimSpace(rec.ScopeID)
		if rec.ScopeID == "" || len(rec.ScopeID) > 128 || strings.ContainsAny(rec.ScopeID, " \r\n\t\x00") {
			return nil, nil, nil, fmt.Errorf("%w: agent-scoped memory requires valid scopeId", ErrInvalid)
		}
	default:
		return nil, nil, nil, fmt.Errorf("%w: invalid memory scope %q", ErrInvalid, rec.Scope)
	}
	rec.Kind = strings.ToLower(strings.TrimSpace(rec.Kind))
	switch rec.Kind {
	case core.MemoryKindResearch, core.MemoryKindContact, core.MemoryKindDecision, core.MemoryKindNote:
	default:
		return nil, nil, nil, fmt.Errorf("%w: invalid memory kind %q", ErrInvalid, rec.Kind)
	}
	rec.Key = strings.TrimSpace(rec.Key)
	if rec.Key == "" || len(rec.Key) > 256 || strings.ContainsAny(rec.Key, "\r\n\x00") {
		return nil, nil, nil, fmt.Errorf("%w: invalid memory key", ErrInvalid)
	}
	if expectedVersion < 0 {
		return nil, nil, nil, fmt.Errorf("%w: expectedVersion cannot be negative", ErrInvalid)
	}
	if rec.Data == nil {
		return nil, nil, nil, fmt.Errorf("%w: memory data object is required", ErrInvalid)
	}
	dataRaw, err := json.Marshal(rec.Data)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%w: memory data is not JSON-serializable", ErrInvalid)
	}
	if len(dataRaw) > MaxMemoryDataBytes {
		return nil, nil, nil, fmt.Errorf("%w: memory data exceeds %d bytes", ErrInvalid, MaxMemoryDataBytes)
	}
	if rec.ExpiresAt != nil && !rec.ExpiresAt.After(now) {
		return nil, nil, nil, fmt.Errorf("%w: expiresAt must be in the future", ErrInvalid)
	}
	tags := make([]string, 0, len(rec.Tags))
	for _, t := range rec.Tags {
		t = strings.TrimSpace(t)
		if t != "" && !slices.Contains(tags, t) {
			tags = append(tags, t)
		}
	}
	rec.Tags = tags
	tagsRaw, _ := json.Marshal(nonNilStrings(rec.Tags))
	provRaw, _ := json.Marshal(rec.Provenance)
	// Go's encoding/json emits map keys sorted deterministically, producing a stable content hash.
	sum := sha256.Sum256(dataRaw)
	rec.DedupeHash = hex.EncodeToString(sum[:])
	rec.WorkspaceID = workspace
	return dataRaw, tagsRaw, provRaw, nil
}

func isMemoryExpired(rec core.MemoryRecord, now time.Time) bool {
	return rec.ExpiresAt != nil && !now.Before(*rec.ExpiresAt)
}

func cloneMemoryRecord(rec core.MemoryRecord) core.MemoryRecord {
	rec.Tags = append([]string(nil), rec.Tags...)
	rec.ExpiresAt = copyTime(rec.ExpiresAt)
	if rec.Data != nil {
		raw, _ := json.Marshal(rec.Data)
		var cp map[string]any
		_ = json.Unmarshal(raw, &cp)
		rec.Data = cp
	}
	return rec
}

func matchesMemoryQuery(rec core.MemoryRecord, q core.MemoryQuery, now time.Time) bool {
	if !q.IncludeExpired && isMemoryExpired(rec, now) {
		return false
	}
	switch q.Scope {
	case core.MemoryScopeWorkspace:
		if rec.Scope != core.MemoryScopeWorkspace {
			return false
		}
	case core.MemoryScopeAgent:
		if rec.Scope != core.MemoryScopeAgent {
			return false
		}
		if q.ScopeID != "" && rec.ScopeID != q.ScopeID {
			return false
		}
		if !q.IncludePrivate && (q.CallerAgentID == "" || rec.ScopeID != q.CallerAgentID) {
			return false
		}
	default:
		// Combined view: workspace-shared plus strictly caller's own agent-private records (or all for admin).
		if rec.Scope == core.MemoryScopeAgent && !q.IncludePrivate && (q.CallerAgentID == "" || rec.ScopeID != q.CallerAgentID) {
			return false
		}
	}
	if q.Kind != "" && rec.Kind != strings.ToLower(strings.TrimSpace(q.Kind)) {
		return false
	}
	if q.Key != "" && rec.Key != strings.TrimSpace(q.Key) {
		return false
	}
	if q.Tag != "" && !slices.Contains(rec.Tags, strings.TrimSpace(q.Tag)) {
		return false
	}
	if q.DedupeHash != "" && rec.DedupeHash != strings.TrimSpace(q.DedupeHash) {
		return false
	}
	return true
}

func (m *MemoryStore) PutMemory(ctx context.Context, rec core.MemoryRecord, expectedVersion int) (core.MemoryRecord, error) {
	now := time.Now().UTC()
	if _, _, _, err := validateMemoryRecord(&rec, m.WorkspaceID(), expectedVersion, now); err != nil {
		return core.MemoryRecord{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return core.MemoryRecord{}, err
	}
	var existing *core.MemoryRecord
	for _, cur := range m.domainMemories {
		if cur.Scope == rec.Scope && cur.ScopeID == rec.ScopeID && cur.Kind == rec.Kind && cur.Key == rec.Key {
			c := cur
			existing = &c
			break
		}
	}
	if expectedVersion == 0 {
		if existing != nil && !isMemoryExpired(*existing, now) {
			return core.MemoryRecord{}, fmt.Errorf("%w: memory record %s/%s already exists at version %d", ErrMemoryExists, rec.Kind, rec.Key, existing.Version)
		}
		if rec.ID == "" {
			rec.ID = core.NewID()
		}
		if existing != nil {
			rec.ID = existing.ID
			rec.Version = existing.Version + 1
		} else {
			rec.Version = 1
		}
		rec.CreatedAt = now
		rec.UpdatedAt = now
	} else {
		if existing == nil || isMemoryExpired(*existing, now) {
			return core.MemoryRecord{}, fmt.Errorf("%w: memory record %s/%s not found", ErrNotFound, rec.Kind, rec.Key)
		}
		if existing.Version != expectedVersion {
			return core.MemoryRecord{}, fmt.Errorf("%w: memory version conflict: expected %d, current %d", ErrConflict, expectedVersion, existing.Version)
		}
		rec.ID = existing.ID
		rec.Version = existing.Version + 1
		rec.CreatedAt = existing.CreatedAt
		rec.UpdatedAt = now
	}
	m.domainMemories[rec.ID] = cloneMemoryRecord(rec)
	return cloneMemoryRecord(rec), nil
}

func (m *MemoryStore) GetMemory(ctx context.Context, id string) (core.MemoryRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return core.MemoryRecord{}, err
	}
	rec, ok := m.domainMemories[strings.TrimSpace(id)]
	if !ok || isMemoryExpired(rec, time.Now().UTC()) {
		return core.MemoryRecord{}, ErrNotFound
	}
	return cloneMemoryRecord(rec), nil
}

func (m *MemoryStore) ListMemories(ctx context.Context, q core.MemoryQuery) ([]core.MemoryRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	q.Scope = strings.ToLower(strings.TrimSpace(q.Scope))
	now := time.Now().UTC()
	out := []core.MemoryRecord{}
	for _, rec := range m.domainMemories {
		if matchesMemoryQuery(rec, q, now) {
			out = append(out, cloneMemoryRecord(rec))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	limit := q.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) DeleteMemory(ctx context.Context, id string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if _, ok := m.domainMemories[id]; !ok {
		return ErrNotFound
	}
	delete(m.domainMemories, id)
	return nil
}

func (m *MemoryStore) PruneExpiredMemories(ctx context.Context, now time.Time) (int, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	n := 0
	for id, rec := range m.domainMemories {
		if isMemoryExpired(rec, now) {
			delete(m.domainMemories, id)
			n++
		}
	}
	return n, nil
}

func scanDomainMemory(row pgx.Row, workspace string) (core.MemoryRecord, error) {
	var rec core.MemoryRecord
	var dataRaw, tagsRaw, provRaw []byte
	if err := row.Scan(
		&rec.ID, &rec.Scope, &rec.ScopeID, &rec.Kind, &rec.Key, &rec.Version,
		&dataRaw, &tagsRaw, &provRaw, &rec.DedupeHash,
		&rec.CreatedAt, &rec.UpdatedAt, &rec.ExpiresAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return core.MemoryRecord{}, ErrNotFound
		}
		return core.MemoryRecord{}, err
	}
	rec.WorkspaceID = workspace
	_ = json.Unmarshal(dataRaw, &rec.Data)
	_ = json.Unmarshal(tagsRaw, &rec.Tags)
	_ = json.Unmarshal(provRaw, &rec.Provenance)
	return rec, nil
}

func (s *PostgresStore) PutMemory(ctx context.Context, rec core.MemoryRecord, expectedVersion int) (_ core.MemoryRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	now := time.Now().UTC()
	dataRaw, tagsRaw, provRaw, err := validateMemoryRecord(&rec, s.WorkspaceID(), expectedVersion, now)
	if err != nil {
		return core.MemoryRecord{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var saved core.MemoryRecord
	err = s.writeTx(ctx, func(tx pgx.Tx) error {
		cur, gErr := scanDomainMemory(tx.QueryRow(ctx, `SELECT id, scope, scope_id, kind, record_key, version, data, tags, provenance, dedupe_hash, created_at, updated_at, expires_at
			FROM domain_memories WHERE scope=$1 AND scope_id=$2 AND kind=$3 AND record_key=$4 FOR UPDATE`,
			rec.Scope, rec.ScopeID, rec.Kind, rec.Key), s.WorkspaceID())
		if gErr != nil && !errors.Is(gErr, ErrNotFound) {
			return gErr
		}
		exists := gErr == nil
		if expectedVersion == 0 {
			if exists && !isMemoryExpired(cur, now) {
				return fmt.Errorf("%w: memory record %s/%s already exists at version %d", ErrMemoryExists, rec.Kind, rec.Key, cur.Version)
			}
			if !exists {
				if rec.ID == "" {
					rec.ID = core.NewID()
				}
				saved, err = scanDomainMemory(tx.QueryRow(ctx, `INSERT INTO domain_memories
					(id, scope, scope_id, kind, record_key, version, data, tags, provenance, dedupe_hash, created_at, updated_at, expires_at)
					VALUES ($1,$2,$3,$4,$5,1,$6::jsonb,$7::jsonb,$8::jsonb,$9,$10,$10,$11)
					ON CONFLICT (scope,scope_id,kind,record_key) DO NOTHING
					RETURNING id, scope, scope_id, kind, record_key, version, data, tags, provenance, dedupe_hash, created_at, updated_at, expires_at`,
					rec.ID, rec.Scope, rec.ScopeID, rec.Kind, rec.Key, dataRaw, tagsRaw, provRaw, rec.DedupeHash, now, rec.ExpiresAt), s.WorkspaceID())
				if errors.Is(err, ErrNotFound) {
					return ErrMemoryExists
				}
				return err
			}
			saved, err = scanDomainMemory(tx.QueryRow(ctx, `UPDATE domain_memories
				SET version=$2, data=$3::jsonb, tags=$4::jsonb, provenance=$5::jsonb, dedupe_hash=$6, created_at=$7, updated_at=$7, expires_at=$8
				WHERE id=$1
				RETURNING id, scope, scope_id, kind, record_key, version, data, tags, provenance, dedupe_hash, created_at, updated_at, expires_at`,
				cur.ID, cur.Version+1, dataRaw, tagsRaw, provRaw, rec.DedupeHash, now, rec.ExpiresAt), s.WorkspaceID())
			return err
		}
		if !exists || isMemoryExpired(cur, now) {
			return fmt.Errorf("%w: memory record %s/%s not found", ErrNotFound, rec.Kind, rec.Key)
		}
		if cur.Version != expectedVersion {
			return fmt.Errorf("%w: memory version conflict: expected %d, current %d", ErrConflict, expectedVersion, cur.Version)
		}
		saved, err = scanDomainMemory(tx.QueryRow(ctx, `UPDATE domain_memories
			SET version=$2, data=$3::jsonb, tags=$4::jsonb, provenance=$5::jsonb, dedupe_hash=$6, updated_at=$7, expires_at=$8
			WHERE id=$1
			RETURNING id, scope, scope_id, kind, record_key, version, data, tags, provenance, dedupe_hash, created_at, updated_at, expires_at`,
			cur.ID, cur.Version+1, dataRaw, tagsRaw, provRaw, rec.DedupeHash, now, rec.ExpiresAt), s.WorkspaceID())
		return err
	})
	return saved, err
}

func (s *PostgresStore) GetMemory(ctx context.Context, id string) (_ core.MemoryRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rec, err := scanDomainMemory(s.pool.QueryRow(ctx, `SELECT id, scope, scope_id, kind, record_key, version, data, tags, provenance, dedupe_hash, created_at, updated_at, expires_at
		FROM domain_memories WHERE id=$1`, strings.TrimSpace(id)), s.WorkspaceID())
	if err != nil {
		return core.MemoryRecord{}, err
	}
	if isMemoryExpired(rec, time.Now().UTC()) {
		return core.MemoryRecord{}, ErrNotFound
	}
	return rec, nil
}

func (s *PostgresStore) ListMemories(ctx context.Context, q core.MemoryQuery) (_ []core.MemoryRecord, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	q.Scope = strings.ToLower(strings.TrimSpace(q.Scope))
	now := time.Now().UTC()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT id, scope, scope_id, kind, record_key, version, data, tags, provenance, dedupe_hash, created_at, updated_at, expires_at
		FROM domain_memories
		WHERE ($1='' OR scope=$1) AND ($2='' OR kind=$2) AND ($3='' OR record_key=$3) AND ($4='' OR dedupe_hash=$4)
		ORDER BY updated_at DESC, id ASC`,
		q.Scope, strings.ToLower(strings.TrimSpace(q.Kind)), strings.TrimSpace(q.Key), strings.TrimSpace(q.DedupeHash))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	limit := q.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	out := []core.MemoryRecord{}
	for rows.Next() {
		rec, err := scanDomainMemory(rows, s.WorkspaceID())
		if err != nil {
			return nil, err
		}
		if matchesMemoryQuery(rec, q, now) {
			out = append(out, rec)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, rows.Err()
}

func (s *PostgresStore) DeleteMemory(ctx context.Context, id string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM domain_memories WHERE id=$1`, strings.TrimSpace(id))
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

func (s *PostgresStore) PruneExpiredMemories(ctx context.Context, now time.Time) (_ int, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var n int
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM domain_memories WHERE expires_at IS NOT NULL AND expires_at <= $1`, now)
		if err == nil {
			n = int(tag.RowsAffected())
		}
		return err
	})
	return n, err
}
