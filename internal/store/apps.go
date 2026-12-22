package store

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/jackc/pgx/v5"
)

const (
	AppStatusActive  = "ACTIVE"
	AppStatusRevoked = "REVOKED"
)

var appSlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,63}$`)

type PublishedApp struct {
	Slug            string    `json:"slug"`
	Title           string    `json:"title"`
	Description     string    `json:"description,omitempty"`
	Mode            string    `json:"mode"` // form | chat | report
	TemplateID      string    `json:"templateId"`
	ActiveVersion   int       `json:"activeVersion"`
	PreviousVersion int       `json:"previousVersion,omitempty"`
	Status          string    `json:"status"`
	TokenDigest     string    `json:"-"`
	CreatedBy       string    `json:"createdBy,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

type AppConnectionBinding struct {
	ConnectorID    string    `json:"connectorId"`
	CreatedAt      time.Time `json:"createdAt"`
	CredentialID   string    `json:"credentialId"`
	Provider       string    `json:"provider"`
	RequiredScopes []string  `json:"requiredScopes"`
}

func (b AppConnectionBinding) Matches(grant ConnectorGrant) bool {
	return b.ConnectorID == grant.ID && b.CreatedAt.Equal(grant.CreatedAt) &&
		b.CredentialID == grant.CredentialID && b.Provider == grant.Provider && grant.GrantType == GrantTeam &&
		len(MissingScopes(b.RequiredScopes, grant.GrantedScopes)) == 0
}

type AppRelease struct {
	Slug               string                          `json:"slug"`
	ReleaseVersion     int                             `json:"releaseVersion"`
	TemplateID         string                          `json:"templateId"`
	TemplateVersion    int                             `json:"templateVersion"`
	WorkflowID         string                          `json:"workflowId"`
	AllowedInputs      core.FieldSchema                `json:"allowedInputs,omitempty"`
	AllowedOutputs     []string                        `json:"allowedOutputs,omitempty"`
	AllowArtifacts     bool                            `json:"allowArtifacts"`
	AllowFiles         bool                            `json:"allowFiles"`
	CreatedBy          string                          `json:"createdBy,omitempty"`
	CreatedAt          time.Time                       `json:"createdAt"`
	ConnectionBindings map[string]AppConnectionBinding `json:"-"`
}

type AppRun struct {
	RunID          string    `json:"runId"`
	Slug           string    `json:"slug"`
	ReleaseVersion int       `json:"releaseVersion"`
	CreatedAt      time.Time `json:"createdAt"`
}

// AppAdmission binds a submitted run to the release and credential authorized
// by the caller. The store revalidates both at the transaction boundary.
type AppAdmission struct {
	Slug           string
	ReleaseVersion int
	TokenDigest    string
	AppUpdatedAt   time.Time
}

type AppStore interface {
	PublishAppRelease(ctx context.Context, app PublishedApp, rel AppRelease) (PublishedApp, AppRelease, error)
	GetPublishedApp(ctx context.Context, slug string) (PublishedApp, error)
	GetPublishedAppByTokenDigest(ctx context.Context, digest string) (PublishedApp, error)
	ListPublishedApps(ctx context.Context) ([]PublishedApp, error)
	ListAppReleases(ctx context.Context, slug string) ([]AppRelease, error)
	GetAppRelease(ctx context.Context, slug string, version int) (AppRelease, error)
	RollbackApp(ctx context.Context, slug string, targetVersion int) (PublishedApp, error)
	RevokeApp(ctx context.Context, slug string) (PublishedApp, error)
	RecordAppRun(ctx context.Context, run AppRun) error
	GetAppRun(ctx context.Context, slug, runID string) (AppRun, error)
	ListAppRuns(ctx context.Context, slug string, limit int) ([]AppRun, error)
}

func validateAppSpec(app PublishedApp, rel AppRelease) error {
	if !appSlugPattern.MatchString(app.Slug) {
		return fmt.Errorf("%w: slug must be 2-64 lowercase alphanumeric or hyphen chars", ErrInvalid)
	}
	if strings.TrimSpace(app.Title) == "" || len(app.Title) > 256 {
		return fmt.Errorf("%w: app title is required", ErrInvalid)
	}
	switch app.Mode {
	case "form", "chat", "report":
	default:
		return fmt.Errorf("%w: mode must be form, chat, or report", ErrInvalid)
	}
	if strings.TrimSpace(rel.TemplateID) == "" || rel.TemplateVersion < 1 || strings.TrimSpace(rel.WorkflowID) == "" {
		return fmt.Errorf("%w: templateId, templateVersion, and workflowId are required", ErrInvalid)
	}
	if err := rel.AllowedInputs.Validate(); err != nil {
		return fmt.Errorf("%w: allowedInputs: %v", ErrInvalid, err)
	}
	return nil
}

