package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type ChannelIdentity struct {
	Channel         string    `json:"channel"`
	ExternalUserID  string    `json:"externalUserId"`
	MemberID        string    `json:"memberId"`
	AllowedChannels []string  `json:"allowedChannels,omitempty"`
	Enabled         bool      `json:"enabled"`
	CreatedBy       string    `json:"createdBy,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
}

type ChannelStore interface {
	PutChannelIdentity(context.Context, ChannelIdentity) (ChannelIdentity, error)
	GetChannelIdentity(ctx context.Context, channel, externalUserID string) (ChannelIdentity, error)
	ListChannelIdentities(ctx context.Context, channel string) ([]ChannelIdentity, error)
	DeleteChannelIdentity(ctx context.Context, channel, externalUserID string) error
	ClaimChannelDelivery(ctx context.Context, channel, deliveryID, status string) (bool, error)
}

func validateChannelIdentity(ci *ChannelIdentity) error {
	ci.Channel = strings.ToLower(strings.TrimSpace(ci.Channel))
	switch ci.Channel {
	case "slack", "discord", "whatsapp", "voice":
	default:
		return fmt.Errorf("%w: unsupported channel %q", ErrInvalid, ci.Channel)
	}
	ci.ExternalUserID = strings.TrimSpace(ci.ExternalUserID)
	ci.MemberID = strings.TrimSpace(ci.MemberID)
	if ci.ExternalUserID == "" || len(ci.ExternalUserID) > 128 || strings.ContainsAny(ci.ExternalUserID, " \r\n\t\x00") {
		return fmt.Errorf("%w: invalid externalUserId", ErrInvalid)
	}
	if ci.MemberID == "" || len(ci.MemberID) > 128 || strings.ContainsAny(ci.MemberID, " \r\n\t\x00") {
		return fmt.Errorf("%w: invalid memberId", ErrInvalid)
	}
	for i, ch := range ci.AllowedChannels {
		ci.AllowedChannels[i] = strings.TrimSpace(ch)
		if ci.AllowedChannels[i] == "" {
			return fmt.Errorf("%w: empty allowedChannel entry", ErrInvalid)
		}
	}
	return nil
}

func (ci ChannelIdentity) AllowsRoom(roomID string) bool {
	if len(ci.AllowedChannels) == 0 {
		return true
	}
	return slices.Contains(ci.AllowedChannels, roomID)
}

// AllowsDiscordRoom applies both guild and channel restrictions to an interaction.
func (ci ChannelIdentity) AllowsDiscordRoom(guildID, channelID string) bool {
	var hasGuilds, hasChannels, guildMatch, channelMatch bool
	for _, entry := range ci.AllowedChannels {
		if strings.HasPrefix(entry, "guild:") {
			hasGuilds = true
			guildMatch = guildMatch || (guildID != "" && entry == "guild:"+guildID)
		} else {
			hasChannels = true
			channelMatch = channelMatch || entry == channelID
		}
	}
	return (!hasGuilds || guildMatch) && (!hasChannels || channelMatch)
}

const (
	channelGoalRunPrefix = "channel-goal-"
	channelGoalRateLimit = 30
	channelGoalWindow    = time.Minute
)

var (
	ErrChannelGoalDuplicate = errors.New("channel goal delivery already processed")
	ErrChannelGoalRateLimit = errors.New("workspace chat goal intake limit reached")
)

// ChannelGoalAdmission binds an authenticated chat delivery to its workspace run.
type ChannelGoalAdmission struct {
	Channel        string
	DeliveryID     string
	ExternalUserID string
	RoomID         string
	GuildID        string
}

func (a ChannelGoalAdmission) RunID() string {
	return fmt.Sprintf("%s%x", channelGoalRunPrefix, sha256.Sum256([]byte(a.Channel+"\x00"+a.DeliveryID)))
}

func (a ChannelGoalAdmission) validate(run RunRecord) error {
	switch a.Channel {
	case "slack", "whatsapp", "discord":
	default:
		return ErrInvalid
	}
	if a.DeliveryID == "" || len(a.DeliveryID) > 512 || strings.ContainsRune(a.DeliveryID, 0) ||
		a.ExternalUserID == "" || a.RoomID == "" || run.ID != a.RunID() || run.WorkflowID != "goal-"+run.ID ||
		run.ParentID != "" || run.Definition.GoalPlan == nil {
		return ErrInvalid
	}
	return nil
}

func (a ChannelGoalAdmission) authorizes(ci ChannelIdentity, actor string) bool {
	if !ci.Enabled || actor == "" || ci.MemberID != actor {
		return false
	}
	if a.Channel == "discord" {
		return ci.AllowsDiscordRoom(a.GuildID, a.RoomID)
	}
	return ci.AllowsRoom(a.RoomID)
}

func (m *MemoryStore) admitChannelGoal(a ChannelGoalAdmission, actor string) error {
	identity := m.channelIdentities[a.Channel+"\x00"+a.ExternalUserID]
	if !a.authorizes(identity, actor) || (actor != "owner" && m.members[actor].Role != "operator") {
		return ErrAdmissionActor
	}
	deliveryKey := a.Channel + "\x00" + a.DeliveryID
	if _, exists := m.channelDeliveries[deliveryKey]; exists {
		return ErrChannelGoalDuplicate
	}
	if _, exists := m.runs[a.RunID()]; exists {
		return ErrConflict
	}
	limit := m.budget.MaxConcurrentRuns
	cutoff := time.Now().UTC().Add(-channelGoalWindow)
	var active, recent int
	for _, entry := range m.runs {
		run := entry.record
		isChannelGoal := strings.HasPrefix(run.ID, channelGoalRunPrefix)
		if isChannelGoal && run.CreatedAt.After(cutoff) {
			recent++
		}
		if limit > 0 && (run.Status == RunRunning || (isChannelGoal && run.Status == RunQueued)) {
			active++
		}
	}
	if limit > 0 && active >= limit {
		return ErrBudgetExhausted
	}
	if recent >= channelGoalRateLimit {
		return ErrChannelGoalRateLimit
	}
	m.channelDeliveries[deliveryKey] = "PROCESSED"
	return nil
}

func admitPostgresChannelGoal(ctx context.Context, tx pgx.Tx, a ChannelGoalAdmission, actor string) error {
	policy, err := lockBudgetPolicy(ctx, tx)
	if err != nil {
		return err
	}
	identity, err := scanChannelIdentity(tx.QueryRow(ctx, `SELECT channel,external_user_id,member_id,allowed_channels,enabled,created_by,created_at
		FROM channel_identities WHERE channel=$1 AND external_user_id=$2 FOR SHARE`, a.Channel, a.ExternalUserID))
	if errors.Is(err, ErrNotFound) {
		return ErrAdmissionActor
	}
	if err != nil {
		return err
	}
	if !a.authorizes(identity, actor) {
		return ErrAdmissionActor
	}
	if actor != "owner" {
		var id string
		err := tx.QueryRow(ctx, "SELECT id FROM workspace_members WHERE id=$1 AND role='operator' FOR SHARE", actor).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAdmissionActor
		}
		if err != nil {
			return err
		}
	}
	var duplicate bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM channel_deliveries WHERE channel=$1 AND delivery_id=$2)`, a.Channel, a.DeliveryID).Scan(&duplicate); err != nil {
		return err
	}
	if duplicate {
		return ErrChannelGoalDuplicate
	}

	// The budget lock serializes check-and-create across chat deliveries and run starts.
	prefix := channelGoalRunPrefix + "%"
	if policy.MaxConcurrentRuns > 0 {
		var active int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM execution_runs WHERE status='RUNNING' OR (status='QUEUED' AND id LIKE $1)`, prefix).Scan(&active); err != nil {
			return err
		}
		if active >= policy.MaxConcurrentRuns {
			return ErrBudgetExhausted
		}
	}
	now := time.Now().UTC()
	var recent int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM execution_runs WHERE created_at>$1 AND id LIKE $2`, now.Add(-channelGoalWindow), prefix).Scan(&recent); err != nil {
		return err
	}
	if recent >= channelGoalRateLimit {
		return ErrChannelGoalRateLimit
	}
	tag, err := tx.Exec(ctx, `INSERT INTO channel_deliveries (channel, delivery_id, status, received_at)
		VALUES ($1, $2, 'PROCESSED', $3) ON CONFLICT (channel, delivery_id) DO NOTHING`, a.Channel, a.DeliveryID, now)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrChannelGoalDuplicate
	}
	return err
}

