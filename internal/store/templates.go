package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/jackc/pgx/v5"
)

type TemplateVersion struct {
	ID          string                    `json:"id"`
	Version     int                       `json:"version"`
	Status      string                    `json:"status"`
	Spec        core.WorkflowTemplateSpec `json:"spec"`
	Checksum    string                    `json:"checksum"`
	CreatedBy   string                    `json:"createdBy,omitempty"`
	CreatedAt   time.Time                 `json:"createdAt"`
	PublishedAt *time.Time                `json:"publishedAt,omitempty"`
}

type TemplateHead struct {
	ID              string    `json:"id"`
	CurrentVersion  int       `json:"currentVersion"`
	PreviousVersion int       `json:"previousVersion,omitempty"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

type TemplateInstance struct {
	ID                 string            `json:"id"`
	TemplateID         string            `json:"templateId"`
	TemplateVersion    int               `json:"templateVersion"`
	WorkflowID         string            `json:"workflowId"`
	Pinned             bool              `json:"pinned"`
	ConnectionBindings map[string]string `json:"connectionBindings,omitempty"`
	CreatedBy          string            `json:"createdBy,omitempty"`
	CreatedAt          time.Time         `json:"createdAt"`
	UpdatedAt          time.Time         `json:"updatedAt"`
}

type TemplateStore interface {
	SaveTemplateVersion(ctx context.Context, spec core.WorkflowTemplateSpec, createdBy string) (TemplateVersion, error)
	PublishTemplateVersion(ctx context.Context, id string, version int) (TemplateVersion, error)
	RollbackTemplate(ctx context.Context, id string, targetVersion int) (TemplateHead, error)
	ImportTemplateBundle(ctx context.Context, bundle core.TemplateBundle, createdBy string) (TemplateVersion, error)
	GetTemplateVersion(ctx context.Context, id string, version int) (TemplateVersion, error)
	ListTemplateVersions(ctx context.Context, id string) ([]TemplateVersion, error)
	GetTemplateHead(ctx context.Context, id string) (TemplateHead, error)
	ListTemplateHeads(ctx context.Context) ([]TemplateHead, error)
	SaveTemplateInstance(ctx context.Context, inst TemplateInstance) (TemplateInstance, error)
	GetTemplateInstance(ctx context.Context, id string) (TemplateInstance, error)
	GetTemplateInstanceByWorkflow(ctx context.Context, workflowID string) (TemplateInstance, error)
	ListTemplateInstances(ctx context.Context, templateID string) ([]TemplateInstance, error)
}

func cloneTemplateVersion(v TemplateVersion) TemplateVersion {
	raw, _ := json.Marshal(v)
	var out TemplateVersion
	_ = json.Unmarshal(raw, &out)
	return out
}

func cloneTemplateInstance(inst TemplateInstance) TemplateInstance {
	raw, _ := json.Marshal(inst)
	var out TemplateInstance
	_ = json.Unmarshal(raw, &out)
	return out
}

func (m *MemoryStore) SaveTemplateVersion(ctx context.Context, spec core.WorkflowTemplateSpec, createdBy string) (TemplateVersion, error) {
	if err := spec.Validate(); err != nil {
		return TemplateVersion{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	sum, err := core.ComputeTemplateChecksum(spec)
	if err != nil {
		return TemplateVersion{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return TemplateVersion{}, err
	}
	list := m.templateVersions[spec.ID]
	v := TemplateVersion{
		ID:        spec.ID,
		Version:   len(list) + 1,
		Status:    VersionDraft,
		Spec:      spec,
		Checksum:  sum,
		CreatedBy: createdBy,
		CreatedAt: time.Now().UTC(),
	}
	m.templateVersions[spec.ID] = append(list, cloneTemplateVersion(v))
	return cloneTemplateVersion(v), nil
}

func (m *MemoryStore) PublishTemplateVersion(ctx context.Context, id string, version int) (TemplateVersion, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return TemplateVersion{}, err
	}
	list := m.templateVersions[id]
	if version < 1 || version > len(list) {
		return TemplateVersion{}, ErrNotFound
	}
	now := time.Now().UTC()
	v := list[version-1]
	v.Status = VersionPublished
	if v.PublishedAt == nil {
		v.PublishedAt = &now
	}
	list[version-1] = v
	prev := m.templateHeads[id].CurrentVersion
	if prev == version {
		prev = m.templateHeads[id].PreviousVersion
	}
	m.templateHeads[id] = TemplateHead{
		ID:              id,
		CurrentVersion:  version,
		PreviousVersion: prev,
		UpdatedAt:       now,
	}
	return cloneTemplateVersion(v), nil
}

func (m *MemoryStore) RollbackTemplate(ctx context.Context, id string, targetVersion int) (TemplateHead, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return TemplateHead{}, err
	}
	head, ok := m.templateHeads[id]
	if !ok {
		return TemplateHead{}, ErrNotFound
	}
	if targetVersion == 0 {
		targetVersion = head.PreviousVersion
	}
	if targetVersion < 1 {
		return TemplateHead{}, fmt.Errorf("%w: no previous published version to roll back to", ErrInvalid)
	}
	list := m.templateVersions[id]
	if targetVersion > len(list) || list[targetVersion-1].Status != VersionPublished {
		return TemplateHead{}, fmt.Errorf("%w: rollback target version %d is not published", ErrInvalid, targetVersion)
	}
	now := time.Now().UTC()
	prev := head.CurrentVersion
	if prev == targetVersion {
		prev = head.PreviousVersion
	}
	next := TemplateHead{
		ID:              id,
		CurrentVersion:  targetVersion,
		PreviousVersion: prev,
		UpdatedAt:       now,
	}
	m.templateHeads[id] = next
	return next, nil
}

func (m *MemoryStore) ImportTemplateBundle(ctx context.Context, bundle core.TemplateBundle, createdBy string) (TemplateVersion, error) {
	if err := bundle.Validate(); err != nil {
		return TemplateVersion{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return TemplateVersion{}, err
	}
	id := bundle.Spec.ID
	list := m.templateVersions[id]
	for _, existing := range list {
		if existing.Version == bundle.Version {
			if strings.EqualFold(existing.Checksum, bundle.Checksum) {
				return cloneTemplateVersion(existing), nil
			}
			return TemplateVersion{}, fmt.Errorf("%w: template %q version %d already exists with different checksum", ErrConflict, id, bundle.Version)
		}
	}
	// Preserve imported bundle version number even if gaps exist by extending list or sorting.
	now := time.Now().UTC()
	v := TemplateVersion{
		ID:          id,
		Version:     bundle.Version,
		Status:      VersionPublished,
		Spec:        bundle.Spec,
		Checksum:    strings.ToLower(bundle.Checksum),
		CreatedBy:   createdBy,
		CreatedAt:   now,
		PublishedAt: &now,
	}
	for len(list) < bundle.Version {
		list = append(list, TemplateVersion{})
	}
	list[bundle.Version-1] = cloneTemplateVersion(v)
	m.templateVersions[id] = list
	head := m.templateHeads[id]
	if bundle.Version > head.CurrentVersion {
		m.templateHeads[id] = TemplateHead{
			ID:              id,
			CurrentVersion:  bundle.Version,
			PreviousVersion: head.CurrentVersion,
			UpdatedAt:       now,
		}
	}
	return cloneTemplateVersion(v), nil
}

func (m *MemoryStore) GetTemplateVersion(ctx context.Context, id string, version int) (TemplateVersion, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return TemplateVersion{}, err
	}
	if version == 0 {
		head, ok := m.templateHeads[id]
		if !ok || head.CurrentVersion < 1 {
			return TemplateVersion{}, ErrNotFound
		}
		version = head.CurrentVersion
	}
	list := m.templateVersions[id]
	if version < 1 || version > len(list) || list[version-1].Version == 0 {
		return TemplateVersion{}, ErrNotFound
	}
	return cloneTemplateVersion(list[version-1]), nil
}

func (m *MemoryStore) ListTemplateVersions(ctx context.Context, id string) ([]TemplateVersion, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := []TemplateVersion{}
	appendID := func(tid string) {
		for _, v := range m.templateVersions[tid] {
			if v.Version > 0 {
				out = append(out, cloneTemplateVersion(v))
			}
		}
	}
	if id != "" {
		appendID(id)
	} else {
		for tid := range m.templateVersions {
			appendID(tid)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID == out[j].ID {
			return out[i].Version < out[j].Version
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) GetTemplateHead(ctx context.Context, id string) (TemplateHead, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return TemplateHead{}, err
	}
	head, ok := m.templateHeads[id]
	if !ok {
		return TemplateHead{}, ErrNotFound
	}
	return head, nil
}

func (m *MemoryStore) ListTemplateHeads(ctx context.Context) ([]TemplateHead, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]TemplateHead, 0, len(m.templateHeads))
	for _, h := range m.templateHeads {
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *MemoryStore) SaveTemplateInstance(ctx context.Context, inst TemplateInstance) (TemplateInstance, error) {
	if strings.TrimSpace(inst.ID) == "" || strings.TrimSpace(inst.TemplateID) == "" || inst.TemplateVersion < 1 || strings.TrimSpace(inst.WorkflowID) == "" {
		return TemplateInstance{}, fmt.Errorf("%w: id, templateId, templateVersion, and workflowId are required", ErrInvalid)
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return TemplateInstance{}, err
	}
	list := m.templateVersions[inst.TemplateID]
	if inst.TemplateVersion > len(list) || list[inst.TemplateVersion-1].Version == 0 {
		return TemplateInstance{}, fmt.Errorf("%w: template %q version %d not found", ErrNotFound, inst.TemplateID, inst.TemplateVersion)
	}
	for otherID, existing := range m.templateInstances {
		if existing.WorkflowID == inst.WorkflowID && otherID != inst.ID {
			return TemplateInstance{}, fmt.Errorf("%w: workflow %q is already bound to template instance %q", ErrConflict, inst.WorkflowID, otherID)
		}
	}
	now := time.Now().UTC()
	if prev, ok := m.templateInstances[inst.ID]; ok {
		inst.CreatedAt = prev.CreatedAt
		if inst.CreatedBy == "" {
			inst.CreatedBy = prev.CreatedBy
		}
	} else {
		inst.CreatedAt = now
	}
	inst.UpdatedAt = now
	cp := cloneTemplateInstance(inst)
	m.templateInstances[inst.ID] = cp
	return cloneTemplateInstance(cp), nil
}

func (m *MemoryStore) GetTemplateInstance(ctx context.Context, id string) (TemplateInstance, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return TemplateInstance{}, err
	}
	inst, ok := m.templateInstances[id]
	if !ok {
		return TemplateInstance{}, ErrNotFound
	}
	return cloneTemplateInstance(inst), nil
}

func (m *MemoryStore) GetTemplateInstanceByWorkflow(ctx context.Context, workflowID string) (TemplateInstance, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return TemplateInstance{}, err
	}
	for _, inst := range m.templateInstances {
		if inst.WorkflowID == workflowID {
			return cloneTemplateInstance(inst), nil
		}
	}
	return TemplateInstance{}, ErrNotFound
}

func (m *MemoryStore) ListTemplateInstances(ctx context.Context, templateID string) ([]TemplateInstance, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := []TemplateInstance{}
	for _, inst := range m.templateInstances {
		if templateID == "" || inst.TemplateID == templateID {
			out = append(out, cloneTemplateInstance(inst))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// --- PostgreSQL implementation ---

func scanTemplateVersion(row pgx.Row) (TemplateVersion, error) {
	var v TemplateVersion
	var raw []byte
	if err := row.Scan(&v.ID, &v.Version, &v.Status, &raw, &v.Checksum, &v.CreatedBy, &v.CreatedAt, &v.PublishedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return TemplateVersion{}, ErrNotFound
		}
		return TemplateVersion{}, err
	}
	return v, json.Unmarshal(raw, &v.Spec)
}

func scanTemplateInstance(row pgx.Row) (TemplateInstance, error) {
	var inst TemplateInstance
	var raw []byte
	if err := row.Scan(&inst.ID, &inst.TemplateID, &inst.TemplateVersion, &inst.WorkflowID, &inst.Pinned, &raw, &inst.CreatedBy, &inst.CreatedAt, &inst.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return TemplateInstance{}, ErrNotFound
		}
		return TemplateInstance{}, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &inst.ConnectionBindings); err != nil {
			return TemplateInstance{}, err
		}
	}
	return inst, nil
}

func (s *PostgresStore) SaveTemplateVersion(ctx context.Context, spec core.WorkflowTemplateSpec, createdBy string) (out TemplateVersion, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if err := spec.Validate(); err != nil {
		return TemplateVersion{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	sum, err := core.ComputeTemplateChecksum(spec)
	if err != nil {
		return TemplateVersion{}, err
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return TemplateVersion{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = s.writeTx(ctx, func(tx pgx.Tx) error {
		var next int
		if err := tx.QueryRow(ctx, `SELECT COALESCE(max(version),0)+1 FROM template_versions WHERE id=$1`, spec.ID).Scan(&next); err != nil {
			return err
		}
		var scanErr error
		out, scanErr = scanTemplateVersion(tx.QueryRow(ctx, `INSERT INTO template_versions (id,version,status,spec,checksum,created_by,created_at)
			VALUES ($1,$2,'DRAFT',$3,$4,$5,$6)
			RETURNING id,version,status,spec,checksum,created_by,created_at,published_at`,
			spec.ID, next, raw, sum, createdBy, time.Now().UTC()))
		return scanErr
	})
	return out, err
}

func (s *PostgresStore) PublishTemplateVersion(ctx context.Context, id string, version int) (out TemplateVersion, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		now := time.Now().UTC()
		var scanErr error
		out, scanErr = scanTemplateVersion(tx.QueryRow(ctx, `UPDATE template_versions
			SET status='PUBLISHED', published_at=COALESCE(published_at,$3)
			WHERE id=$1 AND version=$2
			RETURNING id,version,status,spec,checksum,created_by,created_at,published_at`, id, version, now))
		if scanErr != nil {
			return scanErr
		}
		var cur, prev int
		err := tx.QueryRow(ctx, `SELECT current_version, previous_version FROM template_heads WHERE id=$1 FOR UPDATE`, id).Scan(&cur, &prev)
		if errors.Is(err, pgx.ErrNoRows) {
			_, err = tx.Exec(ctx, `INSERT INTO template_heads (id,current_version,previous_version,updated_at) VALUES ($1,$2,0,$3)`, id, version, now)
			return err
		}
		if err != nil {
			return err
		}
		nextPrev := cur
		if cur == version {
			nextPrev = prev
		}
		_, err = tx.Exec(ctx, `UPDATE template_heads SET current_version=$2, previous_version=$3, updated_at=$4 WHERE id=$1`, id, version, nextPrev, now)
		return err
	})
	return out, err
}

func (s *PostgresStore) RollbackTemplate(ctx context.Context, id string, targetVersion int) (out TemplateHead, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		var cur, prev int
		if err := tx.QueryRow(ctx, `SELECT current_version, previous_version FROM template_heads WHERE id=$1 FOR UPDATE`, id).Scan(&cur, &prev); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if targetVersion == 0 {
			targetVersion = prev
		}
		if targetVersion < 1 {
			return fmt.Errorf("%w: no previous published version to roll back to", ErrInvalid)
		}
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM template_versions WHERE id=$1 AND version=$2`, id, targetVersion).Scan(&status); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: rollback target version %d not found", ErrInvalid, targetVersion)
			}
			return err
		}
		if status != VersionPublished {
			return fmt.Errorf("%w: rollback target version %d is not published", ErrInvalid, targetVersion)
		}
		nextPrev := cur
		if cur == targetVersion {
			nextPrev = prev
		}
		now := time.Now().UTC()
		_, err := tx.Exec(ctx, `UPDATE template_heads SET current_version=$2, previous_version=$3, updated_at=$4 WHERE id=$1`, id, targetVersion, nextPrev, now)
		if err != nil {
			return err
		}
		out = TemplateHead{ID: id, CurrentVersion: targetVersion, PreviousVersion: nextPrev, UpdatedAt: now}
		return nil
	})
	return out, err
}

