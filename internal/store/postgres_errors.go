package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func classifyPostgresError(err error) error {
	switch {
	case err == nil, errors.Is(err, ErrInvalid), errors.Is(err, ErrConflict),
		errors.Is(err, ErrNotFound), errors.Is(err, ErrKnowledgeAccess), errors.Is(err, ErrAdmissionActor), errors.Is(err, ErrVoiceDeliveryDuplicate), errors.Is(err, ErrManagedTool), errors.Is(err, ErrUnavailable), errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	var serverErr *pgconn.PgError
	if errors.As(err, &serverErr) {
		switch {
		case serverErr.Code == "23505", serverErr.Code == "23P01":
			return fmt.Errorf("%w: %w", ErrConflict, err)
		case serverErr.Code == "23503":
			return fmt.Errorf("%w: referenced record: %w", ErrNotFound, err)
		case strings.HasPrefix(serverErr.Code, "22"), strings.HasPrefix(serverErr.Code, "23"):
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	return fmt.Errorf("%w: %w", ErrUnavailable, err)
}
