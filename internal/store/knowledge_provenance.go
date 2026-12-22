package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/jackc/pgx/v5"
)

const maxKnowledgeLineage = 32

var ErrKnowledgeAccess = errors.New("knowledge source unavailable or not authorized")

// KnowledgeProvenance records the input version and parent identity observed at
// publication. The storage layer fills the parent revision and connector pins.
type KnowledgeProvenance struct {
	ParentID           string           `json:"parentId,omitempty"`
	ParentRevision     string           `json:"parentRevision,omitempty"`
	ParentContentHash  string           `json:"parentContentHash,omitempty"`
	File               *core.FileHandle `json:"file,omitempty"`
	ConnectorCreatedAt time.Time        `json:"connectorCreatedAt,omitzero"`
	CredentialID       string           `json:"credentialId,omitempty"`
	GrantedScopes      []string         `json:"grantedScopes,omitempty"`
}

type knowledgeLookup struct {
	document   func(context.Context, string) (KnowledgeDocument, error)
	connector  func(context.Context, string) (ConnectorGrant, error)
	file       func(context.Context, core.FileHandle) (FileRecord, error)
	credential func(context.Context, string) (bool, error)
	now        time.Time
}

func (k knowledgeLookup) authorized(ctx context.Context, doc KnowledgeDocument, q KnowledgeQuery) (bool, error) {
	seen := make(map[string]bool)
	for depth := 0; depth < maxKnowledgeLineage; depth++ {
		proof := doc.Provenance
		if proof == nil || seen[doc.ID] || !KnowledgeAuthorized(doc, q.MemberID, q.Role, q.IncludeStale) {
			return false, nil
		}
		seen[doc.ID] = true
		if doc.ConnectorID != "" {
			g, err := k.connector(ctx, doc.ConnectorID)
			if err != nil {
				return false, ignoreMissingKnowledgeSource(err)
			}
			if !g.CreatedAt.Equal(proof.ConnectorCreatedAt) || g.CredentialID != proof.CredentialID ||
				len(MissingScopes(proof.GrantedScopes, g.GrantedScopes)) != 0 ||
				(q.Role != "owner" && g.GrantType == GrantDelegatedUser && g.OwnerMemberID != q.MemberID) {
				return false, nil
			}
			if ComputeConnectorStatus(g, k.now) != ConnectorConnected || g.CredentialID == "" {
				return false, nil
			}
			active, err := k.credential(ctx, g.CredentialID)
			if !active || err != nil {
				return false, err
			}
		}
		if proof.File != nil {
			active, err := k.fileChainActive(ctx, *proof.File)
			if !active || err != nil {
				return false, err
			}
		}
		if proof.ParentID == "" {
			return true, nil
		}
		parent, err := k.document(ctx, proof.ParentID)
		if err != nil {
			return false, ignoreMissingKnowledgeSource(err)
		}
		if parent.Revision != proof.ParentRevision || parent.ContentHash != proof.ParentContentHash {
			return false, nil
		}
		doc = parent
	}
	return false, nil
}

