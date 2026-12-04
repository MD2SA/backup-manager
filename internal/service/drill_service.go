package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/MD2SA/backup-manager/internal/backup"
	"github.com/MD2SA/backup-manager/internal/config"
	"github.com/MD2SA/backup-manager/internal/drill"
	"github.com/MD2SA/backup-manager/internal/metrics"
	"github.com/MD2SA/backup-manager/internal/notification"
	"github.com/MD2SA/backup-manager/internal/pkg/pgutil"
	"github.com/MD2SA/backup-manager/internal/repository"
	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

var (
	ErrDrillConflict            = errors.New("a restore drill is already active for this profile")
	ErrDrillNoBackup            = errors.New("profile has no successful backup to drill")
	ErrDrillNoArtifact          = errors.New("backup has no stored artifact to drill")
	ErrDrillTargetNotConfigured = errors.New("target database is not configured")
	ErrDrillQueueFull           = backup.ErrQueueFull
)

// drillRunner runs one drill. drill.Engine implements it; tests can inject a
// fake.
type drillRunner interface {
	Run(ctx context.Context, providers drill.ProviderResolver, job drill.Job, logf func(string, ...any)) (drill.Result, error)
}

// NewDrillEngine wires the real artifact and PostgreSQL operations into the
// drill engine.
func NewDrillEngine(cfg config.Config) *drill.Engine {
	return drill.NewWithDeps(cfg, drill.Deps{
		Prepare: func(ctx context.Context, providers drill.ProviderResolver, cfg config.Config, execution db.Execution, candidate drill.Candidate, passphrase, identity string, logf func(string, ...any)) (*backup.Artifact, error) {
			provider, err := providers.ResolveStorageProvider(ctx, candidate.ProviderID)
			if err != nil {
				return nil, err
			}
			return backup.PrepareArtifact(
				ctx,
				provider,
				candidate.StoragePath,
				cfg.TempDir,
				execution.Checksum.String,
				execution.IsEncrypted,
				passphrase,
				identity,
				logf,
			)
		},
		Apply:          backup.ApplyArtifact,
		CreateDatabase: drill.CreateDatabase,
		DropDatabase:   drill.DropDatabase,
		Inspect:        drill.InspectTables,
	})
}

// DrillOptions controls a drill request.
type DrillOptions struct {
	ExecutionID   pgtype.UUID
	RequestID     string
	UserID        pgtype.UUID
	KeyID         pgtype.UUID
	ResetBaseline bool
}

// drillRepository is the subset of the metadata repository used by drills.
// Keeping it narrow makes the workflow testable with a fake.
type drillRepository interface {
	GetProfile(ctx context.Context, id pgtype.UUID) (repository.ProfileFull, error)
	GetExecution(ctx context.Context, id pgtype.UUID) (db.Execution, error)
	ListExecutionsByProfile(ctx context.Context, profileID pgtype.UUID) ([]db.Execution, error)
	ListExecutionStorage(ctx context.Context, executionID pgtype.UUID) ([]db.ExecutionStorage, error)
	GetActiveRestoreDrillByProfile(ctx context.Context, profileID pgtype.UUID) (db.RestoreDrill, error)
	GetLatestPassingRestoreDrill(ctx context.Context, profileID pgtype.UUID) (db.RestoreDrill, error)
	CreateRestoreDrill(ctx context.Context, arg db.CreateRestoreDrillParams) (db.RestoreDrill, error)
	UpdateRestoreDrill(ctx context.Context, arg db.UpdateRestoreDrillParams) (db.RestoreDrill, error)
	GetRestoreDrill(ctx context.Context, id pgtype.UUID) (db.RestoreDrill, error)
}

// DrillService creates, runs and reports scheduled restore drills.
type DrillService struct {
	repo            drillRepository
	providerService *ProviderService
	config          config.Config
	logger          *slog.Logger
	gate            *backup.Gate
	notifier        *Notifier
	metrics         *metrics.Metrics
	runner          drillRunner
	queue           func(pgtype.UUID) error
}

