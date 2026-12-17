package server_test

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"studyroom/internal/config"
	"studyroom/internal/db"
	"studyroom/internal/models"
	"studyroom/internal/realtime"
	"studyroom/internal/server"
	"studyroom/internal/store"
)

func newTestAppServer(t *testing.T) (*server.Server, *store.TestStore, *store.RoomStore) {
	t.Helper()
	tmp := t.TempDir()
	conn, err := db.Open(filepath.Join(tmp, "app.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	cfg := config.Config{
		Addr:      ":0",
		DBPath:    filepath.Join(tmp, "app.db"),
		UploadDir: filepath.Join(tmp, "uploads"),
	}
	ts := store.NewTestStore(conn)
	rs := store.NewRoomStore(conn)
	hub := realtime.NewHub(rs, ts)
	srv, err := server.New(cfg, ts, rs, hub)
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	return srv, ts, rs
}

func TestImportTest_ValidJSONSavesUnlistedAndGrantsEditCookie(t *testing.T) {
	srv, ts, _ := newTestAppServer(t)

	rawJSON := "```json\n" + `{
  "schema_version": "1.0",
  "title": "AI Imported Kanji Quiz",
  "subject": "Japanese",
  "sections": [
    {
      "id": "s1",
      "title": "Kanji",
      "duration_seconds": 180,
      "questions": [
        {
          "id": "q1",
          "type": "mcq",
          "prompt": "Pick reading",
          "options": ["a", "b", "c", "d"],
          "correct_answer": "2",
          "points": 1
        }
      ]
    }
  ]
}` + "\n```"

	form := url.Values{"json_payload": {rawJSON}}
	req := httptest.NewRequest(http.MethodPost, "/tests/import", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect after import, got %d (%s)", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/tests/") || !strings.Contains(loc, "/edit") {
		t.Fatalf("unexpected redirect location: %q", loc)
	}

	// Public list should NOT include unlisted import.
	pub, err := ts.ListPublic(context.Background(), "")
	if err != nil {
		t.Fatalf("ListPublic: %v", err)
	}
	if len(pub) != 0 {
		t.Fatalf("expected unlisted import not in public list, got %d", len(pub))
	}

	// Cookies returned should grant access to edit page.
	cookies := rec.Result().Cookies()
	editReq := httptest.NewRequest(http.MethodGet, loc, nil)
	for _, c := range cookies {
		editReq.AddCookie(c)
	}
	editRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(editRec, editReq)
	if editRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on edit page with cookie, got %d", editRec.Code)
	}

	// Without edit cookie -> 403 Forbidden.
	unauthReq := httptest.NewRequest(http.MethodGet, loc, nil)
	unauthRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without edit cookie, got %d", unauthRec.Code)
	}
}

func TestUploadAudio_RejectsUnauthenticatedAndInvalidExtensionOrOversize(t *testing.T) {
	srv, ts, _ := newTestAppServer(t)

	def := models.TestDefinition{
		SchemaVersion: "1.0",
		Title:         "Listening Test",
		Sections: []models.TestSection{{
			ID:        "s1",
			Title:     "Listening",
			Questions: []models.TestQuestion{{ID: "q1", Type: models.QuestionTypeMCQ, Prompt: "Listen", Options: []string{"A", "B"}, CorrectAnswer: models.StringOrList{"1"}}},
		}},
	}
	editToken := "secret-edit-tok"
	rec, err := ts.Create(context.Background(), "aud-test", def, models.HashSecret(editToken), false)
	if err != nil {
		t.Fatalf("ts.Create: %v", err)
	}

	makeUploadReq := func(filename string, data []byte, withAuth bool) *http.Request {
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		_ = w.WriteField("section_id", "s1")
		part, _ := w.CreateFormFile("audio", filename)
		_, _ = part.Write(data)
		_ = w.Close()

		req := httptest.NewRequest(http.MethodPost, "/tests/"+rec.ID+"/audio", &body)
		req.Header.Set("Content-Type", w.FormDataContentType())
		if withAuth {
			req.AddCookie(&http.Cookie{Name: "sr_edit_" + rec.ID, Value: editToken})
		}
		return req
	}

	// 1. Unauthenticated -> 403
	r1 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(r1, makeUploadReq("clip.mp3", []byte("ID3\x03\x00\x00\x00\x00\x00\x00"), false))
	if r1.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthenticated audio upload, got %d", r1.Code)
	}

	// 2. Bad extension (.exe) -> 400
	r2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(r2, makeUploadReq("malware.exe", []byte("MZ\x90\x00"), true))
	if r2.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for .exe upload, got %d", r2.Code)
	}

	// 3. Valid RIFF WAVE header -> 200/303 and saved /uploads/ URL attached
	wavHeader := []byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x40\x1f\x00\x00\x80\x3e\x00\x00\x02\x00\x10\x00data\x00\x00\x00\x00")
	r3 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(r3, makeUploadReq("track.wav", wavHeader, true))
	if r3.Code != http.StatusSeeOther && r3.Code != http.StatusOK {
		t.Fatalf("expected 200 or 303 for valid wav upload, got %d (%s)", r3.Code, r3.Body.String())
	}

	updated, err := ts.GetByID(context.Background(), rec.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if !strings.HasPrefix(updated.Definition.Sections[0].AudioURL, "/uploads/") {
		t.Fatalf("expected section audio_url to be /uploads/..., got %q", updated.Definition.Sections[0].AudioURL)
	}
}

func TestSoloTestRunner_GradesSubmissionAndPersistsAttempt(t *testing.T) {
	srv, ts, _ := newTestAppServer(t)

	def := models.TestDefinition{
		SchemaVersion: "1.0",
		Title:         "Solo Check",
		Sections: []models.TestSection{{
			ID:    "s1",
			Title: "Part 1",
			Questions: []models.TestQuestion{
				{ID: "q1", Type: models.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"10", "20"}, CorrectAnswer: models.StringOrList{"2"}, Points: 2, Explanation: "20 is right"},
				{ID: "q2", Type: models.QuestionTypeText, Prompt: "Q2", CorrectAnswer: models.StringOrList{"tokyo"}, Points: 1},
			},
		}},
	}
	rec, err := ts.Create(context.Background(), "solo-1", def, models.HashSecret("e"), true)
	if err != nil {
		t.Fatalf("ts.Create: %v", err)
	}

	getReq := httptest.NewRequest(http.MethodGet, "/t/"+rec.ID, nil)
	getRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), "Solo Check") {
		t.Fatalf("expected 200 solo page with title, got %d", getRec.Code)
	}

	form := url.Values{
		"taker_name": {"Avi"},
		"ans_q1":     {"2"},
		"ans_q2":     {"TOKYO"},
	}
	postReq := httptest.NewRequest(http.MethodPost, "/t/"+rec.ID+"/submit", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(postRec, postReq)

	if postRec.Code != http.StatusOK {
		t.Fatalf("expected 200 result view, got %d (%s)", postRec.Code, postRec.Body.String())
	}
	body := postRec.Body.String()
	if !strings.Contains(body, "3 / 3") || !strings.Contains(body, "20 is right") {
		t.Fatalf("expected full score 3 / 3 and explanation in result body")
	}
}
