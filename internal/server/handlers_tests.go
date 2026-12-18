package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"studyroom/internal/models"
	"studyroom/internal/presets"
	"studyroom/internal/store"
)

const maxAudioUploadBytes = 25 << 20 // 25 MB

func (s *Server) registerTestRoutes() {
	s.mux.HandleFunc("GET /tests", s.handleTestsList)
	s.mux.HandleFunc("GET /tests/import", s.handleTestsImportPage)
	s.mux.HandleFunc("POST /tests/prompt", s.handleBuildPrompt)
	s.mux.HandleFunc("POST /tests/import/validate", s.handleValidateImport)
	s.mux.HandleFunc("POST /tests/import", s.handleSaveImport)
	s.mux.HandleFunc("GET /tests/new", s.handleTestsNewPage)
	s.mux.HandleFunc("POST /tests/new", s.handleTestsNewCreate)
	s.mux.HandleFunc("GET /tests/{id}/edit", s.handleTestEditPage)
	s.mux.HandleFunc("POST /tests/{id}/edit", s.handleTestEditSave)
	s.mux.HandleFunc("POST /tests/{id}/add-question", s.handleTestAddQuestion)
	s.mux.HandleFunc("POST /tests/{id}/audio", s.handleTestAudioUpload)
	s.mux.HandleFunc("POST /tests/{id}/audio/ticket", s.handleAudioTicket)
	s.mux.HandleFunc("POST /tests/{id}/audio/commit", s.handleAudioCommit)
	s.mux.HandleFunc("GET /api/tests/{id}/export", s.handleTestExport)
	s.mux.HandleFunc("GET /t/{id}", s.handleSoloTestPage)
	s.mux.HandleFunc("POST /t/{id}/submit", s.handleSoloTestSubmit)
}

func (s *Server) handleTestsList(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	pub, err := s.tests.ListPublic(r.Context(), query)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	myIDs := GetMyTestIDs(r)
	mine, err := s.tests.ListByIDs(r.Context(), myIDs)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.renderPage(w, http.StatusOK, "tests_list.html", map[string]any{
		"Title":       "Test Library",
		"ActiveNav":   "tests",
		"Query":       query,
		"PublicTests": pub,
		"MyTests":     mine,
	})
}

func (s *Server) handleTestsImportPage(w http.ResponseWriter, r *http.Request) {
	defaultPrompt := presets.BuildAIPrompt(presets.PromptRequest{
		Topic:           "General Study Quiz",
		QuestionCount:   10,
		Types:           []string{"mcq", "text"},
		Difficulty:      "Intermediate",
		IncludeSections: false,
	})
	s.renderPage(w, http.StatusOK, "tests_import.html", map[string]any{
		"Title":     "AI Prompt & JSON Import",
		"ActiveNav": "import",
		"Prompt":    defaultPrompt,
	})
}

func (s *Server) handleBuildPrompt(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	count, _ := strconv.Atoi(r.FormValue("question_count"))
	types := r.Form["types"]
	prompt := presets.BuildAIPrompt(presets.PromptRequest{
		Topic:           r.FormValue("topic"),
		QuestionCount:   count,
		Types:           types,
		Difficulty:      r.FormValue("difficulty"),
		IncludeSections: r.FormValue("include_sections") == "1",
		SourceNotes:     r.FormValue("source_notes"),
	})
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, `<textarea id="generated-prompt" class="mono" rows="16" readonly>`+
		htmlEscape(prompt)+`</textarea>`)
}

func (s *Server) handleValidateImport(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderPartial(w, http.StatusOK, "test_preview.html", map[string]any{"Error": "Invalid form data"})
		return
	}
	def, err := models.ParseAndValidateTestJSON(r.FormValue("json_payload"))
	if err != nil {
		s.renderPartial(w, http.StatusOK, "test_preview.html", map[string]any{"Error": err.Error()})
		return
	}
	s.renderPartial(w, http.StatusOK, "test_preview.html", map[string]any{"Def": def})
}

