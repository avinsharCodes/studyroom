package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"studyroom/internal/config"
	"studyroom/internal/db"
	"studyroom/internal/models"
	"studyroom/internal/realtime"
	"studyroom/internal/server"
	"studyroom/internal/store"
)

func createRoomViaHTTP(t *testing.T, srv http.Handler, title, mode, pin string, autoAdmit bool) (roomCode string, hostCookies []*http.Cookie) {
	t.Helper()
	form := url.Values{
		"title":          {title},
		"mode":           {mode},
		"pin":            {pin},
		"host_name":      {"HostAvi"},
		"question_count": {"3"},
		"default_style":  {"mcq_numbers_4"},
	}
	if autoAdmit {
		form.Set("auto_admit", "1")
	}
	req := httptest.NewRequest(http.MethodPost, "/rooms", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /rooms failed: %d (%s)", rec.Code, rec.Body.String())
	}
	loc := strings.Split(rec.Header().Get("Location"), "?")[0]
	parts := strings.Split(strings.Trim(loc, "/"), "/")
	if len(parts) < 2 {
		t.Fatalf("unexpected room redirect: %q", loc)
	}
	return parts[1], rec.Result().Cookies()
}

func addCookies(req *http.Request, cookies []*http.Cookie) {
	for _, c := range cookies {
		req.AddCookie(c)
	}
}

func TestRoomAccess_PendingAndKickedUsersBlockedFromWSAndPartials(t *testing.T) {
	srv, _, rs := newTestAppServer(t)
	h := srv.Handler()

	code, hostCookies := createRoomViaHTTP(t, h, "N1 Prep", "screen", "4321", false)

	// 1. Wrong PIN fails 10 times -> 11th returns 429
	for i := 0; i < 10; i++ {
		badForm := url.Values{"display_name": {"GuestPriya"}, "pin": {"0000"}}
		req := httptest.NewRequest(http.MethodPost, "/r/"+code+"/join", strings.NewReader(badForm.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = "192.0.2.55:12345"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d expected 401, got %d", i+1, rec.Code)
		}
	}
	blockedReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/join", strings.NewReader(url.Values{"display_name": {"GuestPriya"}, "pin": {"4321"}}.Encode()))
	blockedReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	blockedReq.RemoteAddr = "192.0.2.55:12345"
	blockedRec := httptest.NewRecorder()
	h.ServeHTTP(blockedRec, blockedReq)
	if blockedRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after 10 wrong PINs, got %d", blockedRec.Code)
	}

	// 2. Valid PIN from clean IP -> pending guest cookie
	joinForm := url.Values{"display_name": {"GuestPriya"}, "pin": {"4321"}}
	joinReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/join", strings.NewReader(joinForm.Encode()))
	joinReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	joinReq.RemoteAddr = "198.51.100.10:5555"
	joinRec := httptest.NewRecorder()
	h.ServeHTTP(joinRec, joinReq)
	if joinRec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on valid PIN, got %d (%s)", joinRec.Code, joinRec.Body.String())
	}
	guestCookies := joinRec.Result().Cookies()

	// 3. Pending guest blocked from partials, answer submission, and WebSocket
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/r/" + code + "/partials/sheet"},
		{http.MethodPost, "/r/" + code + "/answers"},
		{http.MethodGet, "/ws/rooms/" + code},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		addCookies(req, guestCookies)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("pending guest %s %s expected 403, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// 4. Host admits guest -> guest now gets 200 on /partials/sheet
	plist, err := rs.ListParticipants(context.Background(), code)
	if err != nil {
		t.Fatalf("ListParticipants: %v", err)
	}
	var guestID string
	for _, p := range plist {
		if p.DisplayName == "GuestPriya" {
			guestID = p.ID
		}
	}
	if guestID == "" {
		t.Fatal("guest participant not found")
	}

	admitReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/participants/"+guestID+"/admit", nil)
	addCookies(admitReq, hostCookies)
	admitRec := httptest.NewRecorder()
	h.ServeHTTP(admitRec, admitReq)
	if admitRec.Code != http.StatusOK {
		t.Fatalf("admit expected 200, got %d (%s)", admitRec.Code, admitRec.Body.String())
	}

	sheetReq := httptest.NewRequest(http.MethodGet, "/r/"+code+"/partials/sheet", nil)
	addCookies(sheetReq, guestCookies)
	sheetRec := httptest.NewRecorder()
	h.ServeHTTP(sheetRec, sheetReq)
	if sheetRec.Code != http.StatusOK {
		t.Fatalf("admitted guest expected 200 on sheet, got %d", sheetRec.Code)
	}

	// 5. Host kicks guest -> guest blocked again with 403
	kickReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/participants/"+guestID+"/kick", nil)
	addCookies(kickReq, hostCookies)
	kickRec := httptest.NewRecorder()
	h.ServeHTTP(kickRec, kickReq)
	if kickRec.Code != http.StatusOK {
		t.Fatalf("kick expected 200, got %d", kickRec.Code)
	}

	sheetReq2 := httptest.NewRequest(http.MethodGet, "/r/"+code+"/partials/sheet", nil)
	addCookies(sheetReq2, guestCookies)
	sheetRec2 := httptest.NewRecorder()
	h.ServeHTTP(sheetRec2, sheetReq2)
	if sheetRec2.Code != http.StatusForbidden {
		t.Fatalf("kicked guest expected 403, got %d", sheetRec2.Code)
	}
}

