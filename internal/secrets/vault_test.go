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
	for _, wrong := range []Scope{{"other", "openai", "generate"}, {"agent", "groq", "generate"}, {"agent", "openai", "send"}} {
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