func (s *Server) handleSaveImport(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	raw := r.FormValue("json_payload")
	def, err := models.ParseAndValidateTestJSON(raw)
	if err != nil {
		s.renderPage(w, http.StatusBadRequest, "tests_import.html", map[string]any{
			"Title":     "AI Prompt & JSON Import",
			"ActiveNav": "import",
			"Error":     err.Error(),
			"Payload":   raw,
		})
		return
	}

	editToken, err := models.RandomToken(16)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	isPublic := r.FormValue("is_public") == "1"
	rec, err := s.tests.Create(r.Context(), "", *def, models.HashSecret(editToken), isPublic)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	SetTestEditCookie(w, r, rec.ID, editToken)
	http.Redirect(w, r, fmt.Sprintf("/tests/%s/edit?created=1", rec.ID), http.StatusSeeOther)
}

func (s *Server) handleTestsNewPage(w http.ResponseWriter, r *http.Request) {
	s.renderPage(w, http.StatusOK, "tests_edit.html", map[string]any{
		"Title":     "Create New Test",
		"ActiveNav": "new",
		"IsNew":     true,
	})
}

func (s *Server) handleTestsNewCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" {
		title = "Untitled Practice Test"
	}
	subject := strings.TrimSpace(r.FormValue("subject"))
	secTitle := strings.TrimSpace(r.FormValue("section_title"))
	if secTitle == "" {
		secTitle = "Section 1"
	}
	durMin, _ := strconv.Atoi(r.FormValue("duration_minutes"))
	if durMin < 0 {
		durMin = 0
	}
	qCount, _ := strconv.Atoi(r.FormValue("question_count"))
	if qCount < 1 {
		qCount = 5
	}
	if qCount > 50 {
		qCount = 50
	}

	questions := make([]models.TestQuestion, 0, qCount)
	for i := 1; i <= qCount; i++ {
		questions = append(questions, models.TestQuestion{
			ID:            fmt.Sprintf("q%d", i),
			Type:          models.QuestionTypeMCQ,
			Prompt:        fmt.Sprintf("Question %d", i),
			Options:       []string{"Option 1", "Option 2", "Option 3", "Option 4"},
			CorrectAnswer: models.StringOrList{"1"},
			Points:        1,
		})
	}
	def := models.TestDefinition{
		SchemaVersion: "1.0",
		Title:         title,
		Subject:       subject,
		Description:   strings.TrimSpace(r.FormValue("description")),
		Config: models.TestConfig{
			AllowSectionJump:         r.FormValue("allow_section_jump") == "1",
			ShowExplanationsOnFinish: true,
			LockOnSelect:             r.FormValue("lock_on_select") == "1",
		},
		Sections: []models.TestSection{{
			ID:              "sec-1",
			Title:           secTitle,
			DurationSeconds: durMin * 60,
			Questions:       questions,
		}},
	}
	editToken, err := models.RandomToken(16)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	isPublic := r.FormValue("is_public") == "1"
	rec, err := s.tests.Create(r.Context(), "", def, models.HashSecret(editToken), isPublic)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	SetTestEditCookie(w, r, rec.ID, editToken)
	http.Redirect(w, r, fmt.Sprintf("/tests/%s/edit?created=1", rec.ID), http.StatusSeeOther)
}

func (s *Server) handleTestEditPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, err := s.tests.GetByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !HasTestEditAccess(r, rec.ID, rec.EditTokenHash) {
		http.Error(w, "Edit access denied. Open this page with your creator browser or ?edit_token= link.", http.StatusForbidden)
		return
	}
	if qTok := strings.TrimSpace(r.URL.Query().Get("edit_token")); qTok != "" {
		SetTestEditCookie(w, r, rec.ID, qTok)
	}
	var displayEditToken string
	if r.URL.Query().Get("created") == "1" {
		if c, err := r.Cookie(testEditCookieName(rec.ID)); err == nil {
			displayEditToken = c.Value
		}
	}
	pretty, _ := json.MarshalIndent(rec.Definition, "", "  ")
	s.renderPage(w, http.StatusOK, "tests_edit.html", map[string]any{
		"Title":      "Edit " + rec.Title,
		"ActiveNav":  "tests",
		"Test":       rec,
		"JSONPretty": string(pretty),
		"Created":    r.URL.Query().Get("created") == "1",
		"Saved":      r.URL.Query().Get("saved") == "1",
		"EditToken":  displayEditToken,
	})
}