func cloneAppRelease(rel AppRelease) AppRelease {
	raw, _ := json.Marshal(rel)
	var out AppRelease
	_ = json.Unmarshal(raw, &out)
	out.ConnectionBindings = maps.Clone(rel.ConnectionBindings)
	for alias, binding := range out.ConnectionBindings {
		binding.RequiredScopes = slices.Clone(binding.RequiredScopes)
		out.ConnectionBindings[alias] = binding
	}
	return out
}

func (m *MemoryStore) PublishAppRelease(ctx context.Context, app PublishedApp, rel AppRelease) (PublishedApp, AppRelease, error) {
	if err := validateAppSpec(app, rel); err != nil {
		return PublishedApp{}, AppRelease{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return PublishedApp{}, AppRelease{}, err
	}
	now := time.Now().UTC()
	existing, exists := m.publishedApps[app.Slug]
	if !exists && app.TokenDigest == "" {
		return PublishedApp{}, AppRelease{}, fmt.Errorf("%w: app token digest required on initial publish", ErrInvalid)
	}
	rels := m.appReleases[app.Slug]
	rel.Slug = app.Slug
	rel.ReleaseVersion = len(rels) + 1
	rel.CreatedAt = now
	if exists {
		app.PreviousVersion = existing.ActiveVersion
		app.CreatedAt = existing.CreatedAt
		if app.CreatedBy == "" {
			app.CreatedBy = existing.CreatedBy
		}
		if app.TokenDigest == "" {
			app.TokenDigest = existing.TokenDigest
		}
	} else {
		app.CreatedAt = now
	}
	app.TemplateID = rel.TemplateID
	app.ActiveVersion = rel.ReleaseVersion
	app.Status = AppStatusActive
	app.UpdatedAt = now
	m.publishedApps[app.Slug] = app
	m.appReleases[app.Slug] = append(rels, cloneAppRelease(rel))
	return app, cloneAppRelease(rel), nil
}

func (m *MemoryStore) GetPublishedApp(ctx context.Context, slug string) (PublishedApp, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return PublishedApp{}, err
	}
	app, ok := m.publishedApps[slug]
	if !ok {
		return PublishedApp{}, ErrNotFound
	}
	return app, nil
}

func (m *MemoryStore) GetPublishedAppByTokenDigest(ctx context.Context, digest string) (PublishedApp, error) {
	if digest == "" {
		return PublishedApp{}, ErrNotFound
	}
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return PublishedApp{}, err
	}
	for _, app := range m.publishedApps {
		if app.TokenDigest == digest {
			return app, nil
		}
	}
	return PublishedApp{}, ErrNotFound
}

func (m *MemoryStore) ListPublishedApps(ctx context.Context) ([]PublishedApp, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]PublishedApp, 0, len(m.publishedApps))
	for _, app := range m.publishedApps {
		out = append(out, app)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out, nil
}

func (m *MemoryStore) ListAppReleases(ctx context.Context, slug string) ([]AppRelease, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rels := m.appReleases[slug]
	out := make([]AppRelease, 0, len(rels))
	for _, r := range rels {
		out = append(out, cloneAppRelease(r))
	}
	return out, nil
}

func (m *MemoryStore) GetAppRelease(ctx context.Context, slug string, version int) (AppRelease, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return AppRelease{}, err
	}
	if version == 0 {
		app, ok := m.publishedApps[slug]
		if !ok {
			return AppRelease{}, ErrNotFound
		}
		version = app.ActiveVersion
	}
	rels := m.appReleases[slug]
	if version < 1 || version > len(rels) {
		return AppRelease{}, ErrNotFound
	}
	return cloneAppRelease(rels[version-1]), nil
}

