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

type CreateRoomInput struct {
	Title           string
	Mode            string // "screen" | "test"
	PIN             string
	AutoAdmit       bool
	HostName        string
	HostTokenHash   string
	HostSessionHash string
	Sheet           models.SheetConfig
	ActiveTestID    string
	DurationSeconds int
}

type RoomRecord struct {
	Code                   string
	Title                  string
	Mode                   string
	Phase                  string
	PINHash                string
	HostTokenHash          string
	AutoAdmit              bool
	PresenterParticipantID string
	ActiveTestID           string
	ActiveSectionIndex     int
	Sheet                  models.SheetConfig
	Docs                   []models.RoomDocFile
	TimerEndsAt            *time.Time
	RoundNumber            int
	IsClosed               bool
	ClosedAt               *time.Time
	CreatedAt              time.Time
}

type ParticipantRecord struct {
	ID               string
	RoomCode         string
	DisplayName      string
	Role             string
	Status           string
	SessionTokenHash string
	LastSeenAt       time.Time
	CreatedAt        time.Time
}

type SubmissionRecord struct {
	ID                string
	RoomCode          string
	RoundNumber       int
	ParticipantID     string
	QuestionKey       string
	AnswerValue       string
	IsMarkedSubmitted bool
	IsCorrect         *bool
	UpdatedAt         time.Time
}

type SubmissionStatus struct {
	AnsweredCount int
	IsLocked      bool
}

type RoundSummary struct {
	RoundNumber      int
	SubmittedAnswers int
	Participants     int
	LastUpdated      time.Time
}

type RoomStore struct {
	db sqlWrap
}

func NewRoomStore(conn *sql.DB) *RoomStore {
	return &RoomStore{db: wrapDB(conn)}
}

func (s *RoomStore) CreateRoom(ctx context.Context, in CreateRoomInput) (RoomRecord, ParticipantRecord, error) {
	code, err := models.RandomRoomCode()
	if err != nil {
		return RoomRecord{}, ParticipantRecord{}, err
	}
	hostID, err := models.RandomToken(8)
	if err != nil {
		return RoomRecord{}, ParticipantRecord{}, err
	}
	mode := in.Mode
	if mode != "test" {
		mode = "screen"
	}
	phase := "active"
	if mode == "test" && in.ActiveTestID == "" {
		phase = "lobby"
	}
	sheetJSON, err := json.Marshal(in.Sheet)
	if err != nil {
		return RoomRecord{}, ParticipantRecord{}, err
	}
	now := time.Now().UTC()
	var timerEnds *time.Time
	if in.DurationSeconds > 0 {
		t := now.Add(time.Duration(in.DurationSeconds) * time.Second)
		timerEnds = &t
	}
	autoInt := 0
	if in.AutoAdmit {
		autoInt = 1
	}
	var testIDArg any
	if strings.TrimSpace(in.ActiveTestID) != "" {
		testIDArg = strings.TrimSpace(in.ActiveTestID)
	}

	tx, err := s.db.begin(ctx)
	if err != nil {
		return RoomRecord{}, ParticipantRecord{}, err
	}
	defer func() { _ = tx.rollback() }()

	pinHash := models.HashPIN(code, in.PIN)
	_, err = tx.exec(
		ctx,
		`INSERT INTO rooms (code, title, mode, phase, pin_hash, host_token_hash, auto_admit, presenter_participant_id, active_test_id, active_section_index, sheet_config_json, timer_ends_at, round_number, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, 1, ?)`,
		code, strings.TrimSpace(in.Title), mode, phase, pinHash, in.HostTokenHash, autoInt, hostID, testIDArg, string(sheetJSON), timerEnds, now,
	)
	if err != nil {
		return RoomRecord{}, ParticipantRecord{}, fmt.Errorf("insert room: %w", err)
	}

	_, err = tx.exec(
		ctx,
		`INSERT INTO room_participants (id, room_code, display_name, role, status, session_token_hash, last_seen_at, created_at)
		 VALUES (?, ?, ?, 'host', 'admitted', ?, ?, ?)`,
		hostID, code, strings.TrimSpace(in.HostName), in.HostSessionHash, now, now,
	)
	if err != nil {
		return RoomRecord{}, ParticipantRecord{}, fmt.Errorf("insert host participant: %w", err)
	}

	if err := tx.commit(); err != nil {
		return RoomRecord{}, ParticipantRecord{}, err
	}

	return RoomRecord{
			Code:                   code,
			Title:                  strings.TrimSpace(in.Title),
			Mode:                   mode,
			Phase:                  phase,
			PINHash:                pinHash,
			HostTokenHash:          in.HostTokenHash,
			AutoAdmit:              in.AutoAdmit,
			PresenterParticipantID: hostID,
			ActiveTestID:           strings.TrimSpace(in.ActiveTestID),
			ActiveSectionIndex:     0,
			Sheet:                  in.Sheet,
			TimerEndsAt:            timerEnds,
			RoundNumber:            1,
			CreatedAt:              now,
		}, ParticipantRecord{
			ID:               hostID,
			RoomCode:         code,
			DisplayName:      strings.TrimSpace(in.HostName),
			Role:             "host",
			Status:           "admitted",
			SessionTokenHash: in.HostSessionHash,
			LastSeenAt:       now,
			CreatedAt:        now,
		}, nil
}

