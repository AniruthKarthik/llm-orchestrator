package store

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

func testFileLifecycle(t *testing.T, db Store) {
	t.Helper()
	ctx := t.Context()
	f := FileRecord{Handle: core.FileHandle{ID: "report", WorkspaceID: db.WorkspaceID()}, Name: "report.csv", MediaType: "text/csv", Data: []byte("name,value\na,1\n"), CreatedBy: "alice", ExpiresAt: time.Now().Add(time.Hour)}
	first, err := db.PutFile(ctx, f, 0)
	if err != nil || first.Handle.Version != 1 || first.SHA256 == "" {
		t.Fatal(first, err)
	}
	f.Data = []byte("name,value\na,2\n")
	second, err := db.PutFile(ctx, f, 1)
	if err != nil || second.Handle.Version != 2 {
		t.Fatal(second, err)
	}
	if _, err := db.PutFile(ctx, f, 1); !errors.Is(err, ErrConflict) {
		t.Fatal("lost update", err)
	}
	old, err := db.ReadFile(ctx, first.Handle)
	if err != nil || !bytes.Contains(old.Data, []byte("a,1")) {
		t.Fatal("old revision", err)
	}
	wrong := second.Handle
	wrong.WorkspaceID = "other"
	if _, err := db.ReadFile(ctx, wrong); !errors.Is(err, ErrNotFound) {
		t.Fatal("cross-workspace handle", err)
	}
	if err := db.RevokeFile(ctx, first.Handle.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReadFile(ctx, first.Handle); !errors.Is(err, ErrNotFound) {
		t.Fatal("revoked file", err)
	}
	f.Handle.ID = "expire"
	f.ExpiresAt = time.Now().Add(time.Hour)
	saved, err := db.PutFile(ctx, f, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PruneFiles(ctx, time.Now().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReadFile(ctx, saved.Handle); !errors.Is(err, ErrNotFound) {
		t.Fatal("retention", err)
	}

	f.Handle.ID = "revision-retention"
	now := time.Now()
	f.ExpiresAt = now.Add(3 * time.Hour)
	retained, err := db.PutFile(ctx, f, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.ExpiresAt = now.Add(time.Hour)
	shortLived, err := db.PutFile(ctx, f, retained.Handle.Version)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PruneFiles(ctx, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReadFile(ctx, shortLived.Handle); !errors.Is(err, ErrNotFound) {
		t.Fatal("short-lived revision remains readable", err)
	}
	if got, err := db.ReadFile(ctx, retained.Handle); err != nil || !bytes.Equal(got.Data, f.Data) {
		t.Fatal("pruning a newer revision removed unexpired contents", got, err)
	}
	if err := db.RevokeFile(ctx, retained.Handle.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReadFile(ctx, retained.Handle); !errors.Is(err, ErrNotFound) {
		t.Fatal("explicit revocation must hide retained revisions", err)
	}
}

func TestMemoryFiles(t *testing.T) { testFileLifecycle(t, NewMemoryStore()) }
func TestPostgresFiles(t *testing.T) {
	db, err := NewPostgresStore(t.Context(), postgresTestSchema(t), postgresTestMigrations)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	testFileLifecycle(t, db)
}

func TestFileValidationAndIntegrity(t *testing.T) {
	db := NewMemoryStore()
	f := FileRecord{Handle: core.FileHandle{ID: "safe", WorkspaceID: db.WorkspaceID()}, Name: "x.txt", MediaType: "text/plain", CreatedBy: "owner", ExpiresAt: time.Now().Add(time.Hour), Data: []byte("safe")}
	for _, alter := range []func(*FileRecord){
		func(f *FileRecord) { f.Data = make([]byte, MaxFileBytes()+1) },
		func(f *FileRecord) { f.Name = "../outside" },
		func(f *FileRecord) { f.Name = "bad\\name" },
		func(f *FileRecord) { f.Data = []byte{255} },
		func(f *FileRecord) { f.MediaType = "invalid" },
		func(f *FileRecord) { f.MediaType = "application/pdf" },
	} {
		bad := f
		alter(&bad)
		if _, err := db.PutFile(t.Context(), bad, 0); !errors.Is(err, ErrInvalid) {
			t.Fatal("accepted invalid file", err)
		}
	}
	saved, err := db.PutFile(t.Context(), f, 0)
	if err != nil {
		t.Fatal(err)
	}
	db.files["safe"][0].Data = []byte("tampered")
	if _, err := db.ReadFile(t.Context(), saved.Handle); !errors.Is(err, ErrInvalid) {
		t.Fatal("accepted corrupted file", err)
	}
}
