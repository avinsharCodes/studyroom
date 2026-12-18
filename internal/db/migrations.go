package db

import (
	"database/sql"
	"fmt"
)

const sqliteSchemaSQL = `
CREATE TABLE IF NOT EXISTS tests (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    subject TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    schema_version TEXT NOT NULL DEFAULT '1.0',
    definition_json TEXT NOT NULL,
    edit_token_hash TEXT NOT NULL,
    owner_user_id TEXT,
    is_public INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL
);

CREATE TABLE IF NOT EXISTS rooms (
    code TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    mode TEXT NOT NULL CHECK (mode IN ('screen', 'test')),
    phase TEXT NOT NULL CHECK (phase IN ('lobby', 'active', 'revealed')),
    pin_hash TEXT NOT NULL,
    host_token_hash TEXT NOT NULL,
    auto_admit INTEGER NOT NULL DEFAULT 0,
    presenter_participant_id TEXT NOT NULL DEFAULT '',
    active_test_id TEXT REFERENCES tests(id) ON DELETE SET NULL,
    active_section_index INTEGER NOT NULL DEFAULT 0,
    sheet_config_json TEXT NOT NULL,
    doc_files_json TEXT NOT NULL DEFAULT '[]',
    timer_ends_at DATETIME,
    is_closed INTEGER NOT NULL DEFAULT 0,
    closed_at DATETIME,
    owner_user_id TEXT,
    round_number INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL
);

CREATE TABLE IF NOT EXISTS room_participants (
    id TEXT PRIMARY KEY,
    room_code TEXT NOT NULL REFERENCES rooms(code) ON DELETE CASCADE,
    display_name TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('host', 'member')),
    status TEXT NOT NULL CHECK (status IN ('pending', 'admitted', 'denied', 'kicked')),
    session_token_hash TEXT NOT NULL,
    last_seen_at DATETIME NOT NULL,
    created_at DATETIME NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_room_participants_room_session
    ON room_participants(room_code, session_token_hash);

CREATE TABLE IF NOT EXISTS room_submissions (
    id TEXT PRIMARY KEY,
    room_code TEXT NOT NULL REFERENCES rooms(code) ON DELETE CASCADE,
    round_number INTEGER NOT NULL,
    participant_id TEXT NOT NULL REFERENCES room_participants(id) ON DELETE CASCADE,
    question_key TEXT NOT NULL,
    answer_value TEXT NOT NULL,
    is_marked_submitted INTEGER NOT NULL DEFAULT 0,
    is_correct INTEGER,
    updated_at DATETIME NOT NULL,
    UNIQUE(room_code, round_number, participant_id, question_key)
);

CREATE INDEX IF NOT EXISTS idx_room_submissions_lookup
    ON room_submissions(room_code, round_number, participant_id);

CREATE TABLE IF NOT EXISTS solo_attempts (
    id TEXT PRIMARY KEY,
    test_id TEXT NOT NULL REFERENCES tests(id) ON DELETE CASCADE,
    taker_name TEXT NOT NULL,
    answers_json TEXT NOT NULL,
    score REAL NOT NULL,
    max_score REAL NOT NULL,
    started_at DATETIME NOT NULL,
    completed_at DATETIME NOT NULL
);
`

