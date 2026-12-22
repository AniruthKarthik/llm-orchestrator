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
	"unicode"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/jackc/pgx/v5"
)

const (
	AssignmentQueued    = "QUEUED"
	AssignmentClaimed   = "CLAIMED"
	AssignmentSucceeded = "SUCCEEDED"
	AssignmentFailed    = "FAILED"
	AssignmentCanceled  = "CANCELED"
	AssignmentExpired   = "EXPIRED"

	DefaultWorkerMaxOutputBytes = 64 << 10 // 64 KiB
	MaxWorkerOutputBytes        = 1 << 20  // 1 MiB
	DefaultWorkerMaxTimeoutMs   = 30_000
	MaxWorkerTimeoutMs          = 300_000 // 5 min
)

var (
	ErrWorkerRevoked  = fmt.Errorf("%w: external worker credential revoked", ErrConflict)
	ErrOutputTooLarge = fmt.Errorf("%w: worker output exceeds limit", ErrInvalid)
)

type ExternalWorker struct {
	ID                  string     `json:"id"`
	KeyDigest           string     `json:"-"`
	ActionType          string     `json:"actionType"`
	AllowedDestinations []string   `json:"allowedDestinations"`
	MaxOutputBytes      int        `json:"maxOutputBytes"`
	MaxTimeoutMs        int        `json:"maxTimeoutMs"`
	Revoked             bool       `json:"revoked"`
	CreatedBy           string     `json:"createdBy,omitempty"`
	CreatedAt           time.Time  `json:"createdAt"`
	RevokedAt           *time.Time `json:"revokedAt,omitempty"`
}

type WorkerAssignment struct {
	ID           string         `json:"id"`
	WorkerID     string         `json:"workerId,omitempty"`
	ActionType   string         `json:"actionType"`
	RunID        string         `json:"runId,omitempty"`
	WorkflowID   string         `json:"workflowId,omitempty"`
	TaskID       string         `json:"taskId,omitempty"`
	LeaseEpoch   int            `json:"leaseEpoch"`
	Status       string         `json:"status"`
	Input        map[string]any `json:"input"`
	Output       map[string]any `json:"output,omitempty"`
	Error        string         `json:"error,omitempty"`
	Destination  string         `json:"destination,omitempty"`
	ScratchScope string         `json:"scratchScope"`
	Deadline     time.Time      `json:"deadline"`
	CreatedAt    time.Time      `json:"createdAt"`
	ClaimedAt    *time.Time     `json:"claimedAt,omitempty"`
	FinishedAt   *time.Time     `json:"finishedAt,omitempty"`
}

func (a WorkerAssignment) OutputLimit(workerLimit int) int {
	if a.ActionType != "sandbox.run" || a.WorkerID == "" {
		return workerLimit
	}
	var requested int
	switch raw := a.Input["maxOutputBytes"].(type) {
	case int:
		requested = raw
	case float64:
		requested = int(raw)
	}
	if requested <= 0 {
		return workerLimit
	}
	return min(workerLimit, requested)
}

type WorkerStore interface {
	RegisterExternalWorker(context.Context, ExternalWorker) error
	GetExternalWorker(context.Context, string) (ExternalWorker, error)
	ExternalWorkerByDigest(context.Context, string) (ExternalWorker, error)
	ListExternalWorkers(context.Context) ([]ExternalWorker, error)
	RevokeExternalWorker(context.Context, string) error
	EnqueueAssignment(context.Context, WorkerAssignment) (WorkerAssignment, error)
	ClaimNextAssignment(ctx context.Context, workerID string) (WorkerAssignment, bool, error)
	SubmitAssignmentResult(ctx context.Context, id, workerID string, leaseEpoch int, status string, output map[string]any, errMsg string) (WorkerAssignment, bool, error)
	GetAssignment(ctx context.Context, id string) (WorkerAssignment, error)
	CancelAssignment(ctx context.Context, id string) error
}

