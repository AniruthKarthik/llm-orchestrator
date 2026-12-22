package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

func validateVoiceTransition(proposed, existing VoiceSession, found bool, newGoal, actor string) error {
	expectedExisting := !proposed.UpdatedAt.IsZero()
	if found != expectedExisting || (found && !proposed.UpdatedAt.Equal(existing.UpdatedAt)) {
		return fmt.Errorf("%w: voice call changed before admission", ErrConflict)
	}
	if found {
		if existing.ExternalUserID != proposed.ExternalUserID || existing.MemberID != proposed.MemberID ||
			existing.Provider != proposed.Provider {
			return ErrAdmissionActor
		}
		if !time.Now().Before(existing.RetentionExpiresAt) || !voiceStatusTransitionAllowed(existing, proposed) {
			return fmt.Errorf("%w: voice call is closed", ErrConflict)
		}
		if existing.ConsentGranted && !proposed.ConsentGranted {
			return ErrConflict
		}
	}
	if newGoal != "" {
		if !proposed.ConsentGranted || proposed.Status != VoiceStatusResponded || actor != proposed.MemberID {
			return ErrAdmissionActor
		}
	} else if proposed.GoalRunID != existing.GoalRunID {
		return ErrConflict
	}
	if !proposed.ConsentGranted && proposed.Transcript != "" {
		return ErrInvalid
	}
	return nil
}

func voiceStatusTransitionAllowed(current, proposed VoiceSession) bool {
	if !current.Terminal() || current.Status == proposed.Status {
		return true
	}
	return current.Status == VoiceStatusHandoffRequested &&
		(proposed.Status == VoiceStatusEnded || proposed.Status == VoiceStatusCanceled)
}

func latestVoiceStop(transition VoiceTransition, proposed, current VoiceSession) VoiceSession {
	if !transition.StopCurrentGoal || !proposed.Terminal() || current.CallID == "" || proposed.UpdatedAt.Equal(current.UpdatedAt) ||
		proposed.Provider != current.Provider || proposed.MemberID != current.MemberID ||
		proposed.ExternalUserID != current.ExternalUserID {
		return proposed
	}
	// Stop events use the current link and preserve concurrent consent and call metadata.
	current.Status, current.ResponseText = proposed.Status, proposed.ResponseText
	current.HandoffTarget, current.HandoffReason = proposed.HandoffTarget, proposed.HandoffReason
	return current
}

func voiceCallerAuthorized(session VoiceSession, identity ChannelIdentity) bool {
	return identity.Enabled && identity.MemberID == session.MemberID &&
		identity.AllowsRoom(session.RoomID)
}

func (m *MemoryStore) VoiceDeliveryProcessed(ctx context.Context, id string) (bool, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	_, exists := m.channelDeliveries["voice\x00"+id]
	return exists, nil
}

func (m *MemoryStore) CommitVoiceTransition(ctx context.Context, transition VoiceTransition) (VoiceSession, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return VoiceSession{}, err
	}
	return m.commitVoiceTransition(transition, "", "")
}

func (m *MemoryStore) commitVoiceTransition(transition VoiceTransition, newGoal, actor string) (VoiceSession, error) {
	session := transition.Session
	if newGoal != "" && transition.DeliveryID == "" {
		return VoiceSession{}, ErrInvalid
	}
	if err := validateVoiceSession(&session); err != nil {
		return VoiceSession{}, err
	}
	existing, found := m.voiceSessions[session.CallID]
	session = latestVoiceStop(transition, session, existing)
	key := "voice\x00" + transition.DeliveryID
	if transition.DeliveryID != "" {
		identity := m.channelIdentities["voice\x00"+session.ExternalUserID]
		if !voiceCallerAuthorized(session, identity) ||
			(session.MemberID != "owner" && m.members[session.MemberID].Role != "operator") {
			return VoiceSession{}, ErrAdmissionActor
		}
		if _, exists := m.channelDeliveries[key]; exists {
			return VoiceSession{}, ErrVoiceDeliveryDuplicate
		}
	}
	if err := validateVoiceTransition(session, existing, found, newGoal, actor); err != nil {
		return VoiceSession{}, err
	}
	if newGoal != "" {
		if existing.GoalRunID != "" {
			prior := m.runs[existing.GoalRunID]
			if prior == nil || prior.record.Status == RunQueued || prior.record.Status == RunRunning {
				return VoiceSession{}, fmt.Errorf("%w: previous voice goal is still active", ErrConflict)
			}
		}
		session.GoalRunID = newGoal
	}
	if transition.DeliveryID != "" {
		m.channelDeliveries[key] = "PROCESSED"
	}
	return m.saveVoiceSession(session, time.Now().UTC()), nil
}

