package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/jackc/pgx/v5"
)

const (
	KnowledgeStatusActive  = "ACTIVE"
	KnowledgeStatusStale   = "STALE"
	KnowledgeStatusRevoked = "REVOKED"
	KnowledgeStatusDeleted = "DELETED"

	MaxKnowledgeDocBytes = 2 << 20
	knowledgeColumns     = "id, source_type, source_id, title, revision, source_url, connector_id, allowed_members, allowed_roles, status, content_hash, indexed_at, updated_at, provenance"
)

type KnowledgeChunk struct {
	ID          string    `json:"id"`
	DocumentID  string    `json:"documentId"`
	ChunkIndex  int       `json:"chunkIndex"`
	Location    string    `json:"location"`
	Text        string    `json:"text"`
	TokenCount  int       `json:"tokenCount"`
	Embedding   []float32 `json:"embedding,omitempty"`
	vectorScore *float64
}

type KnowledgeDocument struct {
	ID              string               `json:"id"`
	WorkspaceID     string               `json:"workspaceId,omitempty"`
	SourceType      string               `json:"sourceType"`
	SourceID        string               `json:"sourceId"`
	Title           string               `json:"title"`
	Revision        string               `json:"revision"`
	SourceURL       string               `json:"sourceUrl,omitempty"`
	ConnectorID     string               `json:"connectorId,omitempty"`
	AllowedMembers  []string             `json:"allowedMembers,omitempty"`
	AllowedRoles    []string             `json:"allowedRoles,omitempty"`
	Status          string               `json:"status"`
	ContentHash     string               `json:"contentHash,omitempty"`
	IndexedAt       time.Time            `json:"indexedAt"`
	UpdatedAt       time.Time            `json:"updatedAt"`
	Chunks          []KnowledgeChunk     `json:"chunks,omitempty"`
	RequiresReindex bool                 `json:"requiresReindex,omitempty"`
	Provenance      *KnowledgeProvenance `json:"-"`
}

type KnowledgeQuery struct {
	Query        string    `json:"query"`
	QueryVector  []float32 `json:"queryVector,omitempty"`
	MemberID     string    `json:"memberId,omitempty"`
	Role         string    `json:"role,omitempty"`
	SourceTypes  []string  `json:"sourceTypes,omitempty"`
	ConnectorID  string    `json:"connectorId,omitempty"`
	IncludeStale bool      `json:"includeStale,omitempty"`
	Limit        int       `json:"limit,omitempty"`
	// RedactSnippet sanitizes the entire excerpt source before it is shortened.
	RedactSnippet func(string) string `json:"-"`
}

type KnowledgeHit struct {
	DocumentID string  `json:"documentId"`
	SourceType string  `json:"sourceType"`
	SourceID   string  `json:"sourceId"`
	Title      string  `json:"title"`
	Revision   string  `json:"revision"`
	SourceURL  string  `json:"sourceUrl,omitempty"`
	Location   string  `json:"location"`
	Snippet    string  `json:"snippet"`
	Score      float64 `json:"score"`
	Stale      bool    `json:"stale,omitempty"`
	Citation   string  `json:"citation"`
}

type KnowledgeStore interface {
	PutKnowledgeDocument(ctx context.Context, doc KnowledgeDocument, chunks []KnowledgeChunk) (KnowledgeDocument, error)
	GetKnowledgeDocument(ctx context.Context, id string, access ...KnowledgeQuery) (KnowledgeDocument, error)
	ListKnowledgeDocuments(ctx context.Context, sourceType string, access ...KnowledgeQuery) ([]KnowledgeDocument, error)
	SetKnowledgeDocumentStatus(ctx context.Context, id, status string) error
	DeleteKnowledgeDocument(ctx context.Context, id string) error
	SearchKnowledge(ctx context.Context, q KnowledgeQuery) ([]KnowledgeHit, error)
}

func validKnowledgeSource(s string) bool {
	switch s {
	case "drive", "docs", "sheets", "artifact", "file", "manual":
		return true
	}
	return false
}

func validKnowledgeStatus(s string) bool {
	switch s {
	case KnowledgeStatusActive, KnowledgeStatusStale, KnowledgeStatusRevoked, KnowledgeStatusDeleted:
		return true
	}
	return false
}

