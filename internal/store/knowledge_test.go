package store

import (
	"errors"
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
		ClientID: "c", CredentialID: "cr", RequestedScopes: []string{"drive.readonly"}, Status: ConnectorConnected, ExpiresAt: &exp,
	})
	if err != nil {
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
