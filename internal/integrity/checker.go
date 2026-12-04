package integrity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/MD2SA/backup-manager/internal/backup"
	"github.com/MD2SA/backup-manager/internal/config"
	"github.com/MD2SA/backup-manager/internal/metrics"
	"github.com/MD2SA/backup-manager/internal/notification"
	"github.com/MD2SA/backup-manager/internal/pkg/pgutil"
	"github.com/MD2SA/backup-manager/internal/recovery"
	"github.com/MD2SA/backup-manager/internal/repository"
	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/MD2SA/backup-manager/internal/storage"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// Integrity check outcomes recorded in execution_verifications.status.
const (
	VerificationStatusOK      = "ok"
	VerificationStatusFailed  = "failed"
	VerificationStatusSkipped = "skipped"
)

// ErrVerificationQueueFull is returned when too many manual verification
// requests are waiting for the worker.
var ErrVerificationQueueFull = errors.New("verification queue is full")

type integrityStore interface {
	recovery.ExecutionStore
	GetExecutionVerification(ctx context.Context, arg db.GetExecutionVerificationParams) (db.ExecutionVerification, error)
	UpsertExecutionVerification(ctx context.Context, arg db.UpsertExecutionVerificationParams) (db.ExecutionVerification, error)
	ListVerificationCandidates(ctx context.Context, arg db.ListVerificationCandidatesParams) ([]db.Execution, error)
}

type storageProviderResolver interface {
	ResolveStorageProvider(ctx context.Context, id pgtype.UUID) (storage.StorageProvider, error)
}

type integrityNotifier interface {
	All(ctx context.Context, providerIDs []pgtype.UUID, event notification.Event, message string, metadata map[string]interface{})
}

// Checker re-downloads stored backup copies, decrypts them and checks their
// recorded SHA-256. Scheduled passes inspect due copies of every enabled
// profile, newest first; manual checks are queued through the API. Checks are
// serialized so they do not compete with each other.
type Checker struct {
	logger    *slog.Logger
	repo      integrityStore
	providers storageProviderResolver
	notifier  integrityNotifier
	metrics   *metrics.Metrics
	cfg       config.Config

	enabled      bool
	interval     time.Duration
	sampleSize   int32
	recheckAfter time.Duration
	timeout      time.Duration

	queue   chan pgtype.UUID
	checkMu sync.Mutex
	wg      sync.WaitGroup
	cancel  context.CancelFunc
}

func NewChecker(
	logger *slog.Logger,
	repo integrityStore,
	providers storageProviderResolver,
	notifier integrityNotifier,
	metricsService *metrics.Metrics,
	cfg config.Config,
) *Checker {
	if logger == nil {
		logger = slog.Default()
	}
	sampleSize := cfg.IntegritySampleSize
	if sampleSize < 1 {
		sampleSize = 1
	}
	timeout := cfg.IntegrityTimeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	return &Checker{
		logger:       logger,
		repo:         repo,
		providers:    providers,
		notifier:     notifier,
		metrics:      metricsService,
		cfg:          cfg,
		enabled:      cfg.IntegrityChecksEnabled,
		interval:     cfg.IntegrityCheckInterval,
		sampleSize:   int32(sampleSize),
		recheckAfter: cfg.IntegrityRecheckAfter,
		timeout:      timeout,
		queue:        make(chan pgtype.UUID, 64),
	}
}

// Start launches the manual verification worker and, when enabled, the
// periodic consistency pass.
func (c *Checker) Start(ctx context.Context) {
	if c.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	c.cancel = cancel

	c.wg.Add(1)
	go c.worker(ctx)

	if c.enabled && c.interval > 0 {
		c.wg.Add(1)
		go c.schedule(ctx)
		c.logger.Info("Integrity checks enabled",
			"interval", c.interval,
			"sample_size", c.sampleSize,
			"recheck_after", c.recheckAfter,
			"timeout", c.timeout,
		)
		return
	}
	c.logger.Info("Scheduled integrity checks disabled; manual verification is still available")
}

// Stop cancels the worker and waits briefly for an in-flight check.
func (c *Checker) Stop() {
	if c.cancel == nil {
		return
	}
	c.cancel()

	done := make(chan struct{})
	go func() {
		c.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		c.logger.Warn("Timed out waiting for integrity checks to stop")
	}
}

// Enqueue schedules a manual check of every stored copy of an execution.
func (c *Checker) Enqueue(executionID pgtype.UUID) error {
	if !executionID.Valid {
		return errors.New("invalid execution ID")
	}
	select {
	case c.queue <- executionID:
		return nil
	default:
		return ErrVerificationQueueFull
	}
}

func (c *Checker) worker(ctx context.Context) {
	defer c.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case executionID := <-c.queue:
			if err := c.checkExecution(ctx, executionID, true); err != nil {
				c.logger.Error("Manual integrity check failed to run",
					"execution_id", pgutil.UUIDToString(executionID),
					"error", err,
				)
			}
		}
	}
}