func normalizeWorker(w ExternalWorker) (ExternalWorker, error) {
	if w.ID == "" || len(w.ID) > 128 || strings.IndexFunc(w.ID, unicode.IsControl) >= 0 ||
		w.KeyDigest == "" || w.ActionType == "" || len(w.ActionType) > 128 || strings.IndexFunc(w.ActionType, unicode.IsControl) >= 0 {
		return ExternalWorker{}, fmt.Errorf("%w: invalid worker id, key digest or action type", ErrInvalid)
	}
	if w.MaxOutputBytes == 0 {
		w.MaxOutputBytes = DefaultWorkerMaxOutputBytes
	}
	if w.MaxOutputBytes < 1 || w.MaxOutputBytes > MaxWorkerOutputBytes {
		return ExternalWorker{}, fmt.Errorf("%w: maxOutputBytes must be between 1 and %d", ErrInvalid, MaxWorkerOutputBytes)
	}
	if w.MaxTimeoutMs == 0 {
		w.MaxTimeoutMs = DefaultWorkerMaxTimeoutMs
	}
	if w.MaxTimeoutMs < 100 || w.MaxTimeoutMs > MaxWorkerTimeoutMs {
		return ExternalWorker{}, fmt.Errorf("%w: maxTimeoutMs must be between 100 and %d", ErrInvalid, MaxWorkerTimeoutMs)
	}
	if w.AllowedDestinations == nil {
		w.AllowedDestinations = []string{}
	}
	if len(w.AllowedDestinations) > 50 {
		return ExternalWorker{}, fmt.Errorf("%w: too many allowed destinations", ErrInvalid)
	}
	for _, dest := range w.AllowedDestinations {
		if dest == "" || len(dest) > 256 || strings.IndexFunc(dest, unicode.IsControl) >= 0 {
			return ExternalWorker{}, fmt.Errorf("%w: invalid allowed destination", ErrInvalid)
		}
	}
	w.AllowedDestinations = append([]string(nil), w.AllowedDestinations...)
	return w, nil
}

func cloneWorker(w ExternalWorker) ExternalWorker {
	w.AllowedDestinations = append([]string(nil), w.AllowedDestinations...)
	w.RevokedAt = copyTime(w.RevokedAt)
	return w
}

func cloneAssignment(a WorkerAssignment) WorkerAssignment {
	a.Input = core.DeepCopyMap(a.Input)
	a.Output = core.DeepCopyMap(a.Output)
	a.ClaimedAt = copyTime(a.ClaimedAt)
	a.FinishedAt = copyTime(a.FinishedAt)
	return a
}

func validateAssignmentOutput(status string, output map[string]any, maxBytes int) ([]byte, error) {
	if status != AssignmentSucceeded && status != AssignmentFailed {
		return nil, fmt.Errorf("%w: status must be SUCCEEDED or FAILED", ErrInvalid)
	}
	if status == AssignmentFailed {
		return nil, nil
	}
	raw, err := json.Marshal(output)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid output JSON", ErrInvalid)
	}
	if len(raw) > maxBytes {
		return nil, ErrOutputTooLarge
	}
	return raw, nil
}

func (m *MemoryStore) RegisterExternalWorker(ctx context.Context, w ExternalWorker) error {
	w, err := normalizeWorker(w)
	if err != nil {
		return err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, exists := m.workers[w.ID]; exists {
		return ErrConflict
	}
	for _, existing := range m.workers {
		if existing.KeyDigest == w.KeyDigest {
			return ErrConflict
		}
	}
	w.CreatedAt = time.Now().UTC()
	m.workers[w.ID] = cloneWorker(w)
	return nil
}

func (m *MemoryStore) GetExternalWorker(ctx context.Context, id string) (ExternalWorker, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return ExternalWorker{}, err
	}
	w, ok := m.workers[id]
	if !ok {
		return ExternalWorker{}, ErrNotFound
	}
	return cloneWorker(w), nil
}

