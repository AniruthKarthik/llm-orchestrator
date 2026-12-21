package store

import (
	"errors"
	"testing"
)

func TestChannelIdentitiesAndDeliveriesStore(t *testing.T) {
	for _, mode := range []string{"memory", "postgres"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			var s Store
			if mode == "memory" {
				s = NewMemoryStore()
			} else {
				pg, err := NewPostgresStore(ctx, postgresTestSchema(t), postgresTestMigrations)
				if err != nil {
					t.Fatal(err)
				}
				release, err := pg.AcquireExecutionOwner(ctx)
				if err != nil {
					pg.Close()
					t.Fatal(err)
				}
				t.Cleanup(func() { release(); pg.Close() })
				s = pg
			}

			if _, err := s.PutChannelIdentity(ctx, ChannelIdentity{Channel: "telegram", ExternalUserID: "u1", MemberID: "m1"}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected unsupported channel error, got %v", err)
			}

			ci, err := s.PutChannelIdentity(ctx, ChannelIdentity{
				Channel: "slack", ExternalUserID: "U123", MemberID: "ap-1",
				AllowedChannels: []string{"C-OPS"}, Enabled: true, CreatedBy: "owner",
			})
			if err != nil {
				t.Fatal(err)
			}
			if !ci.AllowsRoom("C-OPS") || ci.AllowsRoom("C-OTHER") {
				t.Fatalf("bad room allowlist: %+v", ci)
			}
			got, err := s.GetChannelIdentity(ctx, "slack", "U123")
			if err != nil || got.MemberID != "ap-1" {
				t.Fatalf("get identity mismatch: %+v (%v)", got, err)
			}
			list, err := s.ListChannelIdentities(ctx, "slack")
			if err != nil || len(list) != 1 {
				t.Fatalf("list identity mismatch: %+v (%v)", list, err)
			}

			// Atomic delivery deduplication.
			fresh1, err := s.ClaimChannelDelivery(ctx, "slack", "Ev-1", "PROCESSED")
			if err != nil || !fresh1 {
				t.Fatalf("first claim should be fresh: fresh=%v err=%v", fresh1, err)
			}
			fresh2, err := s.ClaimChannelDelivery(ctx, "slack", "Ev-1", "PROCESSED")
			if err != nil || fresh2 {
				t.Fatalf("second claim should be duplicate: fresh=%v err=%v", fresh2, err)
			}

			if err := s.DeleteChannelIdentity(ctx, "slack", "U123"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.GetChannelIdentity(ctx, "slack", "U123"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("expected ErrNotFound after delete, got %v", err)
			}
		})
	}
}

