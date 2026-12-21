package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Every executor write holds a shared row lock until commit. Ownership transfer
// increments this row under an exclusive lock, fencing all older runtimes.
func (s *PostgresStore) writeTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return s.writeTxWithOptions(ctx, pgx.TxOptions{}, fn)
}

func (s *PostgresStore) writeTxWithOptions(ctx context.Context, options pgx.TxOptions, fn func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.pool, options, func(tx pgx.Tx) error {
		if epoch := s.ownerEpoch.Load(); epoch != 0 {
			var current int64
			if err := tx.QueryRow(ctx, "SELECT owner_epoch FROM workspace_binding FOR SHARE").Scan(&current); err != nil {
				return err
			}
			if current != epoch {
				return ErrConflict
			}
		}
		return fn(tx)
	})
}
