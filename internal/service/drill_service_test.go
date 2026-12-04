package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/MD2SA/backup-manager/internal/config"
	"github.com/MD2SA/backup-manager/internal/drill"
	"github.com/MD2SA/backup-manager/internal/repository"
	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

func testUUID(n byte) pgtype.UUID {
	return pgtype.UUID{Bytes: [16]byte{n}, Valid: true}
}

func testDrillLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type fakeDrillRepo struct {
	profile       repository.ProfileFull
	executions    []db.Execution
	execution     db.Execution
	storage       []db.ExecutionStorage
	active        *db.RestoreDrill
	previous      *db.RestoreDrill
	drill         db.RestoreDrill
	createdParams db.CreateRestoreDrillParams
	updates       []db.UpdateRestoreDrillParams
}

func (f *fakeDrillRepo) GetProfile(context.Context, pgtype.UUID) (repository.ProfileFull, error) {
	return f.profile, nil
}

func (f *fakeDrillRepo) GetExecution(_ context.Context, id pgtype.UUID) (db.Execution, error) {
	if f.execution.ID == id {
		return f.execution, nil
	}
	for _, execution := range f.executions {
		if execution.ID == id {
			return execution, nil
		}
	}
	return db.Execution{}, pgx.ErrNoRows
}

func (f *fakeDrillRepo) ListExecutionsByProfile(context.Context, pgtype.UUID) ([]db.Execution, error) {
	if len(f.executions) > 0 {
		return f.executions, nil
	}
	if f.execution.ID.Valid {
		return []db.Execution{f.execution}, nil
	}
	return nil, nil
}

func (f *fakeDrillRepo) ListExecutionStorage(context.Context, pgtype.UUID) ([]db.ExecutionStorage, error) {
	return f.storage, nil
}

func (f *fakeDrillRepo) GetActiveRestoreDrillByProfile(context.Context, pgtype.UUID) (db.RestoreDrill, error) {
	if f.active == nil {
		return db.RestoreDrill{}, pgx.ErrNoRows
	}
	return *f.active, nil
}

func (f *fakeDrillRepo) GetLatestPassingRestoreDrill(context.Context, pgtype.UUID) (db.RestoreDrill, error) {
	if f.previous == nil {
		return db.RestoreDrill{}, pgx.ErrNoRows
	}
	return *f.previous, nil
}

func (f *fakeDrillRepo) CreateRestoreDrill(_ context.Context, arg db.CreateRestoreDrillParams) (db.RestoreDrill, error) {
	f.createdParams = arg
	return f.drill, nil
}

func (f *fakeDrillRepo) UpdateRestoreDrill(_ context.Context, arg db.UpdateRestoreDrillParams) (db.RestoreDrill, error) {
	f.updates = append(f.updates, arg)
	updated := f.drill
	updated.Status = arg.Status
	updated.TableCount = arg.TableCount
	updated.RowCount = arg.RowCount
	updated.DatabaseName = arg.DatabaseName
	return updated, nil
}

func (f *fakeDrillRepo) GetRestoreDrill(context.Context, pgtype.UUID) (db.RestoreDrill, error) {
	return f.drill, nil
}

type fakeDrillRunner struct {
	result   drill.Result
	err      error
	calls    int
	previous map[string]int64
}

func (f *fakeDrillRunner) Run(_ context.Context, _ drill.ProviderResolver, job drill.Job, _ func(string, ...any)) (drill.Result, error) {
	f.calls++
	f.previous = job.Previous
	return f.result, f.err
}

func testDrillConfig() config.Config {
	return config.Config{
		TargetDB: config.DatabaseConfig{
			Host:     "db",
			Port:     "5432",
			User:     "postgres",
			Password: "secret",
			DBName:   "app",
			SSLMode:  "disable",
		},
		RestoreTimeout: time.Minute,
	}
}

func newTestDrillService(repo drillRepository, runner drillRunner) *DrillService {
	return NewDrillService(repo, nil, testDrillConfig(), testDrillLogger(), nil, nil, nil, runner)
}