func TestRoomScreenMode_BlindAnswersHiddenUntilHostReveals(t *testing.T) {
	srv, _, _ := newTestAppServer(t)
	h := srv.Handler()

	code, hostCookies := createRoomViaHTTP(t, h, "Book Study", "screen", "1111", true)

	// Guest joins with auto_admit=1
	joinReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/join", strings.NewReader(url.Values{"display_name": {"GuestKen"}, "pin": {"1111"}}.Encode()))
	joinReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	joinRec := httptest.NewRecorder()
	h.ServeHTTP(joinRec, joinReq)
	guestCookies := joinRec.Result().Cookies()

	// Host submits unique text marker on Q1? Use MCQ "2" vs "4", or configure Q1 as text to assert exact string leak absence!
	cfgForm := url.Values{
		"start_number":   {"1"},
		"question_count": {"2"},
		"default_style":  {"text"},
	}
	cfgReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/config-sheet", strings.NewReader(cfgForm.Encode()))
	cfgReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(cfgReq, hostCookies)
	cfgRec := httptest.NewRecorder()
	h.ServeHTTP(cfgRec, cfgReq)
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("config-sheet failed: %d", cfgRec.Code)
	}

	// Host opens answer sheet before answering.
	openReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/sheet/open", nil)
	addCookies(openReq, hostCookies)
	h.ServeHTTP(httptest.NewRecorder(), openReq)

	hostAns := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"q_1": {"SECRET_HOST_ANS"}, "lock": {"1"}}.Encode()))
	hostAns.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(hostAns, hostCookies)
	h.ServeHTTP(httptest.NewRecorder(), hostAns)

	guestAns := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"q_1": {"GUEST_ANS"}, "lock": {"1"}}.Encode()))
	guestAns.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(guestAns, guestCookies)
	h.ServeHTTP(httptest.NewRecorder(), guestAns)

	// Before reveal: guest partial must contain GUEST_ANS and MUST NOT contain SECRET_HOST_ANS
	preReq := httptest.NewRequest(http.MethodGet, "/r/"+code+"/partials/sheet", nil)
	addCookies(preReq, guestCookies)
	preRec := httptest.NewRecorder()
	h.ServeHTTP(preRec, preReq)
	if strings.Contains(preRec.Body.String(), "SECRET_HOST_ANS") {
		t.Fatal("privacy breach: guest saw host answer before reveal")
	}
	if !strings.Contains(preRec.Body.String(), "GUEST_ANS") {
		t.Fatal("expected guest to see own answer before reveal")
	}

	// Host reveals without key -> both answers visible in matrix!
	revReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/reveal", nil)
	addCookies(revReq, hostCookies)
	h.ServeHTTP(httptest.NewRecorder(), revReq)

	postReq := httptest.NewRequest(http.MethodGet, "/r/"+code+"/partials/sheet", nil)
	addCookies(postReq, guestCookies)
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, postReq)
	if !strings.Contains(postRec.Body.String(), "SECRET_HOST_ANS") || !strings.Contains(postRec.Body.String(), "GUEST_ANS") {
		t.Fatalf("expected both answers visible after reveal, got:\n%s", postRec.Body.String())
	}

	// Host optionally enters answer key at the end -> auto-grades Host as correct!
	keyForm := url.Values{"answer_key": {"1: SECRET_HOST_ANS"}}
	keyReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answer-key", strings.NewReader(keyForm.Encode()))
	keyReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(keyReq, hostCookies)
	keyRec := httptest.NewRecorder()
	h.ServeHTTP(keyRec, keyReq)
	if keyRec.Code != http.StatusOK || !strings.Contains(keyRec.Body.String(), "cell-correct") {
		t.Fatalf("expected auto-graded cell-correct after end answer key entry, got %d", keyRec.Code)
	}
}

func TestRoomTestMode_SectionGatingHidesFutureSectionsUntilAdvance(t *testing.T) {
	srv, ts, _ := newTestAppServer(t)
	h := srv.Handler()

	def := models.TestDefinition{
		SchemaVersion: "1.0",
		Title:         "Gated Exam",
		Config:        models.TestConfig{AllowSectionJump: false},
		Sections: []models.TestSection{
			{ID: "s1", Title: "Section One", DurationSeconds: 120, Questions: []models.TestQuestion{{ID: "q1", Type: models.QuestionTypeMCQ, Prompt: "SEC1_UNIQUE_PROMPT", Options: []string{"A", "B"}, CorrectAnswer: models.StringOrList{"1"}}}},
			{ID: "s2", Title: "Section Two", DurationSeconds: 120, Questions: []models.TestQuestion{{ID: "q2", Type: models.QuestionTypeMCQ, Prompt: "SEC2_SECRET_PROMPT", Options: []string{"C", "D"}, CorrectAnswer: models.StringOrList{"2"}}}},
		},
	}
	trec, err := ts.Create(context.Background(), "gated-1", def, models.HashSecret("e"), true)
	if err != nil {
		t.Fatalf("ts.Create: %v", err)
	}

	code, hostCookies := createRoomViaHTTP(t, h, "Exam Group", "test", "2222", true)
	joinReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/join", strings.NewReader(url.Values{"display_name": {"Member"}, "pin": {"2222"}}.Encode()))
	joinReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	joinRec := httptest.NewRecorder()
	h.ServeHTTP(joinRec, joinReq)
	guestCookies := joinRec.Result().Cookies()

	startReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/start-test", strings.NewReader(url.Values{"test_id": {trec.ID}}.Encode()))
	startReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(startReq, hostCookies)
	startRec := httptest.NewRecorder()
	h.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("start-test failed: %d (%s)", startRec.Code, startRec.Body.String())
	}

	stageReq1 := httptest.NewRequest(http.MethodGet, "/r/"+code+"/partials/stage", nil)
	addCookies(stageReq1, guestCookies)
	stageRec1 := httptest.NewRecorder()
	h.ServeHTTP(stageRec1, stageReq1)
	if !strings.Contains(stageRec1.Body.String(), "SEC1_UNIQUE_PROMPT") {
		t.Fatal("expected section 1 prompt in stage")
	}
	if strings.Contains(stageRec1.Body.String(), "SEC2_SECRET_PROMPT") {
		t.Fatal("section 2 prompt leaked before section advance")
	}

	// Host advances to section 2
	advReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/advance-section", nil)
	addCookies(advReq, hostCookies)
	advRec := httptest.NewRecorder()
	h.ServeHTTP(advRec, advReq)
	if advRec.Code != http.StatusOK {
		t.Fatalf("advance-section failed: %d", advRec.Code)
	}

	stageReq2 := httptest.NewRequest(http.MethodGet, "/r/"+code+"/partials/stage", nil)
	addCookies(stageReq2, guestCookies)
	stageRec2 := httptest.NewRecorder()
	h.ServeHTTP(stageRec2, stageReq2)
	if !strings.Contains(stageRec2.Body.String(), "SEC2_SECRET_PROMPT") {
		t.Fatal("expected section 2 prompt after advance")
	}
}

func TestHostReclaim_GrantsWSAndOverridesGuestCookie(t *testing.T) {
	tsrv, _ := newE2EServer(t)
	host := newClient(t)
	otherBrowser := newClient(t)

	// Host creates room -> captures sr_host_{code} token
	roomResp, _ := mustPostForm(t, host, tsrv.URL+"/rooms", url.Values{
		"title":      {"Reclaim Room"},
		"host_name":  {"Avi"},
		"pin":        {"5555"},
		"auto_admit": {"1"},
	})
	code := strings.Split(strings.Trim(roomResp.Request.URL.Path, "/"), "/")[1]
	u, _ := url.Parse(tsrv.URL)
	var hostToken string
	for _, ck := range host.Jar.Cookies(u) {
		if ck.Name == "sr_host_"+code {
			hostToken = ck.Value
		}
	}
	if hostToken == "" {
		t.Fatal("expected sr_host cookie on room creation")
	}

	// otherBrowser joins first as a guest
	mustPostForm(t, otherBrowser, tsrv.URL+"/r/"+code+"/join", url.Values{"display_name": {"TempGuest"}, "pin": {"5555"}})

	// otherBrowser opens Host Reclaim URL -> should gain Host role AND connect to WebSocket!
	_, reclaimedBody := mustGet(t, otherBrowser, tsrv.URL+"/r/"+code+"?host_token="+hostToken)
	if !strings.Contains(reclaimedBody, "(host)") {
		t.Fatalf("expected reclaimed browser to render host role despite prior guest cookie")
	}

	var cookieHeader string
	for _, ck := range otherBrowser.Jar.Cookies(u) {
		cookieHeader += ck.Name + "=" + ck.Value + "; "
	}
	wsURL := "ws" + strings.TrimPrefix(tsrv.URL, "http") + "/ws/rooms/" + code
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	wsConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Cookie": {cookieHeader}},
	})
	if err != nil {
		t.Fatalf("expected reclaimed host to upgrade WebSocket, got %v", err)
	}
	_ = wsConn.CloseNow()
}

