package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"path"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	DefaultMaxFileBytes = 8 << 20  // 8 MiB default
	HardMaxFileBytes    = 64 << 20 // 64 MiB safety ceiling
)

var configuredMaxFileBytes atomic.Int64

func init() {
	configuredMaxFileBytes.Store(DefaultMaxFileBytes)
}

// MaxFileBytes returns the active per-file byte limit (defaults to 8 MiB).
func MaxFileBytes() int {
	n := int(configuredMaxFileBytes.Load())
	if n <= 0 {
		return DefaultMaxFileBytes
	}
	return n
}

// SetMaxFileBytes updates the runtime per-file byte limit (0 resets to default 8 MiB).
func SetMaxFileBytes(n int) error {
	if n == 0 {
		configuredMaxFileBytes.Store(DefaultMaxFileBytes)
		return nil
	}
	if n < 1 || n > HardMaxFileBytes {
		return fmt.Errorf("%w: MAX_FILE_BYTES must be between 1 and %d", ErrInvalid, HardMaxFileBytes)
	}
	configuredMaxFileBytes.Store(int64(n))
	return nil
}

type FileRecord struct {
	Handle         core.FileHandle  `json:"handle"`
	Name           string           `json:"name"`
	MediaType      string           `json:"mediaType"`
	Size           int              `json:"size"`
	SHA256         string           `json:"sha256"`
	CreatedBy      string           `json:"createdBy"`
	RunID          string           `json:"runId,omitempty"`
	TaskID         string           `json:"taskId,omitempty"`
	CreatedAt      time.Time        `json:"createdAt"`
	ExpiresAt      time.Time        `json:"expiresAt"`
	Data           []byte           `json:"-"`
	SourceFile     *core.FileHandle `json:"-"`
	SourceRecorded bool             `json:"-"`
}

type fileVersionMetadata struct {
	FileRecord
	Source   *core.FileHandle `json:"sourceFile,omitempty"`
	Recorded bool             `json:"sourceRecorded,omitempty"`
}

func decodeFileMetadata(raw []byte) (FileRecord, error) {
	var meta fileVersionMetadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		return FileRecord{}, err
	}
	meta.SourceFile = meta.Source
	meta.SourceRecorded = meta.Recorded
	return meta.FileRecord, nil
}

func copyFileSource(h *core.FileHandle) *core.FileHandle {
	if h == nil {
		return nil
	}
	copied := *h
	return &copied
}

type FileStore interface {
	PutFile(context.Context, FileRecord, int) (FileRecord, error)
	ReadFile(context.Context, core.FileHandle) (FileRecord, error)
	ListFiles(context.Context) ([]FileRecord, error)
	RevokeFile(context.Context, string) error
	PruneFiles(context.Context, time.Time) error
}

func prepareFile(f FileRecord, workspace string, expected int) (FileRecord, error) {
	media, params, err := mime.ParseMediaType(f.MediaType)
	if err != nil || !strings.Contains(media, "/") || strings.IndexFunc(f.Name, unicode.IsControl) >= 0 || strings.ContainsAny(f.MediaType, "\r\n") || len(params) > 1 || (params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) || f.Handle.ID == "" || f.Handle.WorkspaceID != workspace || expected < 0 || expected > 10000 || len(f.Data) > MaxFileBytes() || len(f.Name) > 255 || f.Name == "" || path.Base(f.Name) != f.Name || strings.ContainsAny(f.Name, "\\\x00\r\n") || f.CreatedBy == "" || !f.ExpiresAt.After(time.Now()) || f.ExpiresAt.After(time.Now().Add(366*24*time.Hour)) {
		return FileRecord{}, fmt.Errorf("%w: invalid file metadata, size or retention", ErrInvalid)
	}
	if strings.HasPrefix(media, "text/") && (!utf8.Valid(f.Data) || bytes.IndexByte(f.Data, 0) >= 0) {
		return FileRecord{}, fmt.Errorf("%w: text must be UTF-8", ErrInvalid)
	}
	if media == "application/pdf" && !bytes.HasPrefix(f.Data, []byte("%PDF-")) {
		return FileRecord{}, fmt.Errorf("%w: invalid PDF signature", ErrInvalid)
	}
	if f.Data == nil {
		f.Data = []byte{}
	}
	if h := f.SourceFile; h != nil && (h.WorkspaceID != workspace || h.ID == "" || h.ID == f.Handle.ID || h.Version < 1) {
		return FileRecord{}, fmt.Errorf("%w: invalid input file lineage", ErrInvalid)
	}
	f.SourceFile = copyFileSource(f.SourceFile)
	f.SourceRecorded = true
	f.Handle.Version = expected + 1
	f.MediaType = media
	f.CreatedAt = time.Now().UTC()
	f.Size = len(f.Data)
	sum := sha256.Sum256(f.Data)
	f.SHA256 = hex.EncodeToString(sum[:])
	return f, nil
}

func checkFile(f FileRecord) (FileRecord, error) {
	if !time.Now().Before(f.ExpiresAt) {
		return FileRecord{}, ErrNotFound
	}
	sum := sha256.Sum256(f.Data)
	if len(f.Data) != f.Size || hex.EncodeToString(sum[:]) != f.SHA256 {
		return FileRecord{}, fmt.Errorf("%w: file integrity check failed", ErrInvalid)
	}
	return f, nil
}