func TestDrillEnqueueCreatesPendingRowAndQueues(t *testing.T) {
	profileID, executionID, drillID := testUUID(1), testUUID(2), testUUID(3)
	repo := &fakeDrillRepo{
		profile:   repository.ProfileFull{Profile: db.Profile{ID: profileID, Name: "app"}},
		execution: db.Execution{ID: executionID, ProfileID: profileID, Status: "success"},
		storage:   []db.ExecutionStorage{{ProviderID: testUUID(9), StoragePath: "backups/app.dump"}},
		drill:     db.RestoreDrill{ID: drillID, ProfileID: profileID, ExecutionID: executionID, Status: "pending"},
	}
	runner := &fakeDrillRunner{}
	svc := newTestDrillService(repo, runner)

	var queued pgtype.UUID
	svc.SetQueue(func(id pgtype.UUID) error {
		queued = id
		return nil
	})

	row, err := svc.Enqueue(context.Background(), profileID, DrillOptions{})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if row.ID != drillID {
		t.Fatalf("drill ID = %v, want %v", row.ID, drillID)
	}
	if repo.createdParams.ExecutionID != executionID || repo.createdParams.Status != "pending" {
		t.Fatalf("unexpected create params: %+v", repo.createdParams)
	}
	if queued != drillID {
		t.Fatalf("queued = %v, want %v", queued, drillID)
	}
}

func TestDrillEnqueueRejectsActiveDrill(t *testing.T) {
	profileID := testUUID(1)
	active := db.RestoreDrill{ID: testUUID(4), ProfileID: profileID, Status: "running"}
	repo := &fakeDrillRepo{
		profile:   repository.ProfileFull{Profile: db.Profile{ID: profileID}},
		execution: db.Execution{ID: testUUID(2), ProfileID: profileID, Status: "success"},
		storage:   []db.ExecutionStorage{{ProviderID: testUUID(9), StoragePath: "p"}},
		active:    &active,
	}
	svc := newTestDrillService(repo, &fakeDrillRunner{})

	if _, err := svc.Enqueue(context.Background(), profileID, DrillOptions{}); !errors.Is(err, ErrDrillConflict) {
		t.Fatalf("expected ErrDrillConflict, got %v", err)
	}
}

func TestDrillEnqueueRequiresSuccessfulBackup(t *testing.T) {
	profileID := testUUID(1)
	repo := &fakeDrillRepo{
		profile:    repository.ProfileFull{Profile: db.Profile{ID: profileID}},
		executions: []db.Execution{{ID: testUUID(2), ProfileID: profileID, Status: "failed"}},
	}
	svc := newTestDrillService(repo, &fakeDrillRunner{})

	if _, err := svc.Enqueue(context.Background(), profileID, DrillOptions{}); !errors.Is(err, ErrDrillNoBackup) {
		t.Fatalf("expected ErrDrillNoBackup, got %v", err)
	}
}

func TestDrillExecutePersistsPassedResult(t *testing.T) {
	profileID, executionID, drillID := testUUID(1), testUUID(2), testUUID(3)
	repo := &fakeDrillRepo{
		profile:   repository.ProfileFull{Profile: db.Profile{ID: profileID, Name: "app"}},
		execution: db.Execution{ID: executionID, ProfileID: profileID, Status: "success"},
		storage:   []db.ExecutionStorage{{ProviderID: testUUID(9), StoragePath: "p"}},
		drill:     db.RestoreDrill{ID: drillID, ProfileID: profileID, ExecutionID: executionID, Status: "pending"},
	}
	runner := &fakeDrillRunner{result: drill.Result{
		DatabaseName: "bm_drill_abc",
		Tables:       map[string]int64{"public.users": 10},
		TableCount:   1,
		RowCount:     10,
		Checks:       drill.Evaluate(map[string]int64{"public.users": 10}, nil),
	}}
	svc := newTestDrillService(repo, runner)

	if err := svc.Execute(context.Background(), drillID); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if runner.calls != 1 {
		t.Fatalf("runner calls = %d, want 1", runner.calls)
	}
	last := repo.updates[len(repo.updates)-1]
	if last.Status != "passed" {
		t.Fatalf("status = %q, want passed", last.Status)
	}
	if last.TableCount != 1 || last.RowCount != 10 {
		t.Fatalf("unexpected counts: %+v", last)
	}
	if last.DatabaseName != "bm_drill_abc" {
		t.Fatalf("database = %q", last.DatabaseName)
	}
}