func (s *Server) handleTestEditSave(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, err := s.tests.GetByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !HasTestEditAccess(r, rec.ID, rec.EditTokenHash) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	rawJSON := strings.TrimSpace(r.FormValue("json_payload"))
	var def *models.TestDefinition
	if rawJSON != "" {
		def, err = models.ParseAndValidateTestJSON(rawJSON)
		if err != nil {
			s.renderPage(w, http.StatusBadRequest, "tests_edit.html", map[string]any{
				"Title":      "Edit " + rec.Title,
				"ActiveNav":  "tests",
				"Test":       rec,
				"JSONPretty": rawJSON,
				"Error":      err.Error(),
			})
			return
		}
	} else {
		copyDef := rec.Definition
		if t := strings.TrimSpace(r.FormValue("title")); t != "" {
			copyDef.Title = t
		}
		copyDef.Subject = strings.TrimSpace(r.FormValue("subject"))
		copyDef.Description = strings.TrimSpace(r.FormValue("description"))
		def = &copyDef
	}
	isPublic := r.FormValue("is_public") == "1"
	if err := s.tests.Update(r.Context(), rec.ID, *def, isPublic); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/tests/%s/edit?saved=1", rec.ID), http.StatusSeeOther)
}

func (s *Server) handleTestAddQuestion(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, err := s.tests.GetByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !HasTestEditAccess(r, rec.ID, rec.EditTokenHash) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}

	qType := models.QuestionType(strings.TrimSpace(r.FormValue("q_type")))
	if qType == "" {
		qType = models.QuestionTypeMCQ
	}
	prompt := strings.TrimSpace(r.FormValue("prompt"))
	passage := strings.TrimSpace(r.FormValue("passage"))
	correct := strings.TrimSpace(r.FormValue("correct_answer"))
	explanation := strings.TrimSpace(r.FormValue("explanation"))
	pts, _ := strconv.ParseFloat(r.FormValue("points"), 64)
	if pts <= 0 {
		pts = 1
	}

	var opts []string
	if qType == models.QuestionTypeMCQ {
		for _, line := range strings.Split(strings.ReplaceAll(r.FormValue("options"), "\r\n", "\n"), "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				opts = append(opts, trimmed)
			}
		}
	}

	secIdx, _ := strconv.Atoi(r.FormValue("section_index"))
	if secIdx < 0 || secIdx >= len(rec.Definition.Sections) {
		secIdx = 0
	}

	nextNum := rec.Definition.TotalQuestions() + 1
	qID := fmt.Sprintf("q%d", nextNum)
	tok, _ := models.RandomToken(2)
	if tok != "" {
		qID = fmt.Sprintf("q%d_%s", nextNum, tok)
	}

	q := models.TestQuestion{
		ID:            qID,
		Type:          qType,
		Prompt:        prompt,
		Passage:       passage,
		Options:       opts,
		CorrectAnswer: models.StringOrList{correct},
		Points:        pts,
		Explanation:   explanation,
	}
	rec.Definition.Sections[secIdx].Questions = append(rec.Definition.Sections[secIdx].Questions, q)
	raw, _ := json.Marshal(rec.Definition)
	validated, err := models.ParseAndValidateTestJSON(string(raw))
	if err != nil {
		s.renderPage(w, http.StatusBadRequest, "tests_edit.html", map[string]any{
			"Title":     "Edit " + rec.Title,
			"ActiveNav": "tests",
			"Test":      rec,
			"Error":     err.Error(),
		})
		return
	}
	if err := s.tests.Update(r.Context(), rec.ID, *validated, rec.IsPublic); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/tests/%s/edit?saved=1", rec.ID), http.StatusSeeOther)
}

