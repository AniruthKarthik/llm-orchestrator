package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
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
	InstantiateTemplate(ctx context.Context, inst TemplateInstance, def Definition) (TemplateInstance, error)
	UpgradeTemplate(ctx context.Context, expected, inst TemplateInstance, def Definition, actor string) (TemplateInstance, error)
	SetTemplateInstancePinned(ctx context.Context, id string, pinned bool) (TemplateInstance, error)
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
	if err := validateTemplateInstance(inst); err != nil {
		return TemplateInstance{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return TemplateInstance{}, err
	}
	prepared, err := m.prepareTemplateInstanceLocked(inst)
	if err != nil {
		return TemplateInstance{}, err
	}
	m.templateInstances[prepared.ID] = prepared
	return cloneTemplateInstance(prepared), nil
}

func validateTemplateInstance(inst TemplateInstance) error {
	if strings.TrimSpace(inst.ID) == "" || strings.TrimSpace(inst.TemplateID) == "" || inst.TemplateVersion < 1 || strings.TrimSpace(inst.WorkflowID) == "" {
		return fmt.Errorf("%w: id, templateId, templateVersion, and workflowId are required", ErrInvalid)
	}
	return nil
}

func (m *MemoryStore) prepareTemplateInstanceLocked(inst TemplateInstance) (TemplateInstance, error) {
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
	return cloneTemplateInstance(inst), nil
}

type templateCatalog interface {
	GetSkillVersion(context.Context, string, int) (SkillVersion, error)
	SaveSkillVersion(context.Context, core.SkillSpec, string) (SkillVersion, error)
	PublishSkillVersion(context.Context, string, int) (SkillVersion, error)
	GetAgentVersion(context.Context, string, int) (AgentVersion, error)
	SaveAgentVersion(context.Context, core.AgentSpec, string) (AgentVersion, error)
	PublishAgentVersion(context.Context, string, int) (AgentVersion, error)
}

func materializeTemplateCatalog(ctx context.Context, catalog templateCatalog, spec core.WorkflowTemplateSpec, actor string) error {
	for _, skill := range spec.Skills {
		existing, err := catalog.GetSkillVersion(ctx, skill.ID, 0)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if err == nil && sameCatalogSpec(existing.Spec, skill) {
			continue
		}
		version, err := catalog.SaveSkillVersion(ctx, skill, actor)
		if err != nil {
			return err
		}
		if _, err := catalog.PublishSkillVersion(ctx, version.ID, version.Version); err != nil {
			return err
		}
	}
	for _, agent := range spec.Agents {
		existing, err := catalog.GetAgentVersion(ctx, agent.ID, 0)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if err == nil && sameCatalogSpec(existing.Spec, agent) {
			continue
		}
		version, err := catalog.SaveAgentVersion(ctx, agent, actor)
		if err != nil {
			return err
		}
		if _, err := catalog.PublishAgentVersion(ctx, version.ID, version.Version); err != nil {
			return err
		}
	}
	return nil
}

func sameCatalogSpec(a, b any) bool {
	prior, priorErr := json.Marshal(a)
	next, nextErr := json.Marshal(b)
	return priorErr == nil && nextErr == nil && string(prior) == string(next)
}

func validateTemplateDefinition(inst TemplateInstance, def Definition) error {
	if err := validateTemplateInstance(inst); err != nil {
		return err
	}
	if inst.WorkflowID != def.Workflow.ID {
		return fmt.Errorf("%w: template instance workflow does not match definition", ErrInvalid)
	}
	return def.validate()
}

func (m *MemoryStore) stageTemplateCatalogLocked(ctx context.Context, spec core.WorkflowTemplateSpec, actor string) (*MemoryStore, error) {
	stage := &MemoryStore{
		skillVersions: make(map[string][]SkillVersion), skillHeads: make(map[string]int),
		agentVersions: make(map[string][]AgentVersion), agentHeads: make(map[string]int),
		agents: make(map[string]AgentRecord),
	}
	for _, skill := range spec.Skills {
		stage.skillVersions[skill.ID] = slices.Clone(m.skillVersions[skill.ID])
		if head, published := m.skillHeads[skill.ID]; published {
			stage.skillHeads[skill.ID] = head
		}
	}
	for _, agent := range spec.Agents {
		stage.agentVersions[agent.ID] = slices.Clone(m.agentVersions[agent.ID])
		if head, published := m.agentHeads[agent.ID]; published {
			stage.agentHeads[agent.ID] = head
		}
		for _, ref := range agent.SkillRefs {
			if _, bundled := stage.skillVersions[ref.ID]; !bundled {
				stage.skillVersions[ref.ID] = m.skillVersions[ref.ID]
				if head, published := m.skillHeads[ref.ID]; published {
					stage.skillHeads[ref.ID] = head
				}
			}
		}
	}
	return stage, materializeTemplateCatalog(ctx, stage, spec, actor)
}

