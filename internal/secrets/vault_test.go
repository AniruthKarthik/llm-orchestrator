package secrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestCredentialLifecycle(t *testing.T) {
	ctx := context.Background()
	db := store.NewMemoryStore()
	master := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))
	vault, err := NewVault(db, master)
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{AgentID: "agent", Provider: "openai", Action: "generate"}
	const secret = "private-test-provider-key"
	if err := vault.Put(ctx, "report", scope, secret, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	row, err := db.Credential(ctx, "report")
	if err != nil || bytes.Contains(row.Ciphertext, []byte(secret)) {
		t.Fatal("credential storage", err)
	}
	for _, wrong := range []Scope{
		{AgentID: "other", Provider: "openai", Action: "generate"},
		{AgentID: "agent", Provider: "groq", Action: "generate"},
		{AgentID: "agent", Provider: "openai", Action: "send"},
	} {
		if _, err := vault.resolve(ctx, "report", wrong); !errors.Is(err, ErrDenied) {
			t.Fatal("scope", err)
		}
	}
	other, _ := store.NewMemoryWorkspace("blue")
	if err := other.PutCredential(ctx, row); err != nil {
		t.Fatal(err)
	}
	copied, _ := NewVault(other, master)
	if _, err := copied.resolve(ctx, "report", scope); !errors.Is(err, ErrDenied) {
		t.Fatal("copied record", err)
	}
	if err := vault.Put(ctx, "report", scope, "rotated-key", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if key, err := vault.resolve(ctx, "report", scope); err != nil || key != "rotated-key" {
		t.Fatal("rotation", err)
	}
	if err := db.DeleteCredential(ctx, "report"); err != nil {
		t.Fatal(err)
	}
	if _, err := vault.resolve(ctx, "report", scope); !errors.Is(err, ErrDenied) {
		t.Fatal("revocation", err)
	}
	if err := vault.Put(ctx, "report", scope, secret, time.Now().Add(-time.Hour)); err == nil {
		t.Fatal("accepted expired grant")
	}
}

func TestVaultCrossActionIsolationAndRedactedErrors(t *testing.T) {
	ctx := context.Background()
	db := store.NewMemoryStore()
	master := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	vault, err := NewVault(db, master)
	if err != nil {
		t.Fatal(err)
	}

	exp := time.Now().Add(time.Hour)
	// Seal distinct credentials under all 4 vault actions.
	if err := vault.Put(ctx, "gen", Scope{AgentID: "ag", Provider: "local", Action: "generate"}, "gen-secret", exp); err != nil {
		t.Fatal(err)
	}
	if err := vault.Put(ctx, "tool", Scope{AgentID: "ag", Provider: "crm.upsert", Action: "tool.invoke"}, "tool-secret", exp); err != nil {
		t.Fatal(err)
	}
	if err := vault.Put(ctx, "oauth-cs", Scope{AgentID: "connector:gws", Provider: "google_workspace", Action: "connector.client"}, "cs-secret", exp); err != nil {
		t.Fatal(err)
	}
	if err := vault.PutConnectorGrant(ctx, "oauth-tok", "alice", "google_workspace", OAuthTokenBundle{
		AccessToken: "at-secret", RefreshToken: "rt-secret", ExpiresAt: exp, Scopes: []string{"drive.readonly"},
	}); err != nil {
		t.Fatal(err)
	}

	// Cross-action access must always fail closed.
	if _, err := vault.ResolveModelSecret(ctx, "tool", "ag", "crm.upsert"); !errors.Is(err, ErrDenied) {
		t.Fatalf("tool secret leaked via ResolveModelSecret: %v", err)
	}
	if _, err := vault.ResolveModelSecret(ctx, "oauth-tok", "alice", "google_workspace"); !errors.Is(err, ErrDenied) {
		t.Fatalf("oauth bundle leaked via ResolveModelSecret: %v", err)
	}
	if _, err := vault.ResolveModelSecret(ctx, "oauth-cs", "connector:gws", "google_workspace"); !errors.Is(err, ErrDenied) {
		t.Fatalf("client secret leaked via ResolveModelSecret: %v", err)
	}
	if _, err := vault.ResolveBoundToolSecret(ctx, "gen", "ag", "local", "https://fixture.test", "revision"); !errors.Is(err, ErrDenied) {
		t.Fatalf("model secret leaked via ResolveBoundToolSecret: %v", err)
	}
	if _, err := vault.ResolveConnectorClientSecret(ctx, "tool", "gws", "google_workspace"); !errors.Is(err, ErrDenied) {
		t.Fatalf("tool secret leaked via ResolveConnectorClientSecret: %v", err)
	}
	if _, err := vault.ResolveConnectorGrant(ctx, "oauth-tok", "bob", "google_workspace"); !errors.Is(err, ErrDenied) {
		t.Fatalf("alice oauth bundle readable by bob: %v", err)
	}
	if _, err := vault.ResolveConnectorGrant(ctx, "oauth-tok", "", "google_workspace"); !errors.Is(err, ErrDenied) {
		t.Fatalf("alice oauth bundle readable as team: %v", err)
	}
	if _, err := vault.ResolveConnectorGrant(ctx, "gen", "ag", "local"); !errors.Is(err, ErrDenied) {
		t.Fatalf("model secret readable as oauth bundle: %v", err)
	}
	// Valid local model secret resolves cleanly.
	if sec, err := vault.ResolveModelSecret(ctx, "gen", "ag", "local"); err != nil || sec != "gen-secret" {
		t.Fatalf("expected gen-secret, got %q (%v)", sec, err)
	}
	// Tampered ciphertext rejected.
	row, _ := db.Credential(ctx, "gen")
	row.Ciphertext[0] ^= 0xff
	_ = db.PutCredential(ctx, row)
	if _, err := vault.ResolveModelSecret(ctx, "gen", "ag", "local"); !errors.Is(err, ErrDenied) {
		t.Fatalf("expected ErrDenied on tampered ciphertext, got %v", err)
	}

	// Verify redactedError preserves context.Canceled and strips secret.
	re := &redactedError{err: errors.Join(context.Canceled, errors.New("failed with super-secret-xyz")), secret: "super-secret-xyz"}
	if bytes.Contains([]byte(re.Error()), []byte("super-secret-xyz")) || !errors.Is(re.Unwrap(), context.Canceled) {
		t.Fatalf("bad redactedError behavior: %q unwrap=%v", re.Error(), re.Unwrap())
	}
}

func TestElevenLabsVaultScope(t *testing.T) {
	ctx := t.Context()
	db := store.NewMemoryStore()
	master := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{5}, 32))
	vault, err := NewVault(db, master)
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{AgentID: "tts-task", Provider: "elevenlabs", Action: "generate"}
	const key = "elevenlabs-scoped-test-key"
	if err := vault.Put(ctx, "el-key", scope, key, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("expected elevenlabs credential enrollment to succeed: %v", err)
	}
	prov, err := vault.Provider(ctx, "el-key", "tts-task", "elevenlabs")
	if err != nil || prov.Name() != "elevenlabs" || !prov.Capabilities().SupportsSpeechSynthesis {
		t.Fatalf("unexpected elevenlabs vault provider: %v %v", prov, err)
	}
	for _, wrong := range []struct{ agent, provider string }{
		{"other-task", "elevenlabs"},
		{"tts-task", "openai"},
	} {
		if _, err := vault.Provider(ctx, "el-key", wrong.agent, wrong.provider); !errors.Is(err, ErrDenied) {
			t.Fatalf("expected ErrDenied for %+v, got %v", wrong, err)
		}
	}
}