func (s *RoomStore) GetRoom(ctx context.Context, code string) (RoomRecord, error) {
	var r RoomRecord
	var autoInt, closedInt int
	var activeTest sql.NullString
	var sheetJSON, docsJSON string
	var timer, closedAt sql.NullTime
	err := s.db.row(
		ctx,
		`SELECT code, title, mode, phase, pin_hash, host_token_hash, auto_admit, presenter_participant_id, active_test_id, active_section_index, sheet_config_json, doc_files_json, timer_ends_at, is_closed, closed_at, round_number, created_at
		 FROM rooms WHERE code = ?`,
		strings.ToUpper(strings.TrimSpace(code)),
	).Scan(&r.Code, &r.Title, &r.Mode, &r.Phase, &r.PINHash, &r.HostTokenHash, &autoInt, &r.PresenterParticipantID, &activeTest, &r.ActiveSectionIndex, &sheetJSON, &docsJSON, &timer, &closedInt, &closedAt, &r.RoundNumber, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return RoomRecord{}, ErrNotFound
	}
	if err != nil {
		return RoomRecord{}, fmt.Errorf("get room: %w", err)
	}
	r.AutoAdmit = autoInt == 1
	r.IsClosed = closedInt == 1
	if activeTest.Valid {
		r.ActiveTestID = activeTest.String
	}
	if timer.Valid {
		t := timer.Time
		r.TimerEndsAt = &t
	}
	if closedAt.Valid {
		t := closedAt.Time
		r.ClosedAt = &t
	}
	if sheetJSON != "" {
		_ = json.Unmarshal([]byte(sheetJSON), &r.Sheet)
	}
	if docsJSON != "" {
		_ = json.Unmarshal([]byte(docsJSON), &r.Docs)
	}
	return r, nil
}

// SetRoomDocs updates the list of active temporary study files for a room.
func (s *RoomStore) SetRoomDocs(ctx context.Context, roomCode string, docs []models.RoomDocFile) error {
	if docs == nil {
		docs = []models.RoomDocFile{}
	}
	raw, err := json.Marshal(docs)
	if err != nil {
		return err
	}
	_, err = s.db.exec(ctx, `UPDATE rooms SET doc_files_json = ? WHERE code = ?`, string(raw), strings.ToUpper(strings.TrimSpace(roomCode)))
	return err
}

