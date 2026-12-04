package drill_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/MD2SA/backup-manager/internal/backup"
	"github.com/MD2SA/backup-manager/internal/config"
	"github.com/MD2SA/backup-manager/internal/drill"
	"github.com/MD2SA/backup-manager/internal/repository/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// TestDrillIntegration_Postgres is opt-in because it needs a real PostgreSQL
// server and the PostgreSQL client binaries. Set BACKUP_MANAGER_TEST_DSN to a
// database the test may use to CREATE/DROP temporary databases, for example:
//
//	BACKUP_MANAGER_TEST_DSN='postgres://postgres:postgres@127.0.0.1:5432/postgres?sslmode=disable' \
//	go test ./internal/drill -run TestDrillIntegration_Postgres -v
func TestDrillIntegration_Postgres(t *testing.T) {
	adminDSN := os.Getenv("BACKUP_MANAGER_TEST_DSN")
	if adminDSN == "" {
		t.Skip("BACKUP_MANAGER_TEST_DSN is not set")
	}
	for _, binary := range []string{"pg_dump", "psql"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Skipf("%s is not installed", binary)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatalf("connect admin database: %v", err)
	}
	defer func() { _ = admin.Close(context.Background()) }()

	suffix := integrationSuffix(t)
	sourceDB := "bm_drill_src_" + suffix
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{sourceDB}.Sanitize()); err != nil {
		t.Fatalf("create source database: %v", err)
	}
	defer dropIntegrationDatabase(t, adminDSN, sourceDB)

	sourceDSN := replaceIntegrationDatabase(t, adminDSN, sourceDB)
	source, err := pgx.Connect(ctx, sourceDSN)
	if err != nil {
		t.Fatalf("connect source: %v", err)
	}
	if _, err := source.Exec(ctx, `
		CREATE TABLE widgets (id integer PRIMARY KEY, name text NOT NULL);
		INSERT INTO widgets (id, name) VALUES (1, 'one'), (2, 'two'), (3, 'three');
		CREATE TABLE gadgets (id integer PRIMARY KEY);
		INSERT INTO gadgets (id) VALUES (1), (2);
	`); err != nil {
		t.Fatalf("seed source: %v", err)
	}
	_ = source.Close(context.Background())

	dumpPath := filepath.Join(t.TempDir(), "backup.sql")
	dump := exec.CommandContext(ctx, "pg_dump", "--no-owner", "--no-acl", "-f", dumpPath, "-d", sourceDSN)
	if output, err := dump.CombinedOutput(); err != nil {
		t.Fatalf("pg_dump: %v: %s", err, output)
	}

	parsed, err := pgx.ParseConfig(adminDSN)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}

	cfg := config.Config{
		TempDir: t.TempDir(),
		TargetDB: config.DatabaseConfig{
			Host:     parsed.Host,
			Port:     integrationPort(parsed.Port),
			User:     parsed.User,
			Password: parsed.Password,
			DBName:   sourceDB,
			SSLMode:  integrationSSLMode(adminDSN),
		},
	}

	engine := drill.NewWithDeps(cfg, drill.Deps{
		Prepare: func(context.Context, drill.ProviderResolver, config.Config, db.Execution, drill.Candidate, string, string, func(string, ...any)) (*backup.Artifact, error) {
			return &backup.Artifact{Path: dumpPath, ChecksumVerified: true}, nil
		},
		Apply:          backup.ApplyArtifact,
		CreateDatabase: drill.CreateDatabase,
		DropDatabase:   drill.DropDatabase,
		Inspect:        drill.InspectTables,
	})

	result, err := engine.Run(ctx, nil, drill.Job{
		Execution:  db.Execution{ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}},
		Candidates: []drill.Candidate{{StoragePath: "unused"}},
		Previous:   map[string]int64{"public.widgets": 3, "public.gadgets": 2},
	}, t.Logf)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if !drill.AllPassed(result.Checks) {
		t.Fatalf("expected passing checks: %+v", result.Checks)
	}
	if got := result.Tables["public.widgets"]; got != 3 {
		t.Fatalf("widgets rows = %d, want 3", got)
	}
	if got := result.Tables["public.gadgets"]; got != 2 {
		t.Fatalf("gadgets rows = %d, want 2", got)
	}
	if result.TableCount != 2 {
		t.Fatalf("table count = %d, want 2", result.TableCount)
	}
	if !drill.ValidDatabaseName(result.DatabaseName) {
		t.Fatalf("unexpected database name %q", result.DatabaseName)
	}

	var remaining int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM pg_database WHERE datname = $1", result.DatabaseName).Scan(&remaining); err != nil {
		t.Fatalf("inspect databases: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("ephemeral database %s was not dropped", result.DatabaseName)
	}
}

func integrationSuffix(t *testing.T) string {
	t.Helper()
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(buf)
}

func replaceIntegrationDatabase(t *testing.T, dsn, database string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	u.Path = "/" + database
	return u.String()
}

func dropIntegrationDatabase(t *testing.T, adminDSN, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Logf("drop database %s: connect: %v", name, err)
		return
	}
	defer func() { _ = admin.Close(context.Background()) }()

	_, _ = admin.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, name)
	_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize())
}

func integrationPort(port uint16) string {
	if port == 0 {
		return "5432"
	}
	return strconv.Itoa(int(port))
}

func integrationSSLMode(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return "disable"
	}
	if mode := u.Query().Get("sslmode"); mode != "" {
		return mode
	}
	return "disable"
}
