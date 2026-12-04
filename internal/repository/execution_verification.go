package repository

import (
	"context"

	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/jackc/pgx/v5/pgtype"
)

type ExecutionVerificationRepository interface {
	UpsertExecutionVerification(ctx context.Context, arg db.UpsertExecutionVerificationParams) (db.ExecutionVerification, error)
	GetExecutionVerification(ctx context.Context, arg db.GetExecutionVerificationParams) (db.ExecutionVerification, error)
	ListExecutionVerifications(ctx context.Context, executionID pgtype.UUID) ([]db.ExecutionVerification, error)
	ListVerificationCandidates(ctx context.Context, arg db.ListVerificationCandidatesParams) ([]db.Execution, error)
}

func (r *Postgres) UpsertExecutionVerification(ctx context.Context, arg db.UpsertExecutionVerificationParams) (db.ExecutionVerification, error) {
	return r.queries.UpsertExecutionVerification(ctx, arg)
}

func (r *Postgres) GetExecutionVerification(ctx context.Context, arg db.GetExecutionVerificationParams) (db.ExecutionVerification, error) {
	return r.queries.GetExecutionVerification(ctx, arg)
}

func (r *Postgres) ListExecutionVerifications(ctx context.Context, executionID pgtype.UUID) ([]db.ExecutionVerification, error) {
	return r.queries.ListExecutionVerifications(ctx, executionID)
}

func (r *Postgres) ListVerificationCandidates(ctx context.Context, arg db.ListVerificationCandidatesParams) ([]db.Execution, error) {
	return r.queries.ListVerificationCandidates(ctx, arg)
}
