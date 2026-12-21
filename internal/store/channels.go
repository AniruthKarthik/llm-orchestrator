package store

import (
	"context"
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