func (m *MemoryStore) PutFile(ctx context.Context, f FileRecord, expected int) (FileRecord, error) {
	f, err := prepareFile(f, m.WorkspaceID(), expected)
	if err != nil {
		return FileRecord{}, err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return FileRecord{}, err
	}
	versions := m.files[f.Handle.ID]
	if m.revokedFiles[f.Handle.ID] || len(versions) != expected || (len(versions) > 0 && !time.Now().Before(versions[len(versions)-1].ExpiresAt)) {
		return FileRecord{}, ErrConflict
	}
	f.Data = bytes.Clone(f.Data)
	m.files[f.Handle.ID] = append(versions, f)
	f.Data = nil
	f.SourceFile = copyFileSource(f.SourceFile)
	return f, nil
}

func (m *MemoryStore) ReadFile(ctx context.Context, h core.FileHandle) (FileRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return FileRecord{}, err
	}
	versions := m.files[h.ID]
	if h.WorkspaceID != m.workspace || h.Version < 1 || h.Version > len(versions) || m.revokedFiles[h.ID] {
		return FileRecord{}, ErrNotFound
	}
	f := versions[h.Version-1]
	if f.Data == nil {
		return FileRecord{}, ErrNotFound
	}
	f.Data = bytes.Clone(f.Data)
	f.SourceFile = copyFileSource(f.SourceFile)
	return checkFile(f)
}

func (m *MemoryStore) ListFiles(ctx context.Context) ([]FileRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := []FileRecord{}
	for id, versions := range m.files {
		f := versions[len(versions)-1]
		if !m.revokedFiles[id] && f.Data != nil && time.Now().Before(f.ExpiresAt) {
			f.Data = nil
			f.SourceFile = copyFileSource(f.SourceFile)
			result = append(result, f)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Handle.ID < result[j].Handle.ID })
	if len(result) > 200 {
		result = result[:200]
	}
	return result, nil
}

func (m *MemoryStore) RevokeFile(ctx context.Context, id string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(m.files[id]) == 0 {
		return ErrNotFound
	}
	m.revokedFiles[id] = true
	return nil
}
func (m *MemoryStore) PruneFiles(ctx context.Context, now time.Time) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	for id, versions := range m.files {
		retained := false
		for i := range versions {
			if !now.Before(versions[i].ExpiresAt) {
				versions[i].Data = nil
			}
			retained = retained || versions[i].Data != nil
		}
		if !retained {
			delete(m.files, id)
			m.revokedFiles[id] = true
		}
	}
	return nil
}

func (s *PostgresStore) PutFile(ctx context.Context, f FileRecord, expected int) (FileRecord, error) {
	f, err := prepareFile(f, s.WorkspaceID(), expected)
	if err != nil {
		return FileRecord{}, err
	}
	metadata, err := json.Marshal(fileVersionMetadata{FileRecord: f, Source: f.SourceFile, Recorded: f.SourceRecorded})
	if err != nil {
		return FileRecord{}, err
	}
	err = s.writeTx(ctx, func(tx pgx.Tx) error {
		var tag pgconn.CommandTag
		var err error
		if expected == 0 {
			tag, err = tx.Exec(ctx, "INSERT INTO files (id,version,expires_at) VALUES ($1,1,$2) ON CONFLICT DO NOTHING", f.Handle.ID, f.ExpiresAt)
		} else {
			tag, err = tx.Exec(ctx, "UPDATE files SET version=version+1,expires_at=$3 WHERE id=$1 AND version=$2 AND NOT revoked AND expires_at>now()", f.Handle.ID, expected, f.ExpiresAt)
		}
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrConflict
		}
		_, err = tx.Exec(ctx, "INSERT INTO file_versions(id,version,metadata,data,expires_at) VALUES ($1,$2,$3,$4,$5)", f.Handle.ID, f.Handle.Version, metadata, f.Data, f.ExpiresAt)
		return err
	})
	f.Data = nil
	return f, classifyPostgresError(err)
}

func (s *PostgresStore) ReadFile(ctx context.Context, h core.FileHandle) (FileRecord, error) {
	if h.WorkspaceID != s.WorkspaceID() || h.Version < 1 {
		return FileRecord{}, ErrNotFound
	}
	var raw, data []byte
	err := s.pool.QueryRow(ctx, `SELECT v.metadata,v.data FROM file_versions v JOIN files f ON f.id=v.id
	 WHERE v.id=$1 AND v.version=$2 AND NOT f.revoked AND v.expires_at>now()`, h.ID, h.Version).Scan(&raw, &data)
	if err != nil {
		return FileRecord{}, classifyPostgresError(err)
	}
	f, err := decodeFileMetadata(raw)
	if err != nil {
		return FileRecord{}, err
	}
	f.Data = data
	return checkFile(f)
}

func (s *PostgresStore) ListFiles(ctx context.Context) ([]FileRecord, error) {
	rows, err := s.pool.Query(ctx, `SELECT v.metadata FROM files f JOIN file_versions v ON v.id=f.id AND v.version=f.version WHERE NOT f.revoked AND f.expires_at>now() ORDER BY f.id LIMIT 200`)
	if err != nil {
		return nil, classifyPostgresError(err)
	}
	defer rows.Close()
	result := []FileRecord{}
	for rows.Next() {
		var raw []byte
		var f FileRecord
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, err
		}
		result = append(result, f)
	}
	return result, classifyPostgresError(rows.Err())
}

func (s *PostgresStore) RevokeFile(ctx context.Context, id string) error {
	result, err := s.pool.Exec(ctx, "UPDATE files SET revoked=true WHERE id=$1", id)
	if err == nil && result.RowsAffected() == 0 {
		return ErrNotFound
	}
	return classifyPostgresError(err)
}
func (s *PostgresStore) PruneFiles(ctx context.Context, now time.Time) error {
	return classifyPostgresError(s.writeTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "DELETE FROM file_versions WHERE expires_at<=$1", now)
		return err
	}))
}