func (m *MemoryStore) ExternalWorkerByDigest(ctx context.Context, digest string) (ExternalWorker, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return ExternalWorker{}, err
	}
	for _, w := range m.workers {
		if w.KeyDigest == digest && !w.Revoked {
			return cloneWorker(w), nil
		}
	}
	return ExternalWorker{}, ErrNotFound
}

func (m *MemoryStore) ListExternalWorkers(ctx context.Context) ([]ExternalWorker, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]ExternalWorker, 0, len(m.workers))
	for _, w := range m.workers {
		cp := cloneWorker(w)
		cp.KeyDigest = ""
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *MemoryStore) RevokeExternalWorker(ctx context.Context, id string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	w, ok := m.workers[id]
	if !ok {
		return ErrNotFound
	}
	now := time.Now().UTC()
	w.Revoked = true
	w.RevokedAt = &now
	m.workers[id] = w
	for aid, a := range m.assignments {
		if a.WorkerID == id && (a.Status == AssignmentClaimed || a.Status == AssignmentQueued) {
			a.Status = AssignmentCanceled
			a.Error = "assigned worker revoked"
			a.LeaseEpoch++
			a.FinishedAt = &now
			m.assignments[aid] = a
		}
	}
	return nil
}

func (m *MemoryStore) EnqueueAssignment(ctx context.Context, a WorkerAssignment) (WorkerAssignment, error) {
	if a.ID == "" || a.ActionType == "" || a.ScratchScope == "" || !a.Deadline.After(time.Now().UTC()) {
		return WorkerAssignment{}, fmt.Errorf("%w: invalid assignment", ErrInvalid)
	}
	if _, err := encodeJSONField(a.Input); err != nil {
		return WorkerAssignment{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return WorkerAssignment{}, err
	}
	if _, exists := m.assignments[a.ID]; exists {
		return WorkerAssignment{}, ErrConflict
	}
	if a.WorkerID != "" {
		w, ok := m.workers[a.WorkerID]
		if !ok {
			return WorkerAssignment{}, ErrNotFound
		}
		if err := validateTargetWorker(w, a); err != nil {
			return WorkerAssignment{}, err
		}
	}
	a.Status = AssignmentQueued
	a.LeaseEpoch = 0
	a.CreatedAt = time.Now().UTC()
	if a.Input == nil {
		a.Input = map[string]any{}
	}
	m.assignments[a.ID] = cloneAssignment(a)
	return cloneAssignment(a), nil
}

func validateTargetWorker(w ExternalWorker, a WorkerAssignment) error {
	if w.Revoked {
		return ErrWorkerRevoked
	}
	if w.ActionType != a.ActionType || !WorkerDestinationAllowed(a.Destination, w.AllowedDestinations) ||
		time.Until(a.Deadline) > time.Duration(w.MaxTimeoutMs)*time.Millisecond {
		return fmt.Errorf("%w: assignment exceeds selected worker scope", ErrInvalid)
	}
	return nil
}

// WorkerDestinationAllowed applies the same allowlist before enqueue and claim.
func WorkerDestinationAllowed(destination string, allowed []string) bool {
	if destination == "" {
		return true
	}
	if len(allowed) == 0 {
		return false
	}
	target, isURL := parseWorkerURL(destination)
	for _, entry := range allowed {
		if destination == entry {
			return true
		}
		if isURL {
			if prefix, ok := parseWorkerURL(entry); ok {
				pPath, tPath := prefix.EscapedPath(), target.EscapedPath()
				pathOK := pPath == "" || tPath == pPath ||
					(strings.HasSuffix(pPath, "/") && strings.HasPrefix(tPath, pPath)) ||
					strings.HasPrefix(tPath, pPath+"/")
				if strings.EqualFold(target.Scheme, prefix.Scheme) &&
					strings.EqualFold(target.Host, prefix.Host) && pathOK {
					return true
				}
			} else if strings.EqualFold(target.Host, entry) || strings.EqualFold(target.Hostname(), entry) {
				return true
			}
		}
	}
	return false
}

func parseWorkerURL(raw string) (*url.URL, bool) {
	if !strings.Contains(raw, "://") {
		return nil, false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Fragment != "" {
		return nil, false
	}
	return u, true
}

func (m *MemoryStore) ClaimNextAssignment(ctx context.Context, workerID string) (WorkerAssignment, bool, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return WorkerAssignment{}, false, err
	}
	w, ok := m.workers[workerID]
	if !ok {
		return WorkerAssignment{}, false, ErrNotFound
	}
	if w.Revoked {
		return WorkerAssignment{}, false, ErrWorkerRevoked
	}
	now := time.Now().UTC()
	var ids []string
	for id, a := range m.assignments {
		if a.ActionType == w.ActionType && a.Status == AssignmentQueued && (a.WorkerID == "" || a.WorkerID == workerID) {
			if !now.Before(a.Deadline) {
				a.Status = AssignmentExpired
				a.FinishedAt = &now
				m.assignments[id] = a
				continue
			}
			if WorkerDestinationAllowed(a.Destination, w.AllowedDestinations) &&
				a.Deadline.Sub(now) <= time.Duration(w.MaxTimeoutMs)*time.Millisecond {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return WorkerAssignment{}, false, nil
	}
	sort.Slice(ids, func(i, j int) bool {
		ai, aj := m.assignments[ids[i]], m.assignments[ids[j]]
		if ai.CreatedAt.Equal(aj.CreatedAt) {
			return ai.ID < aj.ID
		}
		return ai.CreatedAt.Before(aj.CreatedAt)
	})
	chosen := m.assignments[ids[0]]
	chosen.WorkerID = workerID
	chosen.Status = AssignmentClaimed
	chosen.LeaseEpoch++
	chosen.ClaimedAt = &now
	m.assignments[chosen.ID] = chosen
	return cloneAssignment(chosen), true, nil
}

func (m *MemoryStore) SubmitAssignmentResult(ctx context.Context, id, workerID string, leaseEpoch int, status string, output map[string]any, errMsg string) (WorkerAssignment, bool, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return WorkerAssignment{}, false, err
	}
	w, ok := m.workers[workerID]
	if !ok {
		return WorkerAssignment{}, false, ErrNotFound
	}
	if w.Revoked {
		return WorkerAssignment{}, false, ErrWorkerRevoked
	}
	a, ok := m.assignments[id]
	if !ok {
		return WorkerAssignment{}, false, ErrNotFound
	}
	if a.WorkerID != workerID || a.LeaseEpoch != leaseEpoch {
		return WorkerAssignment{}, false, fmt.Errorf("%w: stale or unauthorized assignment lease", ErrConflict)
	}
	if _, err := validateAssignmentOutput(status, output, a.OutputLimit(w.MaxOutputBytes)); err != nil {
		return WorkerAssignment{}, false, err
	}
	if a.Status == AssignmentSucceeded || a.Status == AssignmentFailed {
		return cloneAssignment(a), true, nil
	}
	if a.Status != AssignmentClaimed {
		return WorkerAssignment{}, false, fmt.Errorf("%w: assignment is %s", ErrConflict, a.Status)
	}
	now := time.Now().UTC()
	if !now.Before(a.Deadline) {
		a.Status = AssignmentExpired
		a.FinishedAt = &now
		m.assignments[id] = a
		return WorkerAssignment{}, false, fmt.Errorf("%w: assignment deadline expired", ErrConflict)
	}
	a.Status = status
	if status == AssignmentSucceeded {
		a.Output = core.DeepCopyMap(output)
		a.Error = ""
	} else {
		a.Error = errMsg
	}
	a.FinishedAt = &now
	m.assignments[id] = a
	return cloneAssignment(a), false, nil
}

func (m *MemoryStore) GetAssignment(ctx context.Context, id string) (WorkerAssignment, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return WorkerAssignment{}, err
	}
	a, ok := m.assignments[id]
	if !ok {
		return WorkerAssignment{}, ErrNotFound
	}
	return cloneAssignment(a), nil
}

func (m *MemoryStore) CancelAssignment(ctx context.Context, id string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	a, ok := m.assignments[id]
	if !ok {
		return ErrNotFound
	}
	if a.Status == AssignmentQueued || a.Status == AssignmentClaimed {
		now := time.Now().UTC()
		a.Status = AssignmentCanceled
		a.LeaseEpoch++
		a.Error = "assignment canceled"
		a.FinishedAt = &now
		m.assignments[id] = a
	}
	return nil
}

const workerColumns = `id, key_digest, action_type, allowed_destinations, max_output_bytes, max_timeout_ms, revoked, created_by, created_at, revoked_at`
const assignmentColumns = `id, worker_id, action_type, run_id, workflow_id, task_id, lease_epoch, status, input, output, error, destination, scratch_scope, deadline, created_at, claimed_at, finished_at`

func scanWorker(row pgx.Row) (ExternalWorker, error) {
	var w ExternalWorker
	var destRaw []byte
	if err := row.Scan(&w.ID, &w.KeyDigest, &w.ActionType, &destRaw, &w.MaxOutputBytes, &w.MaxTimeoutMs, &w.Revoked, &w.CreatedBy, &w.CreatedAt, &w.RevokedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ExternalWorker{}, ErrNotFound
		}
		return ExternalWorker{}, err
	}
	if len(destRaw) > 0 {
		if err := json.Unmarshal(destRaw, &w.AllowedDestinations); err != nil {
			return ExternalWorker{}, err
		}
	}
	return w, nil
}

