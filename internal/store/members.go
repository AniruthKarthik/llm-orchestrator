package store

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

type Member struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Role          string `json:"role"`
	SubjectDigest string `json:"-"`
	KeyDigest     string `json:"-"`
}

type MemberStore interface {
	CreateMember(context.Context, Member) error
	MemberByID(context.Context, string) (Member, error)
	MemberBySubject(context.Context, string) (Member, error)
	MemberByDigest(context.Context, string) (Member, error)
	ListMembers(context.Context) ([]Member, error)
	SetMemberRole(context.Context, string, string) error
	DeleteMember(context.Context, string) error
}

func (m *MemoryStore) CreateMember(ctx context.Context, member Member) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, v := range m.members {
		if v.ID == member.ID || v.KeyDigest == member.KeyDigest || (member.SubjectDigest != "" && member.SubjectDigest == v.SubjectDigest) {
			return ErrConflict
		}
	}
	m.members[member.ID] = member
	return nil
}

func (m *MemoryStore) MemberByDigest(ctx context.Context, digest string) (Member, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return Member{}, err
	}
	for _, v := range m.members {
		if v.KeyDigest == digest {
			return v, nil
		}
	}
	return Member{}, ErrNotFound
}

func (m *MemoryStore) ListMembers(ctx context.Context) ([]Member, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := make([]Member, 0, len(m.members))
	for _, member := range m.members {
		result = append(result, member)
	}
	slices.SortFunc(result, func(a, b Member) int { return strings.Compare(a.ID, b.ID) })
	return result, nil
}

func (m *MemoryStore) SetMemberRole(ctx context.Context, id, role string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	member, ok := m.members[id]
	if !ok {
		return ErrNotFound
	}
	member.Role = role
	m.members[id] = member
	return nil
}

func (m *MemoryStore) DeleteMember(ctx context.Context, id string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := m.members[id]; !ok {
		return ErrNotFound
	}
	delete(m.members, id)
	return nil
}

func (s *PostgresStore) CreateMember(ctx context.Context, m Member) error {
	_, err := s.pool.Exec(ctx, "INSERT INTO workspace_members (id,kind,role,key_digest,subject_digest) VALUES ($1,$2,$3,$4,NULLIF($5,''))", m.ID, m.Kind, m.Role, m.KeyDigest, m.SubjectDigest)
	return classifyPostgresError(err)
}

func (s *PostgresStore) MemberByDigest(ctx context.Context, digest string) (Member, error) {
	m := Member{KeyDigest: digest}
	err := s.pool.QueryRow(ctx, "SELECT id,kind,role,key_digest FROM workspace_members WHERE key_digest=$1", digest).Scan(&m.ID, &m.Kind, &m.Role, &m.KeyDigest)
	return m, classifyPostgresError(err)
}

func (s *PostgresStore) ListMembers(ctx context.Context) ([]Member, error) {
	rows, err := s.pool.Query(ctx, "SELECT id,kind,role FROM workspace_members ORDER BY id")
	if err != nil {
		return nil, classifyPostgresError(err)
	}
	defer rows.Close()
	members := []Member{}
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.ID, &m.Kind, &m.Role); err != nil {
			return nil, classifyPostgresError(err)
		}
		members = append(members, m)
	}
	return members, classifyPostgresError(rows.Err())
}

func (s *PostgresStore) SetMemberRole(ctx context.Context, id, role string) error {
	result, err := s.pool.Exec(ctx, "UPDATE workspace_members SET role=$2 WHERE id=$1", id, role)
	if err == nil && result.RowsAffected() == 0 {
		return ErrNotFound
	}
	return classifyPostgresError(err)
}

func (s *PostgresStore) DeleteMember(ctx context.Context, id string) error {
	result, err := s.pool.Exec(ctx, "DELETE FROM workspace_members WHERE id=$1", id)
	if err == nil && result.RowsAffected() == 0 {
		return ErrNotFound
	}
	return classifyPostgresError(err)
}

func (m *MemoryStore) MemberBySubject(ctx context.Context, digest string) (Member, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return Member{}, err
	}
	for _, v := range m.members {
		if v.Kind == "sso" && digest != "" && v.SubjectDigest == digest {
			return v, nil
		}
	}
	return Member{}, ErrNotFound
}

func (s *PostgresStore) MemberBySubject(ctx context.Context, digest string) (Member, error) {
	var m Member
	err := s.pool.QueryRow(ctx, "SELECT id,kind,role,key_digest FROM workspace_members WHERE kind='sso' AND subject_digest=$1", digest).Scan(&m.ID, &m.Kind, &m.Role, &m.KeyDigest)
	return m, classifyPostgresError(err)
}

func (m *MemoryStore) MemberByID(ctx context.Context, id string) (Member, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return Member{}, err
	}
	member, ok := m.members[id]
	if !ok {
		return Member{}, ErrNotFound
	}
	return member, nil
}

func (s *PostgresStore) MemberByID(ctx context.Context, id string) (Member, error) {
	var member Member
	err := s.pool.QueryRow(ctx, "SELECT id,kind,role FROM workspace_members WHERE id=$1", id).Scan(&member.ID, &member.Kind, &member.Role)
	return member, classifyPostgresError(err)
}

// ErrAdmissionActor indicates that a background source lacks execution authority.
var ErrAdmissionActor = errors.New("execution source must be enrolled by an authorized operator")

type AdmissionIdentity struct {
	MemberID  string
	KeyDigest string
}

func (a AdmissionIdentity) IsOwner() bool {
	return a.MemberID == "owner" && a.KeyDigest == "owner"
}

func (m *MemoryStore) requireAdmissionActor(actor AdmissionIdentity) error {
	member := m.members[actor.MemberID]
	if actor.IsOwner() || (actor.KeyDigest != "" && member.KeyDigest == actor.KeyDigest && member.Role == "operator") {
		return nil
	}
	return ErrAdmissionActor
}

func requirePostgresAdmissionActor(ctx context.Context, tx pgx.Tx, actor AdmissionIdentity) error {
	if actor.IsOwner() {
		return nil
	}
	if actor.MemberID == "" || actor.KeyDigest == "" {
		return ErrAdmissionActor
	}
	var id string
	err := tx.QueryRow(ctx, "SELECT id FROM workspace_members WHERE id=$1 AND key_digest=$2 AND role='operator' FOR SHARE", actor.MemberID, actor.KeyDigest).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAdmissionActor
	}
	return err
}
