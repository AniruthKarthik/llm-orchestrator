package store

import (
	"bytes"
	"context"
)

type CredentialRecord struct {
	ID         string
	Ciphertext []byte `json:"-"`
}

type CredentialStore interface {
	Credential(context.Context, string) (CredentialRecord, error)
	PutCredential(context.Context, CredentialRecord) error
	DeleteCredential(context.Context, string) error
}

func (s *PostgresStore) Credential(ctx context.Context, id string) (CredentialRecord, error) {
	row := CredentialRecord{ID: id}
	err := s.pool.QueryRow(ctx, "SELECT ciphertext FROM credentials WHERE id=$1", id).Scan(&row.Ciphertext)
	return row, classifyPostgresError(err)
}
func (s *PostgresStore) PutCredential(ctx context.Context, row CredentialRecord) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO credentials (id,ciphertext) VALUES ($1,$2)
 ON CONFLICT (id) DO UPDATE SET ciphertext=EXCLUDED.ciphertext`, row.ID, row.Ciphertext)
	return classifyPostgresError(err)
}
func (s *PostgresStore) DeleteCredential(ctx context.Context, id string) error {
	result, err := s.pool.Exec(ctx, "DELETE FROM credentials WHERE id=$1", id)
	if err == nil && result.RowsAffected() == 0 {
		return ErrNotFound
	}
	return classifyPostgresError(err)
}

func (m *MemoryStore) Credential(ctx context.Context, id string) (CredentialRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return CredentialRecord{}, err
	}
	data, ok := m.credentials[id]
	if !ok {
		return CredentialRecord{}, ErrNotFound
	}
	return CredentialRecord{ID: id, Ciphertext: bytes.Clone(data)}, nil
}
func (m *MemoryStore) PutCredential(ctx context.Context, row CredentialRecord) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	m.credentials[row.ID] = bytes.Clone(row.Ciphertext)
	return nil
}
func (m *MemoryStore) DeleteCredential(ctx context.Context, id string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := m.credentials[id]; !ok {
		return ErrNotFound
	}
	delete(m.credentials, id)
	return nil
}
