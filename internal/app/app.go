package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/MD2SA/backup-manager/internal/api/router"
	"github.com/MD2SA/backup-manager/internal/auth"
	"github.com/MD2SA/backup-manager/internal/backup"
	"github.com/MD2SA/backup-manager/internal/config"
	"github.com/MD2SA/backup-manager/internal/database"
	"github.com/MD2SA/backup-manager/internal/drill"
	"github.com/MD2SA/backup-manager/internal/logger"
	"github.com/MD2SA/backup-manager/internal/maintenance"
	"github.com/MD2SA/backup-manager/internal/metrics"
	"github.com/MD2SA/backup-manager/internal/monitor"
	"github.com/MD2SA/backup-manager/internal/pkg/crypto"
	"github.com/MD2SA/backup-manager/internal/pkg/pgutil"
	"github.com/MD2SA/backup-manager/internal/repository"
	"github.com/MD2SA/backup-manager/internal/retention"
	"github.com/MD2SA/backup-manager/internal/scheduler"
	"github.com/MD2SA/backup-manager/internal/selfbackup"
	"github.com/MD2SA/backup-manager/internal/service"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type App struct {
	Config          config.Config
	Logger          *slog.Logger
	DB              *pgxpool.Pool
	Router          http.Handler
	Repo            repository.Repository
	Scheduler       *scheduler.Scheduler
	Runner          *backup.Runner
	Retention       *retention.Engine
	Monitor         *monitor.Service
	BackupService   *service.BackupService
	RestoreService  *service.RestoreService
	DrillService    *service.DrillService
	AuthService     *auth.Service
	RestoreRunner   *backup.RestoreRunner
	ProviderService *service.ProviderService
	MetadataBackup  *selfbackup.Service
	Maintenance     *maintenance.Service
	OverdueNotifier *service.OverdueNotifier
	Metrics         *metrics.Metrics
	InstanceLock    *database.InstanceLock
}

// Options allows the caller to pass resources that must be acquired before
// migrations, such as the single-instance lock.
type Options struct {
	InstanceLock *database.InstanceLock
}

func New(ctx context.Context, cfg config.Config) (*App, error) {
	return NewWithOptions(ctx, cfg, Options{})
}