func TestSetPresenter_ReturnsParticipantsBarWithShareControls(t *testing.T) {
	srv, _, rs := newTestAppServer(t)
	h := srv.Handler()
	code, hostCookies := createRoomViaHTTP(t, h, "Presenter Room", "screen", "1234", true)

	joinReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/join", strings.NewReader(url.Values{"display_name": {"MemberB"}, "pin": {"1234"}}.Encode()))
	joinReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	joinRec := httptest.NewRecorder()
	h.ServeHTTP(joinRec, joinReq)
	guestCookies := joinRec.Result().Cookies()

	plist, _ := rs.ListParticipants(context.Background(), code)
	var guestID string
	for _, p := range plist {
		if p.DisplayName == "MemberB" {
			guestID = p.ID
		}
	}

	presReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/participants/"+guestID+"/presenter", nil)
	addCookies(presReq, hostCookies)
	presRec := httptest.NewRecorder()
	h.ServeHTTP(presRec, presReq)
	if presRec.Code != http.StatusOK || !strings.Contains(presRec.Body.String(), "Members (2):") {
		t.Fatalf("expected participants_bar HTML from Make Presenter, got %d (%s)", presRec.Code, presRec.Body.String())
	}

	// Stage partial for MemberB must now contain btn-share-start!
	stageReq := httptest.NewRequest(http.MethodGet, "/r/"+code+"/partials/stage", nil)
	addCookies(stageReq, guestCookies)
	stageRec := httptest.NewRecorder()
	h.ServeHTTP(stageRec, stageReq)
	if !strings.Contains(stageRec.Body.String(), "btn-share-start") {
		t.Fatal("expected promoted presenter's stage partial to contain Share Screen button")
	}
}

// TestAllowJumpTimer checks manual Start Timer behavior (never auto-started on launch).
func TestAllowJumpTimer(t *testing.T) {
	srv, ts, rs := newTestAppServer(t)
	h := srv.Handler()

	def := models.TestDefinition{
		SchemaVersion: "1.0",
		Title:         "Free Jump Exam",
		Config:        models.TestConfig{AllowSectionJump: true},
		Sections: []models.TestSection{
			{ID: "s1", Title: "S1", DurationSeconds: 60, Questions: []models.TestQuestion{{ID: "q1", Type: models.QuestionTypeMCQ, Prompt: "P1", Options: []string{"A", "B"}, CorrectAnswer: models.StringOrList{"1"}}}},
			{ID: "s2", Title: "S2", DurationSeconds: 90, Questions: []models.TestQuestion{{ID: "q2", Type: models.QuestionTypeMCQ, Prompt: "P2", Options: []string{"A", "B"}, CorrectAnswer: models.StringOrList{"2"}}}},
		},
	}
	trec, err := ts.Create(context.Background(), "jump-1", def, models.HashSecret("e"), true)
	if err != nil {
		t.Fatalf("ts.Create: %v", err)
	}
	code, hostCookies := createRoomViaHTTP(t, h, "Jump Room", "test", "2222", true)

	// In test-mode lobby before test starts, answer sheet must be hidden.
	lobbyReq := httptest.NewRequest(http.MethodGet, "/r/"+code+"/partials/sheet", nil)
	addCookies(lobbyReq, hostCookies)
	lobbyRec := httptest.NewRecorder()
	h.ServeHTTP(lobbyRec, lobbyReq)
	if !strings.Contains(lobbyRec.Body.String(), "Closed") || strings.Contains(lobbyRec.Body.String(), "Submit Final") {
		t.Fatalf("expected locked answer sheet in test lobby before test launch, got:\n%s", lobbyRec.Body.String())
	}

	startReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/start-test", strings.NewReader(url.Values{"test_id": {trec.ID}}.Encode()))
	startReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(startReq, hostCookies)
	startRec := httptest.NewRecorder()
	h.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("start-test failed: %d", startRec.Code)
	}

	// Launching a test must not auto-start the timer; pending duration is staged instead.
	room, _ := rs.GetRoom(context.Background(), code)
	if room.TimerEndsAt != nil {
		t.Fatalf("expected timer not auto-started, got %v", room.TimerEndsAt)
	}
	if !strings.Contains(startRec.Body.String(), `data-pending-sec="150"`) || !strings.Contains(startRec.Body.String(), "Start Timer") {
		t.Fatalf("expected staged 150s timer and Start Timer button, got:\n%s", startRec.Body.String())
	}

	// Answer sheet must stay hidden and /answers rejected before timer starts.
	shBefore := httptest.NewRequest(http.MethodGet, "/r/"+code+"/partials/sheet", nil)
	addCookies(shBefore, hostCookies)
	shRecBefore := httptest.NewRecorder()
	h.ServeHTTP(shRecBefore, shBefore)
	if !strings.Contains(shRecBefore.Body.String(), "Closed") || strings.Contains(shRecBefore.Body.String(), "Submit Final") {
		t.Fatalf("expected locked answer sheet before Start Timer, got:\n%s", shRecBefore.Body.String())
	}
	ansBefore := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"q_q1": {"1"}}.Encode()))
	ansBefore.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(ansBefore, hostCookies)
	ansRecBefore := httptest.NewRecorder()
	h.ServeHTTP(ansRecBefore, ansBefore)
	if ansRecBefore.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict answering before timer starts, got %d", ansRecBefore.Code)
	}

	// Host starts timer manually inside the room -> sets combined ~150s deadline.
	before := time.Now().UTC()
	goReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/timer/start", nil)
	addCookies(goReq, hostCookies)
	goRec := httptest.NewRecorder()
	h.ServeHTTP(goRec, goReq)
	if goRec.Code != http.StatusOK {
		t.Fatalf("timer/start failed: %d (%s)", goRec.Code, goRec.Body.String())
	}
	updated, _ := rs.GetRoom(context.Background(), code)
	if updated.TimerEndsAt == nil || updated.TimerEndsAt.Sub(before) < 140*time.Second {
		t.Fatalf("expected combined timer (~150s) after Start Timer, got %v", updated.TimerEndsAt)
	}
	if !strings.Contains(goRec.Body.String(), "Stop Timer") || !strings.Contains(goRec.Body.String(), `id="room-timer"`) {
		t.Fatal("expected OOB #room-timer and Stop Timer button")
	}
}