func cloneChannelIdentity(ci ChannelIdentity) ChannelIdentity {
	ci.AllowedChannels = append([]string(nil), ci.AllowedChannels...)
	return ci
}

func (m *MemoryStore) PutChannelIdentity(ctx context.Context, ci ChannelIdentity) (ChannelIdentity, error) {
	if err := validateChannelIdentity(&ci); err != nil {
		return ChannelIdentity{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return ChannelIdentity{}, err
	}
	if ci.CreatedAt.IsZero() {
		ci.CreatedAt = time.Now().UTC()
	}
	key := ci.Channel + "\x00" + ci.ExternalUserID
	m.channelIdentities[key] = cloneChannelIdentity(ci)
	return cloneChannelIdentity(ci), nil
}

func (m *MemoryStore) GetChannelIdentity(ctx context.Context, channel, externalUserID string) (ChannelIdentity, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return ChannelIdentity{}, err
	}
	ci, ok := m.channelIdentities[strings.ToLower(channel)+"\x00"+externalUserID]
	if !ok {
		return ChannelIdentity{}, ErrNotFound
	}
	return cloneChannelIdentity(ci), nil
}

func (m *MemoryStore) ListChannelIdentities(ctx context.Context, channel string) ([]ChannelIdentity, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	want := strings.ToLower(strings.TrimSpace(channel))
	out := []ChannelIdentity{}
	for _, ci := range m.channelIdentities {
		if want == "" || ci.Channel == want {
			out = append(out, cloneChannelIdentity(ci))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Channel != out[j].Channel {
			return out[i].Channel < out[j].Channel
		}
		return out[i].ExternalUserID < out[j].ExternalUserID
	})
	return out, nil
}

