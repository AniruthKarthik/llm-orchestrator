package store

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestPostgresKnowledgeVectorIndexAndScopedResults(t *testing.T) {
	ctx := t.Context()
	pg, err := NewPostgresStore(ctx, postgresTestSchema(t), postgresTestMigrations)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pg.Close)

	var extensionAvailable, indexed bool
	if err := pg.pool.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM pg_available_extensions WHERE name='vector'),
		EXISTS (
			SELECT FROM pg_index i
			JOIN pg_class c ON c.oid=i.indexrelid
			JOIN pg_am a ON a.oid=c.relam
			JOIN pg_opclass o ON o.oid=ANY(i.indclass)
			WHERE i.indrelid='knowledge_chunks'::regclass AND i.indisvalid
			    AND a.amname='hnsw' AND o.opcname='vector_cosine_ops'
		)`).Scan(&extensionAvailable, &indexed); err != nil {
		t.Fatal(err)
	}
	if extensionAvailable != indexed {
		t.Fatalf("pgvector availability=%t, cosine HNSW index=%t", extensionAvailable, indexed)
	}

	t.Run("ACL connector and active filters before limit", func(t *testing.T) {
		expiry := time.Now().Add(time.Hour)
		for _, id := range []string{"approved", "different"} {
			if err := pg.PutCredential(ctx, CredentialRecord{ID: id, Ciphertext: []byte("fixture")}); err != nil {
				t.Fatal(err)
			}
			if _, err := pg.PutConnectorGrant(ctx, ConnectorGrant{
				ID: id, Provider: "google_workspace", GrantType: GrantTeam, Status: ConnectorConnected, ExpiresAt: &expiry,
				AuthURL: "https://connector.example/auth", TokenURL: "https://connector.example/token", ClientID: "fixture",
				CredentialID: id, RequestedScopes: []string{"drive.readonly"}, GrantedScopes: []string{"drive.readonly"},
			}); err != nil {
				t.Fatal(err)
			}
		}

		queryVector := make([]float32, 384)
		queryVector[0] = 1
		var authorized []string
		for i := range 60 {
			doc := KnowledgeDocument{SourceType: "drive", SourceID: fmt.Sprintf("fixture-%d", i), ConnectorID: "approved"}
			vector := make([]float32, 384)
			vector[0] = 1
			switch i % 5 {
			case 0:
				doc.AllowedMembers = []string{"someone-else"}
			case 1:
				doc.AllowedRoles = []string{"builder"}
			case 2:
				doc.ConnectorID = "different"
			case 3:
				doc.Status = KnowledgeStatusStale
			case 4:
				vector[1] = 1
				authorized = append(authorized, doc.SourceID)
			}
			if _, err := pg.PutKnowledgeDocument(ctx, doc, []KnowledgeChunk{
				{Location: "section-1", Text: "Relevant material", Embedding: vector},
			}); err != nil {
				t.Fatal(err)
			}
		}
		q := KnowledgeQuery{ConnectorID: "approved", MemberID: "reader", Role: "reader", Limit: 3, QueryVector: queryVector}
		err := pgx.BeginTxFunc(ctx, pg.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
			scores, err := pg.knowledgeVectorScores(ctx, tx, q, postgresKnowledgeLookup(tx, pg.WorkspaceID()))
			if err != nil {
				return err
			}
			if extensionAvailable && len(scores) != 12 {
				return fmt.Errorf("expected SQL vector scores for 12 approved chunks, got %d", len(scores))
			}
			if !extensionAvailable && scores != nil {
				return fmt.Errorf("expected Go fallback without pgvector")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		hits, err := pg.SearchKnowledge(ctx, q)
		if err != nil || len(hits) != 3 {
			t.Fatalf("expected three authorized active results: %+v (%v)", hits, err)
		}
		for _, hit := range hits {
			valid := false
			for _, id := range authorized {
				valid = valid || id == hit.SourceID
			}
			if !valid || hit.Stale || hit.Citation == "" {
				t.Fatalf("unexpected hit after ACL filtering: %+v", hit)
			}
		}
	})
}
