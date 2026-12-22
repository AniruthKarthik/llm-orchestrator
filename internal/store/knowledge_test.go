package store

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

func TestKnowledgeStoreACLStaleRevocationUpdatesAndTwoTenants(t *testing.T) {
	ctx := t.Context()
	tenantA := NewMemoryStore()
	tenantA.workspace = "acme"
	tenantB := NewMemoryStore()
	tenantB.workspace = "globex"

	// Active connector grant for live revocation test.
	exp := time.Now().UTC().Add(time.Hour)
	_, err := tenantA.PutConnectorGrant(ctx, ConnectorGrant{
		ID: "gws-1", Provider: "google_workspace", GrantType: GrantTeam,
		AuthURL: "https://a.test/auth", TokenURL: "https://a.test/tok",
		ClientID: "c", CredentialID: "cr", RequestedScopes: []string{"drive.readonly"}, GrantedScopes: []string{"drive.readonly", "documents.readonly"}, Status: ConnectorConnected, ExpiresAt: &exp,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := tenantA.PutCredential(ctx, CredentialRecord{ID: "cr", Ciphertext: []byte("local fixture")}); err != nil {
		t.Fatal(err)
	}

	// 1. Index Drive doc, Sheets rows, and restricted artifact.
	drvDoc, err := tenantA.PutKnowledgeDocument(ctx, KnowledgeDocument{
		SourceType: "drive", SourceID: "drv-1", Title: "Security Handbook", Revision: "rev-1",
		SourceURL: "https://drive.example/drv-1", ConnectorID: "gws-1", Status: KnowledgeStatusActive,
	}, ChunkKnowledgeText("All customer backups require AES-256 encryption at rest and quarterly restore drills.", "section", 900))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenantA.PutKnowledgeDocument(ctx, KnowledgeDocument{
		SourceType: "artifact", SourceID: "art-9", Title: "Executive Payroll", Revision: "v1",
		AllowedMembers: []string{"alice"}, AllowedRoles: []string{"approver"}, Status: KnowledgeStatusActive,
	}, ChunkKnowledgeText("Executive payroll bonus pool confidential figures.", "artifact", 900)); err != nil {
		t.Fatal(err)
	}

	// 2. Authorized search cites revision and location; no-evidence query returns empty.
	hits, err := tenantA.SearchKnowledge(ctx, KnowledgeQuery{Query: "AES encryption backups", MemberID: "bob", Role: "reader"})
	if err != nil || len(hits) != 1 || !strings.Contains(hits[0].Citation, "rev=rev-1") || !strings.Contains(hits[0].Citation, "loc=section:0") {
		t.Fatalf("expected cited Drive hit, got %+v err=%v", hits, err)
	}
	none, err := tenantA.SearchKnowledge(ctx, KnowledgeQuery{Query: "quantum astrophysics", MemberID: "bob", Role: "reader"})
	if err != nil || len(none) != 0 {
		t.Fatalf("expected no-evidence empty result, got %+v err=%v", none, err)
	}

	// 3. Unauthorized user cannot retrieve restricted executive document.
	unauth, err := tenantA.SearchKnowledge(ctx, KnowledgeQuery{Query: "payroll bonus", MemberID: "bob", Role: "reader"})
	if err != nil || len(unauth) != 0 {
		t.Fatalf("unauthorized user saw restricted document: %+v err=%v", unauth, err)
	}
	authHits, err := tenantA.SearchKnowledge(ctx, KnowledgeQuery{Query: "payroll bonus", MemberID: "alice", Role: "approver"})
	if err != nil || len(authHits) != 1 {
		t.Fatalf("authorized user missed restricted document: %+v err=%v", authHits, err)
	}

	// 4. Two-tenant isolation: tenant B sees zero documents from tenant A.
	bHits, err := tenantB.SearchKnowledge(ctx, KnowledgeQuery{Query: "encryption backups", MemberID: "owner", Role: "owner"})
	if err != nil || len(bHits) != 0 {
		t.Fatalf("tenant B leaked tenant A knowledge: %+v err=%v", bHits, err)
	}

	// 5. Updating revision replaces old chunks immediately.
	if _, err := tenantA.PutKnowledgeDocument(ctx, KnowledgeDocument{
		SourceType: "drive", SourceID: "drv-1", Title: "Security Handbook", Revision: "rev-2",
		ConnectorID: "gws-1", Status: KnowledgeStatusActive,
	}, ChunkKnowledgeText("Backups now rotate daily with automated verification.", "section", 900)); err != nil {
		t.Fatal(err)
	}
	oldHits, _ := tenantA.SearchKnowledge(ctx, KnowledgeQuery{Query: "quarterly", MemberID: "bob", Role: "reader"})
	if len(oldHits) != 0 {
		t.Fatalf("old revision text leaked after update: %+v", oldHits)
	}
	newHits, _ := tenantA.SearchKnowledge(ctx, KnowledgeQuery{Query: "automated verification", MemberID: "bob", Role: "reader"})
	if len(newHits) != 1 || newHits[0].Revision != "rev-2" {
		t.Fatalf("expected rev-2 hit, got %+v", newHits)
	}

	// 6. Stale-index handling: excluded by default, flagged stale when includeStale=true.
	if err := tenantA.SetKnowledgeDocumentStatus(ctx, drvDoc.ID, KnowledgeStatusStale); err != nil {
		t.Fatal(err)
	}
	defStale, _ := tenantA.SearchKnowledge(ctx, KnowledgeQuery{Query: "automated verification", MemberID: "bob", Role: "reader"})
	if len(defStale) != 0 {
		t.Fatalf("stale doc must be hidden by default: %+v", defStale)
	}
	incStale, _ := tenantA.SearchKnowledge(ctx, KnowledgeQuery{Query: "automated verification", MemberID: "bob", Role: "reader", IncludeStale: true})
	if len(incStale) != 1 || !incStale[0].Stale {
		t.Fatalf("expected stale=true hit when includeStale=true, got %+v", incStale)
	}

	grant, err := tenantA.GetConnectorGrant(ctx, "gws-1")
	if err != nil {
		t.Fatal(err)
	}
	grant.GrantedScopes = []string{"drive.readonly"}
	if _, err := tenantA.PutConnectorGrant(ctx, grant); err != nil {
		t.Fatal(err)
	}
	if hits, err := tenantA.SearchKnowledge(ctx, KnowledgeQuery{Query: "automated", Role: "owner", IncludeStale: true}); err != nil || len(hits) != 0 {
		t.Fatalf("connector scope removal left a searchable publication: %+v (%v)", hits, err)
	}
	if _, err := tenantA.PutKnowledgeDocument(ctx, drvDoc, ChunkKnowledgeText("automated verification", "section", 900)); !errors.Is(err, ErrConflict) {
		t.Fatalf("reindex accepted a narrower connector grant: %v", err)
	}

	// 7. Live connector revocation immediately suppresses indexed Drive documents.
	if err := tenantA.SetKnowledgeDocumentStatus(ctx, drvDoc.ID, KnowledgeStatusActive); err != nil {
		t.Fatal(err)
	}
	if _, err := tenantA.PutConnectorGrant(ctx, ConnectorGrant{
		ID: "gws-1", Provider: "google_workspace", GrantType: GrantTeam,
		AuthURL: "https://a.test/auth", TokenURL: "https://a.test/tok",
		ClientID: "c", CredentialID: "cr", RequestedScopes: []string{"drive.readonly"}, Status: ConnectorRevoked,
	}); err != nil {
		t.Fatal(err)
	}
	afterRev, _ := tenantA.SearchKnowledge(ctx, KnowledgeQuery{Query: "automated verification", MemberID: "owner", Role: "owner"})
	if len(afterRev) != 0 {
		t.Fatalf("revoked connector grant must block document retrieval immediately: %+v", afterRev)
	}

	// 8. Delete removes document and chunks completely.
	if err := tenantA.DeleteKnowledgeDocument(ctx, drvDoc.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tenantA.GetKnowledgeDocument(ctx, drvDoc.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	_ = core.NewID()
}

func TestKnowledgeProvenanceStore(t *testing.T) {
	for _, name := range []string{"memory", "postgres"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			var db Store = NewMemoryStore()
			if name == "postgres" {
				pg, err := NewPostgresStore(ctx, postgresTestSchema(t), postgresTestMigrations)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(pg.Close)
				db = pg
			}
			chunks := ChunkKnowledgeText("Derived purchase summary", "section", 100)
			parentChunks := ChunkKnowledgeText("Reference material", "section", 100)
			parent, err := db.PutKnowledgeDocument(ctx, KnowledgeDocument{SourceType: "manual", SourceID: "parent", Revision: "rev-1"}, parentChunks)
			if err != nil {
				t.Fatal(err)
			}
			file := FileRecord{
				Handle: core.FileHandle{ID: "source-file", WorkspaceID: db.WorkspaceID()},
				Name:   "fixture.txt", MediaType: "text/plain", Data: []byte("Reference material"),
				CreatedBy: "owner", ExpiresAt: time.Now().Add(time.Hour),
			}
			input, err := db.PutFile(ctx, file, 0)
			if err != nil {
				t.Fatal(err)
			}
			derived := file
			derived.Handle.ID = "derived-file"
			derived.SourceFile = &input.Handle
			output, err := db.PutFile(ctx, derived, 0)
			if err != nil {
				t.Fatal(err)
			}
			child, err := db.PutKnowledgeDocument(ctx, KnowledgeDocument{
				SourceType: "manual", SourceID: "child", Provenance: &KnowledgeProvenance{ParentID: parent.ID, File: &output.Handle},
			}, chunks)
			if err != nil {
				t.Fatal(err)
			}
			query := KnowledgeQuery{Query: "purchase", MemberID: "alice", Role: "reader", IncludeStale: true}
			if doc, err := db.GetKnowledgeDocument(ctx, child.ID, query); err != nil || len(doc.Chunks) != 1 {
				t.Fatalf("active derived detail = %+v (%v)", doc, err)
			}
			if _, err := db.PutKnowledgeDocument(ctx, KnowledgeDocument{SourceType: child.SourceType, SourceID: child.SourceID}, chunks); !errors.Is(err, ErrConflict) {
				t.Fatalf("detaching source evidence returned %v", err)
			}
			if hits, err := db.SearchKnowledge(ctx, query); err != nil || len(hits) != 1 {
				t.Fatalf("active derived hits = %+v (%v)", hits, err)
			}
			file.Data = []byte("Revised source")
			if _, err := db.PutFile(ctx, file, 1); err != nil {
				t.Fatal(err)
			}
			if hits, err := db.SearchKnowledge(ctx, query); err != nil || len(hits) != 0 {
				t.Fatalf("replaced file remained searchable = %+v (%v)", hits, err)
			}
			if _, err := db.GetKnowledgeDocument(ctx, child.ID, query); !errors.Is(err, ErrKnowledgeAccess) {
				t.Fatalf("replaced file remained accessible = %v", err)
			}
			if docs, err := db.ListKnowledgeDocuments(ctx, "", query); err != nil || len(docs) != 1 || docs[0].ID != parent.ID {
				t.Fatalf("replaced file remained listed = %+v (%v)", docs, err)
			}
		})
	}
}

func TestPostgresKnowledgeRankingAcrossCandidatePages(t *testing.T) {
	ctx := t.Context()
	pg, err := NewPostgresStore(ctx, postgresTestSchema(t), postgresTestMigrations)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pg.Close)
	memory := NewMemoryStore()
	for i := range 2*knowledgePageSize + 5 {
		doc := KnowledgeDocument{
			ID: fmt.Sprintf("document-%04d", i), SourceType: "manual", SourceID: fmt.Sprintf("source-%04d", i),
			Title: "Corpus document",
		}
		text := "routine policy for customers"
		switch {
		case i == 2*knowledgePageSize+4:
			doc.Title, text = "rotation", "rotation rotation policy"
		case i%95 == 0:
			text = "rotation policy policy"
		case i%101 == 0:
			doc.AllowedMembers, text = []string{"restricted-user"}, "rotation rotation rotation rotation"
		case i%99 == 0:
			doc.Status, text = KnowledgeStatusStale, "rotation rotation policy rotation policy"
		}
		for _, db := range []Store{pg, memory} {
			if _, err := db.PutKnowledgeDocument(ctx, doc, ChunkKnowledgeText(text, "section", 100)); err != nil {
				t.Fatal(err)
			}
		}
	}
	q := KnowledgeQuery{Query: "rotation", Role: "reader", MemberID: "reader", Limit: 5, SourceTypes: []string{"manual"}}
	want, err := memory.SearchKnowledge(ctx, q)
	if err != nil || len(want) == 0 {
		t.Fatalf("memory search returned %+v (%v)", want, err)
	}
	got, err := pg.SearchKnowledge(ctx, q)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("paged search = %+v (%v), want %+v", got, err, want)
	}
	if got[0].DocumentID != fmt.Sprintf("document-%04d", 2*knowledgePageSize+4) {
		t.Fatalf("highest-ranked hit from the last page was missed: %+v", got)
	}
}
