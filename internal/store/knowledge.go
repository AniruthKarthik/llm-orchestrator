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
)

type KnowledgeChunk struct {
	ID         string `json:"id"`
	DocumentID string `json:"documentId"`
	ChunkIndex int    `json:"chunkIndex"`
	Location   string `json:"location"`
	Text       string `json:"text"`
	TokenCount int    `json:"tokenCount"`
}

type KnowledgeDocument struct {
	ID             string           `json:"id"`
	WorkspaceID    string           `json:"workspaceId,omitempty"`
	SourceType     string           `json:"sourceType"`
	SourceID       string           `json:"sourceId"`
	Title          string           `json:"title"`
	Revision       string           `json:"revision"`
	SourceURL      string           `json:"sourceUrl,omitempty"`
	ConnectorID    string           `json:"connectorId,omitempty"`
	AllowedMembers []string         `json:"allowedMembers,omitempty"`
	AllowedRoles   []string         `json:"allowedRoles,omitempty"`
	Status         string           `json:"status"`
	ContentHash    string           `json:"contentHash,omitempty"`
	IndexedAt      time.Time        `json:"indexedAt"`
	UpdatedAt      time.Time        `json:"updatedAt"`
	Chunks         []KnowledgeChunk `json:"chunks,omitempty"`
}