func TestDrillExecutePersistsFailedChecks(t *testing.T) {
	profileID, executionID, drillID := testUUID(1), testUUID(2), testUUID(3)
	repo := &fakeDrillRepo{
		profile:   repository.ProfileFull{Profile: db.Profile{ID: profileID, Name: "app"}},
		execution: db.Execution{ID: executionID, ProfileID: profileID, Status: "success"},
		storage:   []db.ExecutionStorage{{ProviderID: testUUID(9), StoragePath: "p"}},
		drill:     db.RestoreDrill{ID: drillID, ProfileID: profileID, ExecutionID: executionID, Status: "pending"},
	}
	runner := &fakeDrillRunner{result: drill.Result{
		Tables:     map[string]int64{"public.users": 1},
		TableCount: 1,
		RowCount:   1,
		Checks:     drill.Evaluate(map[string]int64{"public.users": 1}, map[string]int64{"public.users": 100}),
	}}
	svc := newTestDrillService(repo, runner)

	if err := svc.Execute(context.Background(), drillID); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	last := repo.updates[len(repo.updates)-1]
	if last.Status != "failed" {
		t.Fatalf("status = %q, want failed", last.Status)
	}
}

func TestDrillExecutePersistsRunnerError(t *testing.T) {
	profileID, executionID, drillID := testUUID(1), testUUID(2), testUUID(3)
	repo := &fakeDrillRepo{
		profile:   repository.ProfileFull{Profile: db.Profile{ID: profileID, Name: "app"}},
		execution: db.Execution{ID: executionID, ProfileID: profileID, Status: "success"},
		storage:   []db.ExecutionStorage{{ProviderID: testUUID(9), StoragePath: "p"}},
		drill:     db.RestoreDrill{ID: drillID, ProfileID: profileID, ExecutionID: executionID, Status: "pending"},
	}
	runner := &fakeDrillRunner{err: errors.New("psql failed")}
	svc := newTestDrillService(repo, runner)

	err := svc.Execute(context.Background(), drillID)
	if err == nil {
		t.Fatal("expected error")
	}
	last := repo.updates[len(repo.updates)-1]
	if last.Status != "failed" {
		t.Fatalf("status = %q, want failed", last.Status)
	}
	if last.ErrorMessage.String == "" {
		t.Fatal("expected error message to be persisted")
	}
}

func TestDrillExecuteResetBaselineSkipsComparison(t *testing.T) {
	profileID, executionID, drillID := testUUID(1), testUUID(2), testUUID(3)
	repo := &fakeDrillRepo{
		profile:   repository.ProfileFull{Profile: db.Profile{ID: profileID, Name: "app"}},
		execution: db.Execution{ID: executionID, ProfileID: profileID, Status: "success"},
		storage:   []db.ExecutionStorage{{ProviderID: testUUID(9), StoragePath: "p"}},
		drill:     db.RestoreDrill{ID: drillID, ProfileID: profileID, ExecutionID: executionID, Status: "pending", ResetBaseline: true},
		previous:  &db.RestoreDrill{TableCounts: []byte(`{"public.users":100}`), Status: "passed"},
	}
	runner := &fakeDrillRunner{result: drill.Result{
		Tables:     map[string]int64{"public.users": 1},
		TableCount: 1,
		RowCount:   1,
		Checks:     drill.Evaluate(map[string]int64{"public.users": 1}, nil),
	}}
	svc := newTestDrillService(repo, runner)

	if err := svc.Execute(context.Background(), drillID); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if runner.previous != nil {
		t.Fatalf("reset baseline should skip previous counts, got %v", runner.previous)
	}
	last := repo.updates[len(repo.updates)-1]
	if last.Status != "passed" {
		t.Fatalf("status = %q, want passed", last.Status)
	}
}
