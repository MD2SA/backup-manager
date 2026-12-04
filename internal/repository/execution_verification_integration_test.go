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
	"github.com/jackc/pgx/v5/pgtype"
)

func TestExecutionVerificationQueriesIntegration_Postgres(t *testing.T) {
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

	name := "bm_verif_" + randomSuffix(t)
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

	enabledProfile := pgutil.NewUUID()
	disabledProfile := pgutil.NewUUID()
	for _, profile := range []struct {
		id      pgtype.UUID
		name    string
		enabled bool
	}{
		{enabledProfile, "enabled", true},
		{disabledProfile, "disabled", false},
	} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO profiles (id, name, enabled, schedule, compression_type, compression_level)
			 VALUES ($1,$2,$3,'0 0 * * *','gzip',6)`,
			profile.id, profile.name, profile.enabled,
		); err != nil {
			t.Fatalf("insert profile %s: %v", profile.name, err)
		}
	}

	newExecution := func(profileID pgtype.UUID, status string, createdAt time.Time) pgtype.UUID {
		t.Helper()
		id := pgutil.NewUUID()
		if _, err := pool.Exec(ctx,
			`INSERT INTO executions (id, profile_id, status, checksum, storage_path, created_at)
			 VALUES ($1,$2,$3,$4,$5,$6)`,
			id, profileID, status, "abc123", "profiles/"+pgutil.UUIDToString(id)+".sql.gz", createdAt,
		); err != nil {
			t.Fatalf("insert execution: %v", err)
		}
		return id
	}

	now := time.Now().UTC().Truncate(time.Second)
	newest := newExecution(enabledProfile, "success", now)
	older := newExecution(enabledProfile, "success", now.Add(-time.Hour))
	newExecution(enabledProfile, "failed", now.Add(-30*time.Minute))
	newExecution(disabledProfile, "success", now)

	candidates, err := repo.ListVerificationCandidates(ctx, db.ListVerificationCandidatesParams{
		SampleSize:   2,
		RecheckAfter: pgtype.Interval{Microseconds: int64(time.Hour / time.Microsecond), Valid: true},
	})
	if err != nil {
		t.Fatalf("list candidates: %v", err)
	}
	if len(candidates) != 2 {
		t.Fatalf("candidates = %d, want 2", len(candidates))
	}
	if got := pgutil.UUIDToString(candidates[0].ID); got != pgutil.UUIDToString(newest) {
		t.Fatalf("first candidate = %s, want %s", got, pgutil.UUIDToString(newest))
	}
	if got := pgutil.UUIDToString(candidates[1].ID); got != pgutil.UUIDToString(older) {
		t.Fatalf("second candidate = %s, want %s", got, pgutil.UUIDToString(older))
	}

	providerID := pgutil.NewUUID()
	if _, err := pool.Exec(ctx,
		`INSERT INTO storage_providers (id, name, type, config) VALUES ($1,'local','local','{}')`,
		providerID,
	); err != nil {
		t.Fatalf("insert provider: %v", err)
	}
	if err := repo.AddExecutionStorage(ctx, db.AddExecutionStorageParams{
		ExecutionID: candidates[0].ID,
		ProviderID:  providerID,
		StoragePath: "profiles/backup.sql.gz",
		Size:        42,
	}); err != nil {
		t.Fatalf("add execution storage: %v", err)
	}

	upserted, err := repo.UpsertExecutionVerification(ctx, db.UpsertExecutionVerificationParams{
		ExecutionID:      candidates[0].ID,
		ProviderID:       providerID,
		Status:           "ok",
		ChecksumVerified: true,
		DurationMs:       120,
	})
	if err != nil {
		t.Fatalf("upsert verification: %v", err)
	}
	if !upserted.ChecksumVerified || upserted.Status != "ok" || !upserted.CheckedAt.Valid {
		t.Fatalf("unexpected verification: %+v", upserted)
	}

	// The newest copy now has a recent successful check, so it is no longer due;
	// the older execution (legacy, without execution_storage) remains a candidate.
	due, err := repo.ListVerificationCandidates(ctx, db.ListVerificationCandidatesParams{
		SampleSize:   2,
		RecheckAfter: pgtype.Interval{Microseconds: int64(time.Hour / time.Microsecond), Valid: true},
	})
	if err != nil {
		t.Fatalf("list due candidates: %v", err)
	}
	if len(due) != 1 || pgutil.UUIDToString(due[0].ID) != pgutil.UUIDToString(older) {
		t.Fatalf("due candidates = %+v, want only the older execution", due)
	}

	updated, err := repo.UpsertExecutionVerification(ctx, db.UpsertExecutionVerificationParams{
		ExecutionID:  candidates[0].ID,
		ProviderID:   providerID,
		Status:       "failed",
		DurationMs:   90,
		ErrorMessage: pgutil.ToText("checksum mismatch"),
	})
	if err != nil {
		t.Fatalf("update verification: %v", err)
	}
	if updated.Status != "failed" || updated.ErrorMessage.String != "checksum mismatch" {
		t.Fatalf("unexpected updated verification: %+v", updated)
	}

	listed, err := repo.ListExecutionVerifications(ctx, candidates[0].ID)
	if err != nil {
		t.Fatalf("list verifications: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("listed = %d, want 1", len(listed))
	}

	// A zero recheck window makes every copy due again.
	all, err := repo.ListVerificationCandidates(ctx, db.ListVerificationCandidatesParams{
		SampleSize:   2,
		RecheckAfter: pgtype.Interval{Valid: true},
	})
	if err != nil {
		t.Fatalf("list all candidates: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("all candidates = %d, want 2", len(all))
	}
}