func (s *PostgresStore) VoiceDeliveryProcessed(ctx context.Context, id string) (_ bool, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var processed bool
	err := s.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM channel_deliveries WHERE channel='voice' AND delivery_id=$1)", id).Scan(&processed)
	return processed, err
}

func (s *PostgresStore) CommitVoiceTransition(ctx context.Context, transition VoiceTransition) (_ VoiceSession, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var saved VoiceSession
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		var err error
		saved, err = commitPostgresVoiceTransition(ctx, tx, transition, "", "")
		return err
	})
	return saved, err
}

func commitPostgresVoiceTransition(ctx context.Context, tx pgx.Tx, transition VoiceTransition, newGoal, actor string) (VoiceSession, error) {
	session := transition.Session
	if newGoal != "" && transition.DeliveryID == "" {
		return VoiceSession{}, ErrInvalid
	}
	if err := validateVoiceSession(&session); err != nil {
		return VoiceSession{}, err
	}
	// Initial deliveries have no session row to lock.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended(current_schema() || ':voice:' || $1, 0))", session.CallID); err != nil {
		return VoiceSession{}, err
	}
	existing, err := scanVoiceSession(tx.QueryRow(ctx, "SELECT "+voiceSessionColumns+" FROM voice_sessions WHERE call_id=$1 FOR UPDATE", session.CallID))
	found := err == nil
	if err != nil && !errors.Is(err, ErrNotFound) {
		return VoiceSession{}, err
	}
	session = latestVoiceStop(transition, session, existing)
	if transition.DeliveryID != "" {
		if err := authorizePostgresVoiceDelivery(ctx, tx, session, transition.DeliveryID); err != nil {
			return VoiceSession{}, err
		}
	}
	if err := validateVoiceTransition(session, existing, found, newGoal, actor); err != nil {
		return VoiceSession{}, err
	}
	if newGoal != "" {
		if existing.GoalRunID != "" {
			var status string
			err := tx.QueryRow(ctx, "SELECT status FROM execution_runs WHERE id=$1", existing.GoalRunID).Scan(&status)
			if errors.Is(err, pgx.ErrNoRows) || status == RunQueued || status == RunRunning {
				return VoiceSession{}, fmt.Errorf("%w: previous voice goal is still active", ErrConflict)
			}
			if err != nil {
				return VoiceSession{}, err
			}
		}
		session.GoalRunID = newGoal
	}
	saved, err := savePostgresVoiceSession(ctx, tx, session, time.Now().UTC(), &session.UpdatedAt)
	if errors.Is(err, ErrNotFound) {
		return VoiceSession{}, fmt.Errorf("%w: voice call changed before admission", ErrConflict)
	}
	return saved, err
}

func authorizePostgresVoiceDelivery(ctx context.Context, tx pgx.Tx, session VoiceSession, id string) error {
	identity, err := scanChannelIdentity(tx.QueryRow(ctx, `SELECT channel,external_user_id,member_id,allowed_channels,enabled,created_by,created_at
		FROM channel_identities WHERE channel='voice' AND external_user_id=$1 FOR SHARE`, session.ExternalUserID))
	if errors.Is(err, ErrNotFound) {
		return ErrAdmissionActor
	}
	if err != nil {
		return err
	}
	if !voiceCallerAuthorized(session, identity) {
		return ErrAdmissionActor
	}
	if session.MemberID != "owner" {
		var memberID string
		err := tx.QueryRow(ctx, "SELECT id FROM workspace_members WHERE id=$1 AND role='operator' FOR SHARE", session.MemberID).Scan(&memberID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAdmissionActor
		}
		if err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `INSERT INTO channel_deliveries (channel,delivery_id,status,received_at)
		VALUES ('voice',$1,'PROCESSED',$2) ON CONFLICT (channel,delivery_id) DO NOTHING`, id, time.Now().UTC())
	if err == nil && tag.RowsAffected() == 0 {
		return ErrVoiceDeliveryDuplicate
	}
	return err
}
