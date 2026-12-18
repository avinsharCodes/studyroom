package store_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"studyroom/internal/db"
	"studyroom/internal/models"
	"studyroom/internal/store"
)

func openTestDB(t *testing.T) (*store.TestStore, *store.RoomStore) {
	t.Helper()
	conn, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return store.NewTestStore(conn), store.NewRoomStore(conn)
}

func TestGetVisibleAnswers_HidesPeersBeforeRevealAndShowsAllAfterReveal(t *testing.T) {
	_, rs := openTestDB(t)
	ctx := context.Background()

	sheet := models.BuildDefaultSheet(1, 3, string(models.StyleMCQNumbers), 4, 0, true, false, nil)
	room, host, err := rs.CreateRoom(ctx, store.CreateRoomInput{
		Title:           "Study Session",
		Mode:            "screen",
		PIN:             "1234",
		HostName:        "Avi",
		HostTokenHash:   models.HashSecret("host-secret"),
		HostSessionHash: models.HashSecret("host-sess"),
		Sheet:           sheet,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	guest, err := rs.CreateOrRefreshParticipant(ctx, room.Code, "Priya", "admitted", models.HashSecret("guest-sess"))
	if err != nil {
		t.Fatalf("CreateOrRefreshParticipant: %v", err)
	}

	if err := rs.UpsertAnswer(ctx, room.Code, room.RoundNumber, host.ID, "1", "2", true, false); err != nil {
		t.Fatalf("host UpsertAnswer: %v", err)
	}
	if err := rs.UpsertAnswer(ctx, room.Code, room.RoundNumber, guest.ID, "1", "4", true, false); err != nil {
		t.Fatalf("guest UpsertAnswer: %v", err)
	}

	// Before reveal: guest MUST only see guest's own answer, never host's.
	visibleForGuest, err := rs.GetVisibleAnswers(ctx, room.Code, room.RoundNumber, guest.ID, "active")
	if err != nil {
		t.Fatalf("GetVisibleAnswers active: %v", err)
	}
	if len(visibleForGuest) != 1 || visibleForGuest[0].ParticipantID != guest.ID || visibleForGuest[0].AnswerValue != "4" {
		t.Fatalf("expected only guest's own answer before reveal, got %#v", visibleForGuest)
	}

	// Reveal without key -> ungraded (IsCorrect == nil), both answers visible.
	if err := rs.RevealRound(ctx, room.Code, nil); err != nil {
		t.Fatalf("RevealRound: %v", err)
	}
	visibleAfter, err := rs.GetVisibleAnswers(ctx, room.Code, room.RoundNumber, guest.ID, "revealed")
	if err != nil {
		t.Fatalf("GetVisibleAnswers revealed: %v", err)
	}
	if len(visibleAfter) != 2 {
		t.Fatalf("expected 2 answers after reveal, got %d", len(visibleAfter))
	}

	// Apply optional answer key at the end -> auto-grades both submissions!
	if err := rs.ApplySheetAnswerKey(ctx, room.Code, room.RoundNumber, map[string]string{"1": "2"}); err != nil {
		t.Fatalf("ApplySheetAnswerKey: %v", err)
	}
	graded, err := rs.GetVisibleAnswers(ctx, room.Code, room.RoundNumber, guest.ID, "revealed")
	if err != nil {
		t.Fatalf("GetVisibleAnswers after key: %v", err)
	}
	for _, sub := range graded {
		if sub.IsCorrect == nil {
			t.Fatalf("expected graded submission after applying key, got nil for %s", sub.ParticipantID)
		}
		want := sub.ParticipantID == host.ID
		if *sub.IsCorrect != want {
			t.Fatalf("participant %s: expected is_correct=%v, got %v", sub.ParticipantID, want, *sub.IsCorrect)
		}
	}
}

func TestAdvanceSectionIfMatch_AtomicAgainstDoubleAdvance(t *testing.T) {
	ts, rs := openTestDB(t)
	ctx := context.Background()

	def := models.TestDefinition{
		SchemaVersion: "1.0",
		Title:         "2-Section Exam",
		Sections: []models.TestSection{
			{ID: "s1", Title: "Sec 1", DurationSeconds: 60, Questions: []models.TestQuestion{{ID: "q1", Type: models.QuestionTypeMCQ, Prompt: "P1", Options: []string{"a", "b"}, CorrectAnswer: models.StringOrList{"1"}, Points: 1}}},
			{ID: "s2", Title: "Sec 2", DurationSeconds: 120, Questions: []models.TestQuestion{{ID: "q2", Type: models.QuestionTypeMCQ, Prompt: "P2", Options: []string{"a", "b"}, CorrectAnswer: models.StringOrList{"2"}, Points: 1}}},
		},
	}
	rec, err := ts.Create(ctx, "", def, models.HashSecret("edit"), true)
	if err != nil {
		t.Fatalf("Create test: %v", err)
	}

	room, _, err := rs.CreateRoom(ctx, store.CreateRoomInput{
		Title:           "Exam Room",
		Mode:            "test",
		PIN:             "5678",
		HostName:        "Host",
		HostTokenHash:   models.HashSecret("h"),
		HostSessionHash: models.HashSecret("s"),
		Sheet:           models.BuildDefaultSheet(1, 1, string(models.StyleMCQNumbers), 4, 0, true, false, nil),
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	if err := rs.StartTestRound(ctx, room.Code, rec.ID, def.Sections[0].DurationSeconds); err != nil {
		t.Fatalf("StartTestRound: %v", err)
	}

	room, _ = rs.GetRoom(ctx, room.Code)

	var wg sync.WaitGroup
	advanced := 0
	var mu sync.Mutex
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			newPhase, newSec, ok, err := rs.AdvanceSectionIfMatch(ctx, room.Code, room.RoundNumber, 0, len(def.Sections), def.Sections[1].DurationSeconds, &def)
			if err != nil {
				t.Errorf("AdvanceSectionIfMatch error: %v", err)
				return
			}
			if ok {
				mu.Lock()
				advanced++
				if newPhase != "active" || newSec != 1 {
					t.Errorf("expected phase=active section=1, got %s %d", newPhase, newSec)
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if advanced != 1 {
		t.Fatalf("expected exactly 1 caller to advance section 0->1, got %d", advanced)
	}

	// Advancing from final section reveals and grades.
	newPhase, newSec, ok, err := rs.AdvanceSectionIfMatch(ctx, room.Code, room.RoundNumber, 1, len(def.Sections), 0, &def)
	if err != nil || !ok {
		t.Fatalf("expected final section advance to succeed: ok=%v err=%v", ok, err)
	}
	if newPhase != "revealed" || newSec != 1 {
		t.Fatalf("expected revealed phase on final section end, got phase=%s sec=%d", newPhase, newSec)
	}
}

func TestCreateAndListTests_SeparatesPublicAndUnlisted(t *testing.T) {
	ts, _ := openTestDB(t)
	ctx := context.Background()

	def1 := models.TestDefinition{
		SchemaVersion: "1.0",
		Title:         "Public Practice",
		Subject:       "Japanese",
		Sections:      []models.TestSection{{ID: "s1", Title: "S1", Questions: []models.TestQuestion{{ID: "q1", Type: models.QuestionTypeText, Prompt: "Hello", CorrectAnswer: models.StringOrList{"konnichiwa"}, Points: 1}}}},
	}
	def2 := def1
	def2.Title = "Unlisted Study Set"

	r1, err := ts.Create(ctx, "pub-1", def1, models.HashSecret("e1"), true)
	if err != nil {
		t.Fatalf("Create pub: %v", err)
	}
	r2, err := ts.Create(ctx, "", def2, models.HashSecret("e2"), false)
	if err != nil {
		t.Fatalf("Create unlisted: %v", err)
	}

	pubList, err := ts.ListPublic(ctx, "")
	if err != nil {
		t.Fatalf("ListPublic: %v", err)
	}
	if len(pubList) != 1 || pubList[0].ID != r1.ID {
		t.Fatalf("expected only public test in ListPublic, got %#v", pubList)
	}

	// Direct GetByID still returns unlisted test for sharing via /t/{id}.
	gotUnlisted, err := ts.GetByID(ctx, r2.ID)
	if err != nil || gotUnlisted.Title != "Unlisted Study Set" {
		t.Fatalf("expected GetByID to fetch unlisted test, got %#v err=%v", gotUnlisted, err)
	}

	// Save solo attempt works.
	if err := ts.SaveSoloAttempt(ctx, store.SoloAttempt{
		TestID:      r2.ID,
		TakerName:   "Avi",
		AnswersJSON: `{"q1":"konnichiwa"}`,
		Score:       1,
		MaxScore:    1,
		StartedAt:   time.Now().UTC().Add(-time.Minute),
		CompletedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveSoloAttempt: %v", err)
	}
}

// TestPerQPrivacy verifies per-question reveal hides unrevealed peer answers until unlocked.
func TestPerQPrivacy(t *testing.T) {
	_, rs := openTestDB(t)
	ctx := context.Background()

	sheet := models.BuildDefaultSheet(1, 2, string(models.StyleMCQNumbers), 4, 0, true, false, nil)
	sheet.RevealMode = string(models.RevealPerQuestion)
	room, host, err := rs.CreateRoom(ctx, store.CreateRoomInput{
		Title:           "Per-Q Room",
		Mode:            "screen",
		PIN:             "1234",
		HostName:        "Host",
		HostTokenHash:   models.HashSecret("ht"),
		HostSessionHash: models.HashSecret("hs"),
		Sheet:           sheet,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	guest, err := rs.CreateOrRefreshParticipant(ctx, room.Code, "Guest", "admitted", models.HashSecret("gs"))
	if err != nil {
		t.Fatalf("CreateOrRefreshParticipant: %v", err)
	}

	_ = rs.UpsertAnswer(ctx, room.Code, room.RoundNumber, host.ID, "1", "2", false, false)
	_ = rs.UpsertAnswer(ctx, room.Code, room.RoundNumber, guest.ID, "1", "3", false, false)
	_ = rs.UpsertAnswer(ctx, room.Code, room.RoundNumber, host.ID, "2", "4", false, false)
	_ = rs.UpsertAnswer(ctx, room.Code, room.RoundNumber, guest.ID, "2", "1", false, false)

	// Reveal Q1 only -> guest sees host's Q1 answer, but NOT host's Q2 answer.
	if err := rs.RevealQuestion(ctx, room.Code, "1"); err != nil {
		t.Fatalf("RevealQuestion: %v", err)
	}
	updated, err := rs.GetRoom(ctx, room.Code)
	if err != nil {
		t.Fatalf("GetRoom: %v", err)
	}
	vis, err := rs.GetVisibleAnswersForRound(ctx, room.Code, room.RoundNumber, guest.ID, updated.Phase, updated.Sheet)
	if err != nil {
		t.Fatalf("GetVisibleAnswersForRound: %v", err)
	}
	sawHostQ1 := false
	for _, sub := range vis {
		if sub.ParticipantID == host.ID && sub.QuestionKey == "1" && sub.AnswerValue == "2" {
			sawHostQ1 = true
		}
		if sub.ParticipantID == host.ID && sub.QuestionKey == "2" {
			t.Fatalf("unrevealed Q2 leaked host answer: %#v", sub)
		}
	}
	if !sawHostQ1 {
		t.Fatal("expected revealed Q1 host answer to be visible to guest")
	}

	// Apply single-question answer key -> grades Q1 only.
	if err := rs.ApplyQuestionAnswerKey(ctx, room.Code, room.RoundNumber, "1", "2"); err != nil {
		t.Fatalf("ApplyQuestionAnswerKey: %v", err)
	}
	// Advance to Q2.
	if err := rs.AdvanceQuestion(ctx, room.Code); err != nil {
		t.Fatalf("AdvanceQuestion: %v", err)
	}
	afterAdv, _ := rs.GetRoom(ctx, room.Code)
	if afterAdv.Sheet.ActiveQuestionIndex != 1 {
		t.Fatalf("expected ActiveQuestionIndex=1, got %d", afterAdv.Sheet.ActiveQuestionIndex)
	}
}

// TestRoomDocs verifies saving and clearing temporary study docs on a room record.
func TestRoomDocs(t *testing.T) {
	_, rs := openTestDB(t)
	ctx := context.Background()
	sheet := models.BuildDefaultSheet(1, 1, string(models.StyleMCQNumbers), 4, 0, true, false, nil)
	room, _, err := rs.CreateRoom(ctx, store.CreateRoomInput{
		Title:           "Doc Room",
		Mode:            "screen",
		PIN:             "1234",
		HostName:        "Host",
		HostTokenHash:   models.HashSecret("ht"),
		HostSessionHash: models.HashSecret("hs"),
		Sheet:           sheet,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	docs := []models.RoomDocFile{
		{StoredName: "abc.pdf", OriginalName: "n1-reading.pdf", Kind: "pdf"},
	}
	if err := rs.SetRoomDocs(ctx, room.Code, docs); err != nil {
		t.Fatalf("SetRoomDocs: %v", err)
	}
	got, _ := rs.GetRoom(ctx, room.Code)
	if len(got.Docs) != 1 || got.Docs[0].StoredName != "abc.pdf" {
		t.Fatalf("expected persisted docs, got %#v", got.Docs)
	}
	if err := rs.SetRoomDocs(ctx, room.Code, nil); err != nil {
		t.Fatalf("SetRoomDocs clear: %v", err)
	}
	cleared, _ := rs.GetRoom(ctx, room.Code)
	if len(cleared.Docs) != 0 {
		t.Fatalf("expected cleared docs, got %#v", cleared.Docs)
	}
}
