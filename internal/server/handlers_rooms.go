package server

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"studyroom/internal/models"
	"studyroom/internal/store"
)

const maxRoomDocUploadBytes = 50 << 20 // 50 MB

func (s *Server) registerPageAndRoomRoutes() {
	s.mux.HandleFunc("GET /", s.handleHome)
	s.mux.HandleFunc("POST /rooms", s.handleCreateRoom)
	s.mux.HandleFunc("GET /rooms/join", s.handleJoinRedirect)
	s.mux.HandleFunc("GET /r/{code}", s.handleRoomPage)
	s.mux.HandleFunc("POST /r/{code}/join", s.handleRoomJoin)
	s.mux.HandleFunc("GET /r/{code}/waiting-status", s.handleRoomWaitingStatus)

	s.mux.HandleFunc("POST /r/{code}/participants/{pid}/admit", s.handleParticipantAction("admitted"))
	s.mux.HandleFunc("POST /r/{code}/participants/{pid}/deny", s.handleParticipantAction("denied"))
	s.mux.HandleFunc("POST /r/{code}/participants/{pid}/kick", s.handleParticipantAction("kicked"))
	s.mux.HandleFunc("POST /r/{code}/participants/{pid}/presenter", s.handleSetPresenter)
	s.mux.HandleFunc("POST /r/{code}/auto-admit", s.handleToggleAutoAdmit)

	s.mux.HandleFunc("POST /r/{code}/config-sheet", s.handleConfigSheet)
	s.mux.HandleFunc("POST /r/{code}/add-question", s.handleRoomAddQuestion)
	s.mux.HandleFunc("POST /r/{code}/update-question", s.handleRoomUpdateQuestion)
	s.mux.HandleFunc("POST /r/{code}/start-test", s.handleStartTestRound)
	s.mux.HandleFunc("POST /r/{code}/advance-section", s.handleAdvanceSection)
	s.mux.HandleFunc("POST /r/{code}/answers", s.handleSaveRoomAnswers)
	s.mux.HandleFunc("POST /r/{code}/reveal", s.handleRevealRound)
	s.mux.HandleFunc("POST /r/{code}/answer-key", s.handleApplyAnswerKey)
	s.mux.HandleFunc("POST /r/{code}/grade", s.handleToggleCellGrade)
	s.mux.HandleFunc("POST /r/{code}/next-round", s.handleNextRound)
	s.mux.HandleFunc("POST /r/{code}/close", s.handleCloseRoom)

	s.mux.HandleFunc("POST /r/{code}/docs", s.handleRoomDocsUpload)
	s.mux.HandleFunc("POST /r/{code}/docs/ticket", s.handleDocTicket)
	s.mux.HandleFunc("POST /r/{code}/docs/commit", s.handleDocCommit)
	s.mux.HandleFunc("POST /r/{code}/docs/clear", s.handleRoomDocsClear)
	s.mux.HandleFunc("GET /r/{code}/docs/{idx}", s.handleRoomDocServe)

	s.mux.HandleFunc("POST /r/{code}/reveal-question", s.handleRevealQuestion)
	s.mux.HandleFunc("POST /r/{code}/next-question", s.handleNextQuestion)
	s.mux.HandleFunc("POST /r/{code}/question-key", s.handleQuestionKey)

	s.mux.HandleFunc("POST /r/{code}/timer/start", s.handleStartTimer)
	s.mux.HandleFunc("POST /r/{code}/timer/stop", s.handleStopTimer)
	s.mux.HandleFunc("POST /r/{code}/sheet/open", s.handleOpenSheet)

	s.mux.HandleFunc("GET /r/{code}/partials/waiting", s.handlePartialWaiting)
	s.mux.HandleFunc("GET /r/{code}/partials/participants", s.handlePartialParticipants)
	s.mux.HandleFunc("GET /r/{code}/partials/stage", s.handlePartialStage)
	s.mux.HandleFunc("GET /r/{code}/partials/sheet", s.handlePartialSheet)
	s.mux.HandleFunc("GET /r/{code}/partials/history", s.handlePartialHistory)

	s.mux.HandleFunc("GET /ws/rooms/{code}", s.handleRoomWS)
}

func (s *Server) handleJoinRedirect(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("code")))
	if code == "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/r/"+url.PathEscape(code), http.StatusSeeOther)
}

