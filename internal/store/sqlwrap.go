package store

import (
	"context"
	"database/sql"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// sqlWrap wraps *sql.DB and translates ? placeholders to $N for Postgres.
type sqlWrap struct {
	db   *sql.DB
	isPG bool
}

// txWrap wraps *sql.Tx with automatic Postgres placeholder translation.
type txWrap struct {
	tx   *sql.Tx
	isPG bool
}

func wrapDB(conn *sql.DB) sqlWrap {
	return sqlWrap{db: conn, isPG: isPGConn(conn)}
}

// isPGConn checks whether the underlying SQL driver comes from pgx.
func isPGConn(conn *sql.DB) bool {
	if conn == nil || conn.Driver() == nil {
		return false
	}
	pkg := reflect.TypeOf(conn.Driver()).Elem().PkgPath()
	return strings.Contains(pkg, "pgx")
}

// rebindSQL converts ? bind markers outside single-quoted literals to $1, $2, ... when isPG is true.
func rebindSQL(isPG bool, q string) string {
	if !isPG || !strings.Contains(q, "?") {
		return q
	}
	var b strings.Builder
	b.Grow(len(q) + 16)
	inStr := false
	idx := 1
	for i := 0; i < len(q); i++ {
		c := q[i]
		if c == '\'' {
			b.WriteByte(c)
			if inStr && i+1 < len(q) && q[i+1] == '\'' {
				b.WriteByte(q[i+1])
				i++
				continue
			}
			inStr = !inStr
			continue
		}
		if c == '?' && !inStr {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(idx))
			idx++
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func (w sqlWrap) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return w.db.ExecContext(ctx, rebindSQL(w.isPG, q), args...)
}

func (w sqlWrap) query(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return w.db.QueryContext(ctx, rebindSQL(w.isPG, q), args...)
}

func (w sqlWrap) row(ctx context.Context, q string, args ...any) *sql.Row {
	return w.db.QueryRowContext(ctx, rebindSQL(w.isPG, q), args...)
}

func (w sqlWrap) begin(ctx context.Context) (txWrap, error) {
	tx, err := w.db.BeginTx(ctx, nil)
	return txWrap{tx: tx, isPG: w.isPG}, err
}

func (t txWrap) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return t.tx.ExecContext(ctx, rebindSQL(t.isPG, q), args...)
}

func (t txWrap) query(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return t.tx.QueryContext(ctx, rebindSQL(t.isPG, q), args...)
}

func (t txWrap) row(ctx context.Context, q string, args ...any) *sql.Row {
	return t.tx.QueryRowContext(ctx, rebindSQL(t.isPG, q), args...)
}

func (t txWrap) commit() error   { return t.tx.Commit() }
func (t txWrap) rollback() error { return t.tx.Rollback() }

// scanTime converts either Postgres time.Time or SQLite timestamp strings into UTC time.Time.
func scanTime(v any) time.Time {
	switch tv := v.(type) {
	case time.Time:
		return tv.UTC()
	case []byte:
		return parseTS(string(tv))
	case string:
		return parseTS(tv)
	default:
		return time.Time{}
	}
}

func parseTS(raw string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, strings.TrimSpace(raw)); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