func TestRoom_LockOnSelectPreventsChangingAnswer(t *testing.T) {
	srv, _, _ := newTestAppServer(t)
	h := srv.Handler()

	form := url.Values{
		"title":          {"Strict Exam"},
		"mode":           {"screen"},
		"pin":            {"1234"},
		"host_name":      {"Host"},
		"question_count": {"3"},
		"default_style":  {"mcq_numbers"},
		"option_count":   {"7"},
		"lock_on_select": {"1"},
		"auto_admit":     {"1"},
	}
	req := httptest.NewRequest(http.MethodPost, "/rooms", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create room failed: %d", rec.Code)
	}
	loc := strings.Split(rec.Header().Get("Location"), "?")[0]
	code := strings.Split(strings.Trim(loc, "/"), "/")[1]
	hostCookies := rec.Result().Cookies()

	// Open answer sheet, then verify 7 options rendered
	openReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/sheet/open", nil)
	addCookies(openReq, hostCookies)
	h.ServeHTTP(httptest.NewRecorder(), openReq)

	pageReq := httptest.NewRequest(http.MethodGet, "/r/"+code, nil)
	addCookies(pageReq, hostCookies)
	pageRec := httptest.NewRecorder()
	h.ServeHTTP(pageRec, pageReq)
	if !strings.Contains(pageRec.Body.String(), `value="7"`) {
		t.Fatal("expected 7 MCQ options rendered on answer sheet")
	}

	// Select answer "5" for Q1 -> succeeds
	a1 := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"q_1": {"5"}}.Encode()))
	a1.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(a1, hostCookies)
	r1 := httptest.NewRecorder()
	h.ServeHTTP(r1, a1)
	if r1.Code != http.StatusOK {
		t.Fatalf("first answer selection expected 200, got %d", r1.Code)
	}

	// Attempt to change Q1 to "2" -> rejected with 409 Conflict!
	a2 := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"q_1": {"2"}}.Encode()))
	a2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(a2, hostCookies)
	r2 := httptest.NewRecorder()
	h.ServeHTTP(r2, a2)
	if r2.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when changing locked answer, got %d", r2.Code)
	}
}

func TestRoom_CloseRoomBlocksFurtherJoinsAndAnswers(t *testing.T) {
	srv, _, _ := newTestAppServer(t)
	h := srv.Handler()
	code, hostCookies := createRoomViaHTTP(t, h, "Closable Room", "screen", "1234", true)

	closeReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/close", nil)
	addCookies(closeReq, hostCookies)
	closeRec := httptest.NewRecorder()
	h.ServeHTTP(closeRec, closeReq)
	if closeRec.Code != http.StatusOK && closeRec.Code != http.StatusSeeOther {
		t.Fatalf("expected 200 or 303 closing room, got %d", closeRec.Code)
	}

	joinReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/join", strings.NewReader(url.Values{"display_name": {"Late"}, "pin": {"1234"}}.Encode()))
	joinReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	joinRec := httptest.NewRecorder()
	h.ServeHTTP(joinRec, joinReq)
	if joinRec.Code != http.StatusGone {
		t.Fatalf("expected 410 Gone joining closed room, got %d", joinRec.Code)
	}

	ansReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"q_1": {"1"}}.Encode()))
	ansReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(ansReq, hostCookies)
	ansRec := httptest.NewRecorder()
	h.ServeHTTP(ansRec, ansReq)
	if ansRec.Code != http.StatusGone {
		t.Fatalf("expected 410 Gone answering in closed room, got %d", ansRec.Code)
	}

	// Re-entering previous closed room URL via GET must return 410 Gone and clear cookies.
	getReq := httptest.NewRequest(http.MethodGet, "/r/"+code, nil)
	addCookies(getReq, hostCookies)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusGone {
		t.Fatalf("expected 410 Gone re-entering closed room, got %d", getRec.Code)
	}
	if !strings.Contains(getRec.Body.String(), "cannot be re-entered") {
		t.Fatalf("expected closed message prohibiting re-entry")
	}
}

func TestRoom_DynamicAnswerSheetColsMatchOptionCount(t *testing.T) {
	srv, _, _ := newTestAppServer(t)
	h := srv.Handler()

	createWithOpts := func(opts string) string {
		form := url.Values{
			"title":          {"OptRoom"},
			"mode":           {"screen"},
			"pin":            {"1234"},
			"host_name":      {"Host"},
			"question_count": {"2"},
			"default_style":  {"mcq_numbers"},
			"option_count":   {opts},
		}
		req := httptest.NewRequest(http.MethodPost, "/rooms", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		loc := strings.Split(rec.Header().Get("Location"), "?")[0]
		code := strings.Split(strings.Trim(loc, "/"), "/")[1]
		getReq := httptest.NewRequest(http.MethodGet, "/r/"+code, nil)
		addCookies(getReq, rec.Result().Cookies())
		getRec := httptest.NewRecorder()
		h.ServeHTTP(getRec, getReq)
		return getRec.Body.String()
	}

	body3 := createWithOpts("3")
	if !strings.Contains(body3, `--opt-cols: 3`) {
		t.Fatalf("expected --opt-cols: 3 for 3-option room")
	}
	body5 := createWithOpts("5")
	if !strings.Contains(body5, `--opt-cols: 5`) {
		t.Fatalf("expected --opt-cols: 5 for 5-option room")
	}
}

// TestDocUploadAuth checks upload permissions, MIME sniffing, and participant-only serving.
func TestDocUploadAuth(t *testing.T) {
	srv, _, rs := newTestAppServer(t)
	h := srv.Handler()
	code, hostCookies := createRoomViaHTTP(t, h, "Doc Room", "screen", "1234", false)

	// Pending guest joins
	joinReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/join", strings.NewReader(url.Values{"display_name": {"PendingKen"}, "pin": {"1234"}}.Encode()))
	joinReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	joinRec := httptest.NewRecorder()
	h.ServeHTTP(joinRec, joinReq)
	guestCookies := joinRec.Result().Cookies()

	uploadDocs := func(cookies []*http.Cookie, files map[string][]byte) *httptest.ResponseRecorder {
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		for fname, content := range files {
			part, _ := w.CreateFormFile("files", fname)
			_, _ = part.Write(content)
		}
		_ = w.Close()
		req := httptest.NewRequest(http.MethodPost, "/r/"+code+"/docs", &body)
		req.Header.Set("Content-Type", w.FormDataContentType())
		addCookies(req, cookies)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Non-host cannot upload -> 403
	if rec := uploadDocs(guestCookies, map[string][]byte{"n1.pdf": []byte("%PDF-1.4\n")}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-host doc upload, got %d", rec.Code)
	}
	// Fake .pdf (MZ header) -> 400
	if rec := uploadDocs(hostCookies, map[string][]byte{"bad.pdf": []byte("MZ\x90\x00")}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for disguised .pdf, got %d", rec.Code)
	}
	// SVG disallowed -> 400
	if rec := uploadDocs(hostCookies, map[string][]byte{"xss.svg": []byte("<svg></svg>")}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for .svg upload, got %d", rec.Code)
	}

	// Valid PDF upload -> 200
	if rec := uploadDocs(hostCookies, map[string][]byte{"reading.pdf": []byte("%PDF-1.4\n%test")}); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid PDF upload, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Pending guest cannot fetch /r/{code}/docs/0 -> 403
	docReqPending := httptest.NewRequest(http.MethodGet, "/r/"+code+"/docs/0", nil)
	addCookies(docReqPending, guestCookies)
	docRecPending := httptest.NewRecorder()
	h.ServeHTTP(docRecPending, docReqPending)
	if docRecPending.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for pending guest fetching room doc, got %d", docRecPending.Code)
	}

	// Admit guest -> 200 with Cache-Control: no-store
	plist, _ := rs.ListParticipants(context.Background(), code)
	for _, p := range plist {
		if p.DisplayName == "PendingKen" {
			_ = rs.SetParticipantStatus(context.Background(), code, p.ID, "admitted")
		}
	}
	docReqAdm := httptest.NewRequest(http.MethodGet, "/r/"+code+"/docs/0", nil)
	addCookies(docReqAdm, guestCookies)
	docRecAdm := httptest.NewRecorder()
	h.ServeHTTP(docRecAdm, docReqAdm)
	if docRecAdm.Code != http.StatusOK || !strings.Contains(docRecAdm.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("expected 200 with no-store for admitted guest, got %d", docRecAdm.Code)
	}

	// Valid multi-image & .md uploads also work
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	if rec := uploadDocs(hostCookies, map[string][]byte{"p1.png": png, "p2.png": png}); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for multi-image upload, got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := uploadDocs(hostCookies, map[string][]byte{"notes.md": []byte("# JLPT N1\n練習問題")}); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for markdown upload, got %d (%s)", rec.Code, rec.Body.String())
	}
}