func (m *MemoryStore) DeleteChannelIdentity(ctx context.Context, channel, externalUserID string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	key := strings.ToLower(channel) + "\x00" + externalUserID
	if _, ok := m.channelIdentities[key]; !ok {
		return ErrNotFound
	}
	delete(m.channelIdentities, key)
	return nil
}

func (m *MemoryStore) ClaimChannelDelivery(ctx context.Context, channel, deliveryID, status string) (bool, error) {
	channel = strings.ToLower(strings.TrimSpace(channel))
	deliveryID = strings.TrimSpace(deliveryID)
	if channel == "" || deliveryID == "" {
		return false, fmt.Errorf("%w: channel and deliveryId are required", ErrInvalid)
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	key := channel + "\x00" + deliveryID
	if _, exists := m.channelDeliveries[key]; exists {
		return false, nil
	}
	m.channelDeliveries[key] = status
	return true, nil
}

func scanChannelIdentity(row pgx.Row) (ChannelIdentity, error) {
	var ci ChannelIdentity
	var raw []byte
	if err := row.Scan(&ci.Channel, &ci.ExternalUserID, &ci.MemberID, &raw, &ci.Enabled, &ci.CreatedBy, &ci.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ChannelIdentity{}, ErrNotFound
		}
		return ChannelIdentity{}, err
	}
	_ = json.Unmarshal(raw, &ci.AllowedChannels)
	return ci, nil
}

func (s *PostgresStore) PutChannelIdentity(ctx context.Context, ci ChannelIdentity) (_ ChannelIdentity, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	if err := validateChannelIdentity(&ci); err != nil {
		return ChannelIdentity{}, err
	}
	raw, _ := json.Marshal(nonNilStrings(ci.AllowedChannels))
	now := time.Now().UTC()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var saved ChannelIdentity
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		var err error
		saved, err = scanChannelIdentity(tx.QueryRow(ctx, `INSERT INTO channel_identities
			(channel, external_user_id, member_id, allowed_channels, enabled, created_by, created_at)
			VALUES ($1,$2,$3,$4::jsonb,$5,$6,$7)
			ON CONFLICT (channel, external_user_id) DO UPDATE SET
				member_id=EXCLUDED.member_id,
				allowed_channels=EXCLUDED.allowed_channels,
				enabled=EXCLUDED.enabled
			RETURNING channel, external_user_id, member_id, allowed_channels, enabled, created_by, created_at`,
			ci.Channel, ci.ExternalUserID, ci.MemberID, raw, ci.Enabled, ci.CreatedBy, now))
		return err
	})
	return saved, err
}

func (s *PostgresStore) GetChannelIdentity(ctx context.Context, channel, externalUserID string) (_ ChannelIdentity, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return scanChannelIdentity(s.pool.QueryRow(ctx,
		`SELECT channel, external_user_id, member_id, allowed_channels, enabled, created_by, created_at
		 FROM channel_identities WHERE channel=$1 AND external_user_id=$2`,
		strings.ToLower(channel), externalUserID))
}

func (s *PostgresStore) ListChannelIdentities(ctx context.Context, channel string) (_ []ChannelIdentity, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx,
		`SELECT channel, external_user_id, member_id, allowed_channels, enabled, created_by, created_at
		 FROM channel_identities WHERE ($1='' OR channel=$1) ORDER BY channel, external_user_id`,
		strings.ToLower(strings.TrimSpace(channel)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ChannelIdentity{}
	for rows.Next() {
		ci, err := scanChannelIdentity(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ci)
	}
	return out, rows.Err()
}

func (s *PostgresStore) DeleteChannelIdentity(ctx context.Context, channel, externalUserID string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM channel_identities WHERE channel=$1 AND external_user_id=$2`,
			strings.ToLower(channel), externalUserID)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

func (s *PostgresStore) ClaimChannelDelivery(ctx context.Context, channel, deliveryID, status string) (_ bool, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	channel = strings.ToLower(strings.TrimSpace(channel))
	deliveryID = strings.TrimSpace(deliveryID)
	if channel == "" || deliveryID == "" {
		return false, fmt.Errorf("%w: channel and deliveryId are required", ErrInvalid)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var fresh bool
	err := s.writeTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO channel_deliveries (channel, delivery_id, status, received_at)
			VALUES ($1,$2,$3,$4) ON CONFLICT (channel, delivery_id) DO NOTHING`,
			channel, deliveryID, status, time.Now().UTC())
		if err == nil {
			fresh = tag.RowsAffected() == 1
		}
		return err
	})
	return fresh, err
}