type KnowledgeQuery struct {
	Query        string   `json:"query"`
	MemberID     string   `json:"memberId,omitempty"`
	Role         string   `json:"role,omitempty"`
	SourceTypes  []string `json:"sourceTypes,omitempty"`
	IncludeStale bool     `json:"includeStale,omitempty"`
	Limit        int      `json:"limit,omitempty"`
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
	GetKnowledgeDocument(ctx context.Context, id string) (KnowledgeDocument, error)
	ListKnowledgeDocuments(ctx context.Context, sourceType string) ([]KnowledgeDocument, error)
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
	var out []string
	var buf strings.Builder
	flush := func() {
		if buf.Len() == 0 {
			return
		}
		tok := buf.String()
		buf.Reset()
		if len(tok) >= 2 && !knowledgeStopWords[tok] {
			out = append(out, tok)
		}
	}
	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			buf.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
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

func (s *connectorChecker) connectorActive(ctx context.Context, connectorID string) bool {
	if connectorID == "" {
		return true
	}
	g, err := s.get(ctx, connectorID)
	if err != nil {
		return false
	}
	st := ComputeConnectorStatus(g, time.Now().UTC())
	return st != ConnectorRevoked && st != ConnectorExpired && st != ConnectorPending
}

type connectorChecker struct {
	get func(context.Context, string) (ConnectorGrant, error)
}

func rankKnowledgeChunks(query string, candidates []struct {
	doc   KnowledgeDocument
	chunk KnowledgeChunk
}, limit int) []KnowledgeHit {
	qTokens := TokenizeKnowledge(query)
	if len(qTokens) == 0 || len(candidates) == 0 {
		return []KnowledgeHit{}
	}
	uniqQ := make([]string, 0, len(qTokens))
	for _, t := range qTokens {
		if !slices.Contains(uniqQ, t) {
			uniqQ = append(uniqQ, t)
		}
	}
	// Document frequency across candidate chunks for BM25-style IDF weighting.
	df := make(map[string]int, len(uniqQ))
	tfs := make([]map[string]int, len(candidates))
	avgLen := 0.0
	for i, c := range candidates {
		toks := TokenizeKnowledge(c.doc.Title + " " + c.chunk.Text)
		tf := make(map[string]int, len(toks))
		for _, tok := range toks {
			tf[tok]++
		}
		tfs[i] = tf
		avgLen += float64(max(len(toks), 1))
		for _, qt := range uniqQ {
			if tf[qt] > 0 {
				df[qt]++
			}
		}
	}
	avgLen /= float64(len(candidates))
	n := float64(len(candidates))
	const k1 = 1.2
	const b = 0.75

	hits := []KnowledgeHit{}
	for i, c := range candidates {
		score := 0.0
		docLen := 0.0
		for _, cnt := range tfs[i] {
			docLen += float64(cnt)
		}
		if docLen == 0 {
			docLen = 1
		}
		for _, qt := range uniqQ {
			tf := float64(tfs[i][qt])
			if tf == 0 {
				continue
			}
			idf := math.Log(1.0 + (n-float64(df[qt])+0.5)/(float64(df[qt])+0.5))
			score += idf * (tf * (k1 + 1.0)) / (tf + k1*(1.0-b+b*(docLen/avgLen)))
		}
		if score <= 0 {
			continue
		}
		snippet := c.chunk.Text
		if len(snippet) > 400 {
			snippet = snippet[:400] + "…"
		}
		hits = append(hits, KnowledgeHit{
			DocumentID: c.doc.ID,
			SourceType: c.doc.SourceType,
			SourceID:   c.doc.SourceID,
			Title:      c.doc.Title,
			Revision:   c.doc.Revision,
			SourceURL:  c.doc.SourceURL,
			Location:   c.chunk.Location,
			Snippet:    snippet,
			Score:      math.Round(score*1000) / 1000,
			Stale:      c.doc.Status == KnowledgeStatusStale,
			Citation:   fmt.Sprintf("[%s:%s rev=%s loc=%s]", c.doc.SourceType, c.doc.SourceID, c.doc.Revision, c.chunk.Location),
		})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		if hits[i].DocumentID != hits[j].DocumentID {
			return hits[i].DocumentID < hits[j].DocumentID
		}
		return hits[i].Location < hits[j].Location
	})
	if limit <= 0 || limit > 25 {
		limit = 5
	}
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

func cloneKnowledgeDoc(d KnowledgeDocument) KnowledgeDocument {
	d.AllowedMembers = append([]string(nil), d.AllowedMembers...)
	d.AllowedRoles = append([]string(nil), d.AllowedRoles...)
	d.Chunks = nil
	return d
}

func (m *MemoryStore) PutKnowledgeDocument(ctx context.Context, doc KnowledgeDocument, chunks []KnowledgeChunk) (KnowledgeDocument, error) {
	if _, _, err := validateKnowledgeDoc(&doc, chunks, m.WorkspaceID()); err != nil {
		return KnowledgeDocument{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return KnowledgeDocument{}, err
	}
	now := time.Now().UTC()
	var existingID string
	for id, cur := range m.knowledgeDocs {
		if cur.SourceType == doc.SourceType && cur.SourceID == doc.SourceID {
			existingID = id
			doc.IndexedAt = cur.IndexedAt
			break
		}
	}
	if existingID != "" {
		doc.ID = existingID
	} else {
		if doc.ID == "" {
			doc.ID = core.NewID()
		}
		doc.IndexedAt = now
	}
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

func (m *MemoryStore) GetKnowledgeDocument(ctx context.Context, id string) (KnowledgeDocument, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return KnowledgeDocument{}, err
	}
	doc, ok := m.knowledgeDocs[strings.TrimSpace(id)]
	if !ok || doc.Status == KnowledgeStatusDeleted {
		return KnowledgeDocument{}, ErrNotFound
	}
	out := cloneKnowledgeDoc(doc)
	out.Chunks = append([]KnowledgeChunk(nil), m.knowledgeChunks[doc.ID]...)
	return out, nil
}

func (m *MemoryStore) ListKnowledgeDocuments(ctx context.Context, sourceType string) ([]KnowledgeDocument, error) {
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
		if want == "" || doc.SourceType == want {
			out = append(out, cloneKnowledgeDoc(doc))
		}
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
	now := time.Now().UTC()
	for _, doc := range m.knowledgeDocs {
		if len(q.SourceTypes) > 0 && !slices.Contains(q.SourceTypes, doc.SourceType) {
			continue
		}
		if !KnowledgeAuthorized(doc, q.MemberID, q.Role, q.IncludeStale) {
			continue
		}
		if doc.ConnectorID != "" {
			g, ok := m.connectors[doc.ConnectorID]
			if !ok {
				continue
			}
			st := ComputeConnectorStatus(g, now)
			if st == ConnectorRevoked || st == ConnectorExpired || st == ConnectorPending {
				continue
			}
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
	return rankKnowledgeChunks(q.Query, candidates, q.Limit), nil
}

func scanKnowledgeDoc(row pgx.Row, workspace string) (KnowledgeDocument, error) {
	var d KnowledgeDocument
	var memRaw, roleRaw []byte
	if err := row.Scan(
		&d.ID, &d.SourceType, &d.SourceID, &d.Title, &d.Revision, &d.SourceURL, &d.ConnectorID,
		&memRaw, &roleRaw, &d.Status, &d.ContentHash, &d.IndexedAt, &d.UpdatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return KnowledgeDocument{}, ErrNotFound
		}
		return KnowledgeDocument{}, err
	}
	d.WorkspaceID = workspace
	_ = json.Unmarshal(memRaw, &d.AllowedMembers)
	_ = json.Unmarshal(roleRaw, &d.AllowedRoles)
	return d, nil
}

func (s *PostgresStore) PutKnowledgeDocument(ctx context.Context, doc KnowledgeDocument, chunks []KnowledgeChunk) (_ KnowledgeDocument, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	memRaw, roleRaw, err := validateKnowledgeDoc(&doc, chunks, s.WorkspaceID())
	if err != nil {
		return KnowledgeDocument{}, err
	}
	now := time.Now().UTC()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var saved KnowledgeDocument
	err = s.writeTx(ctx, func(tx pgx.Tx) error {
		if doc.ID == "" {
			doc.ID = core.NewID()
		}
		saved, err = scanKnowledgeDoc(tx.QueryRow(ctx, `INSERT INTO knowledge_documents
			(id, source_type, source_id, title, revision, source_url, connector_id, allowed_members, allowed_roles, status, content_hash, indexed_at, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9::jsonb,$10,$11,$12,$12)
			ON CONFLICT (source_type, source_id) DO UPDATE SET
				title=EXCLUDED.title,
				revision=EXCLUDED.revision,
				source_url=EXCLUDED.source_url,
				connector_id=EXCLUDED.connector_id,
				allowed_members=EXCLUDED.allowed_members,
				allowed_roles=EXCLUDED.allowed_roles,
				status=EXCLUDED.status,
				content_hash=EXCLUDED.content_hash,
				updated_at=EXCLUDED.updated_at
			RETURNING id, source_type, source_id, title, revision, source_url, connector_id, allowed_members, allowed_roles, status, content_hash, indexed_at, updated_at`,
			doc.ID, doc.SourceType, doc.SourceID, doc.Title, doc.Revision, doc.SourceURL, doc.ConnectorID,
			memRaw, roleRaw, doc.Status, doc.ContentHash, now), s.WorkspaceID())
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM knowledge_chunks WHERE document_id=$1`, saved.ID); err != nil {
			return err
		}
		for i, ch := range chunks {
			if _, err := tx.Exec(ctx, `INSERT INTO knowledge_chunks (id, document_id, chunk_index, location, text, token_count)
				VALUES ($1,$2,$3,$4,$5,$6)`,
				fmt.Sprintf("%s-c-%d", saved.ID, i), saved.ID, i, ch.Location, ch.Text, len(TokenizeKnowledge(ch.Text))); err != nil {
				return err
			}
		}
		return nil
	})
	return saved, err
}

func (s *PostgresStore) GetKnowledgeDocument(ctx context.Context, id string) (_ KnowledgeDocument, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	doc, err := scanKnowledgeDoc(s.pool.QueryRow(ctx, `SELECT id, source_type, source_id, title, revision, source_url, connector_id, allowed_members, allowed_roles, status, content_hash, indexed_at, updated_at
		FROM knowledge_documents WHERE id=$1`, strings.TrimSpace(id)), s.WorkspaceID())
	if err != nil || doc.Status == KnowledgeStatusDeleted {
		if err == nil {
			return KnowledgeDocument{}, ErrNotFound
		}
		return KnowledgeDocument{}, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id, document_id, chunk_index, location, text, token_count FROM knowledge_chunks WHERE document_id=$1 ORDER BY chunk_index`, doc.ID)
	if err != nil {
		return KnowledgeDocument{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var ch KnowledgeChunk
		if err := rows.Scan(&ch.ID, &ch.DocumentID, &ch.ChunkIndex, &ch.Location, &ch.Text, &ch.TokenCount); err != nil {
			return KnowledgeDocument{}, err
		}
		doc.Chunks = append(doc.Chunks, ch)
	}
	return doc, rows.Err()
}

func (s *PostgresStore) ListKnowledgeDocuments(ctx context.Context, sourceType string) (_ []KnowledgeDocument, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT id, source_type, source_id, title, revision, source_url, connector_id, allowed_members, allowed_roles, status, content_hash, indexed_at, updated_at
		FROM knowledge_documents WHERE status <> 'DELETED' AND ($1='' OR source_type=$1) ORDER BY id`, strings.ToLower(strings.TrimSpace(sourceType)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []KnowledgeDocument{}
	for rows.Next() {
		d, err := scanKnowledgeDoc(rows, s.WorkspaceID())
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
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
		tag, err := tx.Exec(ctx, `DELETE FROM knowledge_documents WHERE id=$1`, strings.TrimSpace(id))
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

func (s *PostgresStore) SearchKnowledge(ctx context.Context, q KnowledgeQuery) (_ []KnowledgeHit, storeErr error) {
	defer func() { storeErr = classifyPostgresError(storeErr) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var candidates []struct {
		doc   KnowledgeDocument
		chunk KnowledgeChunk
	}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, source_type, source_id, title, revision, source_url, connector_id, allowed_members, allowed_roles, status, content_hash, indexed_at, updated_at
			FROM knowledge_documents WHERE status <> 'DELETED' ORDER BY id`)
		if err != nil {
			return err
		}
		var docs []KnowledgeDocument
		for rows.Next() {
			d, err := scanKnowledgeDoc(rows, s.WorkspaceID())
			if err != nil {
				rows.Close()
				return err
			}
			docs = append(docs, d)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		checker := connectorChecker{get: func(c context.Context, id string) (ConnectorGrant, error) {
			return scanConnectorGrant(tx.QueryRow(c, "SELECT "+connectorColumns+" FROM connector_grants WHERE id=$1", id))
		}}
		for _, doc := range docs {
			if len(q.SourceTypes) > 0 && !slices.Contains(q.SourceTypes, doc.SourceType) {
				continue
			}
			if !KnowledgeAuthorized(doc, q.MemberID, q.Role, q.IncludeStale) {
				continue
			}
			if !checker.connectorActive(ctx, doc.ConnectorID) {
				continue
			}
			cRows, err := tx.Query(ctx, `SELECT id, document_id, chunk_index, location, text, token_count FROM knowledge_chunks WHERE document_id=$1 ORDER BY chunk_index`, doc.ID)
			if err != nil {
				return err
			}
			for cRows.Next() {
				var ch KnowledgeChunk
				if err := cRows.Scan(&ch.ID, &ch.DocumentID, &ch.ChunkIndex, &ch.Location, &ch.Text, &ch.TokenCount); err != nil {
					cRows.Close()
					return err
				}
				candidates = append(candidates, struct {
					doc   KnowledgeDocument
					chunk KnowledgeChunk
				}{doc: doc, chunk: ch})
			}
			cRows.Close()
			if err := cRows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rankKnowledgeChunks(q.Query, candidates, q.Limit), nil
}

