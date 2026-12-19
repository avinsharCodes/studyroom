package models

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

type AnswerStyle string

const (
	StyleMCQNumbers  AnswerStyle = "mcq_numbers"
	StyleMCQLetters  AnswerStyle = "mcq_letters"
	StyleMCQNumbers4 AnswerStyle = "mcq_numbers_4"
	StyleMCQNumbers5 AnswerStyle = "mcq_numbers_5"
	StyleMCQLetters4 AnswerStyle = "mcq_letters_4"
	StyleMCQLetters5 AnswerStyle = "mcq_letters_5"
	StyleTrueFalse   AnswerStyle = "true_false"
	StyleNumeric     AnswerStyle = "numeric"
	StyleText        AnswerStyle = "text"
)

const (
	RevealEnd         = "end"
	RevealPerQuestion = "per_question"
)

// RoomDocFile holds metadata for a temporary file uploaded to a room.
type RoomDocFile struct {
	StoredName   string `json:"stored_name"`
	OriginalName string `json:"original_name"`
	Kind         string `json:"kind"` // "pdf" | "image" | "markdown"
	UploadedAt   int64  `json:"uploaded_at,omitempty"`
}

type SheetQuestion struct {
	Key     string   `json:"key"`
	Label   string   `json:"label,omitempty"`
	Type    string   `json:"type"` // "mcq", "numeric", "text"
	Style   string   `json:"style,omitempty"`
	Options []string `json:"options,omitempty"`
	Points  float64  `json:"points,omitempty"`
}

type SheetConfig struct {
	StartNumber         int               `json:"start_number"`
	DefaultStyle        string            `json:"default_style"`
	OptionCount         int               `json:"option_count,omitempty"`
	AllowEditOnLock     bool              `json:"allow_edit_until_reveal"`
	LockOnSelect        bool              `json:"lock_on_select,omitempty"`
	SheetOpen           bool              `json:"sheet_open,omitempty"`
	RevealMode          string            `json:"reveal_mode,omitempty"` // "end" | "per_question"
	ActiveQuestionIndex int               `json:"active_question_index,omitempty"`
	RevealedQuestions   map[string]bool   `json:"revealed_questions,omitempty"`
	DurationSeconds     int               `json:"duration_seconds"`
	Questions           []SheetQuestion   `json:"questions"`
	AnswerKey           map[string]string `json:"answer_key,omitempty"`
}

// OptionsForStyle returns display options for a sheet question style and arbitrary option count (2..26).
func OptionsForStyle(style string, optionCount int) (qType string, options []string) {
	if optionCount < 2 {
		optionCount = 4
	}
	if optionCount > 26 {
		optionCount = 26
	}
	switch AnswerStyle(style) {
	case StyleMCQNumbers:
		opts := make([]string, optionCount)
		for i := 0; i < optionCount; i++ {
			opts[i] = strconv.Itoa(i + 1)
		}
		return "mcq", opts
	case StyleMCQLetters:
		opts := make([]string, optionCount)
		for i := 0; i < optionCount; i++ {
			opts[i] = string(rune('A' + i))
		}
		return "mcq", opts
	case StyleMCQNumbers4:
		return OptionsForStyle(string(StyleMCQNumbers), 4)
	case StyleMCQNumbers5:
		return OptionsForStyle(string(StyleMCQNumbers), 5)
	case StyleMCQLetters4:
		return OptionsForStyle(string(StyleMCQLetters), 4)
	case StyleMCQLetters5:
		return OptionsForStyle(string(StyleMCQLetters), 5)
	case StyleTrueFalse:
		return "mcq", []string{"True", "False"}
	case StyleNumeric:
		return "numeric", nil
	case StyleText:
		return "text", nil
	default:
		return OptionsForStyle(string(StyleMCQNumbers), optionCount)
	}
}