func NewWithOptions(ctx context.Context, cfg config.Config, opts Options) (*App, error) {
	log := logger.New(cfg.LogLevel)

	dbPool, err := database.New(ctx, cfg.MetadataDB)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize database: %w", err)
	}
	instanceLock := opts.InstanceLock
	if instanceLock == nil {
		instanceLock, err = database.AcquireInstanceLock(ctx, cfg.MetadataDB)
		if err != nil {
			dbPool.Close()
			return nil, fmt.Errorf("single-instance guard: %w", err)
		}
	}

	repo := repository.NewPostgres(dbPool, configKeyForRepo(cfg))
	authService := auth.NewService(repo, log)
	if err := authService.Bootstrap(ctx, cfg.AdminKey, !cfg.IsProduction()); err != nil {
		return nil, fmt.Errorf("auth bootstrap: %w", err)
	}
	retentionEngine := retention.New(repo, log)
	monitorService := monitor.New(repo, cfg.OverdueFactor, cfg.OverdueGrace)
	providerService := service.NewProviderService(repo, cfg)
	notifier := service.NewNotifier(providerService, log)
	gate := backup.NewGate()
	metricsService := metrics.New()
	maintenanceService := maintenance.New(log, authService, cfg.AuditRetentionDays, cfg.AuditCleanupSchedule, metricsService)
	backupService := service.NewBackupService(repo, providerService, retentionEngine, monitorService, cfg, log, gate, notifier, metricsService)
	restoreService := service.NewRestoreService(repo, providerService, cfg, log, gate, notifier, metricsService)
	drillService := service.NewDrillService(repo, providerService, cfg, log, gate, notifier, metricsService, service.NewDrillEngine(cfg))
	overdueNotifier := service.NewOverdueNotifier(log, monitorService, repo, notifier, cfg.OverdueNotifyInterval, cfg.OverdueNotifyRepeat)

	a := &App{
		Config:          cfg,
		Logger:          log,
		DB:              dbPool,
		Repo:            repo,
		Retention:       retentionEngine,
		Monitor:         monitorService,
		BackupService:   backupService,
		RestoreService:  restoreService,
		DrillService:    drillService,
		AuthService:     authService,
		ProviderService: providerService,
		Maintenance:     maintenanceService,
		OverdueNotifier: overdueNotifier,
		Metrics:         metricsService,
		InstanceLock:    instanceLock,
	}

	a.logInfrastructureStatus()

	// Initialize runners. Backups, drills and restores share a target database
	// gate so none of them touch the server at the same time.
	a.Runner = backup.NewRunner(log, func(ctx context.Context, task backup.Task) error {
		switch task.Kind {
		case backup.TaskDrill:
			return a.DrillService.Execute(ctx, task.ID)
		case backup.TaskBackup:
			return a.BackupService.ExecuteBackup(ctx, task.ID)
		default:
			return fmt.Errorf("unknown task kind %q", task.Kind)
		}
	})
	a.RestoreRunner = backup.NewRestoreRunner(log, a.RestoreService.Execute)
	a.RestoreService.SetQueue(a.RestoreRunner.Enqueue)
	a.DrillService.SetQueue(func(drillID pgtype.UUID) error {
		return a.Runner.Enqueue(backup.Task{Kind: backup.TaskDrill, ID: drillID})
	})

	if a.Config.AdminKey == "" {
		log.Warn("SECURITY WARNING: No APP_ADMIN_KEY set. The API is open to anyone with network access.")
	}

	trustedProxies, err := cfg.TrustedProxyPrefixes()
	if err != nil {
		return nil, fmt.Errorf("invalid trusted proxies: %w", err)
	}

	// Initialize Scheduler
	a.Scheduler = scheduler.New(log, func(profileID pgtype.UUID, kind scheduler.Kind) {
		if kind == scheduler.KindDrill {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if _, err := a.DrillService.Enqueue(ctx, profileID, service.DrillOptions{}); err != nil {
				log.Warn("Failed to enqueue scheduled restore drill", "profile_id", profileID, "error", err)
			}
			return
		}
		if err := a.Runner.Enqueue(backup.Task{Kind: backup.TaskBackup, ID: profileID, ProfileID: profileID}); err != nil {
			log.Error("Failed to enqueue scheduled backup", "profile_id", profileID, "error", err)
		}
	})

	r := router.New(log, repo, monitorService, authService, metricsService, a.Config.RateLimitRequests, a.Config.RateLimitWindow, a.Config.CORSOrigins, trustedProxies, func(ctx context.Context) error {
		return dbPool.Ping(ctx)
	}, func(profileID pgtype.UUID) error {
		return a.Runner.Enqueue(backup.Task{Kind: backup.TaskBackup, ID: profileID, ProfileID: profileID})
	}, a.DrillService.Enqueue, a.RestoreService.Enqueue, a.syncScheduler)
	a.Router = r

	// Initialize metadata backup service (scheduled pg_dump of internal state).
	a.MetadataBackup = selfbackup.New(log, cfg)

	return a, nil
}

func (a *App) Start(ctx context.Context) {
	if reconciled, err := a.Repo.ReconcileInterruptedBackups(ctx); err != nil {
		a.Logger.Error("Failed to reconcile interrupted backups", "error", err)
	} else if reconciled > 0 {
		a.Logger.Warn("Marked interrupted backups as failed", "count", reconciled)
	}
	if reconciled, err := a.Repo.ReconcileInterruptedRestores(ctx); err != nil {
		a.Logger.Error("Failed to reconcile interrupted restores", "error", err)
	} else if reconciled > 0 {
		a.Logger.Warn("Marked interrupted restores as failed", "count", reconciled)
	}
	if reconciled, err := a.Repo.ReconcileInterruptedRestoreDrills(ctx); err != nil {
		a.Logger.Error("Failed to reconcile interrupted restore drills", "error", err)
	} else if reconciled > 0 {
		a.Logger.Warn("Marked interrupted restore drills as failed", "count", reconciled)
	}

	a.Runner.Start(ctx)
	a.RestoreRunner.Start(ctx)
	a.Scheduler.Start()
	a.MetadataBackup.Start()
	a.Maintenance.Start()
	if a.OverdueNotifier != nil {
		a.OverdueNotifier.Start(ctx)
	}

	if err := a.syncScheduler(ctx); err != nil {
		a.Logger.Error("Failed to synchronize scheduler", "error", err)
	}

	a.cleanupOrphanedDrills(ctx)
	go a.refreshMetrics(ctx)
}

// cleanupOrphanedDrills removes ephemeral drill databases left behind by a
// crash. It is best-effort: an unreachable target must not block startup.
func (a *App) cleanupOrphanedDrills(ctx context.Context) {
	if !a.Config.IsTargetDBConfigured() {
		return
	}
	go func() {
		cleanupCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		names, err := drill.CleanupOrphaned(cleanupCtx, drill.NewAdminConfig(a.Config))
		if err != nil {
			a.Logger.Warn("Could not clean up orphaned restore drill databases", "error", err)
			return
		}
		if len(names) > 0 {
			a.Logger.Warn("Dropped orphaned restore drill databases", "count", len(names), "databases", names)
		}
	}()
}

