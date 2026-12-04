package drill

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/MD2SA/backup-manager/internal/backup"
	"github.com/MD2SA/backup-manager/internal/config"
	"github.com/jackc/pgx/v5"
)

// databasePrefix namespaces every ephemeral drill database. Cleanup and drop
// guards refuse to touch anything outside this namespace.
const databasePrefix = "bm_drill_"

// AdminConfig is the connection used to create and drop ephemeral databases.
// It points at the target server and an existing database (the target itself)
// because a maintenance database is not guaranteed to exist on managed
// providers.
type AdminConfig struct {
	Host     string
	Port     string
	User     string
	Password string
	SSLMode  string
	Database string
}

// NewAdminConfig builds the drill connection from the target settings. When a
// dedicated restore user is configured, it is used because creating databases
// requires CREATEDB.
func NewAdminConfig(cfg config.Config) AdminConfig {
	admin := AdminConfig{
		Host:     cfg.TargetDB.Host,
		Port:     cfg.TargetDB.Port,
		User:     cfg.TargetDB.User,
		Password: cfg.TargetDB.Password,
		SSLMode:  cfg.TargetDB.SSLMode,
		Database: cfg.TargetDB.DBName,
	}
	if cfg.TargetDB.RestoreUser != "" {
		admin.User = cfg.TargetDB.RestoreUser
		admin.Password = cfg.TargetDB.RestorePassword
	}
	return admin
}

func (a AdminConfig) DSN() string {
	u := &url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(a.User, a.Password),
		Host:   net.JoinHostPort(a.Host, a.Port),
		Path:   "/" + a.Database,
	}
	q := u.Query()
	q.Set("sslmode", a.SSLMode)
	u.RawQuery = q.Encode()
	return u.String()
}

// NewDatabaseName returns a unique ephemeral database name.
func NewDatabaseName() (string, error) {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate drill database name: %w", err)
	}
	return databasePrefix + hex.EncodeToString(buf), nil
}

func ValidDatabaseName(name string) bool {
	if !strings.HasPrefix(name, databasePrefix) || len(name) == len(databasePrefix) {
		return false
	}
	for _, r := range name[len(databasePrefix):] {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

func connect(ctx context.Context, admin AdminConfig) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, admin.DSN())
	if err != nil {
		return nil, fmt.Errorf("connect to target server: %w", err)
	}
	return conn, nil
}

// CreateDatabase creates the ephemeral database used by a drill. It first
// checks that the configured user may create databases and returns an
// actionable error when it cannot.
func CreateDatabase(ctx context.Context, admin AdminConfig, name string) error {
	if !ValidDatabaseName(name) {
		return fmt.Errorf("refusing to create database %q: name must start with %q", name, databasePrefix)
	}

	conn, err := connect(ctx, admin)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()

	var canCreate bool
	if err := conn.QueryRow(ctx, "SELECT rolcreatedb FROM pg_roles WHERE rolname = current_user").Scan(&canCreate); err != nil {
		return fmt.Errorf("inspect drill role privileges: %w", err)
	}
	if !canCreate {
		return fmt.Errorf(
			"drill user %q cannot create databases; grant CREATEDB to the restore user or use a dedicated drill role",
			admin.User,
		)
	}

	quoted := pgx.Identifier{name}.Sanitize()
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		return fmt.Errorf("create drill database: %w", err)
	}
	return nil
}

// DropDatabase removes an ephemeral drill database. It is idempotent, so a
// failed drill never leaves a database behind.
func DropDatabase(ctx context.Context, admin AdminConfig, name string) error {
	if !ValidDatabaseName(name) {
		return fmt.Errorf("refusing to drop database %q: name must start with %q", name, databasePrefix)
	}

	conn, err := connect(ctx, admin)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()

	quoted := pgx.Identifier{name}.Sanitize()
	if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+quoted+" WITH (FORCE)"); err != nil {
		return fmt.Errorf("drop drill database: %w", err)
	}
	return nil
}

// InspectTables returns the exact row count of every user table in the
// restored database. Partition children are excluded so rows are counted once
// through their partitioned parent.
func InspectTables(ctx context.Context, target backup.RestoreTarget) (map[string]int64, error) {
	conn, err := pgx.Connect(ctx, target.DSN())
	if err != nil {
		return nil, fmt.Errorf("connect to restored database: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()

	rows, err := conn.Query(ctx, tableCountsQuery)
	if err != nil {
		return nil, fmt.Errorf("list restored tables: %w", err)
	}
	defer rows.Close()

	tables := make(map[string]int64)
	for rows.Next() {
		var schema, name string
		var count int64
		if err := rows.Scan(&schema, &name, &count); err != nil {
			return nil, fmt.Errorf("read table count: %w", err)
		}
		tables[schema+"."+name] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read table counts: %w", err)
	}
	return tables, nil
}

// CleanupOrphaned drops drill databases left behind by a crash. It only
// considers names in the drill namespace.
func CleanupOrphaned(ctx context.Context, admin AdminConfig) ([]string, error) {
	conn, err := connect(ctx, admin)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.Background()) }()

	rows, err := conn.Query(ctx,
		"SELECT datname FROM pg_database WHERE datname LIKE $1 ORDER BY datname",
		databasePrefix+"%",
	)
	if err != nil {
		return nil, fmt.Errorf("list orphaned drill databases: %w", err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read orphaned drill database: %w", err)
		}
		if ValidDatabaseName(name) {
			names = append(names, name)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list orphaned drill databases: %w", err)
	}

	for _, name := range names {
		quoted := pgx.Identifier{name}.Sanitize()
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+quoted+" WITH (FORCE)"); err != nil {
			return names, fmt.Errorf("drop orphaned drill database %s: %w", name, err)
		}
	}
	return names, nil
}

// Partitioned parents are counted once; their children are excluded. Views,
// materialized views and sequences do not hold backup data and are ignored.
const tableCountsQuery = `SELECT n.nspname, c.relname,
       (xpath('/row/c/text()',
              query_to_xml(format('SELECT count(*) AS c FROM %I.%I', n.nspname, c.relname),
                           false, true, '')))[1]::text::bigint
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
  AND c.relkind IN ('r', 'p')
  AND NOT c.relispartition
ORDER BY 1, 2`
