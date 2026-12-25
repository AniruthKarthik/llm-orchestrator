package store

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"
)

// knowledgeVectorScores returns nil when a complete Go ranking is needed.
func (s *PostgresStore) knowledgeVectorScores(ctx context.Context, tx pgx.Tx, q KnowledgeQuery, lookup knowledgeLookup) (map[string]float64, error) {
	dimensions := len(q.QueryVector)
	switch dimensions {
	case 384, 768, 1024, 1536:
	default:
		return nil, nil
	}
	var nonzero bool
	for _, element := range q.QueryVector {
		if math.IsNaN(float64(element)) || math.IsInf(float64(element), 0) {
			return nil, nil
		}
		nonzero = nonzero || element != 0
	}
	if !nonzero {
		return nil, nil
	}

	var vectorSchema string
	err := tx.QueryRow(ctx, `SELECT n.nspname
		FROM pg_extension e JOIN pg_namespace n ON n.oid=e.extnamespace
		WHERE e.extname='vector' AND has_schema_privilege(n.oid, 'USAGE')
		  AND EXISTS (
			SELECT FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid
			WHERE i.indrelid='knowledge_chunks'::regclass AND i.indisvalid AND c.relname=$1
		  )`, fmt.Sprintf("knowledge_chunks_hnsw_%d", dimensions)).Scan(&vectorSchema)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	// Resolve connector, credential, parent and file provenance in the same
	// snapshot as the SQL ranking. No unverified document enters the limit.
	var documentIDs []string
	if err := s.visitAuthorizedKnowledgePages(ctx, tx, q, lookup, func(ids []string, _ map[string]KnowledgeDocument) error {
		documentIDs = append(documentIDs, ids...)
		return nil
	}); err != nil {
		return nil, err
	}
	if len(documentIDs) == 0 {
		return map[string]float64{}, nil
	}

	limit := 4 * normalizeKnowledgeLimit(q.Limit)
	if _, err := tx.Exec(ctx, "SET LOCAL hnsw.ef_search = 100"); err != nil {
		return nil, err
	}
	namespace := pgx.Identifier{vectorSchema}.Sanitize()
	vectorType := namespace + ".vector"
	input := fmt.Sprintf("knowledge_vector_input(c.embedding, %d)", dimensions)
	distance := fmt.Sprintf("%s::%s(%d) OPERATOR(%s.<=>) ($1::real[])::%s(%d)",
		input, vectorType, dimensions, namespace, vectorType, dimensions)
	rows, err := tx.Query(ctx, `SELECT c.id, `+distance+` AS distance
		FROM knowledge_chunks c JOIN knowledge_documents d ON d.id=c.document_id
		WHERE c.document_id=ANY($2) AND `+input+` IS NOT NULL
		  AND (d.status='ACTIVE' OR ($3 AND d.status='STALE'))
		  AND ($4='' OR d.connector_id=$4)
		  AND ($5='owner' OR ((d.allowed_members='[]'::jsonb OR d.allowed_members ? $6)
		                  AND (d.allowed_roles='[]'::jsonb OR d.allowed_roles ? $5)))
		ORDER BY distance LIMIT $7`, q.QueryVector, documentIDs, q.IncludeStale, q.ConnectorID, q.Role, q.MemberID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	scores := make(map[string]float64, limit)
	for rows.Next() {
		var id string
		var distance float64
		if err := rows.Scan(&id, &distance); err != nil {
			return nil, err
		}
		if !math.IsNaN(distance) && !math.IsInf(distance, 0) {
			scores[id] = max(0, 1-distance)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// ANN filters can exhaust the candidate scan. Preserve all authorized
	// results by reverting to exact ranking when the candidate pool is short.
	if len(scores) < limit {
		return nil, nil
	}
	return scores, nil
}