// TestPerQReveal verifies per-question reveal, quick grading, and Next Question progression.
func TestPerQReveal(t *testing.T) {
	srv, _, _ := newTestAppServer(t)
	h := srv.Handler()

	form := url.Values{
		"title":          {"Per-Q Study"},
		"mode":           {"screen"},
		"pin":            {"1234"},
		"host_name":      {"HostAvi"},
		"question_count": {"2"},
		"default_style":  {"mcq_numbers"},
		"option_count":   {"4"},
		"reveal_mode":    {"per_question"},
		"auto_admit":     {"1"},
	}
	req := httptest.NewRequest(http.MethodPost, "/rooms", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	loc := strings.Split(rec.Header().Get("Location"), "?")[0]
	code := strings.Split(strings.Trim(loc, "/"), "/")[1]
	hostCookies := rec.Result().Cookies()

	joinReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/join", strings.NewReader(url.Values{"display_name": {"GuestKen"}, "pin": {"1234"}}.Encode()))
	joinReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	joinRec := httptest.NewRecorder()
	h.ServeHTTP(joinRec, joinReq)
	guestCookies := joinRec.Result().Cookies()

	// Host opens answer sheet, then both answer Q1
	openReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/sheet/open", nil)
	addCookies(openReq, hostCookies)
	h.ServeHTTP(httptest.NewRecorder(), openReq)

	h1 := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"q_1": {"2"}}.Encode()))
	h1.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(h1, hostCookies)
	h.ServeHTTP(httptest.NewRecorder(), h1)

	g1 := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"q_1": {"4"}}.Encode()))
	g1.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(g1, guestCookies)
	h.ServeHTTP(httptest.NewRecorder(), g1)

	// Host reveals Q1 -> guest sees both answers for Q1
	revQ1 := httptest.NewRequest(http.MethodPost, "/r/"+code+"/reveal-question", strings.NewReader(url.Values{"q_key": {"1"}}.Encode()))
	revQ1.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(revQ1, hostCookies)
	revRec := httptest.NewRecorder()
	h.ServeHTTP(revRec, revQ1)
	if revRec.Code != http.StatusOK {
		t.Fatalf("reveal-question expected 200, got %d (%s)", revRec.Code, revRec.Body.String())
	}

	// Host sets official answer for Q1 -> auto-grades Q1
	keyQ1 := httptest.NewRequest(http.MethodPost, "/r/"+code+"/question-key", strings.NewReader(url.Values{"q_key": {"1"}, "official": {"2"}}.Encode()))
	keyQ1.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(keyQ1, hostCookies)
	keyRec := httptest.NewRecorder()
	h.ServeHTTP(keyRec, keyQ1)
	if keyRec.Code != http.StatusOK || !strings.Contains(keyRec.Body.String(), "cell-correct") {
		t.Fatalf("expected cell-correct after question-key, got %d", keyRec.Code)
	}

	// Advance to Q2 -> Q2 is active and unrevealed!
	nxt := httptest.NewRequest(http.MethodPost, "/r/"+code+"/next-question", nil)
	addCookies(nxt, hostCookies)
	nxtRec := httptest.NewRecorder()
	h.ServeHTTP(nxtRec, nxt)
	if nxtRec.Code != http.StatusOK || !strings.Contains(nxtRec.Body.String(), "Q2") {
		t.Fatalf("expected Q2 after next-question, got %d", nxtRec.Code)
	}
}

// TestPresenceBar checks Connected and Submitted counters in the participants strip.
func TestPresenceBar(t *testing.T) {
	srv, _, _ := newTestAppServer(t)
	h := srv.Handler()
	code, hostCookies := createRoomViaHTTP(t, h, "Presence Room", "screen", "1234", true)

	pReq := httptest.NewRequest(http.MethodGet, "/r/"+code+"/partials/participants", nil)
	addCookies(pReq, hostCookies)
	pRec := httptest.NewRecorder()
	h.ServeHTTP(pRec, pReq)
	body := pRec.Body.String()
	if pRec.Code != http.StatusOK || !strings.Contains(body, "Connected:") || !strings.Contains(body, "Submitted:") {
		t.Fatalf("expected Connected and Submitted summary in participants_bar, got %d:\n%s", pRec.Code, body)
	}
}

