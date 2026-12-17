package server_test

import (
	"context"
	"encoding/json"
	"io"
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

	// Both answer blindly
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

	mustPostForm(t, host, tsrv.URL+"/r/"+code+"/answers", url.Values{"q_q1": {"2"}, "lock": {"1"}})
	_, revBody := mustPostForm(t, host, tsrv.URL+"/r/"+code+"/reveal", url.Values{})
	if !strings.Contains(revBody, "1/1") {
		t.Fatalf("expected 1/1 score in reveal matrix, got:\n%s", revBody)
	}
}
