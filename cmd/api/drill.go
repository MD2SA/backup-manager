package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/MD2SA/backup-manager/internal/backup"
	"github.com/MD2SA/backup-manager/internal/config"
	"github.com/MD2SA/backup-manager/internal/database"
	"github.com/MD2SA/backup-manager/internal/drill"
	"github.com/MD2SA/backup-manager/internal/pkg/crypto"
	"github.com/MD2SA/backup-manager/internal/pkg/pgutil"
	"github.com/MD2SA/backup-manager/internal/repository"
	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/MD2SA/backup-manager/internal/service"
)

func runDrill(args []string) {
	fs := flag.NewFlagSet("drill", flag.ExitOnError)
	configPath := fs.String("config", "", "path to config.yaml")
	profileID := fs.String("profile", "", "profile UUID")
	executionID := fs.String("execution", "", "execution UUID (default: latest successful backup)")
	resetBaseline := fs.Bool("reset-baseline", false, "record the current row counts as the new baseline instead of comparing")
	timeout := fs.Duration("timeout", 0, "overall drill timeout (default: operations.restore_timeout)")
	_ = fs.Parse(args)

	if *profileID == "" {
		fatal("Provide --profile")
	}

	cfg, err := config.LoadLenient(*configPath)
	if err != nil {
		fatal("Configuration error:\n%v", err)
	}
	if !cfg.IsTargetDBConfigured() {
		fatal("Target database is not configured; a restore drill needs it to create the ephemeral database")
	}

	limit := *timeout
	if limit <= 0 {
		limit = cfg.RestoreTimeout
	}
	if limit <= 0 {
		limit = 2 * time.Hour
	}

	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()

	pool, err := database.New(ctx, cfg.MetadataDB)
	if err != nil {
		fatal("Metadata database connection failed: %v", err)
	}
	defer pool.Close()

	var encKey []byte
	if cfg.ConfigEncryptionKey != "" {
		encKey = crypto.DeriveConfigKey(cfg.ConfigEncryptionKey)
	}
	repo := repository.NewPostgres(pool, encKey)
	providers := service.NewProviderService(repo, cfg)

	profileUUID, err := pgutil.ParseUUID(*profileID)
	if err != nil || !profileUUID.Valid {
		fatal("Invalid profile ID: %v", err)
	}
	profile, err := repo.GetProfile(ctx, profileUUID)
	if err != nil {
		fatal("Profile not found: %v", err)
	}

	execution, err := resolveDrillExecution(ctx, repo, profile, *executionID)
	if err != nil {
		fatal("%v", err)
	}

	candidates, err := drillCandidates(ctx, repo, profile, execution)
	if err != nil {
		fatal("Resolve artifact: %v", err)
	}
	if len(candidates) == 0 {
		fatal("Execution %s has no stored artifact", pgutil.UUIDToString(execution.ID))
	}

	previous := map[string]int64(nil)
	if !*resetBaseline {
		if prior, err := repo.GetLatestPassingRestoreDrill(ctx, profile.ID); err == nil && len(prior.TableCounts) > 0 {
			_ = json.Unmarshal(prior.TableCounts, &previous)
		}
	}

	fmt.Printf("Drill profile=%s execution=%s\n", profile.Name, pgutil.UUIDToString(execution.ID))
	engine := service.NewDrillEngine(cfg)
	result, err := engine.Run(ctx, providers, drill.Job{
		Profile:    profile,
		Execution:  execution,
		Candidates: candidates,
		Previous:   previous,
	}, func(format string, args ...any) {
		fmt.Printf("  %s\n", fmt.Sprintf(format, args...))
	})
	if err != nil {
		fatal("Restore drill failed: %v", err)
	}

	fmt.Printf("Tables: %d, rows: %d, database: %s\n", result.TableCount, result.RowCount, result.DatabaseName)
	failed := false
	for _, check := range result.Checks {
		fmt.Printf("  [%s] %s: %s\n", check.Status, check.Name, check.Detail)
		if check.Status != drill.CheckPassed {
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
	fmt.Println("Restore drill passed")
}

func resolveDrillExecution(ctx context.Context, repo repository.Repository, profile repository.ProfileFull, raw string) (db.Execution, error) {
	if raw != "" {
		id, err := pgutil.ParseUUID(raw)
		if err != nil || !id.Valid {
			return db.Execution{}, fmt.Errorf("invalid execution ID: %v", err)
		}
		execution, err := repo.GetExecution(ctx, id)
		if err != nil {
			return db.Execution{}, fmt.Errorf("execution not found: %w", err)
		}
		if execution.ProfileID != profile.ID {
			return db.Execution{}, fmt.Errorf("execution does not belong to profile %s", pgutil.UUIDToString(profile.ID))
		}
		if execution.Status != string(backup.StatusSuccess) {
			return db.Execution{}, fmt.Errorf("execution %s is not a successful backup", pgutil.UUIDToString(execution.ID))
		}
		return execution, nil
	}

	executions, err := repo.ListExecutionsByProfile(ctx, profile.ID)
	if err != nil {
		return db.Execution{}, fmt.Errorf("list executions: %w", err)
	}
	for _, execution := range executions {
		if execution.Status == string(backup.StatusSuccess) {
			return execution, nil
		}
	}
	return db.Execution{}, fmt.Errorf("profile has no successful backup")
}

func drillCandidates(ctx context.Context, repo repository.Repository, profile repository.ProfileFull, execution db.Execution) ([]drill.Candidate, error) {
	records, err := repo.ListExecutionStorage(ctx, execution.ID)
	if err != nil {
		return nil, err
	}
	candidates := make([]drill.Candidate, 0, len(records))
	for _, record := range records {
		candidates = append(candidates, drill.Candidate{
			ProviderID:  record.ProviderID,
			StoragePath: record.StoragePath,
		})
	}
	if len(candidates) == 0 && execution.StoragePath.Valid {
		for _, providerID := range profile.StorageProviderIDs {
			candidates = append(candidates, drill.Candidate{
				ProviderID:  providerID,
				StoragePath: execution.StoragePath.String,
			})
		}
	}
	return candidates, nil
}