// TestApplyKeyMetrics checks sequential Apply & Grade and per-user result counts including the host.
func TestApplyKeyMetrics(t *testing.T) {
	srv, _, _ := newTestAppServer(t)
	h := srv.Handler()

	// Create room starting at Q5 with 3 questions
	form := url.Values{
		"title":          {"Metrics Room"},
		"mode":           {"screen"},
		"pin":            {"1234"},
		"host_name":      {"HostAvi"},
		"start_number":   {"5"},
		"question_count": {"3"},
		"default_style":  {"mcq_numbers"},
		"option_count":   {"4"},
		"auto_admit":     {"1"},
	}
	req := httptest.NewRequest(http.MethodPost, "/rooms", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	loc := strings.Split(rec.Header().Get("Location"), "?")[0]
	code := strings.Split(strings.Trim(loc, "/"), "/")[1]
	hostCookies := rec.Result().Cookies()

	// Confirm Shared Stage page exposes direct upload option alongside Share Screen
	roomReq := httptest.NewRequest(http.MethodGet, "/r/"+code, nil)
	addCookies(roomReq, hostCookies)
	roomRec := httptest.NewRecorder()
	h.ServeHTTP(roomRec, roomReq)
	if !strings.Contains(roomRec.Body.String(), "Upload PDF / Image / MD") {
		t.Fatalf("expected Shared Stage header upload option for host")
	}

	// Guest joins
	joinReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/join", strings.NewReader(url.Values{"display_name": {"MemberB"}, "pin": {"1234"}}.Encode()))
	joinReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	joinRec := httptest.NewRecorder()
	h.ServeHTTP(joinRec, joinReq)
	guestCookies := joinRec.Result().Cookies()

	// Host opens answer sheet, then answers Q5=2 (right), Q6=1 (wrong), Q7="" (unanswered)
	openReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/sheet/open", nil)
	addCookies(openReq, hostCookies)
	h.ServeHTTP(httptest.NewRecorder(), openReq)

	hAns := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"q_5": {"2"}, "q_6": {"1"}, "q_7": {""}}.Encode()))
	hAns.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(hAns, hostCookies)
	h.ServeHTTP(httptest.NewRecorder(), hAns)

	// Guest answers Q5=2 (right), Q6=3 (right), Q7=4 (right)
	gAns := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"q_5": {"2"}, "q_6": {"3"}, "q_7": {"4"}}.Encode()))
	gAns.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(gAns, guestCookies)
	h.ServeHTTP(httptest.NewRecorder(), gAns)

	// Host reveals
	revReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/reveal", nil)
	addCookies(revReq, hostCookies)
	h.ServeHTTP(httptest.NewRecorder(), revReq)

	// Simulate real browser submission of #end-answer-key-form: inline key_* are empty strings while quick answer_key has sequential answers "2, 3, 4"
	akForm := url.Values{
		"key_5":      {""},
		"key_6":      {""},
		"key_7":      {""},
		"answer_key": {"2, 3, 4"},
	}
	akReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answer-key", strings.NewReader(akForm.Encode()))
	akReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(akReq, hostCookies)
	akRec := httptest.NewRecorder()
	h.ServeHTTP(akRec, akReq)

	akBody := akRec.Body.String()
	if akRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on answer-key, got %d", akRec.Code)
	}
	// Verify Host metrics (1/2 score; Total 3, Answered 2, Right 1, Wrong 1, Unanswered 1) & Guest metrics (3/3 score)
	for _, want := range []string{"Member Results Summary", "Total Q", "Answered", "Right", "Wrong", "Unanswered", "1/2", "3/3", `value="2"`, `value="3"`, `value="4"`} {
		if !strings.Contains(akBody, want) {
			t.Fatalf("expected %q in reveal matrix after Apply & Grade, got:\n%s", want, akBody)
		}
	}
}