func scanAssignment(row pgx.Row) (WorkerAssignment, error) {
	var a WorkerAssignment
	var inRaw, outRaw []byte
	if err := row.Scan(&a.ID, &a.WorkerID, &a.ActionType, &a.RunID, &a.WorkflowID, &a.TaskID, &a.LeaseEpoch, &a.Status, &inRaw, &outRaw, &a.Error, &a.Destination, &a.ScratchScope, &a.Deadline, &a.CreatedAt, &a.ClaimedAt, &a.FinishedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return WorkerAssignment{}, ErrNotFound
		}
		return WorkerAssignment{}, err
	}
	if len(inRaw) > 0 {
		if err := json.Unmarshal(inRaw, &a.Input); err != nil {
			return WorkerAssignment{}, err
		}
	}
	if len(outRaw) > 0 && string(outRaw) != "null" {
		if err := json.Unmarshal(outRaw, &a.Output); err != nil {
			return WorkerAssignment{}, err
		}
	}
	return a, nil
}

func (s *PostgresStore) RegisterExternalWorker(ctx context.Context, w ExternalWorker) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	w, err := normalizeWorker(w)
	if err != nil {
		return err
	}
	destRaw, err := json.Marshal(w.AllowedDestinations)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO external_workers
			(id, key_digest, action_type, allowed_destinations, max_output_bytes, max_timeout_ms, created_by, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			w.ID, w.KeyDigest, w.ActionType, destRaw, w.MaxOutputBytes, w.MaxTimeoutMs, w.CreatedBy, time.Now().UTC())
		return err
	})
}