func NewDrillService(
	repo drillRepository,
	providerService *ProviderService,
	cfg config.Config,
	logger *slog.Logger,
	gate *backup.Gate,
	notifier *Notifier,
	metricsService *metrics.Metrics,
	runner drillRunner,
) *DrillService {
	return &DrillService{
		repo:            repo,
		providerService: providerService,
		config:          cfg,
		logger:          logger,
		gate:            gate,
		notifier:        notifier,
		metrics:         metricsService,
		runner:          runner,
	}
}

// SetQueue wires the asynchronous runner after construction.
func (s *DrillService) SetQueue(queue func(pgtype.UUID) error) {
	s.queue = queue
}

// Enqueue validates the request, creates a pending drill row and queues it.
func (s *DrillService) Enqueue(ctx context.Context, profileID pgtype.UUID, opts DrillOptions) (db.RestoreDrill, error) {
	if !s.config.IsTargetDBConfigured() {
		return db.RestoreDrill{}, ErrDrillTargetNotConfigured
	}

	profile, err := s.repo.GetProfile(ctx, profileID)
	if err != nil {
		return db.RestoreDrill{}, err
	}

	execution, err := s.resolveExecution(ctx, profile, opts.ExecutionID)
	if err != nil {
		return db.RestoreDrill{}, err
	}

	candidates, err := s.candidates(ctx, profile, execution)
	if err != nil {
		return db.RestoreDrill{}, err
	}
	if len(candidates) == 0 {
		return db.RestoreDrill{}, ErrDrillNoArtifact
	}

	if _, err := s.repo.GetActiveRestoreDrillByProfile(ctx, profileID); err == nil {
		return db.RestoreDrill{}, ErrDrillConflict
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return db.RestoreDrill{}, err
	}

	row, err := s.repo.CreateRestoreDrill(ctx, db.CreateRestoreDrillParams{
		ProfileID:         profileID,
		ExecutionID:       execution.ID,
		Status:            "pending",
		RequestID:         opts.RequestID,
		ResetBaseline:     opts.ResetBaseline,
		RequestedByUserID: opts.UserID,
		RequestedByKeyID:  opts.KeyID,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return db.RestoreDrill{}, ErrDrillConflict
		}
		return db.RestoreDrill{}, err
	}

	if s.queue == nil {
		_ = s.finishFailed(ctx, row, time.Now(), nil, "restore drill runner is not configured")
		return row, errors.New("restore drill runner is not configured")
	}
	if err := s.queue(row.ID); err != nil {
		_ = s.finishFailed(ctx, row, time.Now(), nil, err.Error())
		return row, err
	}

	return row, nil
}

func (s *DrillService) resolveExecution(ctx context.Context, profile repository.ProfileFull, executionID pgtype.UUID) (db.Execution, error) {
	if executionID.Valid {
		execution, err := s.repo.GetExecution(ctx, executionID)
		if err != nil {
			return db.Execution{}, err
		}
		if execution.ProfileID != profile.ID {
			return db.Execution{}, fmt.Errorf("execution does not belong to profile %s", pgutil.UUIDToString(profile.ID))
		}
		if execution.Status != string(backup.StatusSuccess) {
			return db.Execution{}, fmt.Errorf("execution %s is not a successful backup", pgutil.UUIDToString(execution.ID))
		}
		return execution, nil
	}

	executions, err := s.repo.ListExecutionsByProfile(ctx, profile.ID)
	if err != nil {
		return db.Execution{}, err
	}
	for _, execution := range executions {
		if execution.Status == string(backup.StatusSuccess) {
			return execution, nil
		}
	}
	return db.Execution{}, ErrDrillNoBackup
}

