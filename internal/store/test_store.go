package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"studyroom/internal/models"
)

var ErrNotFound = errors.New("not found")

type TestRecord struct {
	ID            string
	Title         string
	Subject       string
	Description   string
	SchemaVersion string
	Definition    models.TestDefinition
	EditTokenHash string
	IsPublic      bool
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

type TestSummary struct {
	ID            string
	Title         string
	Subject       string
	Description   string
	SectionCount  int
	QuestionCount int
	DurationSec   int
	IsPublic      bool
	CreatedAt     time.Time
}

type SoloAttempt struct {
	ID          string
	TestID      string
	TakerName   string
	AnswersJSON string
	Score       float64
	MaxScore    float64
	StartedAt   time.Time
	CompletedAt time.Time
}

type TestStore struct {
	db sqlWrap
}

func NewTestStore(conn *sql.DB) *TestStore {
	return &TestStore{db: wrapDB(conn)}
}

func (s *TestStore) Create(ctx context.Context, customID string, def models.TestDefinition, editTokenHash string, isPublic bool) (TestRecord, error) {
	id := strings.TrimSpace(customID)
	if id == "" {
		tok, err := models.RandomToken(5)
		if err != nil {
			return TestRecord{}, err
		}
		id = "t_" + tok
	}
	rawJSON, err := json.Marshal(def)
	if err != nil {
		return TestRecord{}, err
	}
	now := time.Now().UTC()
	pubInt := 0
	if isPublic {
		pubInt = 1
	}
	_, err = s.db.exec(
		ctx,
		`INSERT INTO tests (id, title, subject, description, schema_version, definition_json, edit_token_hash, is_public, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, def.Title, def.Subject, def.Description, def.SchemaVersion, string(rawJSON), editTokenHash, pubInt, now, now,
	)
	if err != nil {
		return TestRecord{}, fmt.Errorf("insert test: %w", err)
	}
	return TestRecord{
		ID:            id,
		Title:         def.Title,
		Subject:       def.Subject,
		Description:   def.Description,
		SchemaVersion: def.SchemaVersion,
		Definition:    def,
		EditTokenHash: editTokenHash,
		IsPublic:      isPublic,
		CreatedAt:     now,
		UpdatedAt:     now,
	}, nil
}

func (s *TestStore) GetByID(ctx context.Context, id string) (TestRecord, error) {
	var rec TestRecord
	var defJSON string
	var pubInt int
	err := s.db.row(
		ctx,
		`SELECT id, title, subject, description, schema_version, definition_json, edit_token_hash, is_public, created_at, updated_at
		 FROM tests WHERE id = ?`,
		id,
	).Scan(&rec.ID, &rec.Title, &rec.Subject, &rec.Description, &rec.SchemaVersion, &defJSON, &rec.EditTokenHash, &pubInt, &rec.CreatedAt, &rec.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return TestRecord{}, ErrNotFound
	}
	if err != nil {
		return TestRecord{}, fmt.Errorf("query test: %w", err)
	}
	rec.IsPublic = pubInt == 1
	if err := json.Unmarshal([]byte(defJSON), &rec.Definition); err != nil {
		return TestRecord{}, fmt.Errorf("unmarshal test definition: %w", err)
	}
	return rec, nil
}

func (s *TestStore) Update(ctx context.Context, id string, def models.TestDefinition, isPublic bool) error {
	rawJSON, err := json.Marshal(def)
	if err != nil {
		return err
	}
	pubInt := 0
	if isPublic {
		pubInt = 1
	}
	res, err := s.db.exec(
		ctx,
		`UPDATE tests SET title=?, subject=?, description=?, schema_version=?, definition_json=?, is_public=?, updated_at=? WHERE id=?`,
		def.Title, def.Subject, def.Description, def.SchemaVersion, string(rawJSON), pubInt, time.Now().UTC(), id,
	)
	if err != nil {
		return fmt.Errorf("update test: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *TestStore) ListPublic(ctx context.Context, query string) ([]TestSummary, error) {
	q := strings.TrimSpace(query)
	sqlStr := `SELECT id, title, subject, description, definition_json, is_public, created_at FROM tests WHERE is_public = 1`
	var args []any
	if q != "" {
		like := "%" + q + "%"
		sqlStr += ` AND (LOWER(title) LIKE LOWER(?) OR LOWER(subject) LIKE LOWER(?) OR LOWER(description) LIKE LOWER(?))`
		args = append(args, like, like, like)
	}
	sqlStr += ` ORDER BY created_at DESC LIMIT 100`
	return s.scanSummaries(ctx, sqlStr, args...)
}

func (s *TestStore) ListByIDs(ctx context.Context, ids []string) ([]TestSummary, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	sqlStr := fmt.Sprintf(
		`SELECT id, title, subject, description, definition_json, is_public, created_at FROM tests WHERE id IN (%s) ORDER BY updated_at DESC`,
		strings.Join(placeholders, ","),
	)
	return s.scanSummaries(ctx, sqlStr, args...)
}

func (s *TestStore) scanSummaries(ctx context.Context, sqlStr string, args ...any) ([]TestSummary, error) {
	rows, err := s.db.query(ctx, sqlStr, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TestSummary
	for rows.Next() {
		var item TestSummary
		var defJSON string
		var pubInt int
		if err := rows.Scan(&item.ID, &item.Title, &item.Subject, &item.Description, &defJSON, &pubInt, &item.CreatedAt); err != nil {
			return nil, err
		}
		item.IsPublic = pubInt == 1
		var def models.TestDefinition
		if err := json.Unmarshal([]byte(defJSON), &def); err == nil {
			item.SectionCount = len(def.Sections)
			item.QuestionCount = def.TotalQuestions()
			item.DurationSec = def.TotalDurationSeconds()
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *TestStore) SaveSoloAttempt(ctx context.Context, a SoloAttempt) error {
	if a.ID == "" {
		tok, err := models.RandomToken(8)
		if err != nil {
			return err
		}
		a.ID = tok
	}
	if a.StartedAt.IsZero() {
		a.StartedAt = time.Now().UTC()
	}
	if a.CompletedAt.IsZero() {
		a.CompletedAt = time.Now().UTC()
	}
	_, err := s.db.exec(
		ctx,
		`INSERT INTO solo_attempts (id, test_id, taker_name, answers_json, score, max_score, started_at, completed_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.TestID, a.TakerName, a.AnswersJSON, a.Score, a.MaxScore, a.StartedAt, a.CompletedAt,
	)
	return err
}