func (s *Server) handleTestAudioUpload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, err := s.tests.GetByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !HasTestEditAccess(r, rec.ID, rec.EditTokenHash) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	maxBytes := s.maxDocBytes()
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	if err := r.ParseMultipartForm(maxBytes); err != nil {
		http.Error(w, fmt.Sprintf("audio file exceeds %d MB limit or invalid multipart form", maxBytes>>20), http.StatusBadRequest)
		return
	}
	file, hdr, err := r.FormFile("audio")
	if err != nil {
		http.Error(w, "missing audio file field", http.StatusBadRequest)
		return
	}
	defer file.Close()

	ext := strings.ToLower(filepath.Ext(hdr.Filename))
	switch ext {
	case ".mp3", ".wav", ".m4a", ".ogg":
	default:
		http.Error(w, "unsupported audio extension; allowed: .mp3, .wav, .m4a, .ogg", http.StatusBadRequest)
		return
	}

	sniff := make([]byte, 512)
	n, err := io.ReadFull(file, sniff)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		http.Error(w, "failed reading upload", http.StatusBadRequest)
		return
	}
	sniff = sniff[:n]
	if isDangerousFileHeader(sniff) {
		http.Error(w, "invalid audio file content", http.StatusBadRequest)
		return
	}

	if err := os.MkdirAll(s.cfg.UploadDir, 0o755); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	tok, err := models.RandomToken(12)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	destName := tok + ext
	destPath := filepath.Join(s.cfg.UploadDir, destName)
	out, err := os.Create(destPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if _, err := io.Copy(out, io.MultiReader(bytes.NewReader(sniff), file)); err != nil {
		_ = out.Close()
		_ = os.Remove(destPath)
		http.Error(w, "failed saving upload", http.StatusInternalServerError)
		return
	}
	_ = out.Close()

	audioURL := "/uploads/" + destName
	secID := strings.TrimSpace(r.FormValue("section_id"))
	qID := strings.TrimSpace(r.FormValue("question_id"))
	attached := false
	for si := range rec.Definition.Sections {
		if qID != "" {
			for qi := range rec.Definition.Sections[si].Questions {
				if rec.Definition.Sections[si].Questions[qi].ID == qID {
					rec.Definition.Sections[si].Questions[qi].AudioURL = audioURL
					attached = true
				}
			}
		} else if secID == "" || rec.Definition.Sections[si].ID == secID {
			rec.Definition.Sections[si].AudioURL = audioURL
			attached = true
			break
		}
	}
	if attached {
		if err := s.tests.Update(r.Context(), rec.ID, rec.Definition, rec.IsPublic); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}

	http.Redirect(w, r, fmt.Sprintf("/tests/%s/edit?saved=1", rec.ID), http.StatusSeeOther)
}

// handleAudioTicket issues an upload ticket for direct browser upload to Vercel Blob (<= 20 MB).
func (s *Server) handleAudioTicket(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	rec, err := s.tests.GetByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !HasTestEditAccess(r, rec.ID, rec.EditTokenHash) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if s.blob == nil {
		writeJSON(w, http.StatusOK, map[string]any{"mode": "local"})
		return
	}
	var in struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	maxBytes := s.maxDocBytes()
	if in.Size <= 0 || in.Size > maxBytes {
		http.Error(w, fmt.Sprintf("audio must be <= %d MB", maxBytes>>20), http.StatusBadRequest)
		return
	}
	ext := strings.ToLower(filepath.Ext(in.Name))
	var mime string
	switch ext {
	case ".mp3":
		mime = "audio/mpeg"
	case ".wav":
		mime = "audio/wav"
	case ".m4a":
		mime = "audio/mp4"
	case ".ogg":
		mime = "audio/ogg"
	default:
		http.Error(w, "unsupported audio extension", http.StatusBadRequest)
		return
	}
	tok, err := models.RandomToken(12)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	path := "test_audio/" + rec.ID + "/" + tok + ext
	ticket, err := s.blob.SignTicket(path, maxBytes, []string{mime, "application/octet-stream"}, 5*time.Minute)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":        "blob",
		"pathname":    path,
		"ticket":      ticket,
		"contentType": mime,
	})
}