var knowledgeStopWords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true,
	"be": true, "by": true, "for": true, "from": true, "in": true, "is": true,
	"it": true, "of": true, "on": true, "or": true, "that": true, "the": true,
	"this": true, "to": true, "was": true, "with": true,
}

// TokenizeKnowledge splits text into normalized lexical tokens excluding common stop-words.
func TokenizeKnowledge(text string) []string {
	var tokens []string
	walkKnowledgeTokens(text, func(token string) { tokens = append(tokens, token) })
	return tokens
}

func walkKnowledgeTokens(text string, visit func(string)) {
	lower := strings.ToLower(text)
	start := -1
	emit := func(end int) {
		if start >= 0 && end-start >= 2 {
			token := lower[start:end]
			if !knowledgeStopWords[token] {
				visit(token)
			}
		}
		start = -1
	}
	for i, r := range lower {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if start < 0 {
				start = i
			}
		} else {
			emit(i)
		}
	}
	emit(len(lower))
}

// ChunkKnowledgeText splits plain text deterministically into bounded chunks with location citations.
func ChunkKnowledgeText(text, locationPrefix string, maxRunes int) []KnowledgeChunk {
	if maxRunes <= 0 {
		maxRunes = 900
	}
	if locationPrefix == "" {
		locationPrefix = "section"
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	runes := []rune(text)
	var chunks []KnowledgeChunk
	for idx, start := 0, 0; start < len(runes); idx++ {
		end := min(start+maxRunes, len(runes))
		if end < len(runes) {
			// Prefer breaking cleanly on a newline or space near the boundary.
			for back := end; back > start+maxRunes/2; back-- {
				if runes[back-1] == '\n' || runes[back-1] == ' ' {
					end = back
					break
				}
			}
		}
		piece := strings.TrimSpace(string(runes[start:end]))
		if piece != "" {
			chunks = append(chunks, KnowledgeChunk{
				ChunkIndex: idx,
				Location:   fmt.Sprintf("%s:%d", locationPrefix, idx),
				Text:       piece,
				TokenCount: len(TokenizeKnowledge(piece)),
			})
		}
		start = end
	}
	return chunks
}

func validateKnowledgeDoc(doc *KnowledgeDocument, chunks []KnowledgeChunk, workspace string) ([]byte, []byte, error) {
	doc.SourceType = strings.ToLower(strings.TrimSpace(doc.SourceType))
	doc.SourceID = strings.TrimSpace(doc.SourceID)
	doc.Title = strings.TrimSpace(doc.Title)
	doc.Revision = strings.TrimSpace(doc.Revision)
	doc.ConnectorID = strings.TrimSpace(doc.ConnectorID)
	doc.Status = strings.ToUpper(strings.TrimSpace(doc.Status))
	if doc.Status == "" {
		doc.Status = KnowledgeStatusActive
	}
	if !validKnowledgeSource(doc.SourceType) {
		return nil, nil, fmt.Errorf("%w: unsupported knowledge sourceType %q", ErrInvalid, doc.SourceType)
	}
	if doc.SourceID == "" || len(doc.SourceID) > 256 || strings.ContainsAny(doc.SourceID, "\r\n\x00") {
		return nil, nil, fmt.Errorf("%w: valid sourceId is required", ErrInvalid)
	}
	if !validKnowledgeStatus(doc.Status) {
		return nil, nil, fmt.Errorf("%w: invalid knowledge status %q", ErrInvalid, doc.Status)
	}
	total := 0
	var hashBuf strings.Builder
	for i := range chunks {
		total += len(chunks[i].Text)
		if total > MaxKnowledgeDocBytes {
			return nil, nil, fmt.Errorf("%w: knowledge document exceeds %d bytes", ErrInvalid, MaxKnowledgeDocBytes)
		}
		hashBuf.WriteString(chunks[i].Location)
		hashBuf.WriteByte('\x00')
		hashBuf.WriteString(chunks[i].Text)
		hashBuf.WriteByte('\n')
	}
	sum := sha256.Sum256([]byte(hashBuf.String()))
	doc.ContentHash = hex.EncodeToString(sum[:])
	if doc.Revision == "" {
		doc.Revision = doc.ContentHash[:12]
	}
	doc.WorkspaceID = workspace
	memRaw, _ := json.Marshal(nonNilStrings(doc.AllowedMembers))
	roleRaw, _ := json.Marshal(nonNilStrings(doc.AllowedRoles))
	return memRaw, roleRaw, nil
}

// KnowledgeAuthorized reports whether memberID/role may access doc based on status and ACLs.
// Connector grant revocation is checked separately against live store state.
func KnowledgeAuthorized(doc KnowledgeDocument, memberID, role string, includeStale bool) bool {
	if doc.Status == KnowledgeStatusRevoked || doc.Status == KnowledgeStatusDeleted {
		return false
	}
	if doc.Status == KnowledgeStatusStale && !includeStale {
		return false
	}
	if role == "owner" {
		return true
	}
	if len(doc.AllowedMembers) > 0 && !slices.Contains(doc.AllowedMembers, memberID) {
		return false
	}
	if len(doc.AllowedRoles) > 0 && !slices.Contains(doc.AllowedRoles, role) {
		return false
	}
	return true
}

type visitKnowledgeChunks func(func(KnowledgeDocument, KnowledgeChunk)) error

// CosineSimilarity computes cosine similarity between two equal-length float32 vectors.
func CosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		fa, fb := float64(a[i]), float64(b[i])
		dot += fa * fb
		normA += fa * fa
		normB += fb * fb
	}
	if normA == 0 || normB == 0 || math.IsNaN(dot) || math.IsInf(normA, 0) || math.IsInf(normB, 0) {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

func normalizeKnowledgeLimit(limit int) int {
	if limit <= 0 || limit > 25 {
		return 5
	}
	return limit
}

func rankKnowledgeChunksHybrid(q KnowledgeQuery, visit visitKnowledgeChunks) ([]KnowledgeHit, error) {
	queryVec := q.QueryVector
	terms := make([]string, 0)
	index := make(map[string]int)
	for _, token := range TokenizeKnowledge(q.Query) {
		if _, found := index[token]; !found {
			index[token] = len(terms)
			terms = append(terms, token)
		}
	}
	hits := []KnowledgeHit{}
	if len(terms) == 0 && len(queryVec) == 0 {
		return hits, nil
	}
	limit := normalizeKnowledgeLimit(q.Limit)
	counts := make([]int, len(terms))
	countTerms := func(doc KnowledgeDocument, chunk KnowledgeChunk) int {
		clear(counts)
		length := 0
		tally := func(token string) {
			length++
			if i, found := index[token]; found {
				counts[i]++
			}
		}
		walkKnowledgeTokens(doc.Title, tally)
		walkKnowledgeTokens(chunk.Text, tally)
		return max(length, 1)
	}
	sumLength, total := 0.0, 0
	hasVectors := false
	documentFrequency := make([]int, len(terms))
	if err := visit(func(doc KnowledgeDocument, chunk KnowledgeChunk) {
		sumLength += float64(countTerms(doc, chunk))
		total++
		if len(queryVec) > 0 && (chunk.vectorScore != nil || len(chunk.Embedding) == len(queryVec)) {
			hasVectors = true
		}
		for i, count := range counts {
			if count > 0 {
				documentFrequency[i]++
			}
		}
	}); err != nil {
		return nil, err
	}
	if total == 0 {
		return hits, nil
	}
	averageLength := sumLength / float64(total)
	weights := make([]float64, len(terms))
	for i, frequency := range documentFrequency {
		weights[i] = math.Log(1.0 + (float64(total-frequency)+0.5)/(float64(frequency)+0.5))
	}

	const k1 = 1.2
	const b = 0.75
	useHybrid := len(queryVec) > 0 && hasVectors

	bm25Score := func(doc KnowledgeDocument, chunk KnowledgeChunk) float64 {
		if len(terms) == 0 {
			return 0
		}
		length := float64(countTerms(doc, chunk))
		score := 0.0
		for i, count := range counts {
			tf := float64(count)
			if count > 0 {
				score += weights[i] * (tf * (k1 + 1.0)) / (tf + k1*(1.0-b+b*(length/averageLength)))
			}
		}
		return score
	}

	// If no chunk vectors match, fall back cleanly to pure BM25 scoring.
	if !useHybrid {
		if len(terms) == 0 {
			return hits, nil
		}
		if err := visit(func(doc KnowledgeDocument, chunk KnowledgeChunk) {
			score := bm25Score(doc, chunk)
			if score <= 0 {
				return
			}
			appendKnowledgeHit(&hits, limit, doc, chunk, score, q.RedactSnippet)
		}); err != nil {
			return nil, err
		}
		return hits, nil
	}

	// Hybrid scoring: normalize BM25 by max BM25 and blend with clamped cosine similarity (0.6 BM25 + 0.4 vector).
	maxBM25 := 0.0
	if err := visit(func(doc KnowledgeDocument, chunk KnowledgeChunk) {
		if s := bm25Score(doc, chunk); s > maxBM25 {
			maxBM25 = s
		}
	}); err != nil {
		return nil, err
	}
	if err := visit(func(doc KnowledgeDocument, chunk KnowledgeChunk) {
		bm := bm25Score(doc, chunk)
		var vec float64
		if chunk.vectorScore != nil {
			vec = *chunk.vectorScore
		} else {
			vec = max(0, CosineSimilarity(queryVec, chunk.Embedding))
		}
		var score float64
		if maxBM25 > 0 {
			score = 0.6*(bm/maxBM25) + 0.4*vec
		} else {
			score = vec
		}
		if score <= 0 {
			return
		}
		appendKnowledgeHit(&hits, limit, doc, chunk, score, q.RedactSnippet)
	}); err != nil {
		return nil, err
	}
	return hits, nil
}

func appendKnowledgeHit(hits *[]KnowledgeHit, limit int, doc KnowledgeDocument, chunk KnowledgeChunk, score float64, redact func(string) string) {
	hit := KnowledgeHit{Score: math.Round(score*1000) / 1000, DocumentID: doc.ID, Location: chunk.Location}
	if len(*hits) == limit && !knowledgeHitPrecedes(hit, (*hits)[len(*hits)-1]) {
		return
	}
	hit.SourceType, hit.SourceID, hit.Title = doc.SourceType, doc.SourceID, doc.Title
	hit.Revision, hit.SourceURL = doc.Revision, doc.SourceURL
	hit.Snippet = chunk.Text
	if redact != nil {
		hit.Snippet = redact(hit.Snippet)
	}
	if len(hit.Snippet) > 400 {
		hit.Snippet = hit.Snippet[:400] + "…"
	}
	hit.Stale = doc.Status == KnowledgeStatusStale
	hit.Citation = fmt.Sprintf("[%s:%s rev=%s loc=%s]", doc.SourceType, doc.SourceID, doc.Revision, chunk.Location)
	*hits = append(*hits, hit)
	sort.SliceStable(*hits, func(i, j int) bool { return knowledgeHitPrecedes((*hits)[i], (*hits)[j]) })
	if len(*hits) > limit {
		*hits = (*hits)[:limit]
	}
}

func knowledgeHitPrecedes(first, second KnowledgeHit) bool {
	if first.Score != second.Score {
		return first.Score > second.Score
	}
	if first.DocumentID != second.DocumentID {
		return first.DocumentID < second.DocumentID
	}
	return first.Location < second.Location
}

func cloneKnowledgeDoc(d KnowledgeDocument) KnowledgeDocument {
	d.AllowedMembers = append([]string(nil), d.AllowedMembers...)
	d.AllowedRoles = append([]string(nil), d.AllowedRoles...)
	d.Chunks = nil
	d.Provenance = cloneKnowledgeProvenance(d.Provenance)
	return d
}

func (m *MemoryStore) PutKnowledgeDocument(ctx context.Context, doc KnowledgeDocument, chunks []KnowledgeChunk) (KnowledgeDocument, error) {
	explicitRevision := strings.TrimSpace(doc.Revision) != ""
	if _, _, err := validateKnowledgeDoc(&doc, chunks, m.WorkspaceID()); err != nil {
		return KnowledgeDocument{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return KnowledgeDocument{}, err
	}
	now := time.Now().UTC()
	var prior KnowledgeDocument
	for id, cur := range m.knowledgeDocs {
		if cur.SourceType == doc.SourceType && cur.SourceID == doc.SourceID {
			prior = cur
			prior.ID = id
			doc.IndexedAt = cur.IndexedAt
			break
		}
	}
	if prior.ID != "" {
		doc.ID = prior.ID
	} else {
		if doc.ID == "" {
			doc.ID = core.NewID()
		} else if _, exists := m.knowledgeDocs[doc.ID]; exists {
			return KnowledgeDocument{}, ErrConflict
		}
		doc.IndexedAt = now
	}
	if err := m.knowledgeLookupLocked().prepare(ctx, &doc, prior, explicitRevision); err != nil {
		return KnowledgeDocument{}, err
	}
	doc.RequiresReindex = false
	doc.UpdatedAt = now
	m.knowledgeDocs[doc.ID] = cloneKnowledgeDoc(doc)
	stored := make([]KnowledgeChunk, len(chunks))
	for i, ch := range chunks {
		ch.ID = fmt.Sprintf("%s-c-%d", doc.ID, i)
		ch.DocumentID = doc.ID
		ch.ChunkIndex = i
		ch.TokenCount = len(TokenizeKnowledge(ch.Text))
		stored[i] = ch
	}
	m.knowledgeChunks[doc.ID] = stored
	return cloneKnowledgeDoc(doc), nil
}

func (m *MemoryStore) GetKnowledgeDocument(ctx context.Context, id string, access ...KnowledgeQuery) (KnowledgeDocument, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return KnowledgeDocument{}, err
	}
	doc, ok := m.knowledgeDocs[strings.TrimSpace(id)]
	if !ok || doc.Status == KnowledgeStatusDeleted {
		return KnowledgeDocument{}, ErrNotFound
	}
	if len(access) == 0 {
		return cloneKnowledgeDoc(doc), nil
	}
	ok, err := m.knowledgeLookupLocked().authorized(ctx, doc, access[0])
	if err != nil {
		return KnowledgeDocument{}, err
	}
	if !ok {
		return KnowledgeDocument{}, ErrKnowledgeAccess
	}
	out := cloneKnowledgeDoc(doc)
	out.Chunks = append([]KnowledgeChunk(nil), m.knowledgeChunks[doc.ID]...)
	return out, nil
}

func (m *MemoryStore) ListKnowledgeDocuments(ctx context.Context, sourceType string, access ...KnowledgeQuery) ([]KnowledgeDocument, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	want := strings.ToLower(strings.TrimSpace(sourceType))
	out := []KnowledgeDocument{}
	for _, doc := range m.knowledgeDocs {
		if doc.Status == KnowledgeStatusDeleted {
			continue
		}
		if want != "" && doc.SourceType != want {
			continue
		}
		if len(access) > 0 {
			ok, err := m.knowledgeLookupLocked().authorized(ctx, doc, access[0])
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
		}
		out = append(out, cloneKnowledgeDoc(doc))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *MemoryStore) SetKnowledgeDocumentStatus(ctx context.Context, id, status string) error {
	status = strings.ToUpper(strings.TrimSpace(status))
	if !validKnowledgeStatus(status) {
		return fmt.Errorf("%w: invalid status %q", ErrInvalid, status)
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	doc, ok := m.knowledgeDocs[strings.TrimSpace(id)]
	if !ok {
		return ErrNotFound
	}
	doc.Status = status
	doc.UpdatedAt = time.Now().UTC()
	m.knowledgeDocs[doc.ID] = doc
	if status == KnowledgeStatusDeleted {
		delete(m.knowledgeChunks, doc.ID)
	}
	return nil
}

func (m *MemoryStore) DeleteKnowledgeDocument(ctx context.Context, id string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if _, ok := m.knowledgeDocs[id]; !ok {
		return ErrNotFound
	}
	delete(m.knowledgeDocs, id)
	delete(m.knowledgeChunks, id)
	return nil
}

func (m *MemoryStore) SearchKnowledge(ctx context.Context, q KnowledgeQuery) ([]KnowledgeHit, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mutex.RLock()
	var candidates []struct {
		doc   KnowledgeDocument
		chunk KnowledgeChunk
	}
	lookup := m.knowledgeLookupLocked()
	for _, doc := range m.knowledgeDocs {
		if q.ConnectorID != "" && q.ConnectorID != doc.ConnectorID {
			continue
		}
		if len(q.SourceTypes) > 0 && !slices.Contains(q.SourceTypes, doc.SourceType) {
			continue
		}
		ok, err := lookup.authorized(ctx, doc, q)
		if err != nil {
			m.mutex.RUnlock()
			return nil, err
		}
		if !ok {
			continue
		}
		cloned := cloneKnowledgeDoc(doc)
		for _, ch := range m.knowledgeChunks[doc.ID] {
			candidates = append(candidates, struct {
				doc   KnowledgeDocument
				chunk KnowledgeChunk
			}{doc: cloned, chunk: ch})
		}
	}
	m.mutex.RUnlock()
	return rankKnowledgeChunksHybrid(q, func(yield func(KnowledgeDocument, KnowledgeChunk)) error {
		for _, candidate := range candidates {
			if err := ctx.Err(); err != nil {
				return err
			}
			yield(candidate.doc, candidate.chunk)
		}
		return nil
	})
}

func scanKnowledgeDoc(row pgx.Row, workspace string) (KnowledgeDocument, error) {
	var d KnowledgeDocument
	var memRaw, roleRaw, provenanceRaw []byte
	if err := row.Scan(
		&d.ID, &d.SourceType, &d.SourceID, &d.Title, &d.Revision, &d.SourceURL, &d.ConnectorID,
		&memRaw, &roleRaw, &d.Status, &d.ContentHash, &d.IndexedAt, &d.UpdatedAt, &provenanceRaw,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return KnowledgeDocument{}, ErrNotFound
		}
		return KnowledgeDocument{}, err
	}
	d.WorkspaceID = workspace
	if err := decodeJSONFields(jsonField{memRaw, &d.AllowedMembers}, jsonField{roleRaw, &d.AllowedRoles}); err != nil {
		return KnowledgeDocument{}, err
	}
	if len(provenanceRaw) != 0 {
		if err := json.Unmarshal(provenanceRaw, &d.Provenance); err != nil {
			return KnowledgeDocument{}, err
		}
	}
	d.RequiresReindex = d.Provenance == nil
	return d, nil
}

func lockKnowledgeWriter(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('knowledge-writer:' || current_schema(), 0))")
	return err
}

func (s *PostgresStore) PutKnowledgeDocument(ctx context.Context, doc KnowledgeDocument, chunks []KnowledgeChunk) (_ KnowledgeDocument, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	explicitRevision := strings.TrimSpace(doc.Revision) != ""
	memRaw, roleRaw, err := validateKnowledgeDoc(&doc, chunks, s.WorkspaceID())
	if err != nil {
		return KnowledgeDocument{}, err
	}
	now := time.Now().UTC()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var saved KnowledgeDocument
	err = s.writeTx(ctx, func(tx pgx.Tx) error {
		if err := lockKnowledgeWriter(ctx, tx); err != nil {
			return err
		}
		prior, err := scanKnowledgeDoc(tx.QueryRow(ctx, "SELECT "+knowledgeColumns+" FROM knowledge_documents WHERE source_type=$1 AND source_id=$2", doc.SourceType, doc.SourceID), s.WorkspaceID())
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if prior.ID != "" {
			doc.ID = prior.ID
		}
		if doc.ID == "" {
			doc.ID = core.NewID()
		}
		if err := postgresKnowledgeLookup(tx, s.WorkspaceID()).prepare(ctx, &doc, prior, explicitRevision); err != nil {
			return err
		}
		proof, err := json.Marshal(doc.Provenance)
		if err != nil {
			return err
		}
		saved, err = scanKnowledgeDoc(tx.QueryRow(ctx, `INSERT INTO knowledge_documents
			(`+knowledgeColumns+`)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9::jsonb,$10,$11,$12,$12,$13::jsonb)
			ON CONFLICT (source_type, source_id) DO UPDATE SET
				title=EXCLUDED.title,
				revision=EXCLUDED.revision,
				source_url=EXCLUDED.source_url,
				connector_id=EXCLUDED.connector_id,
				allowed_members=EXCLUDED.allowed_members,
				allowed_roles=EXCLUDED.allowed_roles,
				status=EXCLUDED.status,
				content_hash=EXCLUDED.content_hash,
				provenance=EXCLUDED.provenance,
				updated_at=EXCLUDED.updated_at
			RETURNING `+knowledgeColumns,
			doc.ID, doc.SourceType, doc.SourceID, doc.Title, doc.Revision, doc.SourceURL, doc.ConnectorID,
			memRaw, roleRaw, doc.Status, doc.ContentHash, now, proof), s.WorkspaceID())
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM knowledge_chunks WHERE document_id=$1`, saved.ID); err != nil {
			return err
		}
		for i, ch := range chunks {
			var emb []float32
			if len(ch.Embedding) > 0 {
				emb = ch.Embedding
			}
			if _, err := tx.Exec(ctx, `INSERT INTO knowledge_chunks (id, document_id, chunk_index, location, text, token_count, embedding)
				VALUES ($1,$2,$3,$4,$5,$6,$7)`,
				fmt.Sprintf("%s-c-%d", saved.ID, i), saved.ID, i, ch.Location, ch.Text, len(TokenizeKnowledge(ch.Text)), emb); err != nil {
				return err
			}
		}
		return nil
	})
	return saved, err
}

func (s *PostgresStore) GetKnowledgeDocument(ctx context.Context, id string, access ...KnowledgeQuery) (out KnowledgeDocument, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		lookup := postgresKnowledgeLookup(tx, s.WorkspaceID())
		doc, err := lookup.document(ctx, strings.TrimSpace(id))
		if err != nil {
			return err
		}
		if doc.Status == KnowledgeStatusDeleted {
			return ErrNotFound
		}
		if len(access) == 0 {
			out = doc
			return nil
		}
		ok, err := lookup.authorized(ctx, doc, access[0])
		if err != nil {
			return err
		}
		if !ok {
			return ErrKnowledgeAccess
		}
		rows, err := tx.Query(ctx, `SELECT id, document_id, chunk_index, location, text, token_count FROM knowledge_chunks WHERE document_id=$1 ORDER BY chunk_index`, doc.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ch KnowledgeChunk
			if err := rows.Scan(&ch.ID, &ch.DocumentID, &ch.ChunkIndex, &ch.Location, &ch.Text, &ch.TokenCount); err != nil {
				return err
			}
			doc.Chunks = append(doc.Chunks, ch)
		}
		out = doc
		return rows.Err()
	})
	if err != nil {
		return KnowledgeDocument{}, err
	}
	return out, nil
}

func (s *PostgresStore) ListKnowledgeDocuments(ctx context.Context, sourceType string, access ...KnowledgeQuery) (out []KnowledgeDocument, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out = []KnowledgeDocument{}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+knowledgeColumns+` FROM knowledge_documents
			WHERE status <> 'DELETED' AND ($1='' OR source_type=$1) ORDER BY id`, strings.ToLower(strings.TrimSpace(sourceType)))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d, err := scanKnowledgeDoc(rows, s.WorkspaceID())
			if err != nil {
				return err
			}
			out = append(out, d)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(access) == 0 {
			return nil
		}
		lookup := postgresKnowledgeLookup(tx, s.WorkspaceID())
		filtered := out[:0]
		for _, doc := range out {
			ok, err := lookup.authorized(ctx, doc, access[0])
			if err != nil {
				return err
			}
			if ok {
				filtered = append(filtered, doc)
			}
		}
		out = filtered
		return nil
	})
	return out, err
}

func (s *PostgresStore) SetKnowledgeDocumentStatus(ctx context.Context, id, status string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	status = strings.ToUpper(strings.TrimSpace(status))
	if !validKnowledgeStatus(status) {
		return fmt.Errorf("%w: invalid status %q", ErrInvalid, status)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		if err := lockKnowledgeWriter(ctx, tx); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE knowledge_documents SET status=$2, updated_at=$3 WHERE id=$1`, strings.TrimSpace(id), status, time.Now().UTC())
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if err == nil && status == KnowledgeStatusDeleted {
			_, err = tx.Exec(ctx, `DELETE FROM knowledge_chunks WHERE document_id=$1`, strings.TrimSpace(id))
		}
		return err
	})
}

