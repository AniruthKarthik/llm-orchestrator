package store

import (
	"errors"
	"testing"
	"time"
)

func TestVoiceSessionsLifecycleAndRetention(t *testing.T) {
	ctx := t.Context()
	s := NewMemoryStore()

	// Channel identity accepts "voice".
	ci, err := s.PutChannelIdentity(ctx, ChannelIdentity{
		Channel: "voice", ExternalUserID: "+15550001111", MemberID: "op-1", AllowedChannels: []string{"+15559990000"}, Enabled: true,
	})
	if err != nil || ci.Channel != "voice" || !ci.AllowsRoom("+15559990000") || ci.AllowsRoom("+15558880000") {
		t.Fatalf("unexpected voice channel identity: %+v (%v)", ci, err)
	}

	now := time.Now().UTC()
	active, err := s.PutVoiceSession(ctx, VoiceSession{
		CallID: "call-active", Provider: "twilio", ExternalUserID: "+15550001111", MemberID: "op-1",
		Status: VoiceStatusActive, ConsentGranted: true, ConsentRecordedAt: &now,
		RetentionExpiresAt: now.Add(time.Hour), Transcript: "hello",
	})
	if err != nil || active.CallID != "call-active" {
		t.Fatalf("PutVoiceSession failed: %+v (%v)", active, err)
	}

	expired, err := s.PutVoiceSession(ctx, VoiceSession{
		CallID: "call-expired", Provider: "twilio", ExternalUserID: "+15550001111", MemberID: "op-1",
		Status: VoiceStatusEnded, RetentionExpiresAt: now.Add(-time.Minute),
	})
	if err != nil || expired.CallID != "call-expired" {
		t.Fatalf("seed expired voice session failed: %+v (%v)", expired, err)
	}

	if _, err := s.GetVoiceSession(ctx, "call-expired"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for expired voice session, got %v", err)
	}
	list, err := s.ListVoiceSessions(ctx, 10)
	if err != nil || len(list) != 1 || list[0].CallID != "call-active" {
		t.Fatalf("expected only active voice session in list, got %+v (%v)", list, err)
	}

	pruned, err := s.PruneVoiceSessions(ctx, now)
	if err != nil || pruned != 1 {
		t.Fatalf("expected pruned=1, got %d (%v)", pruned, err)
	}

	// Reject invalid status or >366d retention.
	if _, err := s.PutVoiceSession(ctx, VoiceSession{
		CallID: "bad", ExternalUserID: "+1", MemberID: "op", Status: "UNKNOWN",
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bad status, got %v", err)
	}
	if _, err := s.PutVoiceSession(ctx, VoiceSession{
		CallID: "too-long", ExternalUserID: "+1", MemberID: "op", Status: VoiceStatusActive,
		RetentionExpiresAt: now.Add(400 * 24 * time.Hour),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for excessive retention, got %v", err)
	}
}