// ListRoomsWithDocs returns rooms that still have uploaded file references.
func (s *RoomStore) ListRoomsWithDocs(ctx context.Context) ([]RoomRecord, error) {
	rows, err := s.db.query(
		ctx,
		`SELECT code, is_closed, closed_at, created_at, doc_files_json
		 FROM rooms WHERE doc_files_json != '' AND doc_files_json != '[]'`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoomRecord
	for rows.Next() {
		var r RoomRecord
		var closedInt int
		var closedAt sql.NullTime
		var docsJSON string
		if err := rows.Scan(&r.Code, &closedInt, &closedAt, &r.CreatedAt, &docsJSON); err != nil {
			return nil, err
		}
		r.IsClosed = closedInt == 1
		if closedAt.Valid {
			t := closedAt.Time
			r.ClosedAt = &t
		}
		_ = json.Unmarshal([]byte(docsJSON), &r.Docs)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListOpenRooms returns all rooms that are still open along with creation time and docs.
func (s *RoomStore) ListOpenRooms(ctx context.Context) ([]RoomRecord, error) {
	rows, err := s.db.query(
		ctx,
		`SELECT code, title, created_at, doc_files_json
		 FROM rooms WHERE is_closed = 0`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoomRecord
	for rows.Next() {
		var r RoomRecord
		var docsJSON string
		if err := rows.Scan(&r.Code, &r.Title, &r.CreatedAt, &docsJSON); err != nil {
			return nil, err
		}
		if docsJSON != "" {
			_ = json.Unmarshal([]byte(docsJSON), &r.Docs)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *RoomStore) CloseRoom(ctx context.Context, roomCode string) error {
	now := time.Now().UTC()
	res, err := s.db.exec(
		ctx,
		`UPDATE rooms SET is_closed = 1, closed_at = ?, timer_ends_at = NULL WHERE code = ?`,
		now, strings.ToUpper(strings.TrimSpace(roomCode)),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *RoomStore) CreateOrRefreshParticipant(ctx context.Context, roomCode, name, status, sessionHash string) (ParticipantRecord, error) {
	code := strings.ToUpper(strings.TrimSpace(roomCode))
	now := time.Now().UTC()

	existing, err := s.GetParticipantBySession(ctx, code, sessionHash)
	if err == nil {
		// Kicked or denied stays blocked unless explicitly re-admitted by host; if already admitted, refresh name/seen.
		if existing.Status == "denied" || existing.Status == "kicked" {
			return existing, nil
		}
		_, err = s.db.exec(ctx, `UPDATE room_participants SET display_name=?, last_seen_at=? WHERE id=?`, strings.TrimSpace(name), now, existing.ID)
		if err != nil {
			return ParticipantRecord{}, err
		}
		existing.DisplayName = strings.TrimSpace(name)
		existing.LastSeenAt = now
		return existing, nil
	}

	id, err := models.RandomToken(8)
	if err != nil {
		return ParticipantRecord{}, err
	}
	_, err = s.db.exec(
		ctx,
		`INSERT INTO room_participants (id, room_code, display_name, role, status, session_token_hash, last_seen_at, created_at)
		 VALUES (?, ?, ?, 'member', ?, ?, ?, ?)`,
		id, code, strings.TrimSpace(name), status, sessionHash, now, now,
	)
	if err != nil {
		return ParticipantRecord{}, err
	}
	return ParticipantRecord{
		ID:               id,
		RoomCode:         code,
		DisplayName:      strings.TrimSpace(name),
		Role:             "member",
		Status:           status,
		SessionTokenHash: sessionHash,
		LastSeenAt:       now,
		CreatedAt:        now,
	}, nil
}

func (s *RoomStore) GetParticipantBySession(ctx context.Context, roomCode, sessionHash string) (ParticipantRecord, error) {
	var p ParticipantRecord
	err := s.db.row(
		ctx,
		`SELECT id, room_code, display_name, role, status, session_token_hash, last_seen_at, created_at
		 FROM room_participants WHERE room_code = ? AND session_token_hash = ?`,
		strings.ToUpper(strings.TrimSpace(roomCode)), sessionHash,
	).Scan(&p.ID, &p.RoomCode, &p.DisplayName, &p.Role, &p.Status, &p.SessionTokenHash, &p.LastSeenAt, &p.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ParticipantRecord{}, ErrNotFound
	}
	return p, err
}

func (s *RoomStore) GetHostParticipant(ctx context.Context, roomCode string) (ParticipantRecord, error) {
	var p ParticipantRecord
	err := s.db.row(
		ctx,
		`SELECT id, room_code, display_name, role, status, session_token_hash, last_seen_at, created_at
		 FROM room_participants WHERE room_code = ? AND role = 'host' LIMIT 1`,
		strings.ToUpper(strings.TrimSpace(roomCode)),
	).Scan(&p.ID, &p.RoomCode, &p.DisplayName, &p.Role, &p.Status, &p.SessionTokenHash, &p.LastSeenAt, &p.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ParticipantRecord{}, ErrNotFound
	}
	return p, err
}

func (s *RoomStore) ListParticipants(ctx context.Context, roomCode string) ([]ParticipantRecord, error) {
	rows, err := s.db.query(
		ctx,
		`SELECT id, room_code, display_name, role, status, session_token_hash, last_seen_at, created_at
		 FROM room_participants WHERE room_code = ? ORDER BY created_at ASC`,
		strings.ToUpper(strings.TrimSpace(roomCode)),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ParticipantRecord
	for rows.Next() {
		var p ParticipantRecord
		if err := rows.Scan(&p.ID, &p.RoomCode, &p.DisplayName, &p.Role, &p.Status, &p.SessionTokenHash, &p.LastSeenAt, &p.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *RoomStore) SetParticipantStatus(ctx context.Context, roomCode, participantID, status string) error {
	res, err := s.db.exec(
		ctx,
		`UPDATE room_participants SET status = ?, last_seen_at = ? WHERE room_code = ? AND id = ? AND role != 'host'`,
		status, time.Now().UTC(), strings.ToUpper(roomCode), participantID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *RoomStore) SetPresenter(ctx context.Context, roomCode, participantID string) error {
	_, err := s.db.exec(
		ctx,
		`UPDATE rooms SET presenter_participant_id = ? WHERE code = ?`,
		participantID, strings.ToUpper(roomCode),
	)
	return err
}

func (s *RoomStore) SetAutoAdmit(ctx context.Context, roomCode string, autoAdmit bool) error {
	val := 0
	if autoAdmit {
		val = 1
	}
	_, err := s.db.exec(ctx, `UPDATE rooms SET auto_admit = ? WHERE code = ?`, val, strings.ToUpper(roomCode))
	return err
}

func (s *RoomStore) UpdateSheetConfig(ctx context.Context, roomCode string, sheet models.SheetConfig, timerEnds *time.Time, setActive bool) error {
	sheetJSON, err := json.Marshal(sheet)
	if err != nil {
		return err
	}
	if setActive {
		_, err = s.db.exec(
			ctx,
			`UPDATE rooms SET mode = 'screen', phase = 'active', active_test_id = NULL, sheet_config_json = ?, timer_ends_at = ? WHERE code = ?`,
			string(sheetJSON), timerEnds, strings.ToUpper(roomCode),
		)
		return err
	}
	_, err = s.db.exec(
		ctx,
		`UPDATE rooms SET sheet_config_json = ?, timer_ends_at = ? WHERE code = ?`,
		string(sheetJSON), timerEnds, strings.ToUpper(roomCode),
	)
	return err
}

// SetTimer updates or clears timer_ends_at for a room.
func (s *RoomStore) SetTimer(ctx context.Context, roomCode string, endsAt *time.Time) error {
	_, err := s.db.exec(ctx, `UPDATE rooms SET timer_ends_at = ? WHERE code = ?`, endsAt, strings.ToUpper(strings.TrimSpace(roomCode)))
	return err
}

func (s *RoomStore) StartTestRound(ctx context.Context, roomCode, testID string, sectionDurationSec int) error {
	var timerEnds *time.Time
	if sectionDurationSec > 0 {
		t := time.Now().UTC().Add(time.Duration(sectionDurationSec) * time.Second)
		timerEnds = &t
	}
	_, err := s.db.exec(
		ctx,
		`UPDATE rooms SET mode = 'test', phase = 'active', active_test_id = ?, active_section_index = 0, timer_ends_at = ? WHERE code = ?`,
		testID, timerEnds, strings.ToUpper(roomCode),
	)
	return err
}

func (s *RoomStore) StartNextRound(ctx context.Context, roomCode, mode, testID string, sheet models.SheetConfig, durationSec int) error {
	sheetJSON, err := json.Marshal(sheet)
	if err != nil {
		return err
	}
	var timerEnds *time.Time
	if durationSec > 0 {
		t := time.Now().UTC().Add(time.Duration(durationSec) * time.Second)
		timerEnds = &t
	}
	var testArg any
	if strings.TrimSpace(testID) != "" {
		testArg = strings.TrimSpace(testID)
	}
	_, err = s.db.exec(
		ctx,
		`UPDATE rooms SET mode = ?, phase = 'active', active_test_id = ?, active_section_index = 0, sheet_config_json = ?, timer_ends_at = ?, round_number = round_number + 1 WHERE code = ?`,
		mode, testArg, string(sheetJSON), timerEnds, strings.ToUpper(roomCode),
	)
	return err
}

var ErrAnswerLocked = errors.New("answer already locked for this question")

func (s *RoomStore) UpsertAnswer(ctx context.Context, roomCode string, round int, participantID, qKey, value string, lock bool, lockOnSelect bool) error {
	code := strings.ToUpper(strings.TrimSpace(roomCode))
	trimmed := strings.TrimSpace(value)
	if lockOnSelect {
		var existing string
		err := s.db.row(
			ctx,
			`SELECT answer_value FROM room_submissions WHERE room_code = ? AND round_number = ? AND participant_id = ? AND question_key = ?`,
			code, round, participantID, qKey,
		).Scan(&existing)
		if err == nil && strings.TrimSpace(existing) != "" {
			if trimmed != strings.TrimSpace(existing) {
				return ErrAnswerLocked
			}
			return nil
		}
	}
	id, err := models.RandomToken(8)
	if err != nil {
		return err
	}
	lockInt := 0
	if lock {
		lockInt = 1
	}
	_, err = s.db.exec(
		ctx,
		`INSERT INTO room_submissions (id, room_code, round_number, participant_id, question_key, answer_value, is_marked_submitted, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(room_code, round_number, participant_id, question_key)
		 DO UPDATE SET answer_value = excluded.answer_value, is_marked_submitted = CASE WHEN excluded.is_marked_submitted > room_submissions.is_marked_submitted THEN excluded.is_marked_submitted ELSE room_submissions.is_marked_submitted END, updated_at = excluded.updated_at`,
		id, code, round, participantID, qKey, trimmed, lockInt, time.Now().UTC(),
	)
	return err
}

// MarkParticipantSubmitted locks a participant's round answers, inserting a sentinel when none exist yet.
func (s *RoomStore) MarkParticipantSubmitted(ctx context.Context, roomCode string, round int, participantID string) error {
	code := strings.ToUpper(strings.TrimSpace(roomCode))
	now := time.Now().UTC()
	res, err := s.db.exec(
		ctx,
		`UPDATE room_submissions SET is_marked_submitted = 1, updated_at = ? WHERE room_code = ? AND round_number = ? AND participant_id = ?`,
		now, code, round, participantID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	id, err := models.RandomToken(8)
	if err != nil {
		return err
	}
	_, err = s.db.exec(
		ctx,
		`INSERT INTO room_submissions (id, room_code, round_number, participant_id, question_key, answer_value, is_marked_submitted, updated_at)
		 VALUES (?, ?, ?, ?, '__submitted__', '', 1, ?)
		 ON CONFLICT(room_code, round_number, participant_id, question_key)
		 DO UPDATE SET is_marked_submitted = 1, updated_at = excluded.updated_at`,
		id, code, round, participantID, now,
	)
	return err
}

// GetVisibleAnswers enforces blind privacy: before phase == "revealed", ONLY viewerID's own rows are returned.
func (s *RoomStore) GetVisibleAnswers(ctx context.Context, roomCode string, round int, viewerID, phase string) ([]SubmissionRecord, error) {
	return s.GetVisibleAnswersForRound(ctx, roomCode, round, viewerID, phase, models.SheetConfig{})
}

// GetVisibleAnswersForRound enforces blind privacy for both end-of-test reveal and per-question reveal.
func (s *RoomStore) GetVisibleAnswersForRound(ctx context.Context, roomCode string, round int, viewerID, phase string, sheet models.SheetConfig) ([]SubmissionRecord, error) {
	code := strings.ToUpper(strings.TrimSpace(roomCode))
	if phase == "revealed" {
		rows, err := s.db.query(
			ctx,
			`SELECT id, room_code, round_number, participant_id, question_key, answer_value, is_marked_submitted, is_correct, updated_at
			 FROM room_submissions WHERE room_code = ? AND round_number = ?`,
			code, round,
		)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		return scanSubmissions(rows)
	}

	rows, err := s.db.query(
		ctx,
		`SELECT id, room_code, round_number, participant_id, question_key, answer_value, is_marked_submitted, is_correct, updated_at
		 FROM room_submissions WHERE room_code = ? AND round_number = ?`,
		code, round,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all, err := scanSubmissions(rows)
	if err != nil {
		return nil, err
	}
	perQ := sheet.RevealMode == models.RevealPerQuestion
	out := make([]SubmissionRecord, 0, len(all))
	for _, sub := range all {
		if sub.ParticipantID == viewerID || (perQ && sheet.RevealedQuestions != nil && sheet.RevealedQuestions[sub.QuestionKey]) {
			out = append(out, sub)
		}
	}
	return out, nil
}

func (s *RoomStore) RevealQuestion(ctx context.Context, roomCode string, qKey string) error {
	code := strings.ToUpper(strings.TrimSpace(roomCode))
	tx, err := s.db.begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.rollback() }()

	var sheetJSON string
	var round int
	if err := tx.row(ctx, `SELECT round_number, sheet_config_json FROM rooms WHERE code = ?`, code).Scan(&round, &sheetJSON); err != nil {
		return err
	}
	var sheet models.SheetConfig
	if err := json.Unmarshal([]byte(sheetJSON), &sheet); err != nil {
		return err
	}
	if sheet.RevealedQuestions == nil {
		sheet.RevealedQuestions = make(map[string]bool)
	}
	sheet.RevealedQuestions[qKey] = true
	updatedJSON, err := json.Marshal(sheet)
	if err != nil {
		return err
	}
	if _, err := tx.exec(ctx, `UPDATE rooms SET sheet_config_json = ? WHERE code = ?`, string(updatedJSON), code); err != nil {
		return err
	}
	if strings.TrimSpace(sheet.AnswerKey[qKey]) != "" {
		if err := gradeSingleQuestionTx(ctx, tx, code, round, sheet, qKey); err != nil {
			return err
		}
	}
	return tx.commit()
}

func (s *RoomStore) AdvanceQuestion(ctx context.Context, roomCode string) error {
	code := strings.ToUpper(strings.TrimSpace(roomCode))
	tx, err := s.db.begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.rollback() }()

	var sheetJSON string
	if err := tx.row(ctx, `SELECT sheet_config_json FROM rooms WHERE code = ?`, code).Scan(&sheetJSON); err != nil {
		return err
	}
	var sheet models.SheetConfig
	if err := json.Unmarshal([]byte(sheetJSON), &sheet); err != nil {
		return err
	}
	if sheet.ActiveQuestionIndex+1 < len(sheet.Questions) {
		sheet.ActiveQuestionIndex++
	}
	updatedJSON, err := json.Marshal(sheet)
	if err != nil {
		return err
	}
	if _, err := tx.exec(ctx, `UPDATE rooms SET sheet_config_json = ? WHERE code = ?`, string(updatedJSON), code); err != nil {
		return err
	}
	return tx.commit()
}

func (s *RoomStore) ApplyQuestionAnswerKey(ctx context.Context, roomCode string, round int, qKey, official string) error {
	code := strings.ToUpper(strings.TrimSpace(roomCode))
	tx, err := s.db.begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.rollback() }()

	var sheetJSON string
	if err := tx.row(ctx, `SELECT sheet_config_json FROM rooms WHERE code = ?`, code).Scan(&sheetJSON); err != nil {
		return err
	}
	var sheet models.SheetConfig
	if err := json.Unmarshal([]byte(sheetJSON), &sheet); err != nil {
		return err
	}
	if sheet.AnswerKey == nil {
		sheet.AnswerKey = make(map[string]string)
	}
	trimmed := strings.TrimSpace(official)
	if trimmed == "" {
		delete(sheet.AnswerKey, qKey)
	} else {
		sheet.AnswerKey[qKey] = trimmed
	}
	updatedJSON, err := json.Marshal(sheet)
	if err != nil {
		return err
	}
	if _, err := tx.exec(ctx, `UPDATE rooms SET sheet_config_json = ? WHERE code = ?`, string(updatedJSON), code); err != nil {
		return err
	}
	if err := gradeSingleQuestionTx(ctx, tx, code, round, sheet, qKey); err != nil {
		return err
	}
	return tx.commit()
}

func (s *RoomStore) GetQuestionAnsweredMap(ctx context.Context, roomCode string, round int, qKey string) (map[string]bool, error) {
	rows, err := s.db.query(
		ctx,
		`SELECT participant_id FROM room_submissions WHERE room_code = ? AND round_number = ? AND question_key = ? AND TRIM(answer_value) != ''`,
		strings.ToUpper(strings.TrimSpace(roomCode)), round, qKey,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var pid string
		if err := rows.Scan(&pid); err != nil {
			return nil, err
		}
		out[pid] = true
	}
	return out, rows.Err()
}

func gradeSingleQuestionTx(ctx context.Context, tx txWrap, roomCode string, round int, sheet models.SheetConfig, qKey string) error {
	var sq models.SheetQuestion
	found := false
	for _, q := range sheet.Questions {
		if q.Key == qKey {
			sq = q
			found = true
			break
		}
	}
	if !found {
		return nil
	}
	official := strings.TrimSpace(sheet.AnswerKey[qKey])
	rows, err := tx.query(
		ctx,
		`SELECT id, answer_value FROM room_submissions WHERE room_code = ? AND round_number = ? AND question_key = ?`,
		roomCode, round, qKey,
	)
	if err != nil {
		return err
	}
	type item struct{ id, val string }
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.val); err != nil {
			rows.Close()
			return err
		}
		items = append(items, it)
	}
	rows.Close()
	for _, it := range items {
		var gradeVal any = nil
		if official != "" && strings.TrimSpace(it.val) != "" {
			hasKey, correct := models.GradeSheetSubmission(sq, official, it.val)
			if hasKey {
				if correct {
					gradeVal = 1
				} else {
					gradeVal = 0
				}
			}
		}
		if _, err := tx.exec(ctx, `UPDATE room_submissions SET is_correct = ? WHERE id = ?`, gradeVal, it.id); err != nil {
			return err
		}
	}
	return nil
}

func (s *RoomStore) GetSubmissionStatuses(ctx context.Context, roomCode string, round int) (map[string]SubmissionStatus, error) {
	rows, err := s.db.query(
		ctx,
		`SELECT participant_id, SUM(CASE WHEN TRIM(answer_value) != '' THEN 1 ELSE 0 END), MAX(is_marked_submitted)
		 FROM room_submissions WHERE room_code = ? AND round_number = ? GROUP BY participant_id`,
		strings.ToUpper(roomCode), round,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]SubmissionStatus)
	for rows.Next() {
		var pid string
		var cnt int
		var locked int
		if err := rows.Scan(&pid, &cnt, &locked); err != nil {
			return nil, err
		}
		out[pid] = SubmissionStatus{AnsweredCount: cnt, IsLocked: locked == 1}
	}
	return out, rows.Err()
}

func (s *RoomStore) RevealRound(ctx context.Context, roomCode string, testDef *models.TestDefinition) error {
	code := strings.ToUpper(strings.TrimSpace(roomCode))
	tx, err := s.db.begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.rollback() }()

	var mode, sheetJSON string
	var round int
	if err := tx.row(ctx, `SELECT mode, round_number, sheet_config_json FROM rooms WHERE code = ?`, code).Scan(&mode, &round, &sheetJSON); err != nil {
		return err
	}

	var sheet models.SheetConfig
	_ = json.Unmarshal([]byte(sheetJSON), &sheet)

	if err := gradeRoundTx(ctx, tx, code, round, mode, sheet, testDef); err != nil {
		return err
	}

	if _, err := tx.exec(ctx, `UPDATE rooms SET phase = 'revealed', timer_ends_at = NULL WHERE code = ?`, code); err != nil {
		return err
	}
	return tx.commit()
}

// ApplySheetAnswerKey lets the host enter or paste official answers at the end (during revealed phase) and auto-grades all submissions.
func (s *RoomStore) ApplySheetAnswerKey(ctx context.Context, roomCode string, round int, key map[string]string) error {
	code := strings.ToUpper(strings.TrimSpace(roomCode))
	tx, err := s.db.begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.rollback() }()

	var sheetJSON string
	if err := tx.row(ctx, `SELECT sheet_config_json FROM rooms WHERE code = ?`, code).Scan(&sheetJSON); err != nil {
		return err
	}
	var sheet models.SheetConfig
	if err := json.Unmarshal([]byte(sheetJSON), &sheet); err != nil {
		return err
	}
	if sheet.AnswerKey == nil {
		sheet.AnswerKey = make(map[string]string)
	}
	for k, v := range key {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			delete(sheet.AnswerKey, k)
		} else {
			sheet.AnswerKey[k] = trimmed
		}
	}
	updatedJSON, err := json.Marshal(sheet)
	if err != nil {
		return err
	}
	if _, err := tx.exec(ctx, `UPDATE rooms SET sheet_config_json = ? WHERE code = ?`, string(updatedJSON), code); err != nil {
		return err
	}

	if err := gradeRoundTx(ctx, tx, code, round, "screen", sheet, nil); err != nil {
		return err
	}
	return tx.commit()
}

func (s *RoomStore) ToggleGrade(ctx context.Context, roomCode string, round int, participantID, qKey string, correct bool) error {
	val := 0
	if correct {
		val = 1
	}
	_, err := s.db.exec(
		ctx,
		`UPDATE room_submissions SET is_correct = ? WHERE room_code = ? AND round_number = ? AND participant_id = ? AND question_key = ?`,
		val, strings.ToUpper(roomCode), round, participantID, qKey,
	)
	return err
}

// AdvanceSectionIfMatch atomically advances active_section_index if round and section match; reveals on final section.
func (s *RoomStore) AdvanceSectionIfMatch(ctx context.Context, roomCode string, expectedRound, expectedSection, totalSections, nextDurationSec int, testDef *models.TestDefinition) (string, int, bool, error) {
	code := strings.ToUpper(strings.TrimSpace(roomCode))
	tx, err := s.db.begin(ctx)
	if err != nil {
		return "", 0, false, err
	}
	defer func() { _ = tx.rollback() }()

	if expectedSection+1 < totalSections {
		nextSec := expectedSection + 1
		var timerEnds *time.Time
		if nextDurationSec > 0 {
			t := time.Now().UTC().Add(time.Duration(nextDurationSec) * time.Second)
			timerEnds = &t
		}
		res, err := tx.exec(
			ctx,
			`UPDATE rooms SET active_section_index = ?, timer_ends_at = ? WHERE code = ? AND round_number = ? AND active_section_index = ? AND phase = 'active'`,
			nextSec, timerEnds, code, expectedRound, expectedSection,
		)
		if err != nil {
			return "", 0, false, err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return "", 0, false, nil
		}
		if err := tx.commit(); err != nil {
			return "", 0, false, err
		}
		return "active", nextSec, true, nil
	}

	// Final section completed -> grade and reveal atomically.
	res, err := tx.exec(
		ctx,
		`UPDATE rooms SET phase = 'revealed', timer_ends_at = NULL WHERE code = ? AND round_number = ? AND active_section_index = ? AND phase = 'active'`,
		code, expectedRound, expectedSection,
	)
	if err != nil {
		return "", 0, false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return "", 0, false, nil
	}
	if err := gradeRoundTx(ctx, tx, code, expectedRound, "test", models.SheetConfig{}, testDef); err != nil {
		return "", 0, false, err
	}
	if err := tx.commit(); err != nil {
		return "", 0, false, err
	}
	return "revealed", expectedSection, true, nil
}

func (s *RoomStore) ListCompletedRounds(ctx context.Context, roomCode string, currentRound int) ([]RoundSummary, error) {
	rows, err := s.db.query(
		ctx,
		`SELECT round_number, SUM(CASE WHEN question_key != '__submitted__' THEN 1 ELSE 0 END), COUNT(DISTINCT participant_id), MAX(updated_at)
		 FROM room_submissions WHERE room_code = ? AND round_number < ? GROUP BY round_number ORDER BY round_number DESC`,
		strings.ToUpper(roomCode), currentRound,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoundSummary
	for rows.Next() {
		var rs RoundSummary
		var tsRaw any
		if err := rows.Scan(&rs.RoundNumber, &rs.SubmittedAnswers, &rs.Participants, &tsRaw); err != nil {
			return nil, err
		}
		rs.LastUpdated = scanTime(tsRaw)
		out = append(out, rs)
	}
	return out, rows.Err()
}

func gradeRoundTx(ctx context.Context, tx txWrap, roomCode string, round int, mode string, sheet models.SheetConfig, testDef *models.TestDefinition) error {
	rows, err := tx.query(
		ctx,
		`SELECT id, question_key, answer_value FROM room_submissions WHERE room_code = ? AND round_number = ?`,
		roomCode, round,
	)
	if err != nil {
		return err
	}
	type rowItem struct {
		id, qKey, val string
	}
	var items []rowItem
	for rows.Next() {
		var it rowItem
		if err := rows.Scan(&it.id, &it.qKey, &it.val); err != nil {
			rows.Close()
			return err
		}
		items = append(items, it)
	}
	rows.Close()

	qLookup := make(map[string]models.TestQuestion)
	if testDef != nil {
		for _, sec := range testDef.Sections {
			for _, q := range sec.Questions {
				qLookup[q.ID] = q
			}
		}
	}
	sheetLookup := make(map[string]models.SheetQuestion)
	for _, sq := range sheet.Questions {
		sheetLookup[sq.Key] = sq
	}

	for _, it := range items {
		var gradeVal any = nil
		if mode == "test" {
			if q, ok := qLookup[it.qKey]; ok && strings.TrimSpace(it.val) != "" {
				correct, _ := models.GradeAnswer(q, it.val)
				if correct {
					gradeVal = 1
				} else {
					gradeVal = 0
				}
			}
		} else {
			official := sheet.AnswerKey[it.qKey]
			if sq, ok := sheetLookup[it.qKey]; ok && strings.TrimSpace(official) != "" && strings.TrimSpace(it.val) != "" {
				hasKey, correct := models.GradeSheetSubmission(sq, official, it.val)
				if hasKey {
					if correct {
						gradeVal = 1
					} else {
						gradeVal = 0
					}
				}
			}
		}
		if _, err := tx.exec(ctx, `UPDATE room_submissions SET is_correct = ? WHERE id = ?`, gradeVal, it.id); err != nil {
			return err
		}
	}
	return nil
}

func scanSubmissions(rows *sql.Rows) ([]SubmissionRecord, error) {
	var out []SubmissionRecord
	for rows.Next() {
		var rec SubmissionRecord
		var markInt int
		var corr sql.NullInt64
		if err := rows.Scan(&rec.ID, &rec.RoomCode, &rec.RoundNumber, &rec.ParticipantID, &rec.QuestionKey, &rec.AnswerValue, &markInt, &corr, &rec.UpdatedAt); err != nil {
			return nil, err
		}
		rec.IsMarkedSubmitted = markInt == 1
		if corr.Valid {
			b := corr.Int64 == 1
			rec.IsCorrect = &b
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}