func (c *Checker) schedule(ctx context.Context) {
	defer c.wg.Done()

	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()

	c.runScheduled(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.runScheduled(ctx)
		}
	}
}

func (c *Checker) runScheduled(ctx context.Context) {
	started := time.Now()
	candidates, err := c.repo.ListVerificationCandidates(ctx, db.ListVerificationCandidatesParams{
		SampleSize: c.sampleSize,
		RecheckAfter: pgtype.Interval{
			Microseconds: c.recheckAfter.Microseconds(),
			Valid:        true,
		},
	})
	if err != nil {
		c.logger.Error("Failed to list integrity check candidates", "error", err)
		return
	}

	checked := 0
	for _, execution := range candidates {
		if ctx.Err() != nil {
			return
		}
		if err := c.checkExecutionRecord(ctx, execution, false); err != nil {
			c.logger.Error("Scheduled integrity check failed to run",
				"execution_id", pgutil.UUIDToString(execution.ID),
				"error", err,
			)
			continue
		}
		checked++
	}

	c.logger.Info("Integrity check pass completed",
		"candidates", len(candidates),
		"executions", checked,
		"duration", time.Since(started),
	)
}

func (c *Checker) checkExecution(ctx context.Context, executionID pgtype.UUID, force bool) error {
	execution, err := c.repo.GetExecution(ctx, executionID)
	if err != nil {
		return fmt.Errorf("load execution: %w", err)
	}
	return c.checkExecutionRecord(ctx, execution, force)
}

func (c *Checker) checkExecutionRecord(ctx context.Context, execution db.Execution, force bool) error {
	if execution.Status != string(backup.StatusSuccess) {
		return fmt.Errorf("execution %s is not successful", pgutil.UUIDToString(execution.ID))
	}

	profile, err := c.repo.GetProfile(ctx, execution.ProfileID)
	if err != nil {
		return fmt.Errorf("load profile: %w", err)
	}

	records, err := c.repo.ListExecutionStorage(ctx, execution.ID)
	if err != nil {
		return fmt.Errorf("list stored copies: %w", err)
	}
	legacy := len(records) == 0

	candidates, err := recovery.ExecutionArtifactCandidates(ctx, c.repo, execution, pgtype.UUID{})
	if err != nil {
		return fmt.Errorf("resolve stored copies: %w", err)
	}
	if len(candidates) == 0 {
		return fmt.Errorf("execution has no stored copies")
	}

	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !force && c.skipRecent(ctx, execution.ID, candidate.ProviderID) {
			continue
		}
		c.checkCopy(ctx, execution, profile, candidate, legacy)
	}
	return nil
}

// skipRecent avoids re-downloading a copy that was checked successfully (or
// skipped for a known reason) within the recheck window. Failures are retried
// on the next pass.
func (c *Checker) skipRecent(ctx context.Context, executionID, providerID pgtype.UUID) bool {
	if c.recheckAfter <= 0 {
		return false
	}
	previous, err := c.repo.GetExecutionVerification(ctx, db.GetExecutionVerificationParams{
		ExecutionID: executionID,
		ProviderID:  providerID,
	})
	if err != nil {
		return false
	}
	if previous.Status == VerificationStatusFailed {
		return false
	}
	if !previous.CheckedAt.Valid {
		return false
	}
	return time.Since(previous.CheckedAt.Time) < c.recheckAfter
}