// BuildDefaultSheet constructs a configurable Screen Mode answer sheet.
func BuildDefaultSheet(startNumber, count int, defaultStyle string, optionCount int, durationSeconds int, allowEdit bool, lockOnSelect bool, key map[string]string) SheetConfig {
	if startNumber < 1 {
		startNumber = 1
	}
	if count < 1 {
		count = 1
	}
	if count > 200 {
		count = 200
	}
	if optionCount < 2 {
		optionCount = 4
	}
	if optionCount > 26 {
		optionCount = 26
	}
	if defaultStyle == "" {
		defaultStyle = string(StyleMCQNumbers)
	}
	qType, opts := OptionsForStyle(defaultStyle, optionCount)
	questions := make([]SheetQuestion, 0, count)
	for i := 0; i < count; i++ {
		num := startNumber + i
		k := strconv.Itoa(num)
		questions = append(questions, SheetQuestion{
			Key:     k,
			Label:   fmt.Sprintf("Q%d", num),
			Type:    qType,
			Style:   defaultStyle,
			Options: opts,
			Points:  1,
		})
	}
	if key == nil {
		key = map[string]string{}
	}
	return SheetConfig{
		StartNumber:         startNumber,
		DefaultStyle:        defaultStyle,
		OptionCount:         optionCount,
		AllowEditOnLock:     allowEdit,
		LockOnSelect:        lockOnSelect,
		RevealMode:          RevealEnd,
		ActiveQuestionIndex: 0,
		RevealedQuestions:   map[string]bool{},
		DurationSeconds:     durationSeconds,
		Questions:           questions,
		AnswerKey:           key,
	}
}

// ParseQuickAnswerKey parses either "1:2, 2:4\n3 = Tokyo" or sequential "2, 4, 1, 3".
func ParseQuickAnswerKey(raw string) map[string]string {
	out := make(map[string]string)
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return out
	}

	normalized := strings.ReplaceAll(trimmed, "\r\n", "\n")
	// Split on commas or newlines
	var tokens []string
	for _, line := range strings.Split(normalized, "\n") {
		for _, part := range strings.Split(line, ",") {
			if p := strings.TrimSpace(part); p != "" {
				tokens = append(tokens, p)
			}
		}
	}

	seqIdx := 1
	for _, tok := range tokens {
		var sep string
		if strings.Contains(tok, ":") {
			sep = ":"
		} else if strings.Contains(tok, "=") {
			sep = "="
		}
		if sep != "" {
			parts := strings.SplitN(tok, sep, 2)
			k := strings.TrimSpace(strings.TrimPrefix(strings.ToUpper(parts[0]), "Q"))
			v := strings.TrimSpace(parts[1])
			if k != "" && v != "" {
				out[k] = v
			}
			continue
		}
		out[strconv.Itoa(seqIdx)] = tok
		seqIdx++
	}
	return out
}

// GradeSheetSubmission checks a Screen Mode answer against an official answer value.
func GradeSheetSubmission(q SheetQuestion, official string, submitted string) (bool, bool) {
	off := strings.TrimSpace(official)
	if off == "" {
		return false, false // ungraded
	}
	sub := strings.TrimSpace(submitted)
	if sub == "" {
		return true, false
	}
	if q.Type == "numeric" {
		f1, e1 := strconv.ParseFloat(off, 64)
		f2, e2 := strconv.ParseFloat(sub, 64)
		if e1 == nil && e2 == nil {
			diff := f1 - f2
			if diff < 0 {
				diff = -diff
			}
			return true, diff <= 1e-6
		}
	}
	return true, strings.EqualFold(off, sub)
}

func HashSecret(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func HashPIN(roomCode, pin string) string {
	sum := sha256.Sum256([]byte(strings.ToUpper(roomCode) + ":" + strings.TrimSpace(pin)))
	return hex.EncodeToString(sum[:])
}

func VerifyPIN(roomCode, pin, expectedHash string) bool {
	got := HashPIN(roomCode, pin)
	return subtle.ConstantTimeCompare([]byte(got), []byte(expectedHash)) == 1
}

func RandomToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

var roomCodeEncoding = base32.NewEncoding("23456789ABCDEFGHJKLMNPQRSTUVWXYZ").WithPadding(base32.NoPadding)

func RandomRoomCode() (string, error) {
	buf := make([]byte, 5) // 8 base32 chars
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return roomCodeEncoding.EncodeToString(buf), nil
}
