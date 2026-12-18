package db_test

import (
	"path/filepath"
	"testing"

	"studyroom/internal/db"
)

func TestOpenAndMigrate_CreatesAllTablesAndEnforcesForeignKeys(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "studyroom.db")
	conn, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("db.Open failed: %v", err)
	}
	defer conn.Close()

	expectedTables := []string{
		"tests",
		"rooms",
		"room_participants",
		"room_submissions",
		"solo_attempts",
	}
	for _, tbl := range expectedTables {
		var name string
		err := conn.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&name)
		if err != nil {
			t.Fatalf("expected table %q to exist: %v", tbl, err)
		}
	}

	var fkEnabled int
	if err := conn.QueryRow(`PRAGMA foreign_keys;`).Scan(&fkEnabled); err != nil {
		t.Fatalf("PRAGMA foreign_keys query failed: %v", err)
	}
	if fkEnabled != 1 {
		t.Fatalf("expected PRAGMA foreign_keys=1, got %d", fkEnabled)
	}

	_, err = conn.Exec(
		`INSERT INTO room_participants (id, room_code, display_name, role, status, session_token_hash, last_seen_at, created_at)
		 VALUES ('p1', 'NO_SUCH_ROOM', 'Alice', 'member', 'pending', 'hash', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
	)
	if err == nil {
		t.Fatal("expected foreign key violation when inserting participant for nonexistent room_code, got nil")
	}

	// Verify idempotency: running Migrate a second time succeeds cleanly.
	if err := db.Migrate(conn); err != nil {
		t.Fatalf("second db.Migrate call failed: %v", err)
	}

	var isClosed int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('rooms') WHERE name='is_closed'`).Scan(&isClosed); err != nil || isClosed != 1 {
		t.Fatalf("expected rooms.is_closed column to exist, got count=%d err=%v", isClosed, err)
	}
	var docFiles int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('rooms') WHERE name='doc_files_json'`).Scan(&docFiles); err != nil || docFiles != 1 {
		t.Fatalf("expected rooms.doc_files_json column to exist, got count=%d err=%v", docFiles, err)
	}
}