func (s *PostgresStore) DeleteKnowledgeDocument(ctx context.Context, id string) (storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.writeTx(ctx, func(tx pgx.Tx) error {
		if err := lockKnowledgeWriter(ctx, tx); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM knowledge_documents WHERE id=$1`, strings.TrimSpace(id))
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

const knowledgePageSize = 128

func (s *PostgresStore) SearchKnowledge(ctx context.Context, q KnowledgeQuery) (out []KnowledgeHit, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		lookup := postgresKnowledgeLookup(tx, s.WorkspaceID())
		scores, err := s.knowledgeVectorScores(ctx, tx, q, lookup)
		if err != nil {
			return err
		}
		rank := func(scores map[string]float64) ([]KnowledgeHit, error) {
			return rankKnowledgeChunksHybrid(q, func(yield func(KnowledgeDocument, KnowledgeChunk)) error {
				return s.visitAuthorizedKnowledgePages(ctx, tx, q, lookup, func(ids []string, documents map[string]KnowledgeDocument) error {
					return visitKnowledgeChunkPage(ctx, tx, ids, documents, scores, yield)
				})
			})
		}
		out, err = rank(scores)
		if err == nil && len(scores) > 0 && len(out) < normalizeKnowledgeLimit(q.Limit) {
			out, err = rank(nil)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *PostgresStore) visitAuthorizedKnowledgePages(ctx context.Context, tx pgx.Tx, q KnowledgeQuery, lookup knowledgeLookup, visit func([]string, map[string]KnowledgeDocument) error) error {
	after := ""
	for {
		page, err := s.knowledgeCandidatePage(ctx, tx, q, after)
		if err != nil || len(page) == 0 {
			return err
		}
		ids := make([]string, 0, len(page))
		documents := make(map[string]KnowledgeDocument, len(page))
		for _, doc := range page {
			ok, err := lookup.authorized(ctx, doc, q)
			if err != nil {
				return err
			}
			if ok {
				ids = append(ids, doc.ID)
				documents[doc.ID] = doc
			}
		}
		if err := visit(ids, documents); err != nil {
			return err
		}
		if len(page) < knowledgePageSize {
			return nil
		}
		after = page[len(page)-1].ID
	}
}

func (s *PostgresStore) knowledgeCandidatePage(ctx context.Context, tx pgx.Tx, q KnowledgeQuery, after string) ([]KnowledgeDocument, error) {
	rows, err := tx.Query(ctx, `SELECT `+knowledgeColumns+` FROM knowledge_documents
		WHERE id > $1 AND provenance IS NOT NULL AND status NOT IN ('REVOKED','DELETED')
		AND (COALESCE(cardinality($2::text[]),0)=0 OR source_type=ANY($2))
		AND ($3 OR status <> 'STALE')
		AND ($7='' OR connector_id=$7)
		AND ($4='owner' OR ((allowed_members='[]'::jsonb OR allowed_members ? $5)
		                    AND (allowed_roles='[]'::jsonb OR allowed_roles ? $4)))
		ORDER BY id LIMIT $6`, after, q.SourceTypes, q.IncludeStale, q.Role, q.MemberID, knowledgePageSize, q.ConnectorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := make([]KnowledgeDocument, 0, knowledgePageSize)
	for rows.Next() {
		doc, err := scanKnowledgeDoc(rows, s.WorkspaceID())
		if err != nil {
			return nil, err
		}
		page = append(page, doc)
	}
	return page, rows.Err()
}

func visitKnowledgeChunkPage(ctx context.Context, tx pgx.Tx, ids []string, documents map[string]KnowledgeDocument, scores map[string]float64, yield func(KnowledgeDocument, KnowledgeChunk)) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT id, document_id, chunk_index, location, text, token_count,
		CASE WHEN $2 THEN NULL ELSE embedding END
		FROM knowledge_chunks WHERE document_id=ANY($1) ORDER BY document_id,chunk_index`, ids, scores != nil)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ch KnowledgeChunk
		if err := rows.Scan(&ch.ID, &ch.DocumentID, &ch.ChunkIndex, &ch.Location, &ch.Text, &ch.TokenCount, &ch.Embedding); err != nil {
			return err
		}
		if score, found := scores[ch.ID]; found {
			ch.vectorScore = &score
		}
		yield(documents[ch.DocumentID], ch)
	}
	return rows.Err()
}