const pgSchemaSQL = `
CREATE TABLE IF NOT EXISTS tests (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    subject TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    schema_version TEXT NOT NULL DEFAULT '1.0',
    definition_json TEXT NOT NULL,
    edit_token_hash TEXT NOT NULL,
    owner_user_id TEXT,
    is_public INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS rooms (
    code TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    mode TEXT NOT NULL CHECK (mode IN ('screen', 'test')),
    phase TEXT NOT NULL CHECK (phase IN ('lobby', 'active', 'revealed')),
    pin_hash TEXT NOT NULL,
    host_token_hash TEXT NOT NULL,
    auto_admit INTEGER NOT NULL DEFAULT 0,
    presenter_participant_id TEXT NOT NULL DEFAULT '',
    active_test_id TEXT REFERENCES tests(id) ON DELETE SET NULL,
    active_section_index INTEGER NOT NULL DEFAULT 0,
    sheet_config_json TEXT NOT NULL,
    doc_files_json TEXT NOT NULL DEFAULT '[]',
    timer_ends_at TIMESTAMPTZ,
    is_closed INTEGER NOT NULL DEFAULT 0,
    closed_at TIMESTAMPTZ,
    owner_user_id TEXT,
    round_number INTEGER NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ NOT NULL
);

ALTER TABLE rooms ADD COLUMN IF NOT EXISTS is_closed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE rooms ADD COLUMN IF NOT EXISTS closed_at TIMESTAMPTZ;
ALTER TABLE rooms ADD COLUMN IF NOT EXISTS doc_files_json TEXT NOT NULL DEFAULT '[]';

CREATE TABLE IF NOT EXISTS room_participants (
    id TEXT PRIMARY KEY,
    room_code TEXT NOT NULL REFERENCES rooms(code) ON DELETE CASCADE,
    display_name TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('host', 'member')),
    status TEXT NOT NULL CHECK (status IN ('pending', 'admitted', 'denied', 'kicked')),
    session_token_hash TEXT NOT NULL,
    last_seen_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_room_participants_room_session
    ON room_participants(room_code, session_token_hash);

CREATE TABLE IF NOT EXISTS room_submissions (
    id TEXT PRIMARY KEY,
    room_code TEXT NOT NULL REFERENCES rooms(code) ON DELETE CASCADE,
    round_number INTEGER NOT NULL,
    participant_id TEXT NOT NULL REFERENCES room_participants(id) ON DELETE CASCADE,
    question_key TEXT NOT NULL,
    answer_value TEXT NOT NULL,
    is_marked_submitted INTEGER NOT NULL DEFAULT 0,
    is_correct INTEGER,
    updated_at TIMESTAMPTZ NOT NULL,
    UNIQUE(room_code, round_number, participant_id, question_key)
);

CREATE INDEX IF NOT EXISTS idx_room_submissions_lookup
    ON room_submissions(room_code, round_number, participant_id);

CREATE TABLE IF NOT EXISTS solo_attempts (
    id TEXT PRIMARY KEY,
    test_id TEXT NOT NULL REFERENCES tests(id) ON DELETE CASCADE,
    taker_name TEXT NOT NULL,
    answers_json TEXT NOT NULL,
    score DOUBLE PRECISION NOT NULL,
    max_score DOUBLE PRECISION NOT NULL,
    started_at TIMESTAMPTZ NOT NULL,
    completed_at TIMESTAMPTZ NOT NULL
);
`

// Migrate applies the idempotent SQLite schema.
func Migrate(conn *sql.DB) error {
	if _, err := conn.Exec(sqliteSchemaSQL); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	for _, col := range []struct {
		name string
		def  string
	}{
		{name: "is_closed", def: "INTEGER NOT NULL DEFAULT 0"},
		{name: "closed_at", def: "DATETIME"},
		{name: "doc_files_json", def: "TEXT NOT NULL DEFAULT '[]'"},
	} {
		var cnt int
		if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('rooms') WHERE name = ?`, col.name).Scan(&cnt); err != nil {
			return fmt.Errorf("inspect rooms.%s: %w", col.name, err)
		}
		if cnt == 0 {
			if _, err := conn.Exec(fmt.Sprintf(`ALTER TABLE rooms ADD COLUMN %s %s`, col.name, col.def)); err != nil {
				return fmt.Errorf("add rooms.%s: %w", col.name, err)
			}
		}
	}
	return nil
}

// MigratePG applies the idempotent Postgres schema on Neon.
func MigratePG(conn *sql.DB) error {
	if _, err := conn.Exec(pgSchemaSQL); err != nil {
		return fmt.Errorf("apply pg migrations: %w", err)
	}
	return nil
}
