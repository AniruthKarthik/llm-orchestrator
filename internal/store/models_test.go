package store

import (
	"errors"
	"testing"
)

func TestModelConnectionsStoreAndValidation(t *testing.T) {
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

			// Unsupported consumer subscription accounts rejected during setup.
			for _, badType := range []string{"consumer_subscription", "chatgpt_plus", "claude_pro", "personal_chat"} {
				if _, err := s.PutModelConnection(ctx, ModelConnection{
					ID: "bad-sub", Provider: "openai", AccountType: badType, Enabled: true,
				}); !errors.Is(err, ErrUnsupportedModel) {
					t.Fatalf("accountType %q expected ErrUnsupportedModel, got %v", badType, err)
				}
			}

			// Raw secret rejected in credentialId.
			if _, err := s.PutModelConnection(ctx, ModelConnection{
				ID: "bad-secret", Provider: "openai", CredentialID: "sk-live-1234567890", Enabled: true,
			}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected raw secret rejection, got %v", err)
			}

			// Local provider rejects public cloud endpoints.
			if _, err := s.PutModelConnection(ctx, ModelConnection{
				ID: "bad-local", Provider: "local", Endpoint: "https://api.openai.com/v1", Enabled: true,
			}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected public endpoint rejection for local provider, got %v", err)
			}

			// Cloud connection saved first.
			cloud, err := s.PutModelConnection(ctx, ModelConnection{
				ID:           "cloud-std",
				Provider:     "openai",
				AccountType:  AccountAPIKey,
				CredentialID: "cred-openai",
				Privacy:      PrivacyStandard,
				Capabilities: ModelCapabilities{Tools: true, Vision: true},
				CostPer1kUSD: 0.01,
				MaxLatencyMs: 800,
				Enabled:      true,
			})
			if err != nil || cloud.EntitlementStatus != EntitlementUnverified {
				t.Fatalf("save cloud: %+v (%v)", cloud, err)
			}

			// Local_only connection cannot declare a fallback to a standard cloud connection.
			if _, err := s.PutModelConnection(ctx, ModelConnection{
				ID:               "local-1",
				Provider:         "local",
				Endpoint:         "http://127.0.0.1:11434/v1",
				AllowedFallbacks: []string{"cloud-std"},
				Enabled:          true,
			}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected local_only->cloud fallback rejection, got %v", err)
			}

			local, err := s.PutModelConnection(ctx, ModelConnection{
				ID:           "local-1",
				Provider:     "local",
				Endpoint:     "http://127.0.0.1:11434/v1",
				Models:       []string{"qwen2.5"},
				Capabilities: ModelCapabilities{Tools: true},
				Enabled:      true,
			})
			if err != nil || local.Privacy != PrivacyLocalOnly || !local.Capabilities.Local {
				t.Fatalf("save local: %+v (%v)", local, err)
			}

			if err := s.UpdateModelEntitlement(ctx, "local-1", EntitlementVerified, "ok", []string{"qwen2.5", "llama3"}); err != nil {
				t.Fatal(err)
			}
			// Re-saving same endpoint/account preserves VERIFIED entitlement status.
			resaved, err := s.PutModelConnection(ctx, ModelConnection{
				ID:           "local-1",
				Provider:     "local",
				Endpoint:     "http://127.0.0.1:11434/v1",
				Capabilities: ModelCapabilities{Tools: true, JSON: true},
				Enabled:      true,
			})
			if err != nil || resaved.EntitlementStatus != EntitlementVerified {
				t.Fatalf("expected preserved VERIFIED entitlement, got %+v (%v)", resaved, err)
			}

			list, err := s.ListModelConnections(ctx)
			if err != nil || len(list) != 2 {
				t.Fatalf("list got %d (%v)", len(list), err)
			}

			if err := s.DeleteModelConnection(ctx, "cloud-std"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.GetModelConnection(ctx, "cloud-std"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("expected not found after delete, got %v", err)
			}
		})
	}
}

func TestElevenLabsModelConnectionValidation(t *testing.T) {
	ctx := t.Context()
	s := NewMemoryStore()

	conn, err := s.PutModelConnection(ctx, ModelConnection{
		ID: "el-voice", Provider: "elevenlabs", CredentialID: "el-key",
		Models: []string{"eleven_multilingual_v2"}, Enabled: true,
	})
	if err != nil || conn.Privacy != PrivacyStandard || conn.AccountType != AccountAPIKey ||
		!conn.Capabilities.SpeechSynthesis || conn.Capabilities.Local {
		t.Fatalf("unexpected saved elevenlabs connection: %+v (%v)", conn, err)
	}

	cases := []struct {
		name string
		conn ModelConnection
		want error
	}{
		{"local_only rejected", ModelConnection{ID: "el-bad", Provider: "elevenlabs", Endpoint: "http://127.0.0.1:9999/v1", CredentialID: "el-key", Privacy: PrivacyLocalOnly, Enabled: true}, ErrInvalid},
		{"zero_retention rejected", ModelConnection{ID: "el-bad", Provider: "elevenlabs", CredentialID: "el-key", Privacy: PrivacyEnterpriseZeroRetention, Enabled: true}, ErrInvalid},
		{"enterprise_sso rejected", ModelConnection{ID: "el-bad", Provider: "elevenlabs", CredentialID: "el-key", AccountType: AccountEnterpriseSSO, Enabled: true}, ErrUnsupportedModel},
		{"missing credential rejected", ModelConnection{ID: "el-bad", Provider: "elevenlabs", Enabled: true}, ErrInvalid},
		{"tools capability rejected", ModelConnection{ID: "el-bad", Provider: "elevenlabs", CredentialID: "el-key", Capabilities: ModelCapabilities{Tools: true}, Enabled: true}, ErrInvalid},
		{"transcription capability rejected", ModelConnection{ID: "el-bad", Provider: "elevenlabs", CredentialID: "el-key", Capabilities: ModelCapabilities{AudioTranscription: true}, Enabled: true}, ErrInvalid},
		{"local capability rejected", ModelConnection{ID: "el-bad", Provider: "elevenlabs", CredentialID: "el-key", Capabilities: ModelCapabilities{Local: true}, Enabled: true}, ErrInvalid},
		{"non-loopback http rejected", ModelConnection{ID: "el-bad", Provider: "elevenlabs", Endpoint: "http://192.168.1.5:8000/v1", CredentialID: "el-key", Enabled: true}, ErrInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.PutModelConnection(ctx, tc.conn); !errors.Is(err, tc.want) {
				t.Fatalf("%s: expected %v, got %v", tc.name, tc.want, err)
			}
		})
	}
}

