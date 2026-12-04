package repository

import (
	"context"

	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/jackc/pgx/v5/pgtype"
)

type DrillRepository interface {
	CreateRestoreDrill(ctx context.Context, arg db.CreateRestoreDrillParams) (db.RestoreDrill, error)
	UpdateRestoreDrill(ctx context.Context, arg db.UpdateRestoreDrillParams) (db.RestoreDrill, error)
	GetRestoreDrill(ctx context.Context, id pgtype.UUID) (db.RestoreDrill, error)
	GetActiveRestoreDrillByProfile(ctx context.Context, profileID pgtype.UUID) (db.RestoreDrill, error)
	GetLatestPassingRestoreDrill(ctx context.Context, profileID pgtype.UUID) (db.RestoreDrill, error)
	ListRestoreDrillsPage(ctx context.Context, arg db.ListRestoreDrillsPageParams) ([]db.RestoreDrill, error)
	ListRestoreDrillsByProfilePage(ctx context.Context, arg db.ListRestoreDrillsByProfilePageParams) ([]db.RestoreDrill, error)
	ReconcileInterruptedRestoreDrills(ctx context.Context) (int64, error)
}

func (r *Postgres) CreateRestoreDrill(ctx context.Context, arg db.CreateRestoreDrillParams) (db.RestoreDrill, error) {
	return r.queries.CreateRestoreDrill(ctx, arg)
}

func (r *Postgres) UpdateRestoreDrill(ctx context.Context, arg db.UpdateRestoreDrillParams) (db.RestoreDrill, error) {
	return r.queries.UpdateRestoreDrill(ctx, arg)
}

func (r *Postgres) GetRestoreDrill(ctx context.Context, id pgtype.UUID) (db.RestoreDrill, error) {
	return r.queries.GetRestoreDrill(ctx, id)
}

func (r *Postgres) GetActiveRestoreDrillByProfile(ctx context.Context, profileID pgtype.UUID) (db.RestoreDrill, error) {
	return r.queries.GetActiveRestoreDrillByProfile(ctx, profileID)
}

func (r *Postgres) GetLatestPassingRestoreDrill(ctx context.Context, profileID pgtype.UUID) (db.RestoreDrill, error) {
	return r.queries.GetLatestPassingRestoreDrill(ctx, profileID)
}

func (r *Postgres) ListRestoreDrillsPage(ctx context.Context, arg db.ListRestoreDrillsPageParams) ([]db.RestoreDrill, error) {
	return r.queries.ListRestoreDrillsPage(ctx, arg)
}

func (r *Postgres) ListRestoreDrillsByProfilePage(ctx context.Context, arg db.ListRestoreDrillsByProfilePageParams) ([]db.RestoreDrill, error) {
	return r.queries.ListRestoreDrillsByProfilePage(ctx, arg)
}

func (r *Postgres) ReconcileInterruptedRestoreDrills(ctx context.Context) (int64, error) {
	return r.queries.ReconcileInterruptedRestoreDrills(ctx)
}