func (m *MemoryStore) commitTemplateCatalogLocked(spec core.WorkflowTemplateSpec, stage *MemoryStore) {
	for _, skill := range spec.Skills {
		m.skillVersions[skill.ID] = stage.skillVersions[skill.ID]
		m.skillHeads[skill.ID] = stage.skillHeads[skill.ID]
	}
	for _, agent := range spec.Agents {
		m.agentVersions[agent.ID] = stage.agentVersions[agent.ID]
		m.agentHeads[agent.ID] = stage.agentHeads[agent.ID]
		if projection, changed := stage.agents[agent.ID]; changed {
			m.agents[agent.ID] = projection
		}
	}
}

func (m *MemoryStore) InstantiateTemplate(ctx context.Context, inst TemplateInstance, def Definition) (TemplateInstance, error) {
	if err := validateTemplateDefinition(inst, def); err != nil {
		return TemplateInstance{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if _, exists := m.templateInstances[inst.ID]; exists {
		return TemplateInstance{}, ErrConflict
	}
	return m.applyTemplateDefinitionLocked(ctx, inst, def, inst.CreatedBy, false)
}

func validateTemplateUpgrade(expected, inst TemplateInstance, def Definition) error {
	if inst.ID != expected.ID || inst.TemplateID != expected.TemplateID || inst.WorkflowID != expected.WorkflowID {
		return fmt.Errorf("%w: upgrade must preserve instance, workflow and template identities", ErrInvalid)
	}
	return validateTemplateDefinition(inst, def)
}

func sameTemplateInstance(current, expected TemplateInstance) bool {
	return current.UpdatedAt.Equal(expected.UpdatedAt) && current.TemplateVersion == expected.TemplateVersion &&
		current.TemplateID == expected.TemplateID && current.WorkflowID == expected.WorkflowID &&
		current.Pinned == expected.Pinned && maps.Equal(current.ConnectionBindings, expected.ConnectionBindings)
}

func (m *MemoryStore) UpgradeTemplate(ctx context.Context, expected, inst TemplateInstance, def Definition, actor string) (TemplateInstance, error) {
	if err := validateTemplateUpgrade(expected, inst, def); err != nil {
		return TemplateInstance{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	current, exists := m.templateInstances[inst.ID]
	if !exists {
		return TemplateInstance{}, ErrNotFound
	}
	if !sameTemplateInstance(current, expected) {
		return TemplateInstance{}, ErrConflict
	}
	inst.CreatedBy = current.CreatedBy
	return m.applyTemplateDefinitionLocked(ctx, inst, def, actor, true)
}

func (m *MemoryStore) SetTemplateInstancePinned(ctx context.Context, id string, pinned bool) (TemplateInstance, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return TemplateInstance{}, err
	}
	inst, exists := m.templateInstances[id]
	if !exists {
		return TemplateInstance{}, ErrNotFound
	}
	inst.Pinned = pinned
	inst.UpdatedAt = time.Now().UTC()
	m.templateInstances[id] = inst
	return cloneTemplateInstance(inst), nil
}

func (m *MemoryStore) applyTemplateDefinitionLocked(ctx context.Context, inst TemplateInstance, def Definition, actor string, replace bool) (TemplateInstance, error) {
	prepared, err := m.prepareTemplateInstanceLocked(inst)
	if err != nil {
		return TemplateInstance{}, err
	}
	template := m.templateVersions[inst.TemplateID][inst.TemplateVersion-1]
	if template.Status != VersionPublished {
		return TemplateInstance{}, ErrConflict
	}
	stage, err := m.stageTemplateCatalogLocked(ctx, template.Spec, actor)
	if err != nil {
		return TemplateInstance{}, err
	}
	if err := ctx.Err(); err != nil {
		return TemplateInstance{}, err
	}
	if err := m.saveDefinitionLocked(def, replace); err != nil {
		return TemplateInstance{}, err
	}
	// Explicit generated-agent records in the definition take precedence.
	for _, agent := range def.Agents {
		delete(stage.agents, agent.ID)
	}
	m.commitTemplateCatalogLocked(template.Spec, stage)
	m.templateInstances[inst.ID] = prepared
	return cloneTemplateInstance(prepared), nil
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
	raw, err := templateBindingsJSON(inst.ConnectionBindings)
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

func (s *PostgresStore) InstantiateTemplate(ctx context.Context, inst TemplateInstance, def Definition) (out TemplateInstance, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if err := validateTemplateDefinition(inst, def); err != nil {
		return TemplateInstance{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		if err := lockCatalogWriter(ctx, tx); err != nil {
			return err
		}
		if err := applyTemplateDefinition(ctx, tx, inst, def, inst.CreatedBy, false); err != nil {
			return err
		}
		bindings, err := templateBindingsJSON(inst.ConnectionBindings)
		if err != nil {
			return err
		}
		out, err = scanTemplateInstance(tx.QueryRow(ctx, `INSERT INTO template_instances
			(id,template_id,template_version,workflow_id,pinned,connection_bindings,created_by,created_at,updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$8)
			RETURNING id,template_id,template_version,workflow_id,pinned,connection_bindings,created_by,created_at,updated_at`,
			inst.ID, inst.TemplateID, inst.TemplateVersion, inst.WorkflowID, inst.Pinned, bindings, inst.CreatedBy, time.Now().UTC()))
		return err
	})
	if err != nil {
		return TemplateInstance{}, err
	}
	return out, nil
}

func (s *PostgresStore) UpgradeTemplate(ctx context.Context, expected, inst TemplateInstance, def Definition, actor string) (out TemplateInstance, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if err := validateTemplateUpgrade(expected, inst, def); err != nil {
		return TemplateInstance{}, err
	}
	bindings, err := templateBindingsJSON(inst.ConnectionBindings)
	if err != nil {
		return TemplateInstance{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = s.writeTx(ctx, func(tx pgx.Tx) error {
		if err := lockCatalogWriter(ctx, tx); err != nil {
			return err
		}
		// Match the lock order taken by workflow deletion and its instance cascade.
		if err := lockWorkflow(ctx, tx, inst.WorkflowID); err != nil {
			return err
		}
		current, err := scanTemplateInstance(tx.QueryRow(ctx, `SELECT
			id,template_id,template_version,workflow_id,pinned,connection_bindings,created_by,created_at,updated_at
			FROM template_instances WHERE id=$1 FOR UPDATE`, inst.ID))
		if err != nil {
			return err
		}
		if !sameTemplateInstance(current, expected) {
			return ErrConflict
		}
		if err := applyTemplateDefinition(ctx, tx, inst, def, actor, true); err != nil {
			return err
		}
		out, err = scanTemplateInstance(tx.QueryRow(ctx, `UPDATE template_instances
			SET template_version=$2, pinned=$3, connection_bindings=$4,
			    updated_at=GREATEST(clock_timestamp(),updated_at+interval '1 microsecond')
			WHERE id=$1
			RETURNING id,template_id,template_version,workflow_id,pinned,connection_bindings,created_by,created_at,updated_at`,
			inst.ID, inst.TemplateVersion, inst.Pinned, bindings))
		return err
	})
	if err != nil {
		return TemplateInstance{}, err
	}
	return out, nil
}

func (s *PostgresStore) SetTemplateInstancePinned(ctx context.Context, id string, pinned bool) (out TemplateInstance, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		var err error
		out, err = scanTemplateInstance(tx.QueryRow(ctx, `UPDATE template_instances
			SET pinned=$2, updated_at=GREATEST(clock_timestamp(),updated_at+interval '1 microsecond')
			WHERE id=$1
			RETURNING id,template_id,template_version,workflow_id,pinned,connection_bindings,created_by,created_at,updated_at`, id, pinned))
		return err
	})
	return out, err
}

func applyTemplateDefinition(ctx context.Context, tx pgx.Tx, inst TemplateInstance, def Definition, actor string, replace bool) error {
	template, err := getPublishedTemplate(ctx, tx, inst.TemplateID, inst.TemplateVersion)
	if err != nil {
		return err
	}
	if err := materializeTemplateCatalog(ctx, transactionCatalog{tx: tx}, template.Spec, actor); err != nil {
		return err
	}
	return saveDefinition(ctx, tx, def, replace)
}

func templateBindingsJSON(bindings map[string]string) ([]byte, error) {
	if bindings == nil {
		bindings = map[string]string{}
	}
	return json.Marshal(bindings)
}

func getPublishedTemplate(ctx context.Context, tx pgx.Tx, id string, version int) (TemplateVersion, error) {
	template, err := scanTemplateVersion(tx.QueryRow(ctx, `SELECT id,version,status,spec,checksum,created_by,created_at,published_at
		FROM template_versions WHERE id=$1 AND version=$2`, id, version))
	if err == nil && template.Status != VersionPublished {
		return TemplateVersion{}, ErrConflict
	}
	return template, err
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