// Execute runs a queued drill. It is the callback used by the runner.
func (s *DrillService) Execute(ctx context.Context, drillID pgtype.UUID) error {
	row, err := s.repo.GetRestoreDrill(ctx, drillID)
	if err != nil {
		return err
	}
	if row.Status != "pending" && row.Status != "running" {
		return fmt.Errorf("restore drill %s is not pending", drillID)
	}

	profile, err := s.repo.GetProfile(ctx, row.ProfileID)
	if err != nil {
		return s.finishFailed(ctx, row, time.Now(), nil, err.Error())
	}
	if !row.ExecutionID.Valid {
		return s.finishFailed(ctx, row, time.Now(), nil, "the backup execution for this drill no longer exists")
	}
	execution, err := s.repo.GetExecution(ctx, row.ExecutionID)
	if err != nil {
		return s.finishFailed(ctx, row, time.Now(), nil, err.Error())
	}

	operationCtx, cancelOperation := operationContext(ctx, s.config.RestoreTimeout)
	defer cancelOperation()

	started := time.Now()
	logs := []string{}
	logf := func(format string, args ...any) {
		message := fmt.Sprintf(format, args...)
		logs = append(logs, time.Now().Format(time.RFC3339)+": "+message)
		s.logger.Info("Restore drill", "drill_id", row.ID, "profile_id", row.ProfileID, "message", message)
	}

	row, err = s.update(ctx, db.UpdateRestoreDrillParams{
		ID:        row.ID,
		Status:    "running",
		StartedAt: pgutil.ToTimestamptz(started),
		Logs:      marshalLogs(logs),
	})
	if err != nil {
		return err
	}

	if s.gate != nil {
		logf("waiting for the target database gate")
		if err := s.gate.Acquire(operationCtx); err != nil {
			return s.finishFailed(ctx, row, started, logs, operationError("restore drill", s.config.RestoreTimeout, operationCtx, err).Error())
		}
		defer s.gate.Release()
	}

	candidates, err := s.candidates(ctx, profile, execution)
	if err != nil {
		return s.finishFailed(ctx, row, started, logs, err.Error())
	}
	if len(candidates) == 0 {
		return s.finishFailed(ctx, row, started, logs, ErrDrillNoArtifact.Error())
	}

	previous := s.previousCounts(ctx, profile.ID)
	if row.ResetBaseline {
		previous = nil
		logf("baseline reset requested; this drill records a new baseline")
	}
	result, err := s.runner.Run(operationCtx, s.providerService, drill.Job{
		Profile:    profile,
		Execution:  execution,
		Candidates: candidates,
		Previous:   previous,
	}, logf)
	if err != nil {
		cause := operationError("restore drill", s.config.RestoreTimeout, operationCtx, err)
		return s.finishFailed(ctx, row, started, logs, cause.Error())
	}

	passed := drill.AllPassed(result.Checks)
	status := "passed"
	if !passed {
		status = "failed"
	}

	finished := time.Now()
	logf("drill finished with status %s (%d tables, %d rows)", status, result.TableCount, result.RowCount)
	errorMessage := pgtype.Text{}
	if !passed {
		errorMessage = pgutil.ToText(failedChecksSummary(result.Checks))
	}
	if _, err := s.update(ctx, db.UpdateRestoreDrillParams{
		ID:           row.ID,
		Status:       status,
		DatabaseName: result.DatabaseName,
		StartedAt:    pgutil.ToTimestamptz(started),
		FinishedAt:   pgutil.ToTimestamptz(finished),
		Duration:     pgutil.ToInterval(finished.Sub(started)),
		TableCount:   int32(result.TableCount),
		RowCount:     result.RowCount,
		Checks:       marshalJSON(result.Checks),
		TableCounts:  marshalJSON(result.Tables),
		Logs:         marshalLogs(logs),
		ErrorMessage: errorMessage,
	}); err != nil {
		return err
	}

	if s.metrics != nil {
		s.metrics.DrillsTotal.WithLabelValues(pgutil.UUIDToString(profile.ID), status).Inc()
		s.metrics.DrillDuration.Observe(finished.Sub(started).Seconds())
		if passed {
			s.metrics.DrillLastSuccess.WithLabelValues(pgutil.UUIDToString(profile.ID)).Set(float64(finished.Unix()))
		}
	}

	if passed {
		s.notifyAll(ctx, profile.NotificationProviderIDs, notification.EventDrillPassed,
			fmt.Sprintf("Restore drill passed for profile %q: %d tables and %d rows restored from execution %s",
				profile.Name, result.TableCount, result.RowCount, pgutil.UUIDToString(execution.ID)),
			map[string]interface{}{
				"profile":      profile.Name,
				"execution_id": pgutil.UUIDToString(execution.ID),
				"database":     result.DatabaseName,
				"table_count":  result.TableCount,
				"row_count":    result.RowCount,
				"duration":     finished.Sub(started).String(),
				"checks":       result.Checks,
			})
		return nil
	}

	s.notifyAll(ctx, profile.NotificationProviderIDs, notification.EventDrillFailed,
		fmt.Sprintf("Restore drill FAILED for profile %q using execution %s: %s",
			profile.Name, pgutil.UUIDToString(execution.ID), failedChecksSummary(result.Checks)),
		map[string]interface{}{
			"profile":      profile.Name,
			"execution_id": pgutil.UUIDToString(execution.ID),
			"database":     result.DatabaseName,
			"table_count":  result.TableCount,
			"row_count":    result.RowCount,
			"checks":       result.Checks,
		})
	return nil
}

