package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"studyroom/internal/config"
	"studyroom/internal/db"
	"studyroom/internal/presets"
	"studyroom/internal/realtime"
	"studyroom/internal/server"
	"studyroom/internal/store"
)

func newE2EServer(t *testing.T) (*httptest.Server, *store.RoomStore) {
	t.Helper()
	tmp := t.TempDir()
	conn, err := db.Open(filepath.Join(tmp, "e2e.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ts := store.NewTestStore(conn)
	if err := presets.SeedDefaults(context.Background(), ts); err != nil {
		t.Fatalf("SeedDefaults: %v", err)
	}
	rs := store.NewRoomStore(conn)
	hub := realtime.NewHub(rs, ts)
	cfg := config.Config{
		Addr:        ":0",
		DBPath:      filepath.Join(tmp, "e2e.db"),
		UploadDir:   filepath.Join(tmp, "uploads"),
		STUNServers: []string{"stun:stun.l.google.com:19302"},
	}
	srv, err := server.New(cfg, ts, rs, hub)
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	tsrv := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		tsrv.CloseClientConnections()
		tsrv.Close()
	})
	return tsrv, rs
}

func newClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	return &http.Client{Jar: jar}
}

func mustPostForm(t *testing.T, c *http.Client, target string, data url.Values) (*http.Response, string) {
	t.Helper()
	resp, err := c.PostForm(target, data)
	if err != nil {
		t.Fatalf("POST %s: %v", target, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func mustGet(t *testing.T, c *http.Client, target string) (*http.Response, string) {
	t.Helper()
	resp, err := c.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestE2E_HostCreatesRoomAdmitsGuestCollectsBlindAnswersAndReveals(t *testing.T) {
	tsrv, rs := newE2EServer(t)
	host := newClient(t)
	guest := newClient(t)

	// Home page renders with dark/light toggle & seeded tests
	resp, homeBody := mustGet(t, host, tsrv.URL+"/")
	if resp.StatusCode != 200 || !strings.Contains(homeBody, "theme-toggle") {
		t.Fatalf("expected 200 home page with theme toggle, got %d", resp.StatusCode)
	}

	// Host creates Screen Mode room (auto_admit=0)
	roomResp, _ := mustPostForm(t, host, tsrv.URL+"/rooms", url.Values{
		"title":          {"E2E Study"},
		"host_name":      {"Avi"},
		"pin":            {"9876"},
		"mode":           {"screen"},
		"start_number":   {"1"},
		"question_count": {"2"},
		"default_style":  {"mcq_numbers_4"},
	})
	code := strings.Split(strings.Trim(roomResp.Request.URL.Path, "/"), "/")[1]

	// Guest hits gate, submits PIN -> waiting room
	_, gateBody := mustGet(t, guest, tsrv.URL+"/r/"+code)
	if !strings.Contains(gateBody, "Room PIN") {
		t.Fatal("expected PIN gate for guest")
	}
	_, waitBody := mustPostForm(t, guest, tsrv.URL+"/r/"+code+"/join", url.Values{
		"display_name": {"Ken"},
		"pin":          {"9876"},
	})
	if !strings.Contains(waitBody, "Waiting for the host") {
		t.Fatal("expected guest in waiting room")
	}

	// Host admits guest
	plist, _ := rs.ListParticipants(context.Background(), code)
	var kenID string
	for _, p := range plist {
		if p.DisplayName == "Ken" {
			kenID = p.ID
		}
	}
	mustPostForm(t, host, tsrv.URL+"/r/"+code+"/participants/"+kenID+"/admit", url.Values{})

	// Guest opens WebSocket authenticated with cookiejar cookie
	u, _ := url.Parse(tsrv.URL)
	var cookieHeader string
	for _, ck := range guest.Jar.Cookies(u) {
		cookieHeader += ck.Name + "=" + ck.Value + "; "
	}
	wsURL := "ws" + strings.TrimPrefix(tsrv.URL, "http") + "/ws/rooms/" + code
	wsCtx, wsCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer wsCancel()
	wsConn, _, err := websocket.Dial(wsCtx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Cookie": {cookieHeader}},
	})
	if err != nil {
		t.Fatalf("guest WS dial: %v", err)
	}
	defer wsConn.CloseNow()

	// Host opens answer sheet, then both answer blindly
	mustPostForm(t, host, tsrv.URL+"/r/"+code+"/sheet/open", url.Values{})
	mustPostForm(t, host, tsrv.URL+"/r/"+code+"/answers", url.Values{"q_1": {"2"}, "q_2": {"3"}, "lock": {"1"}})
	mustPostForm(t, guest, tsrv.URL+"/r/"+code+"/answers", url.Values{"q_1": {"4"}, "q_2": {"3"}, "lock": {"1"}})

	// Host reveals -> guest WS receives sync frame
	mustPostForm(t, host, tsrv.URL+"/r/"+code+"/reveal", url.Values{})
	_, rawFrame, err := wsConn.Read(wsCtx)
	if err != nil {
		t.Fatalf("expected WS sync frame after reveal: %v", err)
	}
	var msg realtime.OutboundMessage
	_ = json.Unmarshal(rawFrame, &msg)
	if msg.Type != "sync" {
		t.Fatalf("expected sync message, got %#v", msg)
	}

	// Host enters answer key at the end -> auto-grades Avi 2/2 and Ken 1/2
	_, matrixBody := mustPostForm(t, host, tsrv.URL+"/r/"+code+"/answer-key", url.Values{"answer_key": {"1:2, 2:3"}})
	if !strings.Contains(matrixBody, "2/2") || !strings.Contains(matrixBody, "1/2") {
		t.Fatalf("expected graded scores 2/2 and 1/2 in reveal matrix, got:\n%s", matrixBody)
	}
}

func TestE2E_ImportAITestAndRunInGroupRoom(t *testing.T) {
	tsrv, _ := newE2EServer(t)
	host := newClient(t)

	aiJSON := `{
  "schema_version": "1.0",
  "title": "E2E AI Test",
  "subject": "Science",
  "sections": [{
    "id": "s1",
    "title": "Physics",
    "duration_seconds": 120,
    "questions": [{
      "id": "q1",
      "type": "mcq",
      "prompt": "Unit of force?",
      "options": ["Joule", "Newton", "Watt", "Pascal"],
      "correct_answer": "2",
      "points": 1,
      "explanation": "Newton is the SI unit of force."
    }]
  }]
}`
	editResp, _ := mustPostForm(t, host, tsrv.URL+"/tests/import", url.Values{"json_payload": {aiJSON}})
	parts := strings.Split(strings.Trim(editResp.Request.URL.Path, "/"), "/")
	testID := parts[1]

	// Create room and launch that test
	roomResp, _ := mustPostForm(t, host, tsrv.URL+"/rooms", url.Values{
		"title":     {"Science Group"},
		"host_name": {"Avi"},
		"pin":       {"1234"},
		"mode":      {"test"},
	})
	code := strings.Split(strings.Trim(roomResp.Request.URL.Path, "/"), "/")[1]

	_, stageBody := mustPostForm(t, host, tsrv.URL+"/r/"+code+"/start-test", url.Values{"test_id": {testID}})
	if !strings.Contains(stageBody, "Unit of force?") {
		t.Fatalf("expected imported question in room stage, got:\n%s", stageBody)
	}

	// Timed test must block answers until the host clicks Start Timer.
	blockedResp, _ := mustPostForm(t, host, tsrv.URL+"/r/"+code+"/answers", url.Values{"q_q1": {"2"}})
	if blockedResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict before timer starts, got %d", blockedResp.StatusCode)
	}

	mustPostForm(t, host, tsrv.URL+"/r/"+code+"/timer/start", url.Values{})
	mustPostForm(t, host, tsrv.URL+"/r/"+code+"/answers", url.Values{"q_q1": {"2"}, "lock": {"1"}})
	_, revBody := mustPostForm(t, host, tsrv.URL+"/r/"+code+"/reveal", url.Values{})
	if !strings.Contains(revBody, "1/1") {
		t.Fatalf("expected 1/1 score in reveal matrix, got:\n%s", revBody)
	}
}

// TestDocAndPerQFlow checks beta badges, WebSocket presence, PDF upload auth, and per-question reveal grading.
func TestDocAndPerQFlow(t *testing.T) {
	tsrv, _ := newE2EServer(t)
	host := newClient(t)
	guest := newClient(t)
	stranger := newClient(t)

	// 1. Check UI markers on home, tests library, and AI import pages
	_, homeBody := mustGet(t, host, tsrv.URL+"/")
	if !strings.Contains(homeBody, `data-mcq-toggle-for="default_style"`) {
		t.Fatal("expected conditional MCQ toggle attribute on home page")
	}
	if !strings.Contains(homeBody, "Beta") {
		t.Fatal("expected Beta badge on AI section of home page")
	}
	_, testsBody := mustGet(t, host, tsrv.URL+"/tests")
	if !strings.Contains(testsBody, "Beta") {
		t.Fatal("expected Beta badge on /tests page")
	}
	_, importBody := mustGet(t, host, tsrv.URL+"/tests/import")
	if !strings.Contains(importBody, "Beta") {
		t.Fatal("expected Beta badge on /tests/import page")
	}

	// 2. Host creates room with per_question reveal mode
	roomResp, _ := mustPostForm(t, host, tsrv.URL+"/rooms", url.Values{
		"title":          {"Kanji Drill"},
		"host_name":      {"HostAvi"},
		"pin":            {"2468"},
		"auto_admit":     {"1"},
		"mode":           {"screen"},
		"question_count": {"2"},
		"default_style":  {"mcq"},
		"option_count":   {"4"},
		"reveal_mode":    {"per_question"},
	})
	code := strings.Split(strings.Trim(roomResp.Request.URL.Path, "/"), "/")[1]

	// 3. Guest joins and connects WebSocket -> live connected & Q1 progress
	mustPostForm(t, guest, tsrv.URL+"/r/"+code+"/join", url.Values{"display_name": {"GuestKen"}, "pin": {"2468"}})
	wsURL := "ws" + strings.TrimPrefix(tsrv.URL, "http") + "/ws/rooms/" + code
	u, _ := url.Parse(tsrv.URL)
	var cookieHeader string
	for _, c := range guest.Jar.Cookies(u) {
		cookieHeader += c.Name + "=" + c.Value + "; "
	}
	wsCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsConn, _, err := websocket.Dial(wsCtx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": {cookieHeader}}})
	if err != nil {
		t.Fatalf("guest ws dial: %v", err)
	}
	defer func() { _ = wsConn.CloseNow() }()

	_, partBody := mustGet(t, host, tsrv.URL+"/r/"+code+"/partials/participants")
	if !strings.Contains(partBody, "Connected:") || !strings.Contains(partBody, "1 / 2") {
		t.Fatalf("expected Connected: 1 / 2 in participants bar, got:\n%s", partBody)
	}
	if !strings.Contains(partBody, "Answered Q1:") {
		t.Fatalf("expected Answered Q1: progress in per_question mode, got:\n%s", partBody)
	}

	// 4. Host uploads study PDF; admitted guest retrieves it, stranger blocked
	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)
	fw, err := mw.CreateFormFile("files", "handout.pdf")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	_, _ = fw.Write([]byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n"))
	_ = mw.Close()

	upReq, _ := http.NewRequest(http.MethodPost, tsrv.URL+"/r/"+code+"/docs", &bodyBuf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upResp, err := host.Do(upReq)
	if err != nil {
		t.Fatalf("doc upload: %v", err)
	}
	upBytes, _ := io.ReadAll(upResp.Body)
	_ = upResp.Body.Close()
	if upResp.StatusCode != http.StatusOK || !strings.Contains(string(upBytes), "doc-canvas") {
		t.Fatalf("expected stage with #doc-canvas after upload, got %d:\n%s", upResp.StatusCode, string(upBytes))
	}

	guestDocResp, err := guest.Get(tsrv.URL + "/r/" + code + "/docs/0")
	if err != nil {
		t.Fatalf("guest doc get: %v", err)
	}
	guestDocBytes, _ := io.ReadAll(guestDocResp.Body)
	_ = guestDocResp.Body.Close()
	if guestDocResp.StatusCode != http.StatusOK || !bytes.HasPrefix(guestDocBytes, []byte("%PDF-1.4")) {
		t.Fatalf("expected guest to fetch uploaded PDF, got %d (%q)", guestDocResp.StatusCode, string(guestDocBytes))
	}

	strangerResp, err := stranger.Get(tsrv.URL + "/r/" + code + "/docs/0")
	if err != nil {
		t.Fatalf("stranger doc get: %v", err)
	}
	_ = strangerResp.Body.Close()
	if strangerResp.StatusCode == http.StatusOK {
		t.Fatal("expected unauthenticated stranger to be blocked from room docs")
	}

	// 5. Host opens answer sheet, both answer Q1, host reveals Q1 with official key, then advances to Q2
	mustPostForm(t, host, tsrv.URL+"/r/"+code+"/sheet/open", url.Values{})
	mustPostForm(t, host, tsrv.URL+"/r/"+code+"/answers", url.Values{"q_1": {"2"}, "lock": {"1"}})
	mustPostForm(t, guest, tsrv.URL+"/r/"+code+"/answers", url.Values{"q_1": {"3"}, "lock": {"1"}})

	_, revQResp := mustPostForm(t, host, tsrv.URL+"/r/"+code+"/reveal-question", url.Values{"official": {"2"}})
	if !strings.Contains(revQResp, "HostAvi") || !strings.Contains(revQResp, "GuestKen") || !strings.Contains(revQResp, "Official: 2") || !strings.Contains(revQResp, "cell-correct") || !strings.Contains(revQResp, "cell-wrong") {
		t.Fatalf("expected per-question reveal table with Official: 2 and graded cells, got:\n%s", revQResp)
	}

	_, nextQResp := mustPostForm(t, host, tsrv.URL+"/r/"+code+"/next-question", url.Values{})
	if !strings.Contains(nextQResp, "Q2") {
		t.Fatalf("expected Q2 after next-question, got:\n%s", nextQResp)
	}
	_, partAfter := mustGet(t, host, tsrv.URL+"/r/"+code+"/partials/participants")
	if !strings.Contains(partAfter, "Answered Q2:") {
		t.Fatalf("expected Answered Q2: after advancing question, got:\n%s", partAfter)
	}
}