func (c *Checker) checkCopy(
	parent context.Context,
	execution db.Execution,
	profile repository.ProfileFull,
	candidate recovery.ArtifactCandidate,
	legacy bool,
) {
	c.checkMu.Lock()
	defer c.checkMu.Unlock()

	started := time.Now()
	ctx, cancel := context.WithTimeout(parent, c.timeout)
	defer cancel()

	status := VerificationStatusOK
	checksumVerified := false
	message := ""

	if execution.IsEncrypted && c.cfg.EncryptionPassphrase == "" && c.cfg.AgePrivateKey == "" {
		// Without decryption material the artifact cannot be verified. Report a
		// skip rather than alerting on every pass for an unusable server key.
		status = VerificationStatusSkipped
		message = "no decryption key configured; cannot verify encrypted artifact"
		c.logger.Warn("Integrity check skipped; no decryption key configured",
			"execution_id", pgutil.UUIDToString(execution.ID),
			"provider_id", pgutil.UUIDToString(candidate.ProviderID),
		)
	} else {
		artifact, err := recovery.PrepareCandidateArtifact(
			ctx,
			c.providers,
			c.cfg,
			execution,
			candidate,
			c.cfg.EncryptionPassphrase,
			c.cfg.AgePrivateKey,
			func(format string, args ...any) {
				c.logger.Debug("Integrity check: "+format, args...)
			},
		)
		switch {
		case err != nil && c.artifactRemoved(ctx, execution, candidate, legacy):
			status = VerificationStatusSkipped
			message = "artifact was removed before it could be checked"
			c.logger.Info("Integrity check skipped; artifact no longer exists",
				"execution_id", pgutil.UUIDToString(execution.ID),
				"provider_id", pgutil.UUIDToString(candidate.ProviderID),
			)
		case err != nil:
			status = VerificationStatusFailed
			message = err.Error()
			c.logger.Warn("Integrity check failed",
				"execution_id", pgutil.UUIDToString(execution.ID),
				"provider_id", pgutil.UUIDToString(candidate.ProviderID),
				"error", err,
			)
		default:
			checksumVerified = artifact.ChecksumVerified
			artifact.Cleanup()
			if !checksumVerified {
				status = VerificationStatusSkipped
				message = "execution has no recorded checksum"
			} else {
				c.logger.Info("Integrity check passed",
					"execution_id", pgutil.UUIDToString(execution.ID),
					"provider_id", pgutil.UUIDToString(candidate.ProviderID),
				)
			}
		}
	}

	// The parent may already be canceled (shutdown or timeout); recording the
	// outcome is still useful, so persist without inheriting cancellation.
	persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(parent), 15*time.Second)
	defer persistCancel()

	previous, previousErr := c.repo.GetExecutionVerification(persistCtx, db.GetExecutionVerificationParams{
		ExecutionID: execution.ID,
		ProviderID:  candidate.ProviderID,
	})
	if previousErr != nil && !errors.Is(previousErr, pgx.ErrNoRows) {
		c.logger.Error("Failed to load previous integrity check",
			"execution_id", pgutil.UUIDToString(execution.ID),
			"error", previousErr,
		)
	}

	verification, saveErr := c.repo.UpsertExecutionVerification(persistCtx, db.UpsertExecutionVerificationParams{
		ExecutionID:      execution.ID,
		ProviderID:       candidate.ProviderID,
		Status:           status,
		ChecksumVerified: checksumVerified,
		DurationMs:       time.Since(started).Milliseconds(),
		ErrorMessage:     pgutil.ToText(message),
	})
	if saveErr != nil {
		c.logger.Error("Failed to record integrity check",
			"execution_id", pgutil.UUIDToString(execution.ID),
			"provider_id", pgutil.UUIDToString(candidate.ProviderID),
			"error", saveErr,
		)
		return
	}

	if c.metrics != nil {
		c.metrics.IntegrityChecksTotal.WithLabelValues(status).Inc()
		if status == VerificationStatusOK && profile.ID.Valid {
			checkedAt := time.Now()
			if verification.CheckedAt.Valid {
				checkedAt = verification.CheckedAt.Time
			}
			c.metrics.LastIntegrityCheck.
				WithLabelValues(pgutil.UUIDToString(profile.ID), profile.Name).
				Set(float64(checkedAt.Unix()))
		}
	}

	newFailure := status == VerificationStatusFailed &&
		(previousErr != nil || previous.Status != VerificationStatusFailed)
	if newFailure && c.notifier != nil {
		c.notifier.All(
			persistCtx,
			profile.NotificationProviderIDs,
			notification.EventVerificationFailed,
			fmt.Sprintf(
				"Integrity check failed for execution %s on storage provider %s",
				pgutil.UUIDToString(execution.ID),
				pgutil.UUIDToString(candidate.ProviderID),
			),
			map[string]interface{}{
				"profile_id":   pgutil.UUIDToString(profile.ID),
				"profile_name": profile.Name,
				"execution_id": pgutil.UUIDToString(execution.ID),
				"provider_id":  pgutil.UUIDToString(candidate.ProviderID),
				"storage_path": candidate.StoragePath,
				"status":       status,
				"error":        message,
			},
		)
	}
}

// artifactRemoved distinguishes a retention race (returning skipped) from a
// genuine integrity failure. A copy is considered removed when the execution
// or its execution_storage row no longer exists.
func (c *Checker) artifactRemoved(ctx context.Context, execution db.Execution, candidate recovery.ArtifactCandidate, legacy bool) bool {
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	if _, err := c.repo.GetExecution(checkCtx, execution.ID); errors.Is(err, pgx.ErrNoRows) {
		return true
	} else if err != nil {
		return false
	}
	if legacy {
		// Legacy executions without execution_storage rows use the profile's
		// providers; there is no per-copy record to compare against.
		return false
	}

	records, err := c.repo.ListExecutionStorage(checkCtx, execution.ID)
	if err != nil {
		return false
	}
	for _, record := range records {
		if record.ProviderID == candidate.ProviderID {
			return false
		}
	}
	return true
}