// TestDocAutoClean verifies temporary uploads are removed when a room ends or after DocTTL expires.
func TestDocAutoClean(t *testing.T) {
	tmp := t.TempDir()
	conn, err := db.Open(filepath.Join(tmp, "clean.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	upDir := filepath.Join(tmp, "uploads")
	cfg := config.Config{
		Addr:      ":0",
		DBPath:    filepath.Join(tmp, "clean.db"),
		UploadDir: upDir,
		DocTTL:    1 * time.Second,
	}
	ts := store.NewTestStore(conn)
	rs := store.NewRoomStore(conn)
	hub := realtime.NewHub(rs, ts)
	srv, err := server.New(cfg, ts, rs, hub)
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	h := srv.Handler()

	// Helper to upload one tiny PDF to a room.
	postPDF := func(code string, cookies []*http.Cookie) {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		part, _ := w.CreateFormFile("files", "tmp.pdf")
		_, _ = part.Write([]byte("%PDF-1.4\n%tmp"))
		_ = w.Close()
		req := httptest.NewRequest(http.MethodPost, "/r/"+code+"/docs", &buf)
		req.Header.Set("Content-Type", w.FormDataContentType())
		addCookies(req, cookies)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("upload failed: %d (%s)", rec.Code, rec.Body.String())
		}
	}

	// 1. Closing a room removes its uploaded file immediately.
	c1, cookies1 := createRoomViaHTTP(t, h, "Close Clean", "screen", "1234", true)
	postPDF(c1, cookies1)
	r1, _ := rs.GetRoom(context.Background(), c1)
	if len(r1.Docs) != 1 {
		t.Fatalf("expected 1 doc before close, got %d", len(r1.Docs))
	}
	file1 := filepath.Join(upDir, "room_docs", r1.Docs[0].StoredName)
	if _, err := os.Stat(file1); err != nil {
		t.Fatalf("expected file on disk before close: %v", err)
	}
	closeReq := httptest.NewRequest(http.MethodPost, "/r/"+c1+"/close", nil)
	addCookies(closeReq, cookies1)
	h.ServeHTTP(httptest.NewRecorder(), closeReq)
	if _, err := os.Stat(file1); !os.IsNotExist(err) {
		t.Fatalf("expected file removed after close, stat err=%v", err)
	}
	r1After, _ := rs.GetRoom(context.Background(), c1)
	if len(r1After.Docs) != 0 {
		t.Fatalf("expected room docs cleared after close, got %#v", r1After.Docs)
	}

	// 2. CleanDocs deletes files past DocTTL even if room is still open.
	c2, cookies2 := createRoomViaHTTP(t, h, "TTL Clean", "screen", "1234", true)
	postPDF(c2, cookies2)
	r2, _ := rs.GetRoom(context.Background(), c2)
	file2 := filepath.Join(upDir, "room_docs", r2.Docs[0].StoredName)
	// Wait past 1s TTL (UploadedAt uses whole seconds).
	time.Sleep(2100 * time.Millisecond)
	if n := srv.CleanDocs(context.Background()); n != 1 {
		t.Fatalf("expected CleanDocs to clean 1 expired room, cleaned %d", n)
	}
	if _, err := os.Stat(file2); !os.IsNotExist(err) {
		t.Fatalf("expected expired file deleted by CleanDocs, stat err=%v", err)
	}
	r2After, _ := rs.GetRoom(context.Background(), c2)
	if len(r2After.Docs) != 0 {
		t.Fatalf("expected expired docs cleared from DB, got %#v", r2After.Docs)
	}
}

// TestEmptyRoomAutoClose verifies rooms with zero connected users auto-close past EmptyTTL.
func TestEmptyRoomAutoClose(t *testing.T) {
	tmp := t.TempDir()
	conn, err := db.Open(filepath.Join(tmp, "empty.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	cfg := config.Config{
		Addr:      ":0",
		DBPath:    filepath.Join(tmp, "empty.db"),
		UploadDir: filepath.Join(tmp, "uploads"),
		EmptyTTL:  40 * time.Millisecond,
	}
	ts := store.NewTestStore(conn)
	rs := store.NewRoomStore(conn)
	hub := realtime.NewHub(rs, ts)
	srv, err := server.New(cfg, ts, rs, hub)
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	tsrv := httptest.NewServer(srv.Handler())
	defer tsrv.Close()

	// Create two rooms: R1 stays empty; R2 has an online WebSocket member.
	code1, _ := createRoomViaHTTP(t, srv.Handler(), "Idle Room", "screen", "1234", true)
	code2, host2 := createRoomViaHTTP(t, srv.Handler(), "Busy Room", "screen", "1234", true)

	wsURL := "ws" + strings.TrimPrefix(tsrv.URL, "http") + "/ws/rooms/" + code2
	var ckHdr string
	for _, c := range host2 {
		ckHdr += c.Name + "=" + c.Value + "; "
	}
	wsCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	wsConn, _, err := websocket.Dial(wsCtx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": {ckHdr}}})
	if err != nil {
		t.Fatalf("dial ws for Busy Room: %v", err)
	}
	defer func() { _ = wsConn.CloseNow() }()

	time.Sleep(80 * time.Millisecond)
	if closed := srv.CleanEmptyRooms(context.Background()); closed != 1 {
		t.Fatalf("expected 1 empty room auto-closed, got %d", closed)
	}
	r1, _ := rs.GetRoom(context.Background(), code1)
	r2, _ := rs.GetRoom(context.Background(), code2)
	if !r1.IsClosed {
		t.Fatal("expected idle room with zero members to be closed")
	}
	if r2.IsClosed {
		t.Fatal("expected room with online member to remain open")
	}
}

// TestDocBlobAndCron verifies 20MB ticket signing, Vercel Blob commit validation, redirect serving, close delete, and Cron auth.
func TestDocBlobAndCron(t *testing.T) {
	var deleted []string
	blobSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.pdf":
			_, _ = w.Write([]byte("%PDF-1.4\nhello"))
		case "/bad.pdf":
			_, _ = w.Write([]byte("MZ\x90\x00"))
		case "/delete":
			var body struct {
				URLs []string `json:"urls"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			deleted = append(deleted, body.URLs...)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer blobSrv.Close()

	tmp := t.TempDir()
	conn, err := db.Open(filepath.Join(tmp, "blob.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	cfg := config.Config{
		Addr:        ":0",
		DBPath:      filepath.Join(tmp, "blob.db"),
		UploadDir:   filepath.Join(tmp, "uploads"),
		BlobToken:   "vercel_blob_rw_test",
		CronSecret:  "topsecret",
		DocMaxBytes: 20 << 20,
	}
	ts := store.NewTestStore(conn)
	rs := store.NewRoomStore(conn)
	hub := realtime.NewHub(rs, ts)
	srv, err := server.New(cfg, ts, rs, hub)
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	srv.SetBlobBaseURL(blobSrv.URL)
	h := srv.Handler()

	code, hostCookies := createRoomViaHTTP(t, h, "Blob Room", "screen", "1234", true)

	// 1. Over 20 MB rejected, valid PDF receives signed ticket.
	overReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/docs/ticket", strings.NewReader(`{"files":[{"name":"huge.pdf","size":22020096}]}`))
	addCookies(overReq, hostCookies)
	overRec := httptest.NewRecorder()
	h.ServeHTTP(overRec, overReq)
	if overRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >20MB ticket, got %d", overRec.Code)
	}

	okReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/docs/ticket", strings.NewReader(`{"files":[{"name":"ok.pdf","size":1024}]}`))
	addCookies(okReq, hostCookies)
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK || !strings.Contains(okRec.Body.String(), `"mode":"blob"`) {
		t.Fatalf("expected mode=blob ticket, got %d (%s)", okRec.Code, okRec.Body.String())
	}

	// 2. Fake header blob gets rejected and deleted.
	badCommit := httptest.NewRequest(http.MethodPost, "/r/"+code+"/docs/commit", strings.NewReader(`{"files":[{"url":"`+blobSrv.URL+`/bad.pdf","name":"bad.pdf","kind":"pdf"}]}`))
	addCookies(badCommit, hostCookies)
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badCommit)
	if badRec.Code != http.StatusBadRequest || len(deleted) != 1 {
		t.Fatalf("expected 400 + immediate delete on spoofed blob, got %d deleted=%#v", badRec.Code, deleted)
	}

	// 3. Valid commit saves blob URL, /docs/0 redirects 302, /close deletes blob URL.
	deleted = nil
	goodCommit := httptest.NewRequest(http.MethodPost, "/r/"+code+"/docs/commit", strings.NewReader(`{"files":[{"url":"`+blobSrv.URL+`/ok.pdf","name":"ok.pdf","kind":"pdf"}]}`))
	addCookies(goodCommit, hostCookies)
	goodRec := httptest.NewRecorder()
	h.ServeHTTP(goodRec, goodCommit)
	if goodRec.Code != http.StatusOK || !strings.Contains(goodRec.Body.String(), "doc-canvas") {
		t.Fatalf("expected 200 stage after blob commit, got %d", goodRec.Code)
	}

	getDoc := httptest.NewRequest(http.MethodGet, "/r/"+code+"/docs/0", nil)
	addCookies(getDoc, hostCookies)
	docRec := httptest.NewRecorder()
	h.ServeHTTP(docRec, getDoc)
	if docRec.Code != http.StatusFound || docRec.Header().Get("Location") != blobSrv.URL+"/ok.pdf" {
		t.Fatalf("expected 302 redirect to blob URL, got %d loc=%q", docRec.Code, docRec.Header().Get("Location"))
	}

	closeReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/close", nil)
	addCookies(closeReq, hostCookies)
	h.ServeHTTP(httptest.NewRecorder(), closeReq)
	if len(deleted) != 1 || deleted[0] != blobSrv.URL+"/ok.pdf" {
		t.Fatalf("expected End Room to delete blob URL, got %#v", deleted)
	}

	// 4. Cron endpoint enforces CRON_SECRET.
	unauth := httptest.NewRequest(http.MethodGet, "/api/cron/clean", nil)
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, unauth)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without CRON_SECRET, got %d", unauthRec.Code)
	}
	authReq := httptest.NewRequest(http.MethodGet, "/api/cron/clean", nil)
	authReq.Header.Set("Authorization", "Bearer topsecret")
	authRec := httptest.NewRecorder()
	h.ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusOK || !strings.Contains(authRec.Body.String(), `"rooms"`) {
		t.Fatalf("expected 200 JSON from cron endpoint, got %d (%s)", authRec.Code, authRec.Body.String())
	}
}

// TestLazyTimerExpiry checks expired active timers resolve cleanly on request without goroutines.
func TestLazyTimerExpiry(t *testing.T) {
	srv, _, rs := newTestAppServer(t)
	h := srv.Handler()
	code, hostCookies := createRoomViaHTTP(t, h, "Lazy Timer", "screen", "1234", true)

	past := time.Now().UTC().Add(-2 * time.Second)
	if err := rs.SetTimer(context.Background(), code, &past); err != nil {
		t.Fatalf("SetTimer: %v", err)
	}

	// Loading sheet triggers lazy timer resolution -> screen round reveals automatically.
	req := httptest.NewRequest(http.MethodGet, "/r/"+code+"/partials/sheet", nil)
	addCookies(req, hostCookies)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Revealed Answers") {
		t.Fatalf("expected expired timer to reveal round lazily, got %d:\n%s", rec.Code, rec.Body.String())
	}
}

// TestSheetOpenGate checks that answer sheets stay hidden and blocked until the host opens them.
func TestSheetOpenGate(t *testing.T) {
	srv, _, _ := newTestAppServer(t)
	h := srv.Handler()
	code, hostCookies := createRoomViaHTTP(t, h, "Gate Room", "screen", "1234", true)

	joinReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/join", strings.NewReader(url.Values{"display_name": {"MemberA"}, "pin": {"1234"}}.Encode()))
	joinReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	joinRec := httptest.NewRecorder()
	h.ServeHTTP(joinRec, joinReq)
	guestCookies := joinRec.Result().Cookies()

	// Before opening: host sees Open Answer Sheet button, guest sees no inputs or Open button.
	hSheet := httptest.NewRequest(http.MethodGet, "/r/"+code+"/partials/sheet", nil)
	addCookies(hSheet, hostCookies)
	hRec := httptest.NewRecorder()
	h.ServeHTTP(hRec, hSheet)
	if !strings.Contains(hRec.Body.String(), "Open Answer Sheet") || strings.Contains(hRec.Body.String(), "Submit Final") {
		t.Fatalf("expected closed sheet with host button, got:\n%s", hRec.Body.String())
	}

	gSheet := httptest.NewRequest(http.MethodGet, "/r/"+code+"/partials/sheet", nil)
	addCookies(gSheet, guestCookies)
	gRec := httptest.NewRecorder()
	h.ServeHTTP(gRec, gSheet)
	if strings.Contains(gRec.Body.String(), "Open Answer Sheet") || strings.Contains(gRec.Body.String(), `name="q_1"`) {
		t.Fatalf("expected closed sheet without inputs for guest, got:\n%s", gRec.Body.String())
	}

	// Answering before open is rejected with 409; non-host opening is rejected with 403.
	earlyAns := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"q_1": {"1"}}.Encode()))
	earlyAns.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(earlyAns, guestCookies)
	earlyRec := httptest.NewRecorder()
	h.ServeHTTP(earlyRec, earlyAns)
	if earlyRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 before sheet opens, got %d", earlyRec.Code)
	}

	guestOpen := httptest.NewRequest(http.MethodPost, "/r/"+code+"/sheet/open", nil)
	addCookies(guestOpen, guestCookies)
	guestOpenRec := httptest.NewRecorder()
	h.ServeHTTP(guestOpenRec, guestOpen)
	if guestOpenRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-host opening sheet, got %d", guestOpenRec.Code)
	}

	// Host opens sheet -> inputs visible and answers accepted.
	hostOpen := httptest.NewRequest(http.MethodPost, "/r/"+code+"/sheet/open", nil)
	addCookies(hostOpen, hostCookies)
	openRec := httptest.NewRecorder()
	h.ServeHTTP(openRec, hostOpen)
	if openRec.Code != http.StatusOK || !strings.Contains(openRec.Body.String(), "Submit Final") {
		t.Fatalf("expected open sheet after host click, got %d:\n%s", openRec.Code, openRec.Body.String())
	}

	okAns := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"q_1": {"2"}}.Encode()))
	okAns.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(okAns, guestCookies)
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okAns)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 after sheet opens, got %d", okRec.Code)
	}
}

// TestSubmitFinalLock checks that Submit Final locks both answered and empty sheets against edits.
func TestSubmitFinalLock(t *testing.T) {
	srv, _, _ := newTestAppServer(t)
	h := srv.Handler()
	code, hostCookies := createRoomViaHTTP(t, h, "Lock Room", "screen", "1234", true)

	openReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/sheet/open", nil)
	addCookies(openReq, hostCookies)
	h.ServeHTTP(httptest.NewRecorder(), openReq)

	joinReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/join", strings.NewReader(url.Values{"display_name": {"EmptyGuest"}, "pin": {"1234"}}.Encode()))
	joinReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	joinRec := httptest.NewRecorder()
	h.ServeHTTP(joinRec, joinReq)
	guestCookies := joinRec.Result().Cookies()

	// Host submits final with an answer -> locked UI and 409 on edits.
	subReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"q_1": {"2"}, "lock": {"1"}}.Encode()))
	subReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(subReq, hostCookies)
	subRec := httptest.NewRecorder()
	h.ServeHTTP(subRec, subReq)
	if subRec.Code != http.StatusOK || !strings.Contains(subRec.Body.String(), "Submitted · Locked") || strings.Contains(subRec.Body.String(), "Submit Final") {
		t.Fatalf("expected locked sheet after Submit Final, got %d:\n%s", subRec.Code, subRec.Body.String())
	}

	retryReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"q_1": {"3"}}.Encode()))
	retryReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(retryReq, hostCookies)
	retryRec := httptest.NewRecorder()
	h.ServeHTTP(retryRec, retryReq)
	if retryRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 editing after Submit Final, got %d", retryRec.Code)
	}

	// Guest clicks Submit Final with zero answers -> sentinel lock still blocks later edits.
	emptySub := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"lock": {"1"}}.Encode()))
	emptySub.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(emptySub, guestCookies)
	emptyRec := httptest.NewRecorder()
	h.ServeHTTP(emptyRec, emptySub)
	if emptyRec.Code != http.StatusOK || !strings.Contains(emptyRec.Body.String(), "Submitted · Locked") {
		t.Fatalf("expected locked sheet after empty Submit Final, got %d", emptyRec.Code)
	}

	lateReq := httptest.NewRequest(http.MethodPost, "/r/"+code+"/answers", strings.NewReader(url.Values{"q_1": {"1"}}.Encode()))
	lateReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addCookies(lateReq, guestCookies)
	lateRec := httptest.NewRecorder()
	h.ServeHTTP(lateRec, lateReq)
	if lateRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 after empty Submit Final, got %d", lateRec.Code)
	}
}

// TestBlobDirectPut verifies POST /r/{code}/docs uploads directly to Vercel Blob when configured.
func TestBlobDirectPut(t *testing.T) {
	var putPath string
	var blobSrv *httptest.Server
	blobSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			putPath = r.URL.Path
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"url":"` + blobSrv.URL + r.URL.Path + `"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer blobSrv.Close()

	tmp := t.TempDir()
	conn, err := db.Open(filepath.Join(tmp, "direct.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	cfg := config.Config{
		Addr:        ":0",
		DBPath:      filepath.Join(tmp, "direct.db"),
		UploadDir:   filepath.Join(tmp, "uploads"),
		BlobToken:   "vercel_blob_rw_test",
		DocMaxBytes: 20 << 20,
	}
	ts := store.NewTestStore(conn)
	rs := store.NewRoomStore(conn)
	srv, err := server.New(cfg, ts, rs, realtime.NewHub(rs, ts))
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	srv.SetBlobBaseURL(blobSrv.URL)
	h := srv.Handler()
	code, hostCookies := createRoomViaHTTP(t, h, "Direct Blob", "screen", "1234", true)

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("files", "notes.pdf")
	_, _ = fw.Write([]byte("%PDF-1.4\nhello"))
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/r/"+code+"/docs", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	addCookies(req, hostCookies)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "doc-canvas") {
		t.Fatalf("expected 200 doc-canvas from direct blob upload, got %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.HasPrefix(putPath, "/room_docs/"+code+"/") {
		t.Fatalf("expected PUT to /room_docs/%s/..., got %q", code, putPath)
	}
}
