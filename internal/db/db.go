package db

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

// Open opens (or creates) the local SQLite database, configures WAL and foreign keys,
// and runs idempotent schema migrations.
func Open(path string) (*sql.DB, error) {
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}

	conn, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	conn.SetMaxOpenConns(1)

	pragmas := []string{
		`PRAGMA journal_mode = WAL;`,
		`PRAGMA foreign_keys = ON;`,
		`PRAGMA busy_timeout = 5000;`,
	}
	for _, p := range pragmas {
		if _, err := conn.Exec(p); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("exec pragma %q: %w", p, err)
		}
	}

	if err := Migrate(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// OpenDSN connects to Neon Postgres when dsn is non-empty, or falls back to local SQLite.
func OpenDSN(dsn, sqlitePath string) (*sql.DB, bool, error) {
	trimmed := strings.TrimSpace(dsn)
	if trimmed == "" {
		conn, err := Open(sqlitePath)
		return conn, false, err
	}

	pgCfg, err := pgx.ParseConfig(trimmed)
	if err != nil {
		return nil, true, fmt.Errorf("parse postgres dsn: %w", err)
	}
	// Simple protocol avoids PgBouncer/Neon pooler prepared statement errors across pooled connections.
	pgCfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol

	conn := stdlib.OpenDB(*pgCfg)
	conn.SetMaxOpenConns(10)
	conn.SetMaxIdleConns(2)
	conn.SetConnMaxLifetime(5 * time.Minute)

	if err := conn.Ping(); err != nil {
		_ = conn.Close()
		return nil, true, fmt.Errorf("ping postgres: %w", err)
	}
	if err := MigratePG(conn); err != nil {
		_ = conn.Close()
		return nil, true, err
	}
	return conn, true, nil
}