func (s *PostgresStore) GetExternalWorker(ctx context.Context, id string) (_ ExternalWorker, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanWorker(s.pool.QueryRow(ctx, "SELECT "+workerColumns+" FROM external_workers WHERE id=$1", id))
}

func (s *PostgresStore) ExternalWorkerByDigest(ctx context.Context, digest string) (_ ExternalWorker, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanWorker(s.pool.QueryRow(ctx, "SELECT "+workerColumns+" FROM external_workers WHERE key_digest=$1 AND NOT revoked", digest))
}

func (s *PostgresStore) ListExternalWorkers(ctx context.Context) (_ []ExternalWorker, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, "SELECT "+workerColumns+" FROM external_workers ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExternalWorker{}
	for rows.Next() {
		w, err := scanWorker(rows)
		if err != nil {
			return nil, err
		}
		w.KeyDigest = ""
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *PostgresStore) RevokeExternalWorker(ctx context.Context, id string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		now := time.Now().UTC()
		tag, err := tx.Exec(ctx, "UPDATE external_workers SET revoked=true, revoked_at=$2 WHERE id=$1", id, now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		_, err = tx.Exec(ctx, `UPDATE worker_assignments
			SET status='CANCELED', error='assigned worker revoked', lease_epoch=lease_epoch+1, finished_at=$2
			WHERE worker_id=$1 AND status IN ('QUEUED','CLAIMED')`, id, now)
		return err
	})
}