// candidates mirrors the recovery artifact selection: every recorded storage
// copy, falling back to the profile's storage providers for legacy executions
// that predate execution_storage.
func (s *DrillService) candidates(ctx context.Context, profile repository.ProfileFull, execution db.Execution) ([]drill.Candidate, error) {
	records, err := s.repo.ListExecutionStorage(ctx, execution.ID)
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

func (s *DrillService) previousCounts(ctx context.Context, profileID pgtype.UUID) map[string]int64 {
	previous, err := s.repo.GetLatestPassingRestoreDrill(ctx, profileID)
	if err != nil {
		return nil
	}
	if len(previous.TableCounts) == 0 {
		return nil
	}
	var counts map[string]int64
	if err := json.Unmarshal(previous.TableCounts, &counts); err != nil {
		return nil
	}
	return counts
}

func (s *DrillService) finishFailed(ctx context.Context, row db.RestoreDrill, started time.Time, logs []string, cause string) error {
	finished := time.Now()
	logs = append(logs, time.Now().Format(time.RFC3339)+": restore drill failed: "+cause)

	if _, err := s.update(ctx, db.UpdateRestoreDrillParams{
		ID:           row.ID,
		Status:       "failed",
		StartedAt:    pgutil.ToTimestamptz(started),
		FinishedAt:   pgutil.ToTimestamptz(finished),
		Duration:     pgutil.ToInterval(finished.Sub(started)),
		ErrorMessage: pgutil.ToText(cause),
		Logs:         marshalLogs(logs),
	}); err != nil {
		s.logger.Error("Failed to persist restore drill failure", "drill_id", row.ID, "error", err)
	}

	if s.metrics != nil {
		s.metrics.DrillsTotal.WithLabelValues(pgutil.UUIDToString(row.ProfileID), "failed").Inc()
		s.metrics.DrillDuration.Observe(finished.Sub(started).Seconds())
	}

	// The notification needs the profile; tolerate a missing profile here.
	notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if profile, err := s.repo.GetProfile(notifyCtx, row.ProfileID); err == nil {
		s.notifyAll(notifyCtx, profile.NotificationProviderIDs, notification.EventDrillFailed,
			fmt.Sprintf("Restore drill FAILED for profile %q: %s", profile.Name, cause), nil)
	}

	return errors.New(cause)
}

// update uses a cancellation-independent context so the final state is persisted
// even when the operation times out or the process is shutting down.
func (s *DrillService) update(ctx context.Context, params db.UpdateRestoreDrillParams) (db.RestoreDrill, error) {
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.repo.UpdateRestoreDrill(dbCtx, params)
}

func (s *DrillService) notifyAll(ctx context.Context, providerIDs []pgtype.UUID, event notification.Event, message string, metadata map[string]interface{}) {
	if s.notifier != nil {
		s.notifier.All(ctx, providerIDs, event, message, metadata)
	}
}

func marshalJSON(value any) json.RawMessage {
	encoded, _ := json.Marshal(value)
	return encoded
}

func failedChecksSummary(checks []drill.Check) string {
	for _, check := range checks {
		if check.Status != drill.CheckPassed {
			return check.Name + ": " + check.Detail
		}
	}
	return "one or more checks failed"
}