func (m *MemoryStore) RollbackApp(ctx context.Context, slug string, targetVersion int) (PublishedApp, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return PublishedApp{}, err
	}
	app, ok := m.publishedApps[slug]
	if !ok {
		return PublishedApp{}, ErrNotFound
	}
	if targetVersion == 0 {
		targetVersion = app.PreviousVersion
	}
	rels := m.appReleases[slug]
	if targetVersion < 1 || targetVersion > len(rels) {
		return PublishedApp{}, fmt.Errorf("%w: no valid rollback release version %d", ErrInvalid, targetVersion)
	}
	if app.ActiveVersion != targetVersion {
		app.PreviousVersion = app.ActiveVersion
	}
	app.ActiveVersion = targetVersion
	app.TemplateID = rels[targetVersion-1].TemplateID
	app.Status = AppStatusActive
	app.UpdatedAt = time.Now().UTC()
	m.publishedApps[slug] = app
	return app, nil
}

func (m *MemoryStore) RevokeApp(ctx context.Context, slug string) (PublishedApp, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return PublishedApp{}, err
	}
	app, ok := m.publishedApps[slug]
	if !ok {
		return PublishedApp{}, ErrNotFound
	}
	app.Status = AppStatusRevoked
	app.UpdatedAt = time.Now().UTC()
	m.publishedApps[slug] = app
	return app, nil
}

func (m *MemoryStore) RecordAppRun(ctx context.Context, run AppRun) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if run.CreatedAt.IsZero() {
		run.CreatedAt = time.Now().UTC()
	}
	m.appRuns[run.RunID] = run
	return nil
}

func (m *MemoryStore) GetAppRun(ctx context.Context, slug, runID string) (AppRun, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return AppRun{}, err
	}
	run, ok := m.appRuns[runID]
	if !ok || run.Slug != slug {
		return AppRun{}, ErrNotFound
	}
	return run, nil
}

