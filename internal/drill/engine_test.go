package drill

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/MD2SA/backup-manager/internal/backup"
	"github.com/MD2SA/backup-manager/internal/config"
	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/jackc/pgx/v5/pgtype"
)

func testConfig(t *testing.T) config.Config {
	return config.Config{
		TempDir: t.TempDir(),
		TargetDB: config.DatabaseConfig{
			Host:            "db.internal",
			Port:            "5432",
			User:            "backup_reader",
			Password:        "secret",
			DBName:          "app",
			SSLMode:         "disable",
			RestoreUser:     "restore_admin",
			RestorePassword: "restore-secret",
		},
	}
}

func TestNewDatabaseNameIsPrefixedAndUnique(t *testing.T) {
	first, err := NewDatabaseName()
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewDatabaseName()
	if err != nil {
		t.Fatal(err)
	}
	if !ValidDatabaseName(first) || !ValidDatabaseName(second) {
		t.Fatalf("invalid generated names: %q %q", first, second)
	}
	if first == second {
		t.Fatalf("generated duplicate name %q", first)
	}
}

func TestValidDatabaseNameRejectsOutsideNamespace(t *testing.T) {
	cases := []string{"postgres", "bm_drill_", "bm_drill_X", "bm_drill_x;DROP", "app", "bm_drill_x/y"}
	for _, name := range cases {
		if ValidDatabaseName(name) {
			t.Fatalf("expected %q to be rejected", name)
		}
	}
}

func TestCreateAndDropRefuseOutsideNamespace(t *testing.T) {
	ctx := context.Background()
	if err := CreateDatabase(ctx, AdminConfig{}, "app"); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("CreateDatabase should refuse: %v", err)
	}
	if err := DropDatabase(ctx, AdminConfig{}, "app"); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("DropDatabase should refuse: %v", err)
	}
}

func TestNewAdminConfigUsesRestoreUser(t *testing.T) {
	admin := NewAdminConfig(testConfig(t))
	if admin.User != "restore_admin" || admin.Password != "restore-secret" {
		t.Fatalf("expected restore user, got %q", admin.User)
	}
	if admin.Database != "app" {
		t.Fatalf("database = %q, want app", admin.Database)
	}
}

func TestEngineRunsAndDropsDatabase(t *testing.T) {
	var created, dropped string
	engine := NewWithDeps(testConfig(t), Deps{
		Prepare: func(context.Context, ProviderResolver, config.Config, db.Execution, Candidate, string, string, func(string, ...any)) (*backup.Artifact, error) {
			return &backup.Artifact{}, nil
		},
		Apply: func(context.Context, *backup.Artifact, backup.RestoreTarget, bool) (string, error) {
			return "ok", nil
		},
		CreateDatabase: func(_ context.Context, _ AdminConfig, name string) error {
			created = name
			return nil
		},
		DropDatabase: func(_ context.Context, _ AdminConfig, name string) error {
			dropped = name
			return nil
		},
		Inspect: func(context.Context, backup.RestoreTarget) (map[string]int64, error) {
			return map[string]int64{"public.users": 25}, nil
		},
	})

	result, err := engine.Run(context.Background(), nil, Job{
		Execution:  db.Execution{ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}},
		Candidates: []Candidate{{StoragePath: "backups/app.dump"}},
	}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if created == "" || dropped != created {
		t.Fatalf("expected the created database to be dropped: created=%q dropped=%q", created, dropped)
	}
	if result.TableCount != 1 || result.RowCount != 25 {
		t.Fatalf("unexpected result: %+v", result)
	}
	if !AllPassed(result.Checks) {
		t.Fatalf("expected passing checks: %+v", result.Checks)
	}
}

func TestEngineDropsDatabaseOnFailure(t *testing.T) {
	dropped := ""
	engine := NewWithDeps(testConfig(t), Deps{
		Prepare: func(context.Context, ProviderResolver, config.Config, db.Execution, Candidate, string, string, func(string, ...any)) (*backup.Artifact, error) {
			return &backup.Artifact{}, nil
		},
		Apply: func(context.Context, *backup.Artifact, backup.RestoreTarget, bool) (string, error) {
			return "", errors.New("psql failed")
		},
		CreateDatabase: func(context.Context, AdminConfig, string) error { return nil },
		DropDatabase: func(_ context.Context, _ AdminConfig, name string) error {
			dropped = name
			return nil
		},
		Inspect: func(context.Context, backup.RestoreTarget) (map[string]int64, error) {
			return nil, nil
		},
	})

	_, err := engine.Run(context.Background(), nil, Job{
		Execution:  db.Execution{ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}},
		Candidates: []Candidate{{StoragePath: "backups/app.dump"}},
	}, nil)
	if err == nil {
		t.Fatal("expected apply failure")
	}
	if dropped == "" {
		t.Fatal("database should be dropped after a failed apply")
	}
}

func TestEngineRejectsMissingArtifact(t *testing.T) {
	engine := NewWithDeps(testConfig(t), Deps{})
	_, err := engine.Run(context.Background(), nil, Job{
		Execution: db.Execution{ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "no storage copy") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestEngineRequiresTarget(t *testing.T) {
	engine := NewWithDeps(config.Config{}, Deps{})
	_, err := engine.Run(context.Background(), nil, Job{}, nil)
	if err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestEngineUsesPreviousCounts(t *testing.T) {
	engine := NewWithDeps(testConfig(t), Deps{
		Prepare: func(context.Context, ProviderResolver, config.Config, db.Execution, Candidate, string, string, func(string, ...any)) (*backup.Artifact, error) {
			return &backup.Artifact{}, nil
		},
		Apply:          func(context.Context, *backup.Artifact, backup.RestoreTarget, bool) (string, error) { return "", nil },
		CreateDatabase: func(context.Context, AdminConfig, string) error { return nil },
		DropDatabase:   func(context.Context, AdminConfig, string) error { return nil },
		Inspect: func(context.Context, backup.RestoreTarget) (map[string]int64, error) {
			return map[string]int64{"public.users": 1}, nil
		},
	})

	result, err := engine.Run(context.Background(), nil, Job{
		Execution:  db.Execution{ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}},
		Candidates: []Candidate{{StoragePath: "backups/app.dump"}},
		Previous:   map[string]int64{"public.users": 100},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if AllPassed(result.Checks) {
		t.Fatalf("expected failed checks against previous counts: %+v", result.Checks)
	}
}
