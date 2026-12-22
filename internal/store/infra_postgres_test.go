package store

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/golang-migrate/migrate/v4"
)

func TestPostgresMCPServersLifecycle(t *testing.T) {
	ctx := t.Context()
	db, err := NewPostgresStore(ctx, postgresTestSchema(t), postgresTestMigrations)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	httpSrv, err := db.PutMCPServer(ctx, MCPServer{
		ID:                "crm-http",
		Transport:         MCPTransportStreamableHTTP,
		Endpoint:          "https://mcp.crm.example.com/rpc",
		AllowedHosts:      []string{"mcp.crm.example.com"},
		CredentialID:      "crm-token",
		DefaultSideEffect: true,
		ReadOnlyTools:     []string{"contacts.search"},
		Enabled:           true,
		CreatedBy:         "owner",
	})
	if err != nil || httpSrv.Revision == "" {
		t.Fatalf("PutMCPServer http failed: %+v err=%v", httpSrv, err)
	}

	stdioSrv, err := db.PutMCPServer(ctx, MCPServer{
		ID:                "fs-stdio",
		Transport:         MCPTransportStdio,
		Command:           "/usr/local/bin/mcp-fs",
		Args:              []string{"--root", "/srv/data"},
		AllowedCommands:   []string{"/usr/local/bin/mcp-fs"},
		EnvAllowlist:      []string{"MCP_LOG_LEVEL"},
		DefaultSideEffect: true,
		ReadOnlyTools:     []string{"read_file"},
		Enabled:           true,
		CreatedBy:         "owner",
	})
	if err != nil || stdioSrv.Revision == "" {
		t.Fatalf("PutMCPServer stdio failed: %+v err=%v", stdioSrv, err)
	}

	got, err := db.GetMCPServer(ctx, "crm-http")
	if err != nil || got.Endpoint != httpSrv.Endpoint || got.Revision != httpSrv.Revision || len(got.ReadOnlyTools) != 1 {
		t.Fatalf("GetMCPServer mismatch: %+v err=%v", got, err)
	}

	// Updating ReadOnlyTools updates revision cleanly.
	updated, err := db.PutMCPServer(ctx, MCPServer{
		ID:                "crm-http",
		Transport:         MCPTransportStreamableHTTP,
		Endpoint:          "https://mcp.crm.example.com/rpc",
		AllowedHosts:      []string{"mcp.crm.example.com"},
		CredentialID:      "crm-token",
		DefaultSideEffect: true,
		ReadOnlyTools:     []string{"contacts.search", "deals.get"},
		Enabled:           true,
	})
	if err != nil || updated.Revision == httpSrv.Revision {
		t.Fatalf("expected new revision on update: old=%s new=%s err=%v", httpSrv.Revision, updated.Revision, err)
	}

	list, err := db.ListMCPServers(ctx)
	if err != nil || len(list) != 2 || list[0].ID != "crm-http" || list[1].ID != "fs-stdio" {
		t.Fatalf("unexpected ListMCPServers result: %+v err=%v", list, err)
	}

	if err := db.DeleteMCPServer(ctx, "crm-http"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetMCPServer(ctx, "crm-http"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	if err := db.DeleteMCPServer(ctx, "crm-http"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound on double delete, got %v", err)
	}
}

func TestPostgresKnowledgeHybridVectorAndBM25Fallback(t *testing.T) {
	ctx := t.Context()
	db, err := NewPostgresStore(ctx, postgresTestSchema(t), postgresTestMigrations)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.CreateMember(ctx, Member{ID: "alice", Role: "reader", Kind: "user", KeyDigest: "alice-digest"}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateMember(ctx, Member{ID: "bob", Role: "reader", Kind: "user", KeyDigest: "bob-digest"}); err != nil {
		t.Fatal(err)
	}

	prov := &KnowledgeProvenance{}
	if _, err := db.PutKnowledgeDocument(ctx, KnowledgeDocument{
		SourceType: "manual", SourceID: "secret-auto", Title: "Executive Automobile",
		Revision: "v1", AllowedMembers: []string{"alice"}, Status: KnowledgeStatusActive,
		Provenance: prov,
	}, []KnowledgeChunk{{Location: "sec:1", Text: "Executive automobile lease details.", Embedding: []float32{1, 0}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutKnowledgeDocument(ctx, KnowledgeDocument{
		SourceType: "manual", SourceID: "public-auto", Title: "Fleet Policy",
		Revision: "v1", Status: KnowledgeStatusActive,
		Provenance: prov,
	}, []KnowledgeChunk{{Location: "sec:1", Text: "Company automobile maintenance guide.", Embedding: []float32{0.98, 0.02}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutKnowledgeDocument(ctx, KnowledgeDocument{
		SourceType: "manual", SourceID: "public-lunch", Title: "Cafeteria Menu",
		Revision: "v1", Status: KnowledgeStatusActive,
		Provenance: prov,
	}, []KnowledgeChunk{{Location: "sec:1", Text: "Daily soup and salad.", Embedding: []float32{0, 1}}}); err != nil {
		t.Fatal(err)
	}

	// Semantic vector search for bob must return public-auto and NEVER leak secret-auto.
	hits, err := db.SearchKnowledge(ctx, KnowledgeQuery{
		Query:       "car",
		QueryVector: []float32{1, 0},
		MemberID:    "bob",
		Role:        "reader",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].SourceID != "public-auto" {
		t.Fatalf("expected ACL-isolated hybrid hit public-auto for bob, got %+v", hits)
	}

	// Alice sees both secret-auto and public-auto.
	aliceHits, err := db.SearchKnowledge(ctx, KnowledgeQuery{
		Query:       "car",
		QueryVector: []float32{1, 0},
		MemberID:    "alice",
		Role:        "reader",
	})
	if err != nil || len(aliceHits) != 2 {
		t.Fatalf("expected 2 hybrid hits for alice, got %+v err=%v", aliceHits, err)
	}

	// Pure BM25 fallback (no queryVector) still returns lexical matches.
	bmHits, err := db.SearchKnowledge(ctx, KnowledgeQuery{
		Query:    "cafeteria soup",
		MemberID: "bob",
		Role:     "reader",
	})
	if err != nil || len(bmHits) != 1 || bmHits[0].SourceID != "public-lunch" {
		t.Fatalf("expected BM25 fallback hit public-lunch, got %+v err=%v", bmHits, err)
	}
}

func TestPostgresFileMaxBytesAbove8MiB(t *testing.T) {
	ctx := t.Context()
	db, err := NewPostgresStore(ctx, postgresTestSchema(t), postgresTestMigrations)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	defer func() { _ = SetMaxFileBytes(0) }()
	const customCap = 10 << 20
	if err := SetMaxFileBytes(customCap); err != nil {
		t.Fatal(err)
	}
	// 9 MiB payload must succeed in PostgreSQL (proves migration 000045 dropped the 8 MiB CHECK).
	payload := bytes.Repeat([]byte{0x42}, 9<<20)
	saved, err := db.PutFile(ctx, FileRecord{
		Handle:    core.FileHandle{ID: "large-bin", WorkspaceID: db.WorkspaceID()},
		Name:      "large.bin",
		MediaType: "application/octet-stream",
		Data:      payload,
		CreatedBy: "owner",
		ExpiresAt: time.Now().Add(time.Hour),
	}, 0)
	if err != nil || saved.Size != len(payload) {
		t.Fatalf("expected 9 MiB upload to succeed, got size=%d err=%v", saved.Size, err)
	}
	got, err := db.ReadFile(ctx, saved.Handle)
	if err != nil || !bytes.Equal(got.Data, payload) {
		t.Fatalf("9 MiB readback integrity failed: len=%d err=%v", len(got.Data), err)
	}

	// Cap + 1 must fail validation.
	if _, err := db.PutFile(ctx, FileRecord{
		Handle:    core.FileHandle{ID: "too-large", WorkspaceID: db.WorkspaceID()},
		Name:      "huge.bin",
		MediaType: "application/octet-stream",
		Data:      make([]byte, customCap+1),
		CreatedBy: "owner",
		ExpiresAt: time.Now().Add(time.Hour),
	}, 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid above custom cap, got %v", err)
	}
}

func TestPostgresMigrations43To45DownAndUp(t *testing.T) {
	dsn := postgresTestSchema(t)
	m, err := migrate.New("file://"+postgresTestMigrations, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = m.Close() }()

	if err := m.Up(); err != nil {
		t.Fatal(err)
	}
	ver, dirty, err := m.Version()
	if err != nil || dirty || ver != 45 {
		t.Fatalf("expected clean version 45 after Up, got v=%d dirty=%v err=%v", ver, dirty, err)
	}
	// Roll back 000045, 000044, 000043 -> expect clean version 42.
	if err := m.Steps(-3); err != nil {
		t.Fatalf("rollback 45->42 failed: %v", err)
	}
	ver, dirty, err = m.Version()
	if err != nil || dirty || ver != 42 {
		t.Fatalf("expected clean version 42 after rollback, got v=%d dirty=%v err=%v", ver, dirty, err)
	}
	// Re-apply 43->45 -> expect clean version 45.
	if err := m.Up(); err != nil {
		t.Fatalf("re-apply 42->45 failed: %v", err)
	}
	ver, dirty, err = m.Version()
	if err != nil || dirty || ver != 45 {
		t.Fatalf("expected clean version 45 after re-apply, got v=%d dirty=%v err=%v", ver, dirty, err)
	}
}
