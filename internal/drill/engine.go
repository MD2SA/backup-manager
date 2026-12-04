// Package drill restores a backup into an ephemeral database and checks that
// it contains the expected tables and rows. It is the engine behind scheduled
// restore drills and the `backup-manager drill` command.
package drill

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MD2SA/backup-manager/internal/backup"
	"github.com/MD2SA/backup-manager/internal/config"
	"github.com/MD2SA/backup-manager/internal/pkg/pgutil"
	"github.com/MD2SA/backup-manager/internal/repository"
	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/MD2SA/backup-manager/internal/storage"
	"github.com/jackc/pgx/v5/pgtype"
)

// Candidate is one storage copy of an execution artifact.
type Candidate struct {
	ProviderID  pgtype.UUID
	StoragePath string
}

// ProviderResolver resolves a provider ID to a storage backend.
type ProviderResolver interface {
	ResolveStorageProvider(ctx context.Context, id pgtype.UUID) (storage.StorageProvider, error)
}

// Job is one drill request: a resolved execution, its artifact candidates and
// the row counts of the previous passing drill (nil on the first run).
type Job struct {
	Profile    repository.ProfileFull
	Execution  db.Execution
	Candidates []Candidate
	Previous   map[string]int64
}

// Result is the outcome of a drill whose database was restored and inspected.
type Result struct {
	DatabaseName string
	Tables       map[string]int64
	TableCount   int
	RowCount     int64
	Checks       []Check
}

// Deps are the side-effecting operations of a drill. They are injectable so
// the orchestration can be tested without a PostgreSQL server.
type Deps struct {
	Prepare        func(ctx context.Context, providers ProviderResolver, cfg config.Config, execution db.Execution, candidate Candidate, passphrase, identity string, logf func(string, ...any)) (*backup.Artifact, error)
	Apply          func(ctx context.Context, artifact *backup.Artifact, target backup.RestoreTarget, singleTransaction bool) (string, error)
	CreateDatabase func(ctx context.Context, admin AdminConfig, name string) error
	DropDatabase   func(ctx context.Context, admin AdminConfig, name string) error
	Inspect        func(ctx context.Context, target backup.RestoreTarget) (map[string]int64, error)
}

// Engine runs drills for one configuration.
type Engine struct {
	cfg  config.Config
	deps Deps
}

func NewWithDeps(cfg config.Config, deps Deps) *Engine {
	return &Engine{cfg: cfg, deps: deps}
}

// Run restores the job's execution into an ephemeral database, inspects it and
// always drops the database afterwards. It returns the evaluated checks; a
// failed check is not an error, but an infrastructure failure is.
func (e *Engine) Run(
	ctx context.Context,
	providers ProviderResolver,
	job Job,
	logf func(format string, args ...any),
) (Result, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if !e.cfg.IsTargetDBConfigured() {
		return Result{}, fmt.Errorf("target database is not configured")
	}
	if len(job.Candidates) == 0 {
		return Result{}, fmt.Errorf("execution %s has no storage copy", pgutil.UUIDToString(job.Execution.ID))
	}

	admin := NewAdminConfig(e.cfg)
	name, err := NewDatabaseName()
	if err != nil {
		return Result{}, err
	}

	logf("creating ephemeral database %s", name)
	if err := e.deps.CreateDatabase(ctx, admin, name); err != nil {
		return Result{}, err
	}
	defer func() {
		dropCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if dropErr := e.deps.DropDatabase(dropCtx, admin, name); dropErr != nil {
			logf("failed to drop drill database %s: %v", name, dropErr)
			return
		}
		logf("dropped drill database %s", name)
	}()

	target := backup.RestoreTarget{
		Host:     admin.Host,
		Port:     admin.Port,
		User:     admin.User,
		Password: admin.Password,
		DBName:   name,
		SSLMode:  admin.SSLMode,
	}

	var artifact *backup.Artifact
	var prepErrs []error
	for _, candidate := range job.Candidates {
		logf("preparing artifact provider=%s path=%s", pgutil.UUIDToString(candidate.ProviderID), candidate.StoragePath)
		prepared, prepErr := e.deps.Prepare(
			ctx,
			providers,
			e.cfg,
			job.Execution,
			candidate,
			e.cfg.EncryptionPassphrase,
			e.cfg.AgePrivateKey,
			logf,
		)
		if prepErr != nil {
			prepErrs = append(prepErrs, fmt.Errorf("provider %s: %w", pgutil.UUIDToString(candidate.ProviderID), prepErr))
			logf("artifact unusable: %v", prepErr)
			continue
		}
		artifact = prepared
		break
	}
	if artifact == nil {
		return Result{}, fmt.Errorf("no usable backup artifact: %w", errors.Join(prepErrs...))
	}
	defer artifact.Cleanup()

	logf("applying artifact to %s", name)
	output, err := e.deps.Apply(ctx, artifact, target, true)
	if err != nil {
		return Result{}, fmt.Errorf("apply artifact: %w\n%s", err, output)
	}
	logRestoreOutput(logf, output)

	logf("inspecting restored database")
	tables, err := e.deps.Inspect(ctx, target)
	if err != nil {
		return Result{}, err
	}

	checks := Evaluate(tables, job.Previous)
	result := Result{
		DatabaseName: name,
		Tables:       tables,
		TableCount:   len(tables),
		RowCount:     RowCount(tables),
		Checks:       checks,
	}
	return result, nil
}

// logRestoreOutput records psql/pg_restore output line by line, bounded so a
// noisy restore cannot bloat the drill row.
func logRestoreOutput(logf func(string, ...any), output string) {
	output = strings.TrimSpace(output)
	if output == "" {
		return
	}
	lines := strings.Split(output, "\n")
	const maxLines = 200
	if len(lines) > maxLines {
		lines = append(lines[:maxLines], "[output truncated]")
	}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		logf("[database] %s", line)
	}
}
