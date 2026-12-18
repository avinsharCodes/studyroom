package store

import (
	"testing"
	"time"
)

// TestSQLWrap verifies Postgres placeholder translation and cross-dialect timestamp parsing.
func TestSQLWrap(t *testing.T) {
	in := `SELECT id FROM tests WHERE title = '?' AND is_public = ? AND id = ?`
	if got := rebindSQL(false, in); got != in {
		t.Fatalf("expected SQLite query untouched, got %q", got)
	}
	wantPG := `SELECT id FROM tests WHERE title = '?' AND is_public = $1 AND id = $2`
	if got := rebindSQL(true, in); got != wantPG {
		t.Fatalf("expected %q, got %q", wantPG, got)
	}

	now := time.Now().UTC().Truncate(time.Second)
	if !scanTime(now).Equal(now) {
		t.Fatalf("expected time.Time scan match")
	}
	if got := scanTime(now.Format(time.RFC3339)); !got.Equal(now) {
		t.Fatalf("expected RFC3339 string parse %v, got %v", now, got)
	}
}
