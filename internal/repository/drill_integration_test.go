package repository

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MD2SA/backup-manager/internal/database"
	"github.com/MD2SA/backup-manager/internal/pkg/pgutil"
	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/jackc/pgx/v5"
)

func TestRestoreDrillRepositoryIntegration_Postgres(t *testing.T) {
	adminDSN := os.Getenv("BACKUP_MANAGER_TEST_DSN")
	if adminDSN == "" {
		t.Skip("BACKUP_MANAGER_TEST_DSN is not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	defer func() { _ = admin.Close(context.Background()) }()

	name := "bm_drill_repo_" + randomSuffix(t)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatalf("create database: %v", err)
	}
	defer dropDatabase(t, adminDSN, name)

	cfg := databaseConfig(t, replaceDatabase(t, adminDSN, name))
	if err := database.Migrate(ctx, cfg, filepath.Join("..", "..", "sql", "migrations"), 30*time.Second); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	pool, err := database.New(ctx, cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer pool.Close()
	repo := NewPostgres(pool, nil)

	profileID := pgutil.NewUUID()
	if _, err := pool.Exec(ctx,
		`INSERT INTO profiles (id, name, schedule, drill_schedule, compression_type, compression_level)
		 VALUES ($1,$2,'0 0 * * *','0 3 * * 0','gzip',6)`,
		profileID, "drill-repo",
	); err != nil {
		t.Fatalf("insert profile: %v", err)
	}

	profile, err := repo.GetProfile(ctx, profileID)
	if err != nil {
		t.Fatalf("get profile: %v", err)
	}
	if !profile.DrillSchedule.Valid || profile.DrillSchedule.String != "0 3 * * 0" {
		t.Fatalf("drill schedule = %v, want 0 3 * * 0", profile.DrillSchedule)
	}

	executionID := pgutil.NewUUID()
	if _, err := pool.Exec(ctx,
		`INSERT INTO executions (id, profile_id, status, start_time, end_time) VALUES ($1,$2,'success',now(),now())`,
		executionID, profileID,
	); err != nil {
		t.Fatalf("insert execution: %v", err)
	}

	drill, err := repo.CreateRestoreDrill(ctx, db.CreateRestoreDrillParams{
		ProfileID:   profileID,
		ExecutionID: executionID,
		Status:      "pending",
		RequestID:   "req-1",
	})
	if err != nil {
		t.Fatalf("create drill: %v", err)
	}

	active, err := repo.GetActiveRestoreDrillByProfile(ctx, profileID)
	if err != nil {
		t.Fatalf("get active drill: %v", err)
	}
	if active.ID != drill.ID {
		t.Fatalf("active drill = %v, want %v", active.ID, drill.ID)
	}

	checks := []byte(`[{"name":"tables_present","status":"passed"}]`)
	counts := []byte(`{"public.users":10}`)
	finished := pgutil.ToTimestamptz(time.Now())
	drill, err = repo.UpdateRestoreDrill(ctx, db.UpdateRestoreDrillParams{
		ID:           drill.ID,
		Status:       "passed",
		DatabaseName: "bm_drill_test",
		StartedAt:    pgutil.ToTimestamptz(time.Now().Add(-time.Second)),
		FinishedAt:   finished,
		Duration:     pgutil.ToInterval(time.Second),
		TableCount:   1,
		RowCount:     10,
		Checks:       checks,
		TableCounts:  counts,
		Logs:         []byte(`[]`),
	})
	if err != nil {
		t.Fatalf("update drill: %v", err)
	}
	if drill.Status != "passed" || drill.RowCount != 10 {
		t.Fatalf("unexpected updated drill: %+v", drill)
	}

	previous, err := repo.GetLatestPassingRestoreDrill(ctx, profileID)
	if err != nil {
		t.Fatalf("get previous drill: %v", err)
	}
	if previous.ID != drill.ID {
		t.Fatalf("previous drill = %v, want %v", previous.ID, drill.ID)
	}

	page, err := repo.ListRestoreDrillsByProfilePage(ctx, db.ListRestoreDrillsByProfilePageParams{
		ProfileID: profileID,
		PageLimit: 10,
	})
	if err != nil {
		t.Fatalf("list drills: %v", err)
	}
	if len(page) != 1 {
		t.Fatalf("listed %d drills, want 1", len(page))
	}

	// The retention guard must refuse to delete an execution with an active
	// drill, then allow it once the drill finishes.
	pending, err := repo.CreateRestoreDrill(ctx, db.CreateRestoreDrillParams{
		ProfileID:   profileID,
		ExecutionID: executionID,
		Status:      "running",
	})
	if err != nil {
		t.Fatalf("create pending drill: %v", err)
	}
	deleted, err := repo.DeleteExecutionIfNoStorage(ctx, executionID)
	if err != nil {
		t.Fatalf("delete guarded execution: %v", err)
	}
	if deleted != 0 {
		t.Fatalf("retention deleted an execution with an active drill")
	}

	if _, err := repo.UpdateRestoreDrill(ctx, db.UpdateRestoreDrillParams{
		ID:           pending.ID,
		Status:       "failed",
		StartedAt:    pgutil.ToTimestamptz(time.Now()),
		FinishedAt:   finished,
		Duration:     pgutil.ToInterval(time.Second),
		Checks:       []byte(`[]`),
		TableCounts:  []byte(`{}`),
		Logs:         []byte(`[]`),
		ErrorMessage: pgutil.ToText("boom"),
	}); err != nil {
		t.Fatalf("finish pending drill: %v", err)
	}

	deleted, err = repo.DeleteExecutionIfNoStorage(ctx, executionID)
	if err != nil {
		t.Fatalf("delete finished drill execution: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("deleted %d executions, want 1", deleted)
	}

	// Drill history must survive the execution being pruned so the row-count
	// baseline remains available.
	var remainingDrills, nullExecutions int
	if err := pool.QueryRow(ctx,
		`SELECT count(*), count(*) FILTER (WHERE execution_id IS NULL) FROM restore_drills WHERE profile_id = $1`,
		profileID,
	).Scan(&remainingDrills, &nullExecutions); err != nil {
		t.Fatalf("inspect surviving drills: %v", err)
	}
	if remainingDrills != 2 || nullExecutions != 2 {
		t.Fatalf("drill history not preserved: total=%d null_execution=%d", remainingDrills, nullExecutions)
	}

	reconciled, err := repo.ReconcileInterruptedRestoreDrills(ctx)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if reconciled != 0 {
		t.Fatalf("reconciled %d drills, want 0", reconciled)
	}
}