func (a *App) refreshMetrics(ctx context.Context) {
	if a.Metrics == nil {
		return
	}
	update := func() {
		if a.Runner != nil {
			a.Metrics.QueueDepth.Set(float64(a.Runner.Depth()))
		}
		if a.Scheduler != nil {
			a.Metrics.SchedulerJobs.Set(float64(a.Scheduler.ActiveJobs()))
		}
		summary, err := a.Monitor.GetHealthSummary(ctx)
		if err != nil {
			return
		}
		a.Metrics.ActiveProfiles.Set(float64(summary.ActiveProfiles))
		a.Metrics.OverdueProfiles.Set(float64(summary.OverdueProfiles))
		for _, profile := range summary.ScheduledProfiles {
			if profile.LastSuccess != nil {
				a.Metrics.LastSuccess.WithLabelValues(profile.ID, profile.Name).Set(float64(profile.LastSuccess.Unix()))
			}
			profileID, err := pgutil.ParseUUID(profile.ID)
			if err != nil {
				continue
			}
			if drill, err := a.Repo.GetLatestPassingRestoreDrill(ctx, profileID); err == nil && drill.FinishedAt.Valid {
				a.Metrics.DrillLastSuccess.WithLabelValues(profile.ID).Set(float64(drill.FinishedAt.Time.Unix()))
			}
		}
	}

	update()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			update()
		}
	}
}

// syncScheduler reconciles the in-memory cron jobs with every enabled profile.
func (a *App) syncScheduler(ctx context.Context) error {
	profiles, err := a.Repo.ListProfiles(ctx)
	if err != nil {
		return err
	}

	jobs := make([]scheduler.Job, 0)
	for _, profile := range profiles {
		if !profile.Enabled {
			continue
		}
		jobs = append(jobs, scheduler.Job{
			ProfileID: profile.ID,
			Kind:      scheduler.KindBackup,
			Schedule:  profile.Schedule,
		})
		if profile.DrillSchedule.Valid && profile.DrillSchedule.String != "" {
			jobs = append(jobs, scheduler.Job{
				ProfileID: profile.ID,
				Kind:      scheduler.KindDrill,
				Schedule:  profile.DrillSchedule.String,
			})
		}
	}

	if err := a.Scheduler.Sync(jobs); err != nil {
		return err
	}
	if a.Metrics != nil {
		a.Metrics.SchedulerJobs.Set(float64(a.Scheduler.ActiveJobs()))
	}
	a.Logger.Info("Scheduler synchronized", "jobs", len(jobs))
	return nil
}

// Stop halts background schedulers. It must be called before closing the
// database pool during graceful shutdown.
func (a *App) Stop() {
	if a.OverdueNotifier != nil {
		a.OverdueNotifier.Stop()
	}
	if a.MetadataBackup != nil {
		a.MetadataBackup.Stop()
	}
	if a.Maintenance != nil {
		a.Maintenance.Stop()
	}
	if a.Scheduler != nil {
		a.Scheduler.Stop()
	}
	done := make(chan struct{})
	go func() {
		if a.Runner != nil {
			a.Runner.Wait()
		}
		if a.RestoreRunner != nil {
			a.RestoreRunner.Wait()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		a.Logger.Warn("Timed out waiting for background runners to stop")
	}
	if a.InstanceLock != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		a.InstanceLock.Release(ctx)
	}
}

func (a *App) logInfrastructureStatus() {
	a.Logger.Info("Infrastructure status",
		"metadata_db", "configured",
		"target_db", a.formatStatus(a.Config.IsTargetDBConfigured(), "configured", "MISSING (Backups will fail)"),
		"storage_path", a.Config.StoragePath,
		"encryption", a.formatStatus(a.Config.AgePublicKey != "" || a.Config.EncryptionPassphrase != "", "enabled", "disabled"),
	)

	if !a.Config.IsTargetDBConfigured() {
		a.Logger.Warn("Target Database is not configured. Any backup or restore attempt will fail.")
	}
}

func (a *App) formatStatus(ok bool, success, failure string) string {
	if ok {
		return success
	}
	return failure
}

// configKeyForRepo derives the AES key for provider-config encryption at rest.
// With no key configured, provider configs are stored in plaintext (dev mode).
func configKeyForRepo(cfg config.Config) []byte {
	if cfg.ConfigEncryptionKey == "" {
		return nil
	}
	return crypto.DeriveConfigKey(cfg.ConfigEncryptionKey)
}
