package store

import (
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

func TestPruneExpiredRevision(t *testing.T) {
	db := NewMemoryStore()
	now := time.Now()
	f := FileRecord{Handle: core.FileHandle{ID: "f", WorkspaceID: db.WorkspaceID()}, Name: "report.txt", MediaType: "text/plain", CreatedBy: "owner", ExpiresAt: now.Add(time.Hour), Data: []byte("must expire")}
	if _, err := db.PutFile(t.Context(), f, 0); err != nil {
		t.Fatal(err)
	}
	f.ExpiresAt = now.Add(3 * time.Hour)
	f.Data = []byte("current")
	if _, err := db.PutFile(t.Context(), f, 1); err != nil {
		t.Fatal(err)
	}
	if err := db.PruneFiles(t.Context(), now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if len(db.files["f"]) > 0 && len(db.files["f"][0].Data) > 0 {
		t.Fatal("expired revision bytes were retained")
	}
}

func TestPostgresFileReopenAndRevisionRetention(t *testing.T) {
	dsn := postgresTestSchema(t)
	db, err := NewPostgresStore(t.Context(), dsn, postgresTestMigrations)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	f := FileRecord{Handle: core.FileHandle{ID: "retention", WorkspaceID: db.WorkspaceID()}, Name: "report.txt", MediaType: "text/plain", CreatedBy: "owner", ExpiresAt: now.Add(time.Hour), Data: []byte("old bytes")}
	first, err := db.PutFile(t.Context(), f, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.ExpiresAt = now.Add(3 * time.Hour)
	f.Data = []byte("current bytes")
	second, err := db.PutFile(t.Context(), f, 1)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = NewPostgresStore(t.Context(), dsn, postgresTestMigrations)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got, err := db.ReadFile(t.Context(), first.Handle); err != nil || string(got.Data) != "old bytes" {
		t.Fatal("read after reopen", err)
	}
	if err := db.PruneFiles(t.Context(), now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReadFile(t.Context(), first.Handle); err == nil {
		t.Fatal("pruned revision still readable")
	}
	if got, err := db.ReadFile(t.Context(), second.Handle); err != nil || string(got.Data) != "current bytes" {
		t.Fatal("current revision lost", err)
	}
	var count int
	if err := db.pool.QueryRow(t.Context(), "SELECT count(*) FROM file_versions WHERE id=$1", f.Handle.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal("expired bytes remain", count, err)
	}
}