func (m *MemoryStore) ListAppRuns(ctx context.Context, slug string, limit int) ([]AppRun, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := []AppRun{}
	for _, run := range m.appRuns {
		if run.Slug == slug {
			out = append(out, run)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// --- PostgreSQL implementation ---

func scanPublishedApp(row pgx.Row) (PublishedApp, error) {
	var a PublishedApp
	if err := row.Scan(&a.Slug, &a.Title, &a.Description, &a.Mode, &a.TemplateID, &a.ActiveVersion, &a.PreviousVersion, &a.Status, &a.TokenDigest, &a.CreatedBy, &a.CreatedAt, &a.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PublishedApp{}, ErrNotFound
		}
		return PublishedApp{}, err
	}
	return a, nil
}

func scanAppRelease(row pgx.Row) (AppRelease, error) {
	var r AppRelease
	var inRaw, outRaw, bindingRaw []byte
	if err := row.Scan(&r.Slug, &r.ReleaseVersion, &r.TemplateID, &r.TemplateVersion, &r.WorkflowID, &inRaw, &outRaw, &r.AllowArtifacts, &r.AllowFiles, &r.CreatedBy, &r.CreatedAt, &bindingRaw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AppRelease{}, ErrNotFound
		}
		return AppRelease{}, err
	}
	if len(inRaw) > 0 {
		if err := json.Unmarshal(inRaw, &r.AllowedInputs); err != nil {
			return AppRelease{}, err
		}
	}
	if len(outRaw) > 0 {
		if err := json.Unmarshal(outRaw, &r.AllowedOutputs); err != nil {
			return AppRelease{}, err
		}
	}
	if len(bindingRaw) != 0 {
		if err := json.Unmarshal(bindingRaw, &r.ConnectionBindings); err != nil {
			return AppRelease{}, err
		}
	}
	return r, nil
}

func (s *PostgresStore) PublishAppRelease(ctx context.Context, app PublishedApp, rel AppRelease) (outApp PublishedApp, outRel AppRelease, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if err := validateAppSpec(app, rel); err != nil {
		return PublishedApp{}, AppRelease{}, err
	}
	inRaw, err := json.Marshal(rel.AllowedInputs)
	if err != nil {
		return PublishedApp{}, AppRelease{}, err
	}
	outs := rel.AllowedOutputs
	if outs == nil {
		outs = []string{}
	}
	outRaw, err := json.Marshal(outs)
	if err != nil {
		return PublishedApp{}, AppRelease{}, err
	}
	var bindingRaw []byte
	if rel.ConnectionBindings != nil {
		bindingRaw, err = json.Marshal(rel.ConnectionBindings)
		if err != nil {
			return PublishedApp{}, AppRelease{}, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = s.writeTx(ctx, func(tx pgx.Tx) error {
		now := time.Now().UTC()
		var curActive int
		var curDigest string
		qErr := tx.QueryRow(ctx, `SELECT active_version, token_digest FROM published_apps WHERE slug=$1 FOR UPDATE`, app.Slug).Scan(&curActive, &curDigest)
		if errors.Is(qErr, pgx.ErrNoRows) {
			if app.TokenDigest == "" {
				return fmt.Errorf("%w: app token digest required on initial publish", ErrInvalid)
			}
			_, err = tx.Exec(ctx, `INSERT INTO published_apps (slug,title,description,mode,template_id,active_version,previous_version,status,token_digest,created_by,created_at,updated_at)
				VALUES ($1,$2,$3,$4,$5,0,0,'ACTIVE',$6,$7,$8,$8)`,
				app.Slug, app.Title, app.Description, app.Mode, rel.TemplateID, app.TokenDigest, app.CreatedBy, now)
			if err != nil {
				return err
			}
		} else if qErr != nil {
			return qErr
		} else if app.TokenDigest == "" {
			app.TokenDigest = curDigest
		}

		var nextVer int
		if err := tx.QueryRow(ctx, `SELECT COALESCE(max(release_version),0)+1 FROM app_releases WHERE slug=$1`, app.Slug).Scan(&nextVer); err != nil {
			return err
		}
		var scanErr error
		outRel, scanErr = scanAppRelease(tx.QueryRow(ctx, `INSERT INTO app_releases (slug,release_version,template_id,template_version,workflow_id,allowed_inputs,allowed_outputs,allow_artifacts,allow_files,created_by,created_at,connection_bindings)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
			RETURNING slug,release_version,template_id,template_version,workflow_id,allowed_inputs,allowed_outputs,allow_artifacts,allow_files,created_by,created_at,connection_bindings`,
			app.Slug, nextVer, rel.TemplateID, rel.TemplateVersion, rel.WorkflowID, inRaw, outRaw, rel.AllowArtifacts, rel.AllowFiles, rel.CreatedBy, now, bindingRaw))
		if scanErr != nil {
			return scanErr
		}
		outApp, scanErr = scanPublishedApp(tx.QueryRow(ctx, `UPDATE published_apps
			SET title=$2, description=$3, mode=$4, template_id=$5, active_version=$6, previous_version=$7, status='ACTIVE', token_digest=$8, updated_at=$9
			WHERE slug=$1
			RETURNING slug,title,description,mode,template_id,active_version,previous_version,status,token_digest,created_by,created_at,updated_at`,
			app.Slug, app.Title, app.Description, app.Mode, rel.TemplateID, nextVer, curActive, app.TokenDigest, now))
		return scanErr
	})
	return outApp, outRel, err
}

func (s *PostgresStore) GetPublishedApp(ctx context.Context, slug string) (_ PublishedApp, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanPublishedApp(s.pool.QueryRow(ctx, `SELECT slug,title,description,mode,template_id,active_version,previous_version,status,token_digest,created_by,created_at,updated_at
		FROM published_apps WHERE slug=$1`, slug))
}

func (s *PostgresStore) GetPublishedAppByTokenDigest(ctx context.Context, digest string) (_ PublishedApp, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if digest == "" {
		return PublishedApp{}, ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanPublishedApp(s.pool.QueryRow(ctx, `SELECT slug,title,description,mode,template_id,active_version,previous_version,status,token_digest,created_by,created_at,updated_at
		FROM published_apps WHERE token_digest=$1`, digest))
}

func (s *PostgresStore) ListPublishedApps(ctx context.Context) (_ []PublishedApp, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT slug,title,description,mode,template_id,active_version,previous_version,status,token_digest,created_by,created_at,updated_at
		FROM published_apps ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PublishedApp{}
	for rows.Next() {
		a, sErr := scanPublishedApp(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListAppReleases(ctx context.Context, slug string) (_ []AppRelease, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT slug,release_version,template_id,template_version,workflow_id,allowed_inputs,allowed_outputs,allow_artifacts,allow_files,created_by,created_at,connection_bindings
		FROM app_releases WHERE slug=$1 ORDER BY release_version`, slug)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AppRelease{}
	for rows.Next() {
		r, sErr := scanAppRelease(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PostgresStore) GetAppRelease(ctx context.Context, slug string, version int) (_ AppRelease, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if version == 0 {
		return scanAppRelease(s.pool.QueryRow(ctx, `SELECT r.slug,r.release_version,r.template_id,r.template_version,r.workflow_id,r.allowed_inputs,r.allowed_outputs,r.allow_artifacts,r.allow_files,r.created_by,r.created_at,r.connection_bindings
			FROM app_releases r JOIN published_apps a ON a.slug=r.slug AND a.active_version=r.release_version
			WHERE r.slug=$1`, slug))
	}
	return scanAppRelease(s.pool.QueryRow(ctx, `SELECT slug,release_version,template_id,template_version,workflow_id,allowed_inputs,allowed_outputs,allow_artifacts,allow_files,created_by,created_at,connection_bindings
		FROM app_releases WHERE slug=$1 AND release_version=$2`, slug, version))
}

func (s *PostgresStore) RollbackApp(ctx context.Context, slug string, targetVersion int) (out PublishedApp, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		cur, err := scanPublishedApp(tx.QueryRow(ctx, `SELECT slug,title,description,mode,template_id,active_version,previous_version,status,token_digest,created_by,created_at,updated_at
			FROM published_apps WHERE slug=$1 FOR UPDATE`, slug))
		if err != nil {
			return err
		}
		if targetVersion == 0 {
			targetVersion = cur.PreviousVersion
		}
		if targetVersion < 1 {
			return fmt.Errorf("%w: no previous release to roll back to", ErrInvalid)
		}
		var tplID string
		if err := tx.QueryRow(ctx, `SELECT template_id FROM app_releases WHERE slug=$1 AND release_version=$2`, slug, targetVersion).Scan(&tplID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: rollback release version %d not found", ErrInvalid, targetVersion)
			}
			return err
		}
		prev := cur.ActiveVersion
		if cur.ActiveVersion == targetVersion {
			prev = cur.PreviousVersion
		}
		out, err = scanPublishedApp(tx.QueryRow(ctx, `UPDATE published_apps
			SET template_id=$2, active_version=$3, previous_version=$4, status='ACTIVE', updated_at=$5
			WHERE slug=$1
			RETURNING slug,title,description,mode,template_id,active_version,previous_version,status,token_digest,created_by,created_at,updated_at`,
			slug, tplID, targetVersion, prev, time.Now().UTC()))
		return err
	})
	return out, err
}

func (s *PostgresStore) RevokeApp(ctx context.Context, slug string) (out PublishedApp, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanPublishedApp(s.pool.QueryRow(ctx, `UPDATE published_apps SET status='REVOKED', updated_at=$2
		WHERE slug=$1
		RETURNING slug,title,description,mode,template_id,active_version,previous_version,status,token_digest,created_by,created_at,updated_at`,
		slug, time.Now().UTC()))
}

func (s *PostgresStore) RecordAppRun(ctx context.Context, run AppRun) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if run.CreatedAt.IsZero() {
		run.CreatedAt = time.Now().UTC()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := s.pool.Exec(ctx, `INSERT INTO app_runs (run_id,slug,release_version,created_at) VALUES ($1,$2,$3,$4)`,
		run.RunID, run.Slug, run.ReleaseVersion, run.CreatedAt)
	return err
}

func (s *PostgresStore) GetAppRun(ctx context.Context, slug, runID string) (out AppRun, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.pool.QueryRow(ctx, `SELECT run_id,slug,release_version,created_at FROM app_runs WHERE slug=$1 AND run_id=$2`, slug, runID).
		Scan(&out.RunID, &out.Slug, &out.ReleaseVersion, &out.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AppRun{}, ErrNotFound
	}
	return out, err
}

func (s *PostgresStore) ListAppRuns(ctx context.Context, slug string, limit int) (_ []AppRun, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT run_id,slug,release_version,created_at FROM app_runs WHERE slug=$1 ORDER BY created_at DESC LIMIT $2`, slug, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AppRun{}
	for rows.Next() {
		var r AppRun
		if err := rows.Scan(&r.RunID, &r.Slug, &r.ReleaseVersion, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (a AppAdmission) validate(run RunRecord, app PublishedApp) error {
	if app.Status != AppStatusActive || a.ReleaseVersion < 1 || app.ActiveVersion != a.ReleaseVersion ||
		!app.UpdatedAt.Equal(a.AppUpdatedAt) ||
		a.TokenDigest == "" || subtle.ConstantTimeCompare([]byte(app.TokenDigest), []byte(a.TokenDigest)) != 1 ||
		run.Definition.RequestedBy != "app:"+a.Slug {
		return fmt.Errorf("%w: app release or credential changed before run admission", ErrConflict)
	}
	return nil
}

func (m *MemoryStore) admitAppRun(run RunRecord, a AppAdmission) error {
	if err := a.validate(run, m.publishedApps[a.Slug]); err != nil {
		return err
	}
	rels := m.appReleases[a.Slug]
	if a.ReleaseVersion > len(rels) {
		return ErrConflict
	}
	rel := rels[a.ReleaseVersion-1]
	if rel.WorkflowID != run.WorkflowID || rel.ConnectionBindings == nil {
		return ErrConflict
	}
	if _, exists := m.appRuns[run.ID]; exists {
		return ErrConflict
	}
	m.appRuns[run.ID] = AppRun{
		RunID: run.ID, Slug: a.Slug, ReleaseVersion: a.ReleaseVersion, CreatedAt: run.CreatedAt,
	}
	return nil
}

func admitPostgresAppRun(ctx context.Context, tx pgx.Tx, run RunRecord, a AppAdmission) error {
	app, err := scanPublishedApp(tx.QueryRow(ctx, `SELECT slug,title,description,mode,template_id,active_version,previous_version,status,token_digest,created_by,created_at,updated_at
		FROM published_apps WHERE slug=$1 FOR UPDATE`, a.Slug))
	if err != nil {
		return err
	}
	if err := a.validate(run, app); err != nil {
		return err
	}
	var workflowID string
	var bindings []byte
	err = tx.QueryRow(ctx, "SELECT workflow_id, connection_bindings FROM app_releases WHERE slug=$1 AND release_version=$2", a.Slug, a.ReleaseVersion).Scan(&workflowID, &bindings)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if workflowID != run.WorkflowID || len(bindings) == 0 || string(bindings) == "null" {
		return ErrConflict
	}
	_, err = tx.Exec(ctx, "INSERT INTO app_runs (run_id,slug,release_version,created_at) VALUES ($1,$2,$3,$4)",
		run.ID, a.Slug, a.ReleaseVersion, run.CreatedAt)
	return err
}

type appConnectorBindingsKey struct{}

// WithAppConnectorBindings limits connector resolution to a published release.
func WithAppConnectorBindings(ctx context.Context, bindings map[string]AppConnectionBinding) context.Context {
	byID := make(map[string][]AppConnectionBinding, len(bindings))
	for _, binding := range bindings {
		byID[binding.ConnectorID] = append(byID[binding.ConnectorID], binding)
	}
	return context.WithValue(ctx, appConnectorBindingsKey{}, byID)
}

func checkAppConnectorBinding(ctx context.Context, grant ConnectorGrant) error {
	bindings, restricted := ctx.Value(appConnectorBindingsKey{}).(map[string][]AppConnectionBinding)
	if !restricted {
		return nil
	}
	required := bindings[grant.ID]
	if len(required) == 0 {
		return fmt.Errorf("%w: connector is not enrolled for this app release", ErrConflict)
	}
	for _, binding := range required {
		if !binding.Matches(grant) {
			return fmt.Errorf("%w: connector enrollment or scopes changed for this app release", ErrConflict)
		}
	}
	return nil
}

// AppConnectorTokenAllowed rechecks the live token after resolving the grant.
func AppConnectorTokenAllowed(ctx context.Context, credentialID string, scopes []string) bool {
	bindings, restricted := ctx.Value(appConnectorBindingsKey{}).(map[string][]AppConnectionBinding)
	if !restricted {
		return true
	}
	found := false
	for _, aliases := range bindings {
		for _, binding := range aliases {
			if binding.CredentialID == credentialID {
				if len(MissingScopes(binding.RequiredScopes, scopes)) != 0 {
					return false
				}
				found = true
			}
		}
	}
	return found
}