// handleAudioCommit validates a Vercel Blob audio file header and attaches it to a section/question.
func (s *Server) handleAudioCommit(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	rec, err := s.tests.GetByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil || !HasTestEditAccess(r, rec.ID, rec.EditTokenHash) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if s.blob == nil {
		http.Error(w, "blob not configured", http.StatusServiceUnavailable)
		return
	}
	var in struct {
		URL        string `json:"url"`
		SectionID  string `json:"section_id"`
		QuestionID string `json:"question_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	head, err := s.blob.FetchHead(r.Context(), in.URL, 512)
	if err != nil || isDangerousFileHeader(head) {
		_ = s.blob.DeleteURLs(r.Context(), []string{in.URL})
		http.Error(w, "invalid uploaded audio file", http.StatusBadRequest)
		return
	}
	secID := strings.TrimSpace(in.SectionID)
	qID := strings.TrimSpace(in.QuestionID)
	for si := range rec.Definition.Sections {
		if qID != "" {
			for qi := range rec.Definition.Sections[si].Questions {
				if rec.Definition.Sections[si].Questions[qi].ID == qID {
					rec.Definition.Sections[si].Questions[qi].AudioURL = in.URL
				}
			}
		} else if secID == "" || rec.Definition.Sections[si].ID == secID {
			rec.Definition.Sections[si].AudioURL = in.URL
			break
		}
	}
	if err := s.tests.Update(r.Context(), rec.ID, rec.Definition, rec.IsPublic); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"redirect": fmt.Sprintf("/tests/%s/edit?saved=1", rec.ID)})
}

func isDangerousFileHeader(head []byte) bool {
	if len(head) >= 2 && head[0] == 'M' && head[1] == 'Z' {
		return true // PE/EXE
	}
	if len(head) >= 4 && head[0] == 0x7f && head[1] == 'E' && head[2] == 'L' && head[3] == 'F' {
		return true // ELF
	}
	mime := http.DetectContentType(head)
	if strings.HasPrefix(mime, "text/html") || strings.HasPrefix(mime, "application/x-") {
		return true
	}
	return false
}

func (s *Server) handleTestExport(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, err := s.tests.GetByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	data, _ := json.MarshalIndent(rec.Definition, "", "  ")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.json"`, rec.ID))
	_, _ = w.Write(data)
}

func (s *Server) handleSoloTestPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, err := s.tests.GetByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	untimed := r.URL.Query().Get("mode") == "untimed"
	s.renderPage(w, http.StatusOK, "test_solo.html", map[string]any{
		"Title":     rec.Title,
		"ActiveNav": "tests",
		"Test":      rec,
		"Untimed":   untimed,
		"StartedAt": time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleSoloTestSubmit(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, err := s.tests.GetByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}

	answers := make(map[string]string)
	for _, sec := range rec.Definition.Sections {
		for _, q := range sec.Questions {
			answers[q.ID] = strings.TrimSpace(r.FormValue("ans_" + q.ID))
		}
	}
	taker := strings.TrimSpace(r.FormValue("taker_name"))
	if taker == "" {
		taker = "Solo Learner"
	}
	startedAt := time.Now().UTC()
	if rawStart := strings.TrimSpace(r.FormValue("started_at")); rawStart != "" {
		if parsed, err := time.Parse(time.RFC3339, rawStart); err == nil {
			startedAt = parsed
		}
	}

	result := models.GradeTestAttempt(rec.Definition, answers)
	ansJSON, _ := json.Marshal(answers)
	_ = s.tests.SaveSoloAttempt(r.Context(), store.SoloAttempt{
		TestID:      rec.ID,
		TakerName:   taker,
		AnswersJSON: string(ansJSON),
		Score:       result.Score,
		MaxScore:    result.MaxScore,
		StartedAt:   startedAt,
		CompletedAt: time.Now().UTC(),
	})

	s.renderPage(w, http.StatusOK, "test_solo.html", map[string]any{
		"Title":     "Results — " + rec.Title,
		"ActiveNav": "tests",
		"Test":      rec,
		"Result":    result,
		"TakerName": taker,
	})
}

func htmlEscape(s string) string {
	replacer := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return replacer.Replace(s)
}