func (s *Server) handleCreateRoom(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" {
		title = "Study Group Room"
	}
	hostName := strings.TrimSpace(r.FormValue("host_name"))
	if hostName == "" {
		hostName = "Host"
	}
	pin := strings.TrimSpace(r.FormValue("pin"))
	if pin == "" {
		pin = "1234"
	}
	mode := r.FormValue("mode")
	if mode != "test" {
		mode = "screen"
	}

	startNum, _ := strconv.Atoi(r.FormValue("start_number"))
	if startNum < 1 {
		startNum = 1
	}
	qCount, _ := strconv.Atoi(r.FormValue("question_count"))
	if qCount < 1 {
		qCount = 10
	}
	defaultStyle := strings.TrimSpace(r.FormValue("default_style"))
	if defaultStyle == "" {
		defaultStyle = string(models.StyleMCQNumbers)
	}
	optCount, _ := strconv.Atoi(r.FormValue("option_count"))
	if optCount < 2 {
		optCount = 4
	}
	durMin, _ := strconv.Atoi(r.FormValue("timer_minutes"))
	if durMin < 0 {
		durMin = 0
	}
	lockOnSelect := r.FormValue("lock_on_select") == "1"
	keyMap := models.ParseQuickAnswerKey(r.FormValue("answer_key"))
	sheet := models.BuildDefaultSheet(startNum, qCount, defaultStyle, optCount, durMin*60, true, lockOnSelect, keyMap)
	if r.FormValue("reveal_mode") == models.RevealPerQuestion {
		sheet.RevealMode = models.RevealPerQuestion
	}

	hostToken, err := models.RandomToken(16)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	sessToken, err := models.RandomToken(16)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	testID := strings.TrimSpace(r.FormValue("test_id"))
	durSec := durMin * 60
	if mode == "test" && testID != "" {
		if rec, err := s.tests.GetByID(r.Context(), testID); err == nil && len(rec.Definition.Sections) > 0 {
			if rec.Definition.Config.AllowSectionJump {
				durSec = rec.Definition.TotalDurationSeconds()
			} else {
				durSec = rec.Definition.Sections[0].DurationSeconds
			}
		} else {
			testID = ""
		}
	}

	// Timer does not auto-start on room creation; host starts it manually inside the room.
	room, _, err := s.rooms.CreateRoom(r.Context(), store.CreateRoomInput{
		Title:           title,
		Mode:            mode,
		PIN:             pin,
		AutoAdmit:       r.FormValue("auto_admit") == "1",
		HostName:        hostName,
		HostTokenHash:   models.HashSecret(hostToken),
		HostSessionHash: models.HashSecret(sessToken),
		Sheet:           sheet,
		ActiveTestID:    testID,
		DurationSeconds: 0,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_ = durSec

	SetRoomSessionCookie(w, r, room.Code, sessToken)
	SetRoomHostCookie(w, r, room.Code, hostToken)
	http.Redirect(w, r, "/r/"+room.Code+"?created=1", http.StatusSeeOther)
}

func (s *Server) handleRoomPage(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
	room, err := s.rooms.GetRoom(r.Context(), code)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	s.maybeLazyClean(r.Context())

	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, private")
	w.Header().Set("Pragma", "no-cache")

	if room.IsClosed {
		ClearRoomCookies(w, r, room.Code)
		s.renderPage(w, http.StatusGone, "room_closed.html", map[string]any{
			"Title":     "Room Closed — " + room.Title,
			"ActiveNav": "home",
			"Room":      room,
		})
		return
	}

	s.syncTimers(r.Context(), &room)

	// Host reclaim via ?host_token=...
	if reclaimTok := strings.TrimSpace(r.URL.Query().Get("host_token")); reclaimTok != "" {
		if HasHostSecret(reclaimTok, room.HostTokenHash) {
			SetRoomHostCookie(w, r, room.Code, reclaimTok)
		}
	}

	p, ok := s.resolveRoomParticipant(r, room)
	if !ok {
		s.renderPage(w, http.StatusOK, "room_gate.html", map[string]any{
			"Title":     "Join " + room.Title,
			"ActiveNav": "home",
			"Room":      room,
		})
		return
	}

	if p.Status == "pending" || p.Status == "denied" || p.Status == "kicked" {
		s.renderPage(w, http.StatusOK, "room_waiting.html", map[string]any{
			"Title":       "Waiting Room — " + room.Title,
			"ActiveNav":   "home",
			"Room":        room,
			"Participant": p,
		})
		return
	}

	data, err := s.buildRoomViewData(r, room, p)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if r.URL.Query().Get("created") == "1" && p.Role == "host" {
		data["HostReclaimToken"] = ReadRoomHostCookie(r, room.Code)
	}
	s.renderPage(w, http.StatusOK, "room.html", data)
}

func (s *Server) handleRoomJoin(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
	room, err := s.rooms.GetRoom(r.Context(), code)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	s.maybeLazyClean(r.Context())

	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, private")
	w.Header().Set("Pragma", "no-cache")

	if room.IsClosed {
		ClearRoomCookies(w, r, room.Code)
		s.renderPage(w, http.StatusGone, "room_closed.html", map[string]any{
			"Title":     "Room Closed — " + room.Title,
			"ActiveNav": "home",
			"Room":      room,
		})
		return
	}

	s.syncTimers(r.Context(), &room)

	ip := clientIP(r, s.cfg.TrustProxy)
	if !s.pinLimiter.Allow(ip, room.Code) {
		s.renderPage(w, http.StatusTooManyRequests, "room_gate.html", map[string]any{
			"Title":     "Join " + room.Title,
			"ActiveNav": "home",
			"Room":      room,
			"Error":     "Too many incorrect PIN attempts. Please wait 5 minutes and try again.",
		})
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(r.FormValue("display_name"))
	if name == "" {
		name = "Study Member"
	}
	pin := strings.TrimSpace(r.FormValue("pin"))
	if !models.VerifyPIN(room.Code, pin, room.PINHash) {
		s.pinLimiter.RecordFailure(ip, room.Code)
		s.renderPage(w, http.StatusUnauthorized, "room_gate.html", map[string]any{
			"Title":     "Join " + room.Title,
			"ActiveNav": "home",
			"Room":      room,
			"Error":     "Incorrect Room PIN.",
			"LastName":  name,
		})
		return
	}
	s.pinLimiter.Reset(ip, room.Code)

	rawSess := ReadRoomSessionCookie(r, room.Code)
	if rawSess == "" {
		rawSess, err = models.RandomToken(16)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	status := "pending"
	if room.AutoAdmit {
		status = "admitted"
	}
	p, err := s.rooms.CreateOrRefreshParticipant(r.Context(), room.Code, name, status, models.HashSecret(rawSess))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	SetRoomSessionCookie(w, r, room.Code, rawSess)
	if p.Status == "pending" {
		s.hub.NotifyWaitingUpdate(room.Code)
	} else if p.Status == "admitted" {
		s.hub.BroadcastSync(room.Code, "participants")
	}
	http.Redirect(w, r, "/r/"+room.Code, http.StatusSeeOther)
}


func (s *Server) handleRoomWaitingStatus(w http.ResponseWriter, r *http.Request) {
	room, p, ok := s.requireParticipant(w, r, false)
	if !ok {
		return
	}
	if room.IsClosed {
		w.Header().Set("HX-Redirect", "/r/"+room.Code)
		w.WriteHeader(http.StatusGone)
		return
	}
	if p.Status == "admitted" {
		w.Header().Set("HX-Redirect", "/r/"+room.Code)
		w.WriteHeader(http.StatusOK)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if p.Status == "denied" || p.Status == "kicked" {
		_, _ = fmt.Fprintf(w, `<div class="alert alert-error">Your access to this room was %s by the host.</div>`, htmlEscape(p.Status))
		return
	}
	_, _ = fmt.Fprintf(w, `<div class="alert alert-info">Waiting for the host to admit <strong>%s</strong>...</div>`, htmlEscape(p.DisplayName))
}

func (s *Server) handleParticipantAction(targetStatus string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		room, _, ok := s.requireHost(w, r)
		if !ok {
			return
		}
		pid := r.PathValue("pid")
		if err := s.rooms.SetParticipantStatus(r.Context(), room.Code, pid, targetStatus); err != nil {
			http.Error(w, "participant not found", http.StatusNotFound)
			return
		}
		if targetStatus == "kicked" || targetStatus == "denied" {
			s.hub.KickParticipant(room.Code, pid, "removed by host")
		}
		s.hub.BroadcastSync(room.Code, "waiting", "participants", "sheet")
		s.renderWaitingAndParticipants(w, r, room.Code)
	}
}

func (s *Server) handleSetPresenter(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	pid := r.PathValue("pid")
	if room.PresenterParticipantID != "" && room.PresenterParticipantID != pid {
		s.hub.StopPresenterShare(room.Code, room.PresenterParticipantID)
	}
	if err := s.rooms.SetPresenter(r.Context(), room.Code, pid); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.BroadcastSync(room.Code, "participants", "stage")
	updated, err := s.rooms.GetRoom(r.Context(), room.Code)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.renderParticipantsPartial(w, r.Context(), updated, host)
}

func (s *Server) handleToggleAutoAdmit(w http.ResponseWriter, r *http.Request) {
	room, _, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	auto := r.FormValue("auto_admit") == "1"
	if err := s.rooms.SetAutoAdmit(r.Context(), room.Code, auto); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.BroadcastSync(room.Code, "waiting")
	s.renderWaitingAndParticipants(w, r, room.Code)
}

func (s *Server) handleConfigSheet(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	startNum, _ := strconv.Atoi(r.FormValue("start_number"))
	qCount, _ := strconv.Atoi(r.FormValue("question_count"))
	style := strings.TrimSpace(r.FormValue("default_style"))
	optCount, _ := strconv.Atoi(r.FormValue("option_count"))
	if optCount < 2 {
		optCount = room.Sheet.OptionCount
	}
	if optCount < 2 {
		optCount = 4
	}
	durMin, _ := strconv.Atoi(r.FormValue("timer_minutes"))
	if durMin < 0 {
		durMin = 0
	}
	allowEdit := r.FormValue("allow_edit") != "0"
	lockOnSelect := r.FormValue("lock_on_select") == "1"
	keyMap := models.ParseQuickAnswerKey(r.FormValue("answer_key"))
	sheet := models.BuildDefaultSheet(startNum, qCount, style, optCount, durMin*60, allowEdit, lockOnSelect, keyMap)
	if r.FormValue("reveal_mode") == models.RevealPerQuestion {
		sheet.RevealMode = models.RevealPerQuestion
	} else if r.FormValue("reveal_mode") == "" && room.Sheet.RevealMode == models.RevealPerQuestion {
		sheet.RevealMode = models.RevealPerQuestion
	}

	// Save configured timer duration without auto-starting; host starts it manually.
	if err := s.rooms.UpdateSheetConfig(r.Context(), room.Code, sheet, nil, true); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.CancelTimer(room.Code)
	s.hub.BroadcastSync(room.Code, "stage", "sheet", "participants")
	updatedRoom, _ := s.rooms.GetRoom(r.Context(), room.Code)
	s.renderSheetPartial(w, r, updatedRoom, host)
}

func (s *Server) handleRoomAddQuestion(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	style := strings.TrimSpace(r.FormValue("style"))
	if style == "" {
		style = room.Sheet.DefaultStyle
	}
	optCount, _ := strconv.Atoi(r.FormValue("option_count"))
	if optCount < 2 {
		optCount = room.Sheet.OptionCount
	}
	if optCount < 2 {
		optCount = 4
	}
	qType, opts := models.OptionsForStyle(style, optCount)
	nextIdx := room.Sheet.StartNumber + len(room.Sheet.Questions)
	key := strconv.Itoa(nextIdx)
	label := strings.TrimSpace(r.FormValue("label"))
	if label == "" {
		label = "Q" + key
	}
	pts, _ := strconv.ParseFloat(r.FormValue("points"), 64)
	if pts <= 0 {
		pts = 1
	}

	room.Sheet.Questions = append(room.Sheet.Questions, models.SheetQuestion{
		Key:     key,
		Label:   label,
		Type:    qType,
		Style:   style,
		Options: opts,
		Points:  pts,
	})
	if err := s.rooms.UpdateSheetConfig(r.Context(), room.Code, room.Sheet, room.TimerEndsAt, false); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.BroadcastSync(room.Code, "sheet")
	s.renderSheetPartial(w, r, room, host)
}

func (s *Server) handleRoomUpdateQuestion(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	qKey := strings.TrimSpace(r.FormValue("q_key"))
	style := strings.TrimSpace(r.FormValue("style"))
	label := strings.TrimSpace(r.FormValue("label"))
	optCount, _ := strconv.Atoi(r.FormValue("option_count"))
	if optCount < 2 {
		optCount = room.Sheet.OptionCount
	}
	qType, opts := models.OptionsForStyle(style, optCount)
	for i := range room.Sheet.Questions {
		if room.Sheet.Questions[i].Key == qKey {
			if style != "" {
				room.Sheet.Questions[i].Style = style
				room.Sheet.Questions[i].Type = qType
				room.Sheet.Questions[i].Options = opts
			}
			if label != "" {
				room.Sheet.Questions[i].Label = label
			}
		}
	}
	if err := s.rooms.UpdateSheetConfig(r.Context(), room.Code, room.Sheet, room.TimerEndsAt, false); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.BroadcastSync(room.Code, "sheet")
	s.renderSheetPartial(w, r, room, host)
}

func (s *Server) handleStartTestRound(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	testID := strings.TrimSpace(r.FormValue("test_id"))
	// Also accept full /t/{id} URL pasted by host
	if idx := strings.LastIndex(testID, "/t/"); idx >= 0 {
		testID = strings.Trim(testID[idx+3:], "/")
	}
	rec, err := s.tests.GetByID(r.Context(), testID)
	if err != nil {
		http.Error(w, "test not found: "+testID, http.StatusNotFound)
		return
	}
	dur := 0
	if len(rec.Definition.Sections) > 0 {
		if rec.Definition.Config.AllowSectionJump {
			dur = rec.Definition.TotalDurationSeconds()
		} else {
			dur = rec.Definition.Sections[0].DurationSeconds
		}
	}
	// Leave timer_ends_at empty and answer sheet closed until host starts it manually.
	room.Sheet.SheetOpen = false
	if err := s.rooms.StartNextRound(r.Context(), room.Code, "test", rec.ID, room.Sheet, 0); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_ = dur
	updated, _ := s.rooms.GetRoom(r.Context(), room.Code)
	s.hub.CancelTimer(updated.Code)
	s.hub.BroadcastSync(room.Code, "stage", "sheet", "participants")
	s.renderStagePartial(w, r, updated, host)
}

func (s *Server) handleAdvanceSection(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if room.Mode != "test" || room.ActiveTestID == "" {
		http.Error(w, "room is not in active test mode", http.StatusBadRequest)
		return
	}
	rec, err := s.tests.GetByID(r.Context(), room.ActiveTestID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	nextDur := 0
	if room.ActiveSectionIndex+1 < len(rec.Definition.Sections) {
		nextDur = rec.Definition.Sections[room.ActiveSectionIndex+1].DurationSeconds
	}
	newPhase, newSec, okAdv, err := s.rooms.AdvanceSectionIfMatch(
		r.Context(), room.Code, room.RoundNumber, room.ActiveSectionIndex, len(rec.Definition.Sections), nextDur, &rec.Definition,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if okAdv {
		if newPhase == "active" && nextDur > 0 {
			s.hub.StartSectionTimer(room.Code, room.RoundNumber, newSec, time.Now().UTC().Add(time.Duration(nextDur)*time.Second))
		} else {
			s.hub.CancelTimer(room.Code)
		}
		s.hub.BroadcastSync(room.Code, "stage", "sheet", "participants")
	}
	updated, _ := s.rooms.GetRoom(r.Context(), room.Code)
	s.renderStagePartial(w, r, updated, host)
}

func (s *Server) handleSaveRoomAnswers(w http.ResponseWriter, r *http.Request) {
	room, p, ok := s.requireParticipant(w, r, true)
	if !ok {
		return
	}
	if room.Phase != "active" {
		http.Error(w, "round is already locked", http.StatusConflict)
		return
	}
	s.syncTimers(r.Context(), &room)
	if room.Phase != "active" {
		http.Error(w, "timer expired; round revealed", http.StatusConflict)
		return
	}
	var activeTest *store.TestRecord
	if room.Mode == "test" && room.ActiveTestID != "" {
		if rec, err := s.tests.GetByID(r.Context(), room.ActiveTestID); err == nil {
			activeTest = &rec
		}
	}
	if locked, msg := sheetLockedUntilStart(room, activeTest); locked {
		http.Error(w, msg, http.StatusConflict)
		return
	}
	statuses, _ := s.rooms.GetSubmissionStatuses(r.Context(), room.Code, room.RoundNumber)
	if statuses[p.ID].IsLocked {
		http.Error(w, "Your final answers are already submitted and locked.", http.StatusConflict)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	lock := r.FormValue("lock") == "1"
	lockOnSelect := room.Sheet.LockOnSelect
	if activeTest != nil {
		lockOnSelect = activeTest.Definition.Config.LockOnSelect
	}

	for k, vals := range r.PostForm {
		if strings.HasPrefix(k, "q_") && len(vals) > 0 {
			qKey := strings.TrimPrefix(k, "q_")
			if err := s.rooms.UpsertAnswer(r.Context(), room.Code, room.RoundNumber, p.ID, qKey, strings.TrimSpace(vals[0]), lock, lockOnSelect); err != nil {
				if errors.Is(err, store.ErrAnswerLocked) {
					http.Error(w, "Answer for question "+qKey+" is locked and cannot be changed.", http.StatusConflict)
					return
				}
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
	}
	if lock {
		_ = s.rooms.MarkParticipantSubmitted(r.Context(), room.Code, room.RoundNumber, p.ID)
	}
	s.hub.BroadcastSync(room.Code, "participants")
	s.renderSheetPartial(w, r, room, p)
}

func (s *Server) handleRevealRound(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	var defPtr *models.TestDefinition
	if room.Mode == "test" && room.ActiveTestID != "" {
		if rec, err := s.tests.GetByID(r.Context(), room.ActiveTestID); err == nil {
			defPtr = &rec.Definition
		}
	}
	s.hub.CancelTimer(room.Code)
	if err := s.rooms.RevealRound(r.Context(), room.Code, defPtr); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.BroadcastSync(room.Code, "stage", "sheet", "participants")
	updated, _ := s.rooms.GetRoom(r.Context(), room.Code)
	s.renderSheetPartial(w, r, updated, host)
}

func (s *Server) handleApplyAnswerKey(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	key := make(map[string]string)
	for k, vals := range r.PostForm {
		if strings.HasPrefix(k, "key_") && len(vals) > 0 {
			qKey := strings.TrimPrefix(k, "key_")
			key[qKey] = strings.TrimSpace(vals[0])
		}
	}
	if raw := strings.TrimSpace(r.FormValue("answer_key")); raw != "" {
		if !strings.ContainsAny(raw, ":=") && len(room.Sheet.Questions) > 0 {
			normalized := strings.ReplaceAll(raw, "\r\n", "\n")
			var toks []string
			for _, line := range strings.Split(normalized, "\n") {
				for _, part := range strings.Split(line, ",") {
					if tok := strings.TrimSpace(part); tok != "" {
						toks = append(toks, tok)
					}
				}
			}
			for i, tok := range toks {
				if i < len(room.Sheet.Questions) {
					key[room.Sheet.Questions[i].Key] = tok
				}
			}
		} else {
			for k, v := range models.ParseQuickAnswerKey(raw) {
				key[k] = v
			}
		}
	}
	if err := s.rooms.ApplySheetAnswerKey(r.Context(), room.Code, room.RoundNumber, key); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.BroadcastSync(room.Code, "sheet")
	updated, _ := s.rooms.GetRoom(r.Context(), room.Code)
	s.renderSheetPartial(w, r, updated, host)
}

func (s *Server) handleToggleCellGrade(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	pid := strings.TrimSpace(r.FormValue("participant_id"))
	qKey := strings.TrimSpace(r.FormValue("q_key"))
	correct := r.FormValue("correct") == "1"
	if err := s.rooms.ToggleGrade(r.Context(), room.Code, room.RoundNumber, pid, qKey, correct); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.BroadcastSync(room.Code, "sheet")
	s.renderSheetPartial(w, r, room, host)
}

func (s *Server) handleNextRound(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	startNum := room.Sheet.StartNumber
	if v, err := strconv.Atoi(r.FormValue("start_number")); err == nil && v >= 1 {
		startNum = v
	}
	qCount := len(room.Sheet.Questions)
	if v, err := strconv.Atoi(r.FormValue("question_count")); err == nil && v >= 1 {
		qCount = v
	}
	style := strings.TrimSpace(r.FormValue("default_style"))
	if style == "" {
		style = room.Sheet.DefaultStyle
	}
	optCount, _ := strconv.Atoi(r.FormValue("option_count"))
	if optCount < 2 {
		optCount = room.Sheet.OptionCount
	}
	if optCount < 2 {
		optCount = 4
	}
	lockOnSelect := room.Sheet.LockOnSelect
	if r.FormValue("lock_on_select_present") == "1" {
		lockOnSelect = r.FormValue("lock_on_select") == "1"
	}
	durMin, _ := strconv.Atoi(r.FormValue("timer_minutes"))
	sheet := models.BuildDefaultSheet(startNum, qCount, style, optCount, durMin*60, true, lockOnSelect, nil)
	if rm := strings.TrimSpace(r.FormValue("reveal_mode")); rm == models.RevealPerQuestion {
		sheet.RevealMode = models.RevealPerQuestion
	} else if rm == "" && room.Sheet.RevealMode == models.RevealPerQuestion {
		sheet.RevealMode = models.RevealPerQuestion
	}

	if err := s.rooms.StartNextRound(r.Context(), room.Code, "screen", "", sheet, 0); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	updated, _ := s.rooms.GetRoom(r.Context(), room.Code)
	s.hub.CancelTimer(updated.Code)
	s.hub.BroadcastSync(room.Code, "stage", "sheet", "participants", "history")
	s.renderSheetPartial(w, r, updated, host)
}

// handleCloseRoom marks a room closed and deletes any temporary study files on disk.
func (s *Server) handleCloseRoom(w http.ResponseWriter, r *http.Request) {
	room, _, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	s.removeDocs(room.Docs)
	_ = s.rooms.SetRoomDocs(r.Context(), room.Code, nil)
	if err := s.rooms.CloseRoom(r.Context(), room.Code); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.CloseRoom(room.Code)
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", "/r/"+room.Code)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, "/r/"+room.Code, http.StatusSeeOther)
}

// docDir returns the dedicated directory for temporary room study files.
func (s *Server) docDir() string {
	return filepath.Join(s.cfg.UploadDir, "room_docs")
}

// docTTL returns the configured retention duration for room uploads (default 24h).
func (s *Server) docTTL() time.Duration {
	if s.cfg.DocTTL > 0 {
		return s.cfg.DocTTL
	}
	return 24 * time.Hour
}

// emptyTTL returns how long an empty room stays open before auto-closing (default 5m).
func (s *Server) emptyTTL() time.Duration {
	if s.cfg.EmptyTTL > 0 {
		return s.cfg.EmptyTTL
	}
	return 5 * time.Minute
}

// CleanEmptyRooms auto-closes open rooms with zero connected members past EmptyTTL.
func (s *Server) CleanEmptyRooms(ctx context.Context) int {
	ttl := s.emptyTTL()
	now := time.Now().UTC()
	closed := 0

	openRooms, err := s.rooms.ListOpenRooms(ctx)
	if err != nil {
		return 0
	}
	for _, r := range openRooms {
		if len(s.hub.ConnectedParticipantIDs(r.Code)) > 0 {
			continue
		}
		since := r.CreatedAt
		if leftAt, ok := s.hub.EmptySince(r.Code); ok && !leftAt.IsZero() {
			since = leftAt
		}
		if now.Sub(since) <= ttl {
			continue
		}
		s.removeDocs(r.Docs)
		_ = s.rooms.SetRoomDocs(ctx, r.Code, nil)
		if err := s.rooms.CloseRoom(ctx, r.Code); err == nil {
			s.hub.CloseRoom(r.Code)
			closed++
		}
	}
	return closed
}

// handleStartTimer lets the host start or restart the configured room countdown manually.
func (s *Server) handleStartTimer(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if room.Phase != "active" {
		http.Error(w, "timer can only start in an active round", http.StatusConflict)
		return
	}
	_ = r.ParseForm()
	var activeTest *store.TestRecord
	if room.Mode == "test" && room.ActiveTestID != "" {
		if rec, err := s.tests.GetByID(r.Context(), room.ActiveTestID); err == nil {
			activeTest = &rec
		}
	}

	durSec := pendingSec(room, activeTest)
	if minVal, err := strconv.Atoi(strings.TrimSpace(r.FormValue("minutes"))); err == nil && minVal > 0 {
		durSec = minVal * 60
		if room.Mode != "test" {
			room.Sheet.DurationSeconds = durSec
			_ = s.rooms.UpdateSheetConfig(r.Context(), room.Code, room.Sheet, room.TimerEndsAt, false)
		}
	}
	if durSec <= 0 {
		http.Error(w, "enter timer minutes greater than 0", http.StatusBadRequest)
		return
	}

	deadline := time.Now().UTC().Add(time.Duration(durSec) * time.Second)
	room.Sheet.SheetOpen = true
	if err := s.rooms.UpdateSheetConfig(r.Context(), room.Code, room.Sheet, &deadline, false); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.StartSectionTimer(room.Code, room.RoundNumber, room.ActiveSectionIndex, deadline)
	s.hub.BroadcastSync(room.Code, "stage", "sheet", "participants")

	updated, _ := s.rooms.GetRoom(r.Context(), room.Code)
	s.renderTimerUpdate(w, r, updated, host)
}

// handleOpenSheet lets the host explicitly open the answer sheet for viewing and submission.
func (s *Server) handleOpenSheet(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if room.Phase != "active" {
		http.Error(w, "answer sheet can only open during an active round", http.StatusConflict)
		return
	}
	room.Sheet.SheetOpen = true
	if err := s.rooms.UpdateSheetConfig(r.Context(), room.Code, room.Sheet, room.TimerEndsAt, false); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.BroadcastSync(room.Code, "sheet", "participants")
	updated, _ := s.rooms.GetRoom(r.Context(), room.Code)
	s.renderSheetPartial(w, r, updated, host)
}

// handleStopTimer cancels the active countdown timer without clearing the configured duration.
func (s *Server) handleStopTimer(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if err := s.rooms.SetTimer(r.Context(), room.Code, nil); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.CancelTimer(room.Code)
	s.hub.BroadcastSync(room.Code, "stage", "sheet")

	updated, _ := s.rooms.GetRoom(r.Context(), room.Code)
	s.renderTimerUpdate(w, r, updated, host)
}

// renderTimerUpdate writes updated timer controls plus OOB answer-sheet HTML so gated sheets unlock immediately.
func (s *Server) renderTimerUpdate(w http.ResponseWriter, r *http.Request, room store.RoomRecord, viewer store.ParticipantRecord) {
	data, err := s.buildRoomViewData(r, room, viewer)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	data["IsPartial"] = true
	var buf bytes.Buffer
	if err := s.partials.ExecuteTemplate(&buf, "timer_controls.html", data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	sheetData := make(map[string]any, len(data))
	for k, v := range data {
		sheetData[k] = v
	}
	sheetData["IsPartial"] = false
	if room.Phase != "revealed" {
		_, _ = fmt.Fprint(&buf, `<div id="answer-sheet-pane" hx-swap-oob="innerHTML">`)
		_ = s.partials.ExecuteTemplate(&buf, "answer_sheet.html", sheetData)
		_, _ = fmt.Fprint(&buf, `</div>`)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = buf.WriteTo(w)
}

// maxDocBytes returns the per-file upload limit in bytes (default 20 MB).
func (s *Server) maxDocBytes() int64 {
	if s.cfg.DocMaxBytes > 0 {
		return s.cfg.DocMaxBytes
	}
	return 20 << 20
}

// removeDocs deletes temporary room files either from Vercel Blob or local disk.
func (s *Server) removeDocs(docs []models.RoomDocFile) {
	dir := s.docDir()
	var blobURLs []string
	for _, d := range docs {
		if d.StoredName == "" {
			continue
		}
		if strings.HasPrefix(d.StoredName, "https://") || strings.HasPrefix(d.StoredName, "http://") {
			blobURLs = append(blobURLs, d.StoredName)
			continue
		}
		_ = os.Remove(filepath.Join(dir, filepath.Base(d.StoredName)))
	}
	if len(blobURLs) > 0 && s.blob != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.blob.DeleteURLs(ctx, blobURLs)
	}
}

// CleanDocs deletes uploaded files belonging to closed rooms, expired rooms, or stale orphans.
func (s *Server) CleanDocs(ctx context.Context) int {
	ttl := s.docTTL()
	now := time.Now().UTC()
	cleaned := 0
	keep := make(map[string]bool)

	rooms, err := s.rooms.ListRoomsWithDocs(ctx)
	if err == nil {
		for _, r := range rooms {
			expired := r.IsClosed
			if !expired {
				for _, d := range r.Docs {
					ts := r.CreatedAt
					if d.UploadedAt > 0 {
						ts = time.Unix(d.UploadedAt, 0).UTC()
					}
					if now.Sub(ts) > ttl {
						expired = true
						break
					}
				}
			}
			if expired {
				s.removeDocs(r.Docs)
				_ = s.rooms.SetRoomDocs(ctx, r.Code, nil)
				if !r.IsClosed {
					s.hub.BroadcastSync(r.Code, "stage")
				}
				cleaned++
				continue
			}
			for _, d := range r.Docs {
				if d.StoredName != "" {
					keep[filepath.Base(d.StoredName)] = true
				}
			}
		}
	}

	// Remove any orphaned temporary files past TTL in room_docs/.
	dir := s.docDir()
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, ent := range entries {
			if ent.IsDir() || keep[ent.Name()] {
				continue
			}
			info, err := ent.Info()
			if err == nil && now.Sub(info.ModTime().UTC()) > ttl {
				_ = os.Remove(filepath.Join(dir, ent.Name()))
			}
		}
	}
	return cleaned
}

// handleRoomDocsUpload validates and saves temporary room docs (PDF, images, or .md).
func (s *Server) handleRoomDocsUpload(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	maxBytes := s.maxDocBytes()
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	if err := r.ParseMultipartForm(maxBytes); err != nil {
		http.Error(w, fmt.Sprintf("uploaded files exceed %d MB limit or invalid form", maxBytes>>20), http.StatusBadRequest)
		return
	}
	var headers []*multipart.FileHeader
	if r.MultipartForm != nil {
		headers = append(headers, r.MultipartForm.File["files"]...)
		if len(headers) == 0 {
			headers = append(headers, r.MultipartForm.File["file"]...)
		}
	}
	if len(headers) == 0 {
		http.Error(w, "no files selected", http.StatusBadRequest)
		return
	}

	type docItem struct {
		name string
		ext  string
		kind string
		data []byte
	}
	var items []docItem
	var batchKind string
	for _, hdr := range headers {
		f, err := hdr.Open()
		if err != nil {
			http.Error(w, "failed reading uploaded file", http.StatusBadRequest)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
		_ = f.Close()
		if err != nil || int64(len(raw)) > maxBytes || len(raw) == 0 {
			http.Error(w, "invalid or oversized file", http.StatusBadRequest)
			return
		}
		ext := strings.ToLower(filepath.Ext(hdr.Filename))
		kind, err := checkDocBytes(ext, raw)
		if err != nil {
			http.Error(w, fmt.Sprintf("%s: %v", hdr.Filename, err), http.StatusBadRequest)
			return
		}
		if batchKind == "" {
			batchKind = kind
		} else if batchKind != kind {
			http.Error(w, "cannot mix PDF, images, and markdown in a single upload", http.StatusBadRequest)
			return
		}
		items = append(items, docItem{
			name: filepath.Base(hdr.Filename),
			ext:  ext,
			kind: kind,
			data: raw,
		})
	}
	if (batchKind == "pdf" || batchKind == "markdown") && len(items) > 1 {
		http.Error(w, "upload one PDF or Markdown file at a time (or multiple images)", http.StatusBadRequest)
		return
	}
	nowSec := time.Now().UTC().Unix()
	var docs []models.RoomDocFile
	if s.blob != nil {
		var uploaded []string
		for _, it := range items {
			tok, err := models.RandomToken(12)
			if err != nil {
				_ = s.blob.DeleteURLs(r.Context(), uploaded)
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_, mime := docKindAndMIME(it.ext)
			path := "room_docs/" + room.Code + "/" + tok + it.ext
			blobURL, err := s.blob.Put(r.Context(), path, mime, it.data)
			if err != nil {
				_ = s.blob.DeleteURLs(r.Context(), uploaded)
				http.Error(w, "blob upload failed: "+err.Error(), http.StatusBadGateway)
				return
			}
			uploaded = append(uploaded, blobURL)
			docs = append(docs, models.RoomDocFile{
				StoredName:   blobURL,
				OriginalName: it.name,
				Kind:         it.kind,
				UploadedAt:   nowSec,
			})
		}
	} else {
		dir := s.docDir()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		for _, it := range items {
			tok, err := models.RandomToken(12)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			stored := tok + it.ext
			if err := os.WriteFile(filepath.Join(dir, stored), it.data, 0o644); err != nil {
				http.Error(w, "failed writing uploaded file", http.StatusInternalServerError)
				return
			}
			docs = append(docs, models.RoomDocFile{
				StoredName:   stored,
				OriginalName: it.name,
				Kind:         it.kind,
				UploadedAt:   nowSec,
			})
		}
	}
	s.removeDocs(room.Docs)
	if err := s.rooms.SetRoomDocs(r.Context(), room.Code, docs); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.BroadcastSync(room.Code, "stage")
	updated, _ := s.rooms.GetRoom(r.Context(), room.Code)
	s.renderStagePartial(w, r, updated, host)
}

// handleDocTicket validates upload metadata and signs Vercel Blob tickets (or returns mode=local).
func (s *Server) handleDocTicket(w http.ResponseWriter, r *http.Request) {
	room, _, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if s.blob == nil {
		writeJSON(w, http.StatusOK, map[string]any{"mode": "local"})
		return
	}
	var in struct {
		Files []struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
		} `json:"files"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&in); err != nil || len(in.Files) == 0 || len(in.Files) > 25 {
		http.Error(w, "select 1 to 25 files", http.StatusBadRequest)
		return
	}

	maxBytes := s.maxDocBytes()
	type ticketItem struct {
		Pathname     string `json:"pathname"`
		Ticket       string `json:"ticket"`
		ContentType  string `json:"contentType"`
		OriginalName string `json:"originalName"`
		Kind         string `json:"kind"`
	}
	var items []ticketItem
	var batchKind string

	for _, f := range in.Files {
		if f.Size <= 0 || f.Size > maxBytes {
			http.Error(w, fmt.Sprintf("%s exceeds %d MB limit", filepath.Base(f.Name), maxBytes>>20), http.StatusBadRequest)
			return
		}
		ext := strings.ToLower(filepath.Ext(f.Name))
		kind, mime := docKindAndMIME(ext)
		if kind == "" {
			http.Error(w, "unsupported file type; allowed: .pdf, .png, .jpg, .jpeg, .webp, .gif, .md", http.StatusBadRequest)
			return
		}
		if batchKind == "" {
			batchKind = kind
		} else if batchKind != kind {
			http.Error(w, "cannot mix PDF, images, and markdown in one upload", http.StatusBadRequest)
			return
		}
		tok, err := models.RandomToken(12)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		path := "room_docs/" + room.Code + "/" + tok + ext
		ticket, err := s.blob.SignTicket(path, maxBytes, []string{mime, "text/plain", "application/octet-stream"}, 5*time.Minute)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		items = append(items, ticketItem{
			Pathname:     path,
			Ticket:       ticket,
			ContentType:  mime,
			OriginalName: filepath.Base(f.Name),
			Kind:         kind,
		})
	}
	if (batchKind == "pdf" || batchKind == "markdown") && len(items) > 1 {
		http.Error(w, "upload one PDF or Markdown file at a time (or multiple images)", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mode": "blob", "items": items})
}

// handleDocCommit verifies magic bytes of direct Vercel Blob uploads and activates them in the room.
func (s *Server) handleDocCommit(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if s.blob == nil {
		http.Error(w, "blob storage not enabled", http.StatusServiceUnavailable)
		return
	}
	var in struct {
		Files []struct {
			URL  string `json:"url"`
			Name string `json:"name"`
			Kind string `json:"kind"`
		} `json:"files"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&in); err != nil || len(in.Files) == 0 || len(in.Files) > 25 {
		http.Error(w, "invalid commit payload", http.StatusBadRequest)
		return
	}

	nowSec := time.Now().UTC().Unix()
	var docs []models.RoomDocFile
	var batchKind string
	var uploadedURLs []string
	for _, f := range in.Files {
		uploadedURLs = append(uploadedURLs, f.URL)
	}

	for _, f := range in.Files {
		ext := strings.ToLower(filepath.Ext(f.Name))
		head, err := s.blob.FetchHead(r.Context(), f.URL, 512)
		if err != nil {
			_ = s.blob.DeleteURLs(r.Context(), uploadedURLs)
			http.Error(w, "failed verifying uploaded blob", http.StatusBadRequest)
			return
		}
		kind, err := checkDocBytes(ext, head)
		if err != nil {
			_ = s.blob.DeleteURLs(r.Context(), uploadedURLs)
			http.Error(w, fmt.Sprintf("%s: %v", filepath.Base(f.Name), err), http.StatusBadRequest)
			return
		}
		if batchKind == "" {
			batchKind = kind
		} else if batchKind != kind {
			_ = s.blob.DeleteURLs(r.Context(), uploadedURLs)
			http.Error(w, "cannot mix file kinds", http.StatusBadRequest)
			return
		}
		docs = append(docs, models.RoomDocFile{
			StoredName:   f.URL,
			OriginalName: filepath.Base(f.Name),
			Kind:         kind,
			UploadedAt:   nowSec,
		})
	}
	if (batchKind == "pdf" || batchKind == "markdown") && len(docs) > 1 {
		_ = s.blob.DeleteURLs(r.Context(), uploadedURLs)
		http.Error(w, "upload one PDF or Markdown file at a time", http.StatusBadRequest)
		return
	}

	s.removeDocs(room.Docs)
	if err := s.rooms.SetRoomDocs(r.Context(), room.Code, docs); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.BroadcastSync(room.Code, "stage")
	updated, _ := s.rooms.GetRoom(r.Context(), room.Code)
	s.renderStagePartial(w, r, updated, host)
}

func docKindAndMIME(ext string) (string, string) {
	switch ext {
	case ".pdf":
		return "pdf", "application/pdf"
	case ".png":
		return "image", "image/png"
	case ".jpg", ".jpeg":
		return "image", "image/jpeg"
	case ".webp":
		return "image", "image/webp"
	case ".gif":
		return "image", "image/gif"
	case ".md":
		return "markdown", "text/markdown"
	default:
		return "", ""
	}
}

// checkDocBytes verifies file extension matches magic bytes or valid UTF-8 text.
func checkDocBytes(ext string, raw []byte) (string, error) {
	switch ext {
	case ".pdf":
		trimmed := bytes.TrimSpace(raw)
		if !bytes.HasPrefix(trimmed, []byte("%PDF-")) {
			return "", errors.New("file content is not a valid PDF header")
		}
		return "pdf", nil
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		head := raw
		if len(head) > 512 {
			head = head[:512]
		}
		mime := http.DetectContentType(head)
		switch mime {
		case "image/png", "image/jpeg", "image/webp", "image/gif":
			return "image", nil
		default:
			return "", fmt.Errorf("invalid image content (%s)", mime)
		}
	case ".md":
		if isDangerousFileHeader(raw) || !utf8.Valid(raw) {
			return "", errors.New("markdown file must be valid UTF-8 text")
		}
		return "markdown", nil
	default:
		return "", errors.New("unsupported file type; allowed: .pdf, .png, .jpg, .jpeg, .webp, .gif, .md")
	}
}

// handleRoomDocsClear deletes active temporary study files for a room.
func (s *Server) handleRoomDocsClear(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	s.removeDocs(room.Docs)
	if err := s.rooms.SetRoomDocs(r.Context(), room.Code, nil); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.BroadcastSync(room.Code, "stage")
	updated, _ := s.rooms.GetRoom(r.Context(), room.Code)
	s.renderStagePartial(w, r, updated, host)
}

// handleRoomDocServe streams an uploaded file to admitted participants unless expired.
func (s *Server) handleRoomDocServe(w http.ResponseWriter, r *http.Request) {
	room, _, ok := s.requireParticipant(w, r, true)
	if !ok {
		return
	}
	idx, err := strconv.Atoi(r.PathValue("idx"))
	if err != nil || idx < 0 || idx >= len(room.Docs) {
		http.NotFound(w, r)
		return
	}
	doc := room.Docs[idx]
	if doc.UploadedAt > 0 && time.Since(time.Unix(doc.UploadedAt, 0).UTC()) > s.docTTL() {
		s.removeDocs(room.Docs)
		_ = s.rooms.SetRoomDocs(r.Context(), room.Code, nil)
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store, private")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Content-Disposition", "inline")
	if strings.HasPrefix(doc.StoredName, "https://") || strings.HasPrefix(doc.StoredName, "http://") {
		http.Redirect(w, r, doc.StoredName, http.StatusFound)
		return
	}
	name := filepath.Base(doc.StoredName)
	if name == "." || name == "/" || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	if doc.Kind == "markdown" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	http.ServeFile(w, r, filepath.Join(s.docDir(), name))
}

func (s *Server) handleRevealQuestion(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	_ = r.ParseForm()
	qKey := strings.TrimSpace(r.FormValue("q_key"))
	if qKey == "" && room.Sheet.ActiveQuestionIndex >= 0 && room.Sheet.ActiveQuestionIndex < len(room.Sheet.Questions) {
		qKey = room.Sheet.Questions[room.Sheet.ActiveQuestionIndex].Key
	}
	if qKey == "" {
		http.Error(w, "missing q_key", http.StatusBadRequest)
		return
	}
	if official := strings.TrimSpace(r.FormValue("official")); official != "" {
		_ = s.rooms.ApplyQuestionAnswerKey(r.Context(), room.Code, room.RoundNumber, qKey, official)
	}
	if err := s.rooms.RevealQuestion(r.Context(), room.Code, qKey); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.BroadcastSync(room.Code, "sheet", "participants")
	updated, _ := s.rooms.GetRoom(r.Context(), room.Code)
	s.renderSheetPartial(w, r, updated, host)
}

func (s *Server) handleNextQuestion(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if err := s.rooms.AdvanceQuestion(r.Context(), room.Code); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.BroadcastSync(room.Code, "sheet", "participants")
	updated, _ := s.rooms.GetRoom(r.Context(), room.Code)
	s.renderSheetPartial(w, r, updated, host)
}

func (s *Server) handleQuestionKey(w http.ResponseWriter, r *http.Request) {
	room, host, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	qKey := strings.TrimSpace(r.FormValue("q_key"))
	official := strings.TrimSpace(r.FormValue("official"))
	if qKey == "" {
		http.Error(w, "missing q_key", http.StatusBadRequest)
		return
	}
	if err := s.rooms.ApplyQuestionAnswerKey(r.Context(), room.Code, room.RoundNumber, qKey, official); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.hub.BroadcastSync(room.Code, "sheet")
	updated, _ := s.rooms.GetRoom(r.Context(), room.Code)
	s.renderSheetPartial(w, r, updated, host)
}

func (s *Server) handlePartialWaiting(w http.ResponseWriter, r *http.Request) {
	room, _, ok := s.requireHost(w, r)
	if !ok {
		return
	}
	s.renderWaitingPartial(w, r.Context(), room)
}

func (s *Server) handlePartialParticipants(w http.ResponseWriter, r *http.Request) {
	room, p, ok := s.requireParticipant(w, r, true)
	if !ok {
		return
	}
	s.renderParticipantsPartial(w, r.Context(), room, p)
}

func (s *Server) handlePartialStage(w http.ResponseWriter, r *http.Request) {
	room, p, ok := s.requireParticipant(w, r, true)
	if !ok {
		return
	}
	s.syncTimers(r.Context(), &room)
	s.renderStagePartial(w, r, room, p)
}

func (s *Server) handlePartialSheet(w http.ResponseWriter, r *http.Request) {
	room, p, ok := s.requireParticipant(w, r, true)
	if !ok {
		return
	}
	s.syncTimers(r.Context(), &room)
	s.renderSheetPartial(w, r, room, p)
}

// syncTimers checks whether an active timer deadline has passed and resolves it atomically.
func (s *Server) syncTimers(ctx context.Context, room *store.RoomRecord) {
	if room == nil || room.Phase != "active" || room.TimerEndsAt == nil || !time.Now().UTC().After(*room.TimerEndsAt) {
		return
	}
	if room.Mode == "screen" {
		if err := s.rooms.RevealRound(ctx, room.Code, nil); err == nil {
			if updated, err := s.rooms.GetRoom(ctx, room.Code); err == nil {
				*room = updated
				s.hub.BroadcastSync(room.Code, "stage", "sheet", "participants")
			}
		}
		return
	}
	if room.ActiveTestID == "" {
		return
	}
	rec, err := s.tests.GetByID(ctx, room.ActiveTestID)
	if err != nil {
		return
	}
	var defPtr = &rec.Definition
	if rec.Definition.Config.AllowSectionJump {
		total := len(rec.Definition.Sections)
		if total > 0 {
			_, _, okAdv, err := s.rooms.AdvanceSectionIfMatch(ctx, room.Code, room.RoundNumber, room.ActiveSectionIndex, 1, 0, defPtr)
			if err == nil && okAdv {
				if updated, err := s.rooms.GetRoom(ctx, room.Code); err == nil {
					*room = updated
					s.hub.BroadcastSync(room.Code, "stage", "sheet", "participants")
				}
			}
		}
		return
	}
	nextDur := 0
	if room.ActiveSectionIndex+1 < len(rec.Definition.Sections) {
		nextDur = rec.Definition.Sections[room.ActiveSectionIndex+1].DurationSeconds
	}
	_, _, okAdv, err := s.rooms.AdvanceSectionIfMatch(ctx, room.Code, room.RoundNumber, room.ActiveSectionIndex, len(rec.Definition.Sections), nextDur, defPtr)
	if err == nil && okAdv {
		if updated, err := s.rooms.GetRoom(ctx, room.Code); err == nil {
			*room = updated
			s.hub.BroadcastSync(room.Code, "stage", "sheet", "participants")
		}
	}
}

// maybeLazyClean runs expired-doc and empty-room sweeps at most once per minute across instances.
func (s *Server) maybeLazyClean(ctx context.Context) {
	if !s.hub.TryCleanLock(time.Minute) {
		return
	}
	cleanCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	s.CleanDocs(cleanCtx)
	s.CleanEmptyRooms(cleanCtx)
}

// handleCronClean authorizes CRON_SECRET and sweeps expired docs and empty rooms.
func (s *Server) handleCronClean(w http.ResponseWriter, r *http.Request) {
	secret := strings.TrimSpace(s.cfg.CronSecret)
	if secret == "" {
		http.Error(w, "CRON_SECRET not set", http.StatusUnauthorized)
		return
	}
	auth := strings.TrimPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(auth), []byte(secret)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	docs := s.CleanDocs(r.Context())
	rooms := s.CleanEmptyRooms(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"docs": docs, "rooms": rooms})
}

func (s *Server) handlePartialHistory(w http.ResponseWriter, r *http.Request) {
	room, _, ok := s.requireParticipant(w, r, true)
	if !ok {
		return
	}
	rounds, _ := s.rooms.ListCompletedRounds(r.Context(), room.Code, room.RoundNumber)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if len(rounds) == 0 {
		_, _ = fmt.Fprint(w, `<p class="muted" style="margin:0;">No completed previous rounds yet.</p>`)
		return
	}
	for _, rs := range rounds {
		_, _ = fmt.Fprintf(w, `<div class="panel-subtle" style="margin-bottom:0.45rem; font-size:0.88rem;"><strong>Round %d</strong> · %d submitted answers · %d participant(s)</div>`, rs.RoundNumber, rs.SubmittedAnswers, rs.Participants)
	}
}

func (s *Server) resolveRoomParticipant(r *http.Request, room store.RoomRecord) (store.ParticipantRecord, bool) {
	hostSecret := strings.TrimSpace(r.URL.Query().Get("host_token"))
	if hostSecret == "" {
		hostSecret = ReadRoomHostCookie(r, room.Code)
	}
	if HasHostSecret(hostSecret, room.HostTokenHash) {
		if hostP, err := s.rooms.GetHostParticipant(r.Context(), room.Code); err == nil {
			return hostP, true
		}
	}
	rawSess := ReadRoomSessionCookie(r, room.Code)
	if rawSess != "" {
		if p, err := s.rooms.GetParticipantBySession(r.Context(), room.Code, models.HashSecret(rawSess)); err == nil {
			return p, true
		}
	}
	return store.ParticipantRecord{}, false
}

func (s *Server) requireParticipant(w http.ResponseWriter, r *http.Request, requireAdmitted bool) (store.RoomRecord, store.ParticipantRecord, bool) {
	code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
	room, err := s.rooms.GetRoom(r.Context(), code)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return store.RoomRecord{}, store.ParticipantRecord{}, false
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return store.RoomRecord{}, store.ParticipantRecord{}, false
	}
	if room.IsClosed {
		http.Error(w, "room is closed", http.StatusGone)
		return store.RoomRecord{}, store.ParticipantRecord{}, false
	}
	p, ok := s.resolveRoomParticipant(r, room)
	if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return store.RoomRecord{}, store.ParticipantRecord{}, false
	}
	if requireAdmitted && p.Status != "admitted" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return store.RoomRecord{}, store.ParticipantRecord{}, false
	}
	return room, p, true
}

func (s *Server) requireHost(w http.ResponseWriter, r *http.Request) (store.RoomRecord, store.ParticipantRecord, bool) {
	room, p, ok := s.requireParticipant(w, r, true)
	if !ok {
		return store.RoomRecord{}, store.ParticipantRecord{}, false
	}
	if p.Role != "host" {
		http.Error(w, "host only", http.StatusForbidden)
		return store.RoomRecord{}, store.ParticipantRecord{}, false
	}
	return room, p, true
}

type RevealRow struct {
	QuestionKey    string
	Label          string
	OfficialAnswer string
	Cells          []RevealCell
}

type RevealCell struct {
	ParticipantID string
	Value         string
	HasGrade      bool
	IsCorrect     bool
}

type RevealScore struct {
	ParticipantID  string
	DisplayName    string
	Role           string
	TotalQuestions int
	Answered       int
	Right          int
	Wrong          int
	Unanswered     int
	Correct        int
	Graded         int
}

func (s *Server) buildRoomViewData(r *http.Request, room store.RoomRecord, viewer store.ParticipantRecord) (map[string]any, error) {
	ctx := r.Context()
	plist, err := s.rooms.ListParticipants(ctx, room.Code)
	if err != nil {
		return nil, err
	}
	statuses, _ := s.rooms.GetSubmissionStatuses(ctx, room.Code, room.RoundNumber)
	var admitted, pending []store.ParticipantRecord
	for _, p := range plist {
		if p.Status == "admitted" {
			admitted = append(admitted, p)
		} else if p.Status == "pending" {
			pending = append(pending, p)
		}
	}

	subs, err := s.rooms.GetVisibleAnswersForRound(ctx, room.Code, room.RoundNumber, viewer.ID, room.Phase, room.Sheet)
	if err != nil {
		return nil, err
	}
	myAnswers := make(map[string]string)
	myLocked := statuses[viewer.ID].IsLocked
	for _, sub := range subs {
		if sub.ParticipantID == viewer.ID {
			if sub.QuestionKey != "__submitted__" {
				myAnswers[sub.QuestionKey] = sub.AnswerValue
			}
			if sub.IsMarkedSubmitted {
				myLocked = true
			}
		}
	}

	var activeTest *store.TestRecord
	var visibleSections []models.TestSection
	if room.Mode == "test" && room.ActiveTestID != "" {
		if rec, err := s.tests.GetByID(ctx, room.ActiveTestID); err == nil {
			activeTest = &rec
			if room.Phase == "revealed" || rec.Definition.Config.AllowSectionJump {
				visibleSections = rec.Definition.Sections
			} else if room.ActiveSectionIndex >= 0 && room.ActiveSectionIndex < len(rec.Definition.Sections) {
				visibleSections = []models.TestSection{rec.Definition.Sections[room.ActiveSectionIndex]}
			}
		}
	}

	pubTests, _ := s.tests.ListPublic(ctx, "")
	myTests, _ := s.tests.ListByIDs(ctx, GetMyTestIDs(r))
	history, _ := s.rooms.ListCompletedRounds(ctx, room.Code, room.RoundNumber)

	var revealRows []RevealRow
	var revealScores []RevealScore
	if room.Phase == "revealed" {
		revealRows, revealScores = buildRevealMatrix(room, admitted, subs, activeTest)
	}

	var timerEpoch int64
	if room.TimerEndsAt != nil {
		timerEpoch = room.TimerEndsAt.UnixMilli()
	}
	pendSec := 0
	if room.TimerEndsAt == nil && room.Phase == "active" {
		pendSec = pendingSec(room, activeTest)
	}
	sheetBlocked, blockMsg := sheetLockedUntilStart(room, activeTest)

	lockOnSelect := room.Sheet.LockOnSelect
	if room.Mode == "test" && activeTest != nil {
		lockOnSelect = activeTest.Definition.Config.LockOnSelect
	}

	sheetOptCols := computeSheetOptCols(room, visibleSections)
	docsBytes, _ := json.Marshal(room.Docs)

	connectedMap := s.hub.ConnectedParticipantIDs(room.Code)
	connectedCount, submittedCount := presenceStats(admitted, connectedMap, statuses)
	allSubmitted := len(admitted) > 0 && submittedCount == len(admitted)

	isPerQ := room.Mode == "screen" && room.Sheet.RevealMode == models.RevealPerQuestion && room.Phase != "revealed"
	var activeQ *models.SheetQuestion
	var activeQRevealed, hasNextQ, allAnsweredActiveQ bool
	var activeQAnsweredMap map[string]bool
	var activeQAnsweredCount int
	var perQActiveRow *RevealRow
	var perQRevealedRows []RevealRow
	var perQScores []RevealScore

	var activeQLabel string
	if isPerQ && len(room.Sheet.Questions) > 0 {
		idx := room.Sheet.ActiveQuestionIndex
		if idx < 0 {
			idx = 0
		}
		if idx >= len(room.Sheet.Questions) {
			idx = len(room.Sheet.Questions) - 1
		}
		qCopy := room.Sheet.Questions[idx]
		activeQ = &qCopy
		activeQLabel = qCopy.Label
		activeQRevealed = room.Sheet.RevealedQuestions != nil && room.Sheet.RevealedQuestions[qCopy.Key]
		hasNextQ = idx+1 < len(room.Sheet.Questions)
		activeQAnsweredMap, _ = s.rooms.GetQuestionAnsweredMap(ctx, room.Code, room.RoundNumber, qCopy.Key)
		for _, p := range admitted {
			if activeQAnsweredMap[p.ID] {
				activeQAnsweredCount++
			}
		}
		allAnsweredActiveQ = len(admitted) > 0 && activeQAnsweredCount == len(admitted)

		allRows, sc := buildRevealMatrix(room, admitted, subs, nil)
		perQScores = sc
		for _, row := range allRows {
			if room.Sheet.RevealedQuestions != nil && room.Sheet.RevealedQuestions[row.QuestionKey] {
				if row.QuestionKey == qCopy.Key {
					rCopy := row
					perQActiveRow = &rCopy
				} else {
					perQRevealedRows = append(perQRevealedRows, row)
				}
			}
		}
	}

	return map[string]any{
		"Title":                room.Title,
		"ActiveNav":            "home",
		"FullWidth":            true,
		"Room":                 room,
		"Viewer":               viewer,
		"IsHost":               viewer.Role == "host",
		"IsPresenter":          viewer.ID == room.PresenterParticipantID,
		"LockOnSelect":         lockOnSelect,
		"SheetOptCols":         sheetOptCols,
		"SheetIsRevealed":      room.Phase == "revealed",
		"DocsJSON":             string(docsBytes),
		"HasDocs":              len(room.Docs) > 0,
		"ConnectedMap":         connectedMap,
		"ConnectedCount":       connectedCount,
		"SubmittedCount":       submittedCount,
		"AllSubmitted":         allSubmitted,
		"IsPerQuestion":        isPerQ,
		"ActiveQLabel":         activeQLabel,
		"ActiveQuestion":       activeQ,
		"ActiveQuestionNum":    room.Sheet.ActiveQuestionIndex + 1,
		"TotalQuestions":       len(room.Sheet.Questions),
		"ActiveQRevealed":      activeQRevealed,
		"HasNextQuestion":      hasNextQ,
		"ActiveQAnsweredMap":   activeQAnsweredMap,
		"ActiveQAnsweredCount": activeQAnsweredCount,
		"AllAnsweredActiveQ":   allAnsweredActiveQ,
		"PerQActiveRow":        perQActiveRow,
		"PerQRevealedRows":     perQRevealedRows,
		"PerQScores":           perQScores,
		"Admitted":             admitted,
		"Pending":         pending,
		"Statuses":        statuses,
		"MyAnswers":       myAnswers,
		"MyLocked":        myLocked,
		"ActiveTest":      activeTest,
		"VisibleSections": visibleSections,
		"PublicTests":     pubTests,
		"MyTests":         myTests,
		"History":         history,
		"RevealRows":      revealRows,
		"RevealScores":    revealScores,
		"TimerEndsMS":     timerEpoch,
		"PendingTimerSec": pendSec,
		"SheetBlocked":    sheetBlocked,
		"SheetBlockReason": blockMsg,
		"ICEServersJSON":  s.iceJSON,
	}, nil
}

func computeSheetOptCols(room store.RoomRecord, visibleSections []models.TestSection) int {
	maxOpts := 0
	hasInput := false
	if room.Mode == "test" {
		for _, sec := range visibleSections {
			for _, q := range sec.Questions {
				if q.Type == models.QuestionTypeMCQ {
					if len(q.Options) > maxOpts {
						maxOpts = len(q.Options)
					}
				} else {
					hasInput = true
				}
			}
		}
	} else {
		for _, sq := range room.Sheet.Questions {
			if sq.Type == "mcq" {
				if len(sq.Options) > maxOpts {
					maxOpts = len(sq.Options)
				}
			} else {
				hasInput = true
			}
		}
	}
	if maxOpts == 0 {
		if hasInput {
			return 5
		}
		return 4
	}
	if hasInput && maxOpts < 5 {
		maxOpts = 5
	}
	if maxOpts < 2 {
		maxOpts = 2
	}
	if maxOpts > 8 {
		maxOpts = 8
	}
	return maxOpts
}

func buildRevealMatrix(room store.RoomRecord, admitted []store.ParticipantRecord, subs []store.SubmissionRecord, activeTest *store.TestRecord) ([]RevealRow, []RevealScore) {
	subMap := make(map[string]store.SubmissionRecord)
	for _, s := range subs {
		subMap[s.ParticipantID+"|"+s.QuestionKey] = s
	}

	type qMeta struct {
		key, label, official string
	}
	var items []qMeta
	if room.Mode == "test" && activeTest != nil {
		for _, sec := range activeTest.Definition.Sections {
			for _, q := range sec.Questions {
				items = append(items, qMeta{
					key:      q.ID,
					label:    q.ID,
					official: q.CorrectAnswer.Display(),
				})
			}
		}
	} else {
		for _, sq := range room.Sheet.Questions {
			items = append(items, qMeta{
				key:      sq.Key,
				label:    sq.Label,
				official: room.Sheet.AnswerKey[sq.Key],
			})
		}
	}

	totalQ := len(items)
	scoreMap := make(map[string]*RevealScore)
	var scores []RevealScore
	for _, p := range admitted {
		sc := &RevealScore{
			ParticipantID:  p.ID,
			DisplayName:    p.DisplayName,
			Role:           p.Role,
			TotalQuestions: totalQ,
		}
		scoreMap[p.ID] = sc
	}

	rows := make([]RevealRow, 0, len(items))
	for _, it := range items {
		row := RevealRow{
			QuestionKey:    it.key,
			Label:          it.label,
			OfficialAnswer: it.official,
		}
		for _, p := range admitted {
			sub, ok := subMap[p.ID+"|"+it.key]
			cell := RevealCell{ParticipantID: p.ID}
			if ok {
				val := strings.TrimSpace(sub.AnswerValue)
				cell.Value = val
				if val != "" {
					scoreMap[p.ID].Answered++
					if sub.IsCorrect != nil {
						cell.HasGrade = true
						cell.IsCorrect = *sub.IsCorrect
						scoreMap[p.ID].Graded++
						if *sub.IsCorrect {
							scoreMap[p.ID].Right++
							scoreMap[p.ID].Correct++
						} else {
							scoreMap[p.ID].Wrong++
						}
					}
				}
			}
			row.Cells = append(row.Cells, cell)
		}
		rows = append(rows, row)
	}
	for _, p := range admitted {
		sc := scoreMap[p.ID]
		sc.Unanswered = totalQ - sc.Answered
		if sc.Unanswered < 0 {
			sc.Unanswered = 0
		}
		scores = append(scores, *sc)
	}
	return rows, scores
}

func (s *Server) renderWaitingAndParticipants(w http.ResponseWriter, r *http.Request, roomCode string) {
	room, err := s.rooms.GetRoom(r.Context(), roomCode)
	if err != nil {
		return
	}
	s.renderWaitingPartial(w, r.Context(), room)
}

func (s *Server) renderWaitingPartial(w http.ResponseWriter, ctx context.Context, room store.RoomRecord) {
	plist, _ := s.rooms.ListParticipants(ctx, room.Code)
	var pending []store.ParticipantRecord
	for _, p := range plist {
		if p.Status == "pending" {
			pending = append(pending, p)
		}
	}
	s.renderPartial(w, http.StatusOK, "waiting_list.html", map[string]any{
		"Room":    room,
		"Pending": pending,
	})
}

// presenceStats counts online members and submitted answer sheets for a room.
func presenceStats(admitted []store.ParticipantRecord, online map[string]bool, statuses map[string]store.SubmissionStatus) (int, int) {
	conn, sub := 0, 0
	for _, p := range admitted {
		if online[p.ID] {
			conn++
		}
		if statuses[p.ID].IsLocked {
			sub++
		}
	}
	return conn, sub
}

func (s *Server) renderParticipantsPartial(w http.ResponseWriter, ctx context.Context, room store.RoomRecord, viewer store.ParticipantRecord) {
	plist, _ := s.rooms.ListParticipants(ctx, room.Code)
	statuses, _ := s.rooms.GetSubmissionStatuses(ctx, room.Code, room.RoundNumber)
	var admitted []store.ParticipantRecord
	for _, p := range plist {
		if p.Status == "admitted" {
			admitted = append(admitted, p)
		}
	}
	connectedMap := s.hub.ConnectedParticipantIDs(room.Code)
	connectedCount, submittedCount := presenceStats(admitted, connectedMap, statuses)
	allSubmitted := len(admitted) > 0 && submittedCount == len(admitted)

	isPerQ := room.Mode == "screen" && room.Sheet.RevealMode == models.RevealPerQuestion && room.Phase != "revealed"
	var activeQAnsweredMap map[string]bool
	var activeQAnsweredCount int
	var allAnsweredActiveQ bool
	var activeQLabel string
	if isPerQ && room.Sheet.ActiveQuestionIndex >= 0 && room.Sheet.ActiveQuestionIndex < len(room.Sheet.Questions) {
		q := room.Sheet.Questions[room.Sheet.ActiveQuestionIndex]
		activeQLabel = q.Label
		activeQAnsweredMap, _ = s.rooms.GetQuestionAnsweredMap(ctx, room.Code, room.RoundNumber, q.Key)
		for _, p := range admitted {
			if activeQAnsweredMap[p.ID] {
				activeQAnsweredCount++
			}
		}
		allAnsweredActiveQ = len(admitted) > 0 && activeQAnsweredCount == len(admitted)
	}

	s.renderPartial(w, http.StatusOK, "participants_bar.html", map[string]any{
		"Room":                 room,
		"Admitted":             admitted,
		"Statuses":             statuses,
		"ConnectedMap":         connectedMap,
		"ConnectedCount":       connectedCount,
		"SubmittedCount":       submittedCount,
		"AllSubmitted":         allSubmitted,
		"IsPerQuestion":        isPerQ,
		"ActiveQLabel":         activeQLabel,
		"ActiveQAnsweredMap":   activeQAnsweredMap,
		"ActiveQAnsweredCount": activeQAnsweredCount,
		"AllAnsweredActiveQ":   allAnsweredActiveQ,
		"IsHost":               viewer.Role == "host",
	})
}

func (s *Server) renderStagePartial(w http.ResponseWriter, r *http.Request, room store.RoomRecord, viewer store.ParticipantRecord) {
	data, err := s.buildRoomViewData(r, room, viewer)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	data["IsPartial"] = true
	data["TimerOOB"] = true
	s.renderPartial(w, http.StatusOK, "room_stage.html", data)
}

func (s *Server) renderSheetPartial(w http.ResponseWriter, r *http.Request, room store.RoomRecord, viewer store.ParticipantRecord) {
	data, err := s.buildRoomViewData(r, room, viewer)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	data["IsPartial"] = true
	data["TimerOOB"] = true
	if room.Phase == "revealed" {
		s.renderPartial(w, http.StatusOK, "reveal_matrix.html", data)
		return
	}
	s.renderPartial(w, http.StatusOK, "answer_sheet.html", data)
}

// pendingSec returns the configured unstarted timer duration in seconds for an active round.
func pendingSec(room store.RoomRecord, test *store.TestRecord) int {
	if room.Mode == "test" && test != nil {
		if test.Definition.Config.AllowSectionJump {
			return test.Definition.TotalDurationSeconds()
		}
		if room.ActiveSectionIndex >= 0 && room.ActiveSectionIndex < len(test.Definition.Sections) {
			return test.Definition.Sections[room.ActiveSectionIndex].DurationSeconds
		}
		return 0
	}
	return room.Sheet.DurationSeconds
}

// sheetLockedUntilStart blocks viewing/answering until the host opens the sheet or starts a pending test/timer.
func sheetLockedUntilStart(room store.RoomRecord, test *store.TestRecord) (bool, string) {
	if room.Phase == "revealed" {
		return false, ""
	}
	if room.Mode == "test" && (room.Phase != "active" || room.ActiveTestID == "") {
		return true, "Waiting for the host to launch the test. The answer sheet will appear when the test starts."
	}
	if room.Phase == "active" && room.TimerEndsAt == nil && pendingSec(room, test) > 0 {
		return true, "Waiting for the host to start the timer. The answer sheet will open once the timer starts."
	}
	if room.Phase == "active" && !room.Sheet.SheetOpen {
		return true, "Waiting for the host to open the answer sheet. Answers cannot be viewed or entered until it opens."
	}
	return false, ""
}
