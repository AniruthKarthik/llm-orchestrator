package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	VoiceStatusConsentRequired  = "CONSENT_REQUIRED"
	VoiceStatusActive           = "ACTIVE"
	VoiceStatusResponded        = "RESPONDED"
	VoiceStatusHandoffRequested = "HANDOFF_REQUESTED"
	VoiceStatusCanceled         = "CANCELED"
	VoiceStatusFailed           = "FAILED"
	VoiceStatusEnded            = "ENDED"
)

type VoiceSession struct {
	CallID             string     `json:"callId"`
	Provider           string     `json:"provider"`
	ExternalUserID     string     `json:"externalUserId"`
	MemberID           string     `json:"memberId"`
	RoomID             string     `json:"roomId,omitempty"`
	Status             string     `json:"status"`
	ConsentGranted     bool       `json:"consentGranted"`
	ConsentRecordedAt  *time.Time `json:"consentRecordedAt,omitempty"`
	RetentionExpiresAt time.Time  `json:"retentionExpiresAt"`
	GoalRunID          string     `json:"goalRunId,omitempty"`
	Transcript         string     `json:"transcript,omitempty"`
	ResponseText       string     `json:"responseText,omitempty"`
	HandoffTarget      string     `json:"handoffTarget,omitempty"`
	HandoffReason      string     `json:"handoffReason,omitempty"`
	AudioFileID        string     `json:"audioFileId,omitempty"`
	AudioFileVersion   int        `json:"audioFileVersion,omitempty"`
	CreatedAt          time.Time  `json:"createdAt"`
	UpdatedAt          time.Time  `json:"updatedAt"`
}

func (s VoiceSession) Terminal() bool {
	switch s.Status {
	case VoiceStatusHandoffRequested, VoiceStatusCanceled, VoiceStatusFailed, VoiceStatusEnded:
		return true
	default:
		return false
	}
}

// VoiceTransition carries the call state observed before processing a delivery.
type VoiceTransition struct {
	Session         VoiceSession
	DeliveryID      string
	StopCurrentGoal bool
}

var ErrVoiceDeliveryDuplicate = errors.New("voice delivery already processed")

type VoiceStore interface {
	PutVoiceSession(context.Context, VoiceSession) (VoiceSession, error)
	CommitVoiceTransition(context.Context, VoiceTransition) (VoiceSession, error)
	VoiceDeliveryProcessed(context.Context, string) (bool, error)
	GetVoiceSession(ctx context.Context, callID string) (VoiceSession, error)
	ListVoiceSessions(ctx context.Context, limit int) ([]VoiceSession, error)
	PruneVoiceSessions(ctx context.Context, now time.Time) (int, error)
}

func validateVoiceSession(vs *VoiceSession) error {
	vs.CallID = strings.TrimSpace(vs.CallID)
	vs.Provider = strings.ToLower(strings.TrimSpace(vs.Provider))
	if vs.Provider == "" {
		vs.Provider = "generic"
	}
	vs.ExternalUserID = strings.TrimSpace(vs.ExternalUserID)
	vs.MemberID = strings.TrimSpace(vs.MemberID)
	if vs.CallID == "" || len(vs.CallID) > 128 || strings.ContainsAny(vs.CallID, " \r\n\t\x00/") {
		return fmt.Errorf("%w: invalid voice callId", ErrInvalid)
	}
	if vs.ExternalUserID == "" || len(vs.ExternalUserID) > 128 || vs.MemberID == "" || len(vs.MemberID) > 128 {
		return fmt.Errorf("%w: voice session requires externalUserId and memberId", ErrInvalid)
	}
	switch vs.Status {
	case VoiceStatusConsentRequired, VoiceStatusActive, VoiceStatusResponded, VoiceStatusHandoffRequested, VoiceStatusCanceled, VoiceStatusFailed, VoiceStatusEnded:
	default:
		return fmt.Errorf("%w: invalid voice session status %q", ErrInvalid, vs.Status)
	}
	if vs.RetentionExpiresAt.IsZero() {
		vs.RetentionExpiresAt = time.Now().UTC().Add(7 * 24 * time.Hour)
	}
	if vs.RetentionExpiresAt.After(time.Now().UTC().Add(366 * 24 * time.Hour)) {
		return fmt.Errorf("%w: voice retention exceeds 366 days", ErrInvalid)
	}
	return nil
}

func cloneVoiceSession(vs VoiceSession) VoiceSession {
	vs.ConsentRecordedAt = copyTime(vs.ConsentRecordedAt)
	return vs
}

func (m *MemoryStore) PutVoiceSession(ctx context.Context, vs VoiceSession) (VoiceSession, error) {
	if err := validateVoiceSession(&vs); err != nil {
		return VoiceSession{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return VoiceSession{}, err
	}
	return m.saveVoiceSession(vs, time.Now().UTC()), nil
}

func (m *MemoryStore) saveVoiceSession(vs VoiceSession, now time.Time) VoiceSession {
	if prev, ok := m.voiceSessions[vs.CallID]; ok {
		vs.CreatedAt = prev.CreatedAt
	} else if vs.CreatedAt.IsZero() {
		vs.CreatedAt = now
	}
	vs.UpdatedAt = now
	m.voiceSessions[vs.CallID] = cloneVoiceSession(vs)
	return cloneVoiceSession(vs)
}

func (m *MemoryStore) GetVoiceSession(ctx context.Context, callID string) (VoiceSession, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return VoiceSession{}, err
	}
	vs, ok := m.voiceSessions[strings.TrimSpace(callID)]
	if !ok || !time.Now().UTC().Before(vs.RetentionExpiresAt) {
		return VoiceSession{}, ErrNotFound
	}
	return cloneVoiceSession(vs), nil
}