func ignoreMissingKnowledgeSource(err error) error {
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func (k knowledgeLookup) prepare(ctx context.Context, doc *KnowledgeDocument, prior KnowledgeDocument, explicitRevision bool) error {
	proof := cloneKnowledgeProvenance(doc.Provenance)
	if proof == nil {
		proof = &KnowledgeProvenance{}
	}
	proof.ParentID = strings.TrimSpace(proof.ParentID)
	if prior.ConnectorID != "" && doc.ConnectorID != prior.ConnectorID {
		return fmt.Errorf("%w: publication connector cannot be detached or replaced", ErrConflict)
	}
	if prior.ID != "" && prior.Provenance == nil {
		if !knowledgeACLSubset(doc.AllowedMembers, prior.AllowedMembers) || !knowledgeACLSubset(doc.AllowedRoles, prior.AllowedRoles) {
			return fmt.Errorf("%w: reindex cannot widen legacy publication access", ErrConflict)
		}
		switch prior.SourceType {
		case "file":
			if proof.File == nil {
				return fmt.Errorf("%w: reindex from a current workspace file", ErrConflict)
			}
		case "drive", "docs", "sheets":
			if doc.ConnectorID == "" || !explicitRevision {
				return fmt.Errorf("%w: reindex with a connector and source revision", ErrConflict)
			}
		}
	}
	if p := prior.Provenance; p != nil {
		if p.ParentID != proof.ParentID || (p.File != nil && (proof.File == nil || p.File.ID != proof.File.ID)) {
			return fmt.Errorf("%w: publication source cannot be detached or replaced", ErrConflict)
		}
	}
	if proof.ParentID != "" {
		parent, err := k.document(ctx, proof.ParentID)
		if err != nil {
			return err
		}
		if parent.ID == doc.ID {
			return fmt.Errorf("%w: knowledge document cannot derive from itself", ErrInvalid)
		}
		if doc.ConnectorID != parent.ConnectorID && parent.ConnectorID != "" {
			return fmt.Errorf("%w: derived document must retain the parent's connector", ErrInvalid)
		}
		if !knowledgeACLSubset(doc.AllowedMembers, parent.AllowedMembers) || !knowledgeACLSubset(doc.AllowedRoles, parent.AllowedRoles) {
			return fmt.Errorf("%w: derived document cannot widen the parent's access", ErrInvalid)
		}
		proof.ParentRevision = parent.Revision
		proof.ParentContentHash = parent.ContentHash
	}
	if doc.ConnectorID != "" {
		g, err := k.connector(ctx, doc.ConnectorID)
		if err != nil {
			return err
		}
		if ComputeConnectorStatus(g, k.now) != ConnectorConnected || g.CredentialID == "" {
			return ErrKnowledgeAccess
		}
		available, err := k.credential(ctx, g.CredentialID)
		if err != nil {
			return err
		}
		if !available {
			return ErrKnowledgeAccess
		}
		if prior.Provenance != nil && len(MissingScopes(prior.Provenance.GrantedScopes, g.GrantedScopes)) != 0 {
			return fmt.Errorf("%w: existing publication requires its prior connector scopes", ErrConflict)
		}
		proof.ConnectorCreatedAt, proof.CredentialID = g.CreatedAt, g.CredentialID
		proof.GrantedScopes = slices.Clone(g.GrantedScopes)
	}
	doc.Provenance = proof
	if proof.ParentID != "" || proof.File != nil {
		allowed, err := k.authorized(ctx, *doc, KnowledgeQuery{Role: "owner", IncludeStale: true})
		if err != nil {
			return err
		}
		if !allowed {
			return ErrKnowledgeAccess
		}
	}
	return nil
}

func knowledgeACLSubset(candidate, parent []string) bool {
	if len(parent) == 0 {
		return true
	}
	if len(candidate) == 0 {
		return false
	}
	for _, entry := range candidate {
		if !slices.Contains(parent, entry) {
			return false
		}
	}
	return true
}

func cloneKnowledgeProvenance(src *KnowledgeProvenance) *KnowledgeProvenance {
	if src == nil {
		return nil
	}
	copied := *src
	copied.File = copyFileSource(src.File)
	copied.GrantedScopes = slices.Clone(src.GrantedScopes)
	return &copied
}

func (k knowledgeLookup) fileChainActive(ctx context.Context, handle core.FileHandle) (bool, error) {
	seen := make(map[core.FileHandle]bool)
	for len(seen) < maxKnowledgeLineage && !seen[handle] {
		seen[handle] = true
		record, err := k.file(ctx, handle)
		if err != nil {
			return false, ignoreMissingKnowledgeSource(err)
		}
		if record.SourceFile == nil {
			if record.SourceRecorded {
				return true, nil
			}
			// Older media outputs do not record their source. Require a fresh
			// conversion before indexing them rather than treating them as roots.
			for _, prefix := range []string{"doc-", "ocr-", "cvt-", "frm-", "aud-", "vid-", "tr-"} {
				if record.RunID != "" && strings.HasPrefix(handle.ID, prefix) {
					return false, nil
				}
			}
			return true, nil
		}
		handle = *record.SourceFile
	}
	return false, nil
}

func (m *MemoryStore) knowledgeLookupLocked() knowledgeLookup {
	now := time.Now().UTC()
	return knowledgeLookup{
		now: now,
		document: func(_ context.Context, id string) (KnowledgeDocument, error) {
			d, exists := m.knowledgeDocs[id]
			if !exists {
				return KnowledgeDocument{}, ErrNotFound
			}
			return d, nil
		},
		connector: func(_ context.Context, id string) (ConnectorGrant, error) {
			g, exists := m.connectors[id]
			if !exists {
				return ConnectorGrant{}, ErrNotFound
			}
			return g, nil
		},
		credential: func(_ context.Context, id string) (bool, error) {
			_, exists := m.credentials[id]
			return exists, nil
		},
		file: func(_ context.Context, h core.FileHandle) (FileRecord, error) {
			versions := m.files[h.ID]
			if h.WorkspaceID != m.workspace || h.Version < 1 || h.Version != len(versions) || m.revokedFiles[h.ID] {
				return FileRecord{}, ErrNotFound
			}
			f := versions[h.Version-1]
			if f.Data == nil || !now.Before(f.ExpiresAt) {
				return FileRecord{}, ErrNotFound
			}
			return f, nil
		},
	}
}

func postgresKnowledgeLookup(tx pgx.Tx, workspace string) knowledgeLookup {
	now := time.Now().UTC()
	return knowledgeLookup{
		now: now,
		document: func(ctx context.Context, id string) (KnowledgeDocument, error) {
			return scanKnowledgeDoc(tx.QueryRow(ctx, "SELECT "+knowledgeColumns+" FROM knowledge_documents WHERE id=$1", id), workspace)
		},
		connector: func(ctx context.Context, id string) (ConnectorGrant, error) {
			return scanConnectorGrant(tx.QueryRow(ctx, "SELECT "+connectorColumns+" FROM connector_grants WHERE id=$1", id))
		},
		credential: func(ctx context.Context, id string) (bool, error) {
			var exists bool
			err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM credentials WHERE id=$1)", id).Scan(&exists)
			return exists, err
		},
		file: func(ctx context.Context, h core.FileHandle) (FileRecord, error) {
			if h.WorkspaceID != workspace || h.Version < 1 {
				return FileRecord{}, ErrNotFound
			}
			var metadata []byte
			err := tx.QueryRow(ctx, `SELECT v.metadata FROM files f JOIN file_versions v ON v.id=f.id AND v.version=f.version
				WHERE f.id=$1 AND f.version=$2 AND NOT f.revoked AND f.expires_at>$3 AND v.expires_at>$3 AND v.data IS NOT NULL`,
				h.ID, h.Version, now).Scan(&metadata)
			if errors.Is(err, pgx.ErrNoRows) {
				return FileRecord{}, ErrNotFound
			}
			if err != nil {
				return FileRecord{}, err
			}
			return decodeFileMetadata(metadata)
		},
	}
}
