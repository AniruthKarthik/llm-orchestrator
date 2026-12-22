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
				AuthURL:      "https://accounts.google.com/o/oauth2/v2/auth",
				TokenURL:     "https://oauth2.googleapis.com/token",
				ClientID:     "cid-1", ClientSecretRef: "gws-client-secret",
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
				OwnerMemberID:   "alice",
				AuthURL:         "https://accounts.google.com/o/oauth2/v2/auth",
				TokenURL:        "https://oauth2.googleapis.com/token",
				ClientID:        "cid-2",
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

func TestConnectorAuthorizationRotationAndAppBinding(t *testing.T) {
	t.Run("memory", func(t *testing.T) { checkConnectorAuthorization(t, NewMemoryStore()) })
	t.Run("postgres", func(t *testing.T) {
		db, err := NewPostgresStore(t.Context(), postgresTestSchema(t), postgresTestMigrations)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		checkConnectorAuthorization(t, db)
	})
}

func checkConnectorAuthorization(t *testing.T, db Store) {
	t.Helper()
	ctx := t.Context()
	grant, err := db.CreateConnectorGrant(ctx, ConnectorGrant{
		ID: "app-connector", Provider: "generic_oauth", GrantType: GrantTeam, Status: ConnectorConnected,
		AuthURL: "https://fixture.test/auth", TokenURL: "https://fixture.test/token", ClientID: "client",
		RequestedScopes: []string{"files.read"}, GrantedScopes: []string{"files.read"},
	})
	if err != nil {
		t.Fatal(err)
	}
	original := CredentialRecord{ID: grant.CredentialID, Ciphertext: []byte("stored fixture")}
	if err := db.PutCredential(ctx, original); err != nil {
		t.Fatal(err)
	}
	bound := WithAppConnectorBindings(ctx, map[string]AppConnectionBinding{"files": {
		ConnectorID: grant.ID, CredentialID: grant.CredentialID, Provider: grant.Provider,
		CreatedAt: grant.CreatedAt, RequiredScopes: []string{"files.read"},
	}})
	if _, err := db.GetConnectorGrant(bound, grant.ID); err != nil {
		t.Fatal(err)
	}
	if AppConnectorTokenAllowed(bound, grant.CredentialID, nil) ||
		!AppConnectorTokenAllowed(bound, grant.CredentialID, grant.GrantedScopes) {
		t.Fatal("token checks must enforce the release's required scopes")
	}

	narrowed := grant
	narrowed.GrantedScopes = nil
	narrowed, err = db.UpdateConnectorGrant(ctx, narrowed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetConnectorGrant(bound, grant.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("app binding accepted loss of scope: %v", err)
	}
	replacement := CredentialRecord{ID: "new-app-connector", Ciphertext: []byte("replacement fixture")}
	grant.CredentialID = replacement.ID
	if _, err := db.UpdateConnectorAuthorization(ctx, grant, &replacement); !errors.Is(err, ErrConflict) {
		t.Fatalf("outdated authorization update returned %v", err)
	}
	if _, err := db.Credential(ctx, replacement.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rejected authorization left a new credential: %v", err)
	}
	grant.UpdatedAt = narrowed.UpdatedAt
	updated, err := db.UpdateConnectorAuthorization(ctx, grant, &replacement)
	if err != nil || updated.CredentialID != replacement.ID {
		t.Fatalf("rotated connector credential = %q, err = %v", updated.CredentialID, err)
	}
	if _, err := db.Credential(ctx, original.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("retired authorization remained in vault: %v", err)
	}
	if _, err := db.GetConnectorGrant(bound, grant.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("app binding accepted new consent: %v", err)
	}
	revoked := updated
	revoked.Status, revoked.GrantedScopes = ConnectorRevoked, nil
	revoked.UpdatedAt = narrowed.UpdatedAt
	if _, err := db.UpdateConnectorAuthorization(ctx, revoked, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("outdated revocation returned %v", err)
	}
	if _, err := db.Credential(ctx, replacement.ID); err != nil {
		t.Fatalf("outdated revocation removed the current credential: %v", err)
	}
	revoked.UpdatedAt = updated.UpdatedAt
	if _, err := db.UpdateConnectorAuthorization(ctx, revoked, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Credential(ctx, replacement.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked credential remained in vault: %v", err)
	}

}