func (m *MemoryStore) ListVoiceSessions(ctx context.Context, limit int) ([]VoiceSession, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	now := time.Now().UTC()
	out := make([]VoiceSession, 0)
	for _, vs := range m.voiceSessions {
		if now.Before(vs.RetentionExpiresAt) {
			out = append(out, cloneVoiceSession(vs))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].CallID < out[j].CallID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) PruneVoiceSessions(ctx context.Context, now time.Time) (int, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	pruned := 0
	for id, vs := range m.voiceSessions {
		if !now.Before(vs.RetentionExpiresAt) {
			delete(m.voiceSessions, id)
			pruned++
		}
	}
	return pruned, nil
}

const voiceSessionColumns = `call_id, provider, external_user_id, member_id, room_id, status, consent_granted, consent_recorded_at, retention_expires_at, goal_run_id, transcript, response_text, handoff_target, handoff_reason, audio_file_id, audio_file_version, created_at, updated_at`

func scanVoiceSession(row pgx.Row) (VoiceSession, error) {
	var vs VoiceSession
	if err := row.Scan(
		&vs.CallID, &vs.Provider, &vs.ExternalUserID, &vs.MemberID, &vs.RoomID, &vs.Status,
		&vs.ConsentGranted, &vs.ConsentRecordedAt, &vs.RetentionExpiresAt, &vs.GoalRunID,
		&vs.Transcript, &vs.ResponseText, &vs.HandoffTarget, &vs.HandoffReason,
		&vs.AudioFileID, &vs.AudioFileVersion, &vs.CreatedAt, &vs.UpdatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return VoiceSession{}, ErrNotFound
		}
		return VoiceSession{}, err
	}
	return vs, nil
}

func (s *PostgresStore) PutVoiceSession(ctx context.Context, vs VoiceSession) (_ VoiceSession, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if err := validateVoiceSession(&vs); err != nil {
		return VoiceSession{}, err
	}
	now := time.Now().UTC()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var saved VoiceSession
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		var err error
		saved, err = savePostgresVoiceSession(ctx, tx, vs, now, nil)
		return err
	})
	return saved, err
}

func savePostgresVoiceSession(ctx context.Context, tx pgx.Tx, vs VoiceSession, now time.Time, expected *time.Time) (VoiceSession, error) {
	return scanVoiceSession(tx.QueryRow(ctx, `INSERT INTO voice_sessions
			(`+voiceSessionColumns+`)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$17)
			ON CONFLICT (call_id) DO UPDATE SET
				provider=EXCLUDED.provider,
				room_id=EXCLUDED.room_id,
				status=EXCLUDED.status,
				consent_granted=EXCLUDED.consent_granted,
				consent_recorded_at=COALESCE(voice_sessions.consent_recorded_at, EXCLUDED.consent_recorded_at),
				retention_expires_at=EXCLUDED.retention_expires_at,
				goal_run_id=EXCLUDED.goal_run_id,
				transcript=EXCLUDED.transcript,
				response_text=EXCLUDED.response_text,
				handoff_target=EXCLUDED.handoff_target,
				handoff_reason=EXCLUDED.handoff_reason,
				audio_file_id=EXCLUDED.audio_file_id,
				audio_file_version=EXCLUDED.audio_file_version,
				updated_at=EXCLUDED.updated_at
			WHERE $18::timestamptz IS NULL OR voice_sessions.updated_at=$18
			RETURNING `+voiceSessionColumns,
		vs.CallID, vs.Provider, vs.ExternalUserID, vs.MemberID, vs.RoomID, vs.Status,
		vs.ConsentGranted, vs.ConsentRecordedAt, vs.RetentionExpiresAt, vs.GoalRunID,
		vs.Transcript, vs.ResponseText, vs.HandoffTarget, vs.HandoffReason,
		vs.AudioFileID, vs.AudioFileVersion, now, expected))
}

func (s *PostgresStore) GetVoiceSession(ctx context.Context, callID string) (_ VoiceSession, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanVoiceSession(s.pool.QueryRow(ctx,
		`SELECT `+voiceSessionColumns+` FROM voice_sessions WHERE call_id=$1 AND retention_expires_at > $2`,
		strings.TrimSpace(callID), time.Now().UTC()))
}

func (s *PostgresStore) ListVoiceSessions(ctx context.Context, limit int) (_ []VoiceSession, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx,
		`SELECT `+voiceSessionColumns+` FROM voice_sessions WHERE retention_expires_at > $1 ORDER BY updated_at DESC, call_id ASC LIMIT $2`,
		time.Now().UTC(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VoiceSession{}
	for rows.Next() {
		vs, err := scanVoiceSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, vs)
	}
	return out, rows.Err()
}

func (s *PostgresStore) PruneVoiceSessions(ctx context.Context, now time.Time) (_ int, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var pruned int
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM voice_sessions WHERE retention_expires_at <= $1`, now.UTC())
		if err == nil {
			pruned = int(tag.RowsAffected())
		}
		return err
	})
	return pruned, err
}