func (s *PostgresStore) ImportTemplateBundle(ctx context.Context, bundle core.TemplateBundle, createdBy string) (out TemplateVersion, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if err := bundle.Validate(); err != nil {
		return TemplateVersion{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	raw, err := json.Marshal(bundle.Spec)
	if err != nil {
		return TemplateVersion{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = s.writeTx(ctx, func(tx pgx.Tx) error {
		existing, gErr := scanTemplateVersion(tx.QueryRow(ctx, `SELECT id,version,status,spec,checksum,created_by,created_at,published_at
			FROM template_versions WHERE id=$1 AND version=$2`, bundle.Spec.ID, bundle.Version))
		if gErr == nil {
			if strings.EqualFold(existing.Checksum, bundle.Checksum) {
				out = existing
				return nil
			}
			return fmt.Errorf("%w: template %q version %d already exists with different checksum", ErrConflict, bundle.Spec.ID, bundle.Version)
		}
		if !errors.Is(gErr, ErrNotFound) {
			return gErr
		}
		now := time.Now().UTC()
		var scanErr error
		out, scanErr = scanTemplateVersion(tx.QueryRow(ctx, `INSERT INTO template_versions (id,version,status,spec,checksum,created_by,created_at,published_at)
			VALUES ($1,$2,'PUBLISHED',$3,$4,$5,$6,$6)
			RETURNING id,version,status,spec,checksum,created_by,created_at,published_at`,
			bundle.Spec.ID, bundle.Version, raw, strings.ToLower(bundle.Checksum), createdBy, now))
		if scanErr != nil {
			return scanErr
		}
		var cur int
		hErr := tx.QueryRow(ctx, `SELECT current_version FROM template_heads WHERE id=$1 FOR UPDATE`, bundle.Spec.ID).Scan(&cur)
		if errors.Is(hErr, pgx.ErrNoRows) {
			_, hErr = tx.Exec(ctx, `INSERT INTO template_heads (id,current_version,previous_version,updated_at) VALUES ($1,$2,0,$3)`, bundle.Spec.ID, bundle.Version, now)
			return hErr
		}
		if hErr != nil {
			return hErr
		}
		if bundle.Version > cur {
			_, hErr = tx.Exec(ctx, `UPDATE template_heads SET current_version=$2, previous_version=$3, updated_at=$4 WHERE id=$1`, bundle.Spec.ID, bundle.Version, cur, now)
		}
		return hErr
	})
	return out, err
}

func (s *PostgresStore) GetTemplateVersion(ctx context.Context, id string, version int) (_ TemplateVersion, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if version == 0 {
		return scanTemplateVersion(s.pool.QueryRow(ctx, `SELECT v.id,v.version,v.status,v.spec,v.checksum,v.created_by,v.created_at,v.published_at
			FROM template_versions v JOIN template_heads h ON h.id=v.id AND h.current_version=v.version
			WHERE v.id=$1`, id))
	}
	return scanTemplateVersion(s.pool.QueryRow(ctx, `SELECT id,version,status,spec,checksum,created_by,created_at,published_at
		FROM template_versions WHERE id=$1 AND version=$2`, id, version))
}

func (s *PostgresStore) ListTemplateVersions(ctx context.Context, id string) (_ []TemplateVersion, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var rows pgx.Rows
	var err error
	if id != "" {
		rows, err = s.pool.Query(ctx, `SELECT id,version,status,spec,checksum,created_by,created_at,published_at FROM template_versions WHERE id=$1 ORDER BY version`, id)
	} else {
		rows, err = s.pool.Query(ctx, `SELECT id,version,status,spec,checksum,created_by,created_at,published_at FROM template_versions ORDER BY id, version`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TemplateVersion{}
	for rows.Next() {
		v, sErr := scanTemplateVersion(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *PostgresStore) GetTemplateHead(ctx context.Context, id string) (out TemplateHead, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.pool.QueryRow(ctx, `SELECT id,current_version,previous_version,updated_at FROM template_heads WHERE id=$1`, id).
		Scan(&out.ID, &out.CurrentVersion, &out.PreviousVersion, &out.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return TemplateHead{}, ErrNotFound
	}
	return out, err
}

func (s *PostgresStore) ListTemplateHeads(ctx context.Context) (_ []TemplateHead, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT id,current_version,previous_version,updated_at FROM template_heads ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TemplateHead{}
	for rows.Next() {
		var h TemplateHead
		if err := rows.Scan(&h.ID, &h.CurrentVersion, &h.PreviousVersion, &h.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *PostgresStore) SaveTemplateInstance(ctx context.Context, inst TemplateInstance) (out TemplateInstance, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if strings.TrimSpace(inst.ID) == "" || strings.TrimSpace(inst.TemplateID) == "" || inst.TemplateVersion < 1 || strings.TrimSpace(inst.WorkflowID) == "" {
		return TemplateInstance{}, fmt.Errorf("%w: id, templateId, templateVersion, and workflowId are required", ErrInvalid)
	}
	bindings := inst.ConnectionBindings
	if bindings == nil {
		bindings = map[string]string{}
	}
	raw, err := json.Marshal(bindings)
	if err != nil {
		return TemplateInstance{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	now := time.Now().UTC()
	out, err = scanTemplateInstance(s.pool.QueryRow(ctx, `INSERT INTO template_instances (id,template_id,template_version,workflow_id,pinned,connection_bindings,created_by,created_at,updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$8)
		ON CONFLICT (id) DO UPDATE SET
			template_id=EXCLUDED.template_id,
			template_version=EXCLUDED.template_version,
			workflow_id=EXCLUDED.workflow_id,
			pinned=EXCLUDED.pinned,
			connection_bindings=EXCLUDED.connection_bindings,
			updated_at=EXCLUDED.updated_at
		RETURNING id,template_id,template_version,workflow_id,pinned,connection_bindings,created_by,created_at,updated_at`,
		inst.ID, inst.TemplateID, inst.TemplateVersion, inst.WorkflowID, inst.Pinned, raw, inst.CreatedBy, now))
	return out, err
}

func (s *PostgresStore) GetTemplateInstance(ctx context.Context, id string) (_ TemplateInstance, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanTemplateInstance(s.pool.QueryRow(ctx, `SELECT id,template_id,template_version,workflow_id,pinned,connection_bindings,created_by,created_at,updated_at
		FROM template_instances WHERE id=$1`, id))
}

func (s *PostgresStore) GetTemplateInstanceByWorkflow(ctx context.Context, workflowID string) (_ TemplateInstance, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanTemplateInstance(s.pool.QueryRow(ctx, `SELECT id,template_id,template_version,workflow_id,pinned,connection_bindings,created_by,created_at,updated_at
		FROM template_instances WHERE workflow_id=$1`, workflowID))
}

func (s *PostgresStore) ListTemplateInstances(ctx context.Context, templateID string) (_ []TemplateInstance, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var rows pgx.Rows
	var err error
	if templateID != "" {
		rows, err = s.pool.Query(ctx, `SELECT id,template_id,template_version,workflow_id,pinned,connection_bindings,created_by,created_at,updated_at FROM template_instances WHERE template_id=$1 ORDER BY id`, templateID)
	} else {
		rows, err = s.pool.Query(ctx, `SELECT id,template_id,template_version,workflow_id,pinned,connection_bindings,created_by,created_at,updated_at FROM template_instances ORDER BY id`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TemplateInstance{}
	for rows.Next() {
		inst, sErr := scanTemplateInstance(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, inst)
	}
	return out, rows.Err()
}

