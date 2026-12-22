package store

import "testing"

func BenchmarkPostgresKnowledgeSearch(b *testing.B) {
	db, err := NewPostgresStore(b.Context(), postgresTestSchema(b), postgresTestMigrations)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(db.Close)
	if _, err := db.pool.Exec(b.Context(), `INSERT INTO knowledge_documents(id,source_type,source_id,title,provenance)
		SELECT 'fixture-'||i,'manual','fixture-'||i,'Fixture','{}'::jsonb FROM generate_series(1, 512) i;
		INSERT INTO knowledge_chunks(id,document_id,chunk_index,location,text)
		SELECT 'fixture-'||i||'-'||j,'fixture-'||i,j,'section:'||j,
		    repeat(CASE WHEN mod(i,16)=0 THEN 'purchase summary ' ELSE 'routine checks ' END, 25)
		FROM generate_series(1, 512) i CROSS JOIN generate_series(1, 4) j;`); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		hits, err := db.SearchKnowledge(b.Context(), KnowledgeQuery{Query: "purchase", Limit: 10})
		if err != nil || len(hits) != 10 {
			b.Fatalf("search returned %d hits, err = %v", len(hits), err)
		}
	}
}