func (s *PostgresStore) EnqueueAssignment(ctx context.Context, a WorkerAssignment) (out WorkerAssignment, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if a.ID == "" || a.ActionType == "" || a.ScratchScope == "" || !a.Deadline.After(time.Now().UTC()) {
		return WorkerAssignment{}, fmt.Errorf("%w: invalid assignment", ErrInvalid)
	}
	if a.Input == nil {
		a.Input = map[string]any{}
	}
	inRaw, err := encodeJSONField(a.Input)
	if err != nil {
		return WorkerAssignment{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = s.writeTx(ctx, func(tx pgx.Tx) error {
		if a.WorkerID != "" {
			w, err := scanWorker(tx.QueryRow(ctx, "SELECT "+workerColumns+" FROM external_workers WHERE id=$1 FOR SHARE", a.WorkerID))
			if err != nil {
				return err
			}
			if err := validateTargetWorker(w, a); err != nil {
				return err
			}
		}
		var scanErr error
		out, scanErr = scanAssignment(tx.QueryRow(ctx, `INSERT INTO worker_assignments
			(id, action_type, run_id, workflow_id, task_id, lease_epoch, status, input, destination, scratch_scope, deadline, created_at, worker_id)
			VALUES ($1,$2,$3,$4,$5,0,'QUEUED',$6,$7,$8,$9,$10,$11)
			RETURNING `+assignmentColumns,
			a.ID, a.ActionType, a.RunID, a.WorkflowID, a.TaskID, inRaw, a.Destination, a.ScratchScope, a.Deadline, time.Now().UTC(), a.WorkerID))
		return scanErr
	})
	return out, err
}

func (s *PostgresStore) ClaimNextAssignment(ctx context.Context, workerID string) (out WorkerAssignment, claimed bool, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		w, err := scanWorker(tx.QueryRow(ctx, "SELECT "+workerColumns+" FROM external_workers WHERE id=$1 FOR SHARE", workerID))
		if err != nil {
			return err
		}
		if w.Revoked {
			return ErrWorkerRevoked
		}
		now := time.Now().UTC()
		if _, err := tx.Exec(ctx, `UPDATE worker_assignments SET status='EXPIRED', finished_at=$2
			WHERE action_type=$1 AND status='QUEUED' AND deadline<=$2`, w.ActionType, now); err != nil {
			return err
		}
		// Read only the queue's eligibility fields. Lock a candidate only
		// when it is eligible for this worker's registration.
		rows, err := tx.Query(ctx, `SELECT id,destination FROM worker_assignments
			WHERE action_type=$1 AND status='QUEUED' AND deadline>$2 AND deadline<=$3 AND worker_id IN ('',$4)`,
			w.ActionType, now, now.Add(time.Duration(w.MaxTimeoutMs)*time.Millisecond), workerID)
		if err != nil {
			return err
		}
		var eligible []string
		for rows.Next() {
			var id, destination string
			if err := rows.Scan(&id, &destination); err != nil {
				rows.Close()
				return err
			}
			if WorkerDestinationAllowed(destination, w.AllowedDestinations) {
				eligible = append(eligible, id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(eligible) == 0 {
			return nil
		}
		row, err := scanAssignment(tx.QueryRow(ctx, `UPDATE worker_assignments SET
			worker_id=$1, status='CLAIMED', lease_epoch=lease_epoch+1, claimed_at=$3
			WHERE id = (
				SELECT id FROM worker_assignments
				WHERE action_type=$2 AND status='QUEUED' AND deadline>$3 AND id=ANY($4) AND worker_id IN ('',$1)
				ORDER BY created_at, id
				FOR UPDATE SKIP LOCKED
				LIMIT 1
			)
			RETURNING `+assignmentColumns, workerID, w.ActionType, now, eligible))
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		out, claimed = row, true
		return nil
	})
	return out, claimed, err
}

func (s *PostgresStore) SubmitAssignmentResult(ctx context.Context, id, workerID string, leaseEpoch int, status string, output map[string]any, errMsg string) (out WorkerAssignment, duplicate bool, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	expired := false
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		w, err := scanWorker(tx.QueryRow(ctx, "SELECT "+workerColumns+" FROM external_workers WHERE id=$1 FOR SHARE", workerID))
		if err != nil {
			return err
		}
		if w.Revoked {
			return ErrWorkerRevoked
		}
		a, err := scanAssignment(tx.QueryRow(ctx, "SELECT "+assignmentColumns+" FROM worker_assignments WHERE id=$1 FOR UPDATE", id))
		if err != nil {
			return err
		}
		if a.WorkerID != workerID || a.LeaseEpoch != leaseEpoch {
			return fmt.Errorf("%w: stale or unauthorized assignment lease", ErrConflict)
		}
		rawOut, err := validateAssignmentOutput(status, output, a.OutputLimit(w.MaxOutputBytes))
		if err != nil {
			return err
		}
		if a.Status == AssignmentSucceeded || a.Status == AssignmentFailed {
			out, duplicate = a, true
			return nil
		}
		if a.Status != AssignmentClaimed {
			return fmt.Errorf("%w: assignment is %s", ErrConflict, a.Status)
		}
		now := time.Now().UTC()
		if !now.Before(a.Deadline) {
			_, err := tx.Exec(ctx, "UPDATE worker_assignments SET status='EXPIRED', finished_at=$2 WHERE id=$1", id, now)
			expired = err == nil
			return err
		}
		if status == AssignmentSucceeded {
			errMsg = ""
		} else {
			rawOut = nil
		}
		out, err = scanAssignment(tx.QueryRow(ctx, `UPDATE worker_assignments
			SET status=$2, output=$3::jsonb, error=$4, finished_at=$5
			WHERE id=$1
			RETURNING `+assignmentColumns, id, status, rawOut, errMsg, now))
		return err
	})
	if err == nil && expired {
		return WorkerAssignment{}, false, fmt.Errorf("%w: assignment deadline expired", ErrConflict)
	}
	return out, duplicate, err
}

func (s *PostgresStore) GetAssignment(ctx context.Context, id string) (_ WorkerAssignment, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanAssignment(s.pool.QueryRow(ctx, "SELECT "+assignmentColumns+" FROM worker_assignments WHERE id=$1", id))
}

func (s *PostgresStore) CancelAssignment(ctx context.Context, id string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE worker_assignments
			SET status='CANCELED', lease_epoch=lease_epoch+1, error='assignment canceled', finished_at=$2
			WHERE id=$1 AND status IN ('QUEUED','CLAIMED')`, id, time.Now().UTC())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM worker_assignments WHERE id=$1)", id).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return ErrNotFound
			}
		}
		return nil
	})
}
