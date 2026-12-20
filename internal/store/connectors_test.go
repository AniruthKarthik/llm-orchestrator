package store

import (
	"errors"
	"testing"
	"time"
)

func TestConnectorGrantsStoreAndValidation(t *testing.T) {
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

			// Delegated grant requires ownerMemberId.
			if _, err := s.PutConnectorGrant(ctx, ConnectorGrant{
				ID: "bad-del", Provider: "google_workspace", GrantType: GrantDelegatedUser,
				AuthURL: "https://auth.example.com/o", TokenURL: "https://auth.example.com/t",
				ClientID: "cid", RequestedScopes: []string{"gmail.readonly"},
			}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected invalid for missing ownerMemberId, got %v", err)
			}

			// Non-local HTTP rejected.
			if _, err := s.PutConnectorGrant(ctx, ConnectorGrant{
				ID: "bad-http", Provider: "slack", GrantType: GrantTeam,
				AuthURL: "http://slack.example.com/o", TokenURL: "https://slack.example.com/t",
				ClientID: "cid", RequestedScopes: []string{"chat:write"},
			}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected invalid for non-local HTTP URL, got %v", err)
			}

			// Raw secret rejected in clientSecretRef.
			if _, err := s.PutConnectorGrant(ctx, ConnectorGrant{
				ID: "bad-ref", Provider: "slack", GrantType: GrantTeam,
				AuthURL: "https://slack.example.com/o", TokenURL: "https://slack.example.com/t",
				ClientID: "cid", ClientSecretRef: "sk-live-secret", RequestedScopes: []string{"chat:write"},
			}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected invalid for raw secret ref, got %v", err)
			}

			// Save team and delegated grants.
			exp := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
			team, err := s.PutConnectorGrant(ctx, ConnectorGrant{
				ID: "gws-team", Provider: "google_workspace", GrantType: GrantTeam,
				AccountLabel: "ops@example.com",
				AuthURL: "https://accounts.google.com/o/oauth2/v2/auth",
				TokenURL: "https://oauth2.googleapis.com/token",
				ClientID: "cid-1", ClientSecretRef: "gws-client-secret",
				RequestedScopes: []string{"drive.readonly", "gmail.send"},
				GrantedScopes:   []string{"drive.readonly"},
				Status:          ConnectorConnected,
				ExpiresAt:       &exp,
				CreatedBy:       "owner",
			})
			if err != nil {
				t.Fatal(err)
			}
			if status := ComputeConnectorStatus(team, time.Now().UTC()); status != ConnectorInsufficientScopes {
				t.Fatalf("expected INSUFFICIENT_SCOPES, got %s", status)
			}
			if status := ComputeConnectorStatus(team, exp.Add(time.Second)); status != ConnectorExpired {
				t.Fatalf("expected EXPIRED, got %s", status)
			}

			del, err := s.PutConnectorGrant(ctx, ConnectorGrant{
				ID: "gws-user", Provider: "google_workspace", GrantType: GrantDelegatedUser,
				OwnerMemberID: "alice",
				AuthURL: "https://accounts.google.com/o/oauth2/v2/auth",
				TokenURL: "https://oauth2.googleapis.com/token",
				ClientID: "cid-2",
				RequestedScopes: []string{"calendar.readonly"},
				GrantedScopes:   []string{"calendar.readonly"},
				Status:          ConnectorConnected,
				ExpiresAt:       &exp,
				CreatedBy:       "alice",
			})
			if err != nil || del.OwnerMemberID != "alice" {
				t.Fatalf("save delegated: %+v (%v)", del, err)
			}
			if status := ComputeConnectorStatus(del, time.Now().UTC()); status != ConnectorConnected {
				t.Fatalf("expected CONNECTED, got %s", status)
			}

			list, err := s.ListConnectorGrants(ctx)
			if err != nil || len(list) != 2 {
				t.Fatalf("list got %d (%v)", len(list), err)
			}
			if err := s.DeleteConnectorGrant(ctx, "gws-team"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.GetConnectorGrant(ctx, "gws-team"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("expected not found after delete, got %v", err)
			}
		})
	}
}

