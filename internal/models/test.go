package models

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
)

type QuestionType string

const (
	QuestionTypeMCQ     QuestionType = "mcq"
	QuestionTypeNumeric QuestionType = "numeric"
	QuestionTypeText    QuestionType = "text"
)

// StringOrList unmarshals either a JSON string, number, or []string into []string.
type StringOrList []string

func (s *StringOrList) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*s = nil
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var list []string
		if err := json.Unmarshal(data, &list); err != nil {
			var mixed []any
			if err2 := json.Unmarshal(data, &mixed); err2 != nil {
				return err
			}
			for _, item := range mixed {
				list = append(list, strings.TrimSpace(fmt.Sprint(item)))
			}
		}
		*s = list
		return nil
	}
	var single string
	if err := json.Unmarshal(data, &single); err == nil {
		*s = []string{single}
		return nil
	}
	var num json.Number
	if err := json.Unmarshal(data, &num); err == nil {
		*s = []string{num.String()}
		return nil
	}
	return fmt.Errorf("expected string, number, or array of strings")
}

func (s StringOrList) MarshalJSON() ([]byte, error) {
	if len(s) == 1 {
		return json.Marshal(s[0])
	}
	return json.Marshal([]string(s))
}

func (s StringOrList) Primary() string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

func (s StringOrList) Display() string {
	return strings.Join(s, " / ")
}

type TestConfig struct {
	AllowSectionJump         bool `json:"allow_section_jump"`
	ShuffleQuestions         bool `json:"shuffle_questions"`
	ShowExplanationsOnFinish bool `json:"show_explanations_on_finish"`
	LockOnSelect             bool `json:"lock_on_select,omitempty"`
}

type TestQuestion struct {
	ID            string       `json:"id"`
	Type          QuestionType `json:"type"`
	Prompt        string       `json:"prompt"`
	Passage       string       `json:"passage,omitempty"`
	AudioURL      string       `json:"audio_url,omitempty"`
	MaxAudioPlays int          `json:"max_audio_plays,omitempty"`
	Options       []string     `json:"options,omitempty"`
	CorrectAnswer StringOrList `json:"correct_answer"`
	Tolerance     float64      `json:"tolerance,omitempty"`
	Points        float64      `json:"points,omitempty"`
	Explanation   string       `json:"explanation,omitempty"`
}

type TestSection struct {
	ID              string         `json:"id"`
	Title           string         `json:"title"`
	DurationSeconds int            `json:"duration_seconds"`
	AudioURL        string         `json:"audio_url,omitempty"`
	MaxAudioPlays   int            `json:"max_audio_plays,omitempty"`
	Questions       []TestQuestion `json:"questions"`
}

type TestDefinition struct {
	SchemaVersion string        `json:"schema_version"`
	Title         string        `json:"title"`
	Subject       string        `json:"subject"`
	Description   string        `json:"description,omitempty"`
	Tags          []string      `json:"tags,omitempty"`
	Config        TestConfig    `json:"config"`
	Sections      []TestSection `json:"sections"`
}

type QuestionResult struct {
	QuestionID    string
	Prompt        string
	Type          QuestionType
	Options       []string
	Submitted     string
	CorrectAnswer string
	IsCorrect     bool
	PointsEarned  float64
	MaxPoints     float64
	Explanation   string
}

type AttemptResult struct {
	Score        float64
	MaxScore     float64
	CorrectCount int
	TotalCount   int
	Questions    []QuestionResult
}

// ExtractJSONPayload strips optional prose and ```json ... ``` markdown fences.
func ExtractJSONPayload(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if start := strings.Index(trimmed, "```"); start >= 0 {
		rest := trimmed[start+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[nl+1:]
		}
		if end := strings.Index(rest, "```"); end >= 0 {
			return strings.TrimSpace(rest[:end])
		}
	}
	firstBrace := strings.IndexByte(trimmed, '{')
	lastBrace := strings.LastIndexByte(trimmed, '}')
	if firstBrace >= 0 && lastBrace > firstBrace {
		return trimmed[firstBrace : lastBrace+1]
	}
	return trimmed
}

// ParseAndValidateTestJSON validates and normalizes a TestDefinition v1.0 JSON payload.
func ParseAndValidateTestJSON(raw string) (*TestDefinition, error) {
	cleaned := ExtractJSONPayload(raw)
	if cleaned == "" {
		return nil, fmt.Errorf("test JSON is empty")
	}

	var def TestDefinition
	if err := json.Unmarshal([]byte(cleaned), &def); err != nil {
		return nil, fmt.Errorf("invalid JSON syntax: %w", err)
	}

	def.SchemaVersion = strings.TrimSpace(def.SchemaVersion)
	def.Title = strings.TrimSpace(def.Title)
	def.Subject = strings.TrimSpace(def.Subject)
	def.Description = strings.TrimSpace(def.Description)

	if def.SchemaVersion != "1.0" {
		return nil, fmt.Errorf("schema_version must be \"1.0\" (got %q)", def.SchemaVersion)
	}
	if def.Title == "" {
		return nil, fmt.Errorf("title is required")
	}
	if len(def.Sections) == 0 {
		return nil, fmt.Errorf("at least one section is required")
	}

	seenQIDs := make(map[string]struct{})
	seenSIDs := make(map[string]struct{})

	for si := range def.Sections {
		sec := &def.Sections[si]
		sec.ID = strings.TrimSpace(sec.ID)
		sec.Title = strings.TrimSpace(sec.Title)
		sec.AudioURL = strings.TrimSpace(sec.AudioURL)
		if sec.ID == "" {
			sec.ID = fmt.Sprintf("sec-%d", si+1)
		}
		if _, dup := seenSIDs[sec.ID]; dup {
			return nil, fmt.Errorf("sections[%d].id %q is duplicated", si, sec.ID)
		}
		seenSIDs[sec.ID] = struct{}{}

		if sec.Title == "" {
			return nil, fmt.Errorf("sections[%d].title is required", si)
		}
		if sec.DurationSeconds < 0 {
			return nil, fmt.Errorf("sections[%d].duration_seconds cannot be negative", si)
		}
		if err := validateAudioURL(sec.AudioURL); err != nil {
			return nil, fmt.Errorf("sections[%d].audio_url: %w", si, err)
		}
		if len(sec.Questions) == 0 {
			return nil, fmt.Errorf("sections[%d] must contain at least one question", si)
		}

		for qi := range sec.Questions {
			q := &sec.Questions[qi]
			q.ID = strings.TrimSpace(q.ID)
			q.Prompt = strings.TrimSpace(q.Prompt)
			q.AudioURL = strings.TrimSpace(q.AudioURL)
			if q.ID == "" {
				q.ID = fmt.Sprintf("s%d-q%d", si+1, qi+1)
			}
			if _, dup := seenQIDs[q.ID]; dup {
				return nil, fmt.Errorf("duplicate question id %q", q.ID)
			}
			seenQIDs[q.ID] = struct{}{}

			if q.Prompt == "" {
				return nil, fmt.Errorf("question %q: prompt is required", q.ID)
			}
			if err := validateAudioURL(q.AudioURL); err != nil {
				return nil, fmt.Errorf("question %q audio_url: %w", q.ID, err)
			}
			if q.Points <= 0 {
				q.Points = 1
			}

			switch q.Type {
			case QuestionTypeMCQ:
				if len(q.Options) < 2 {
					return nil, fmt.Errorf("question %q (mcq): at least 2 options are required", q.ID)
				}
				norm, err := normalizeMCQCorrect(q.CorrectAnswer, q.Options)
				if err != nil {
					return nil, fmt.Errorf("question %q (mcq): %w", q.ID, err)
				}
				q.CorrectAnswer = StringOrList{norm}
			case QuestionTypeNumeric:
				ans := strings.TrimSpace(q.CorrectAnswer.Primary())
				if ans == "" {
					return nil, fmt.Errorf("question %q (numeric): correct_answer is required", q.ID)
				}
				if _, err := strconv.ParseFloat(ans, 64); err != nil {
					return nil, fmt.Errorf("question %q (numeric): correct_answer %q is not a number", q.ID, ans)
				}
				q.CorrectAnswer = StringOrList{ans}
			case QuestionTypeText:
				var cleanedAns []string
				for _, a := range q.CorrectAnswer {
					if trimmed := strings.TrimSpace(a); trimmed != "" {
						cleanedAns = append(cleanedAns, trimmed)
					}
				}
				if len(cleanedAns) == 0 {
					return nil, fmt.Errorf("question %q (text): correct_answer must be a non-empty string or array", q.ID)
				}
				q.CorrectAnswer = cleanedAns
			default:
				return nil, fmt.Errorf("question %q: unsupported type %q (use mcq, numeric, or text)", q.ID, q.Type)
			}
		}
	}

	return &def, nil
}

func normalizeMCQCorrect(raw StringOrList, options []string) (string, error) {
	ans := strings.TrimSpace(raw.Primary())
	if ans == "" {
		return "", fmt.Errorf("correct_answer is required")
	}
	if idx, err := strconv.Atoi(ans); err == nil {
		if idx < 1 || idx > len(options) {
			return "", fmt.Errorf("correct_answer index %d out of range [1..%d]", idx, len(options))
		}
		return strconv.Itoa(idx), nil
	}
	for i, opt := range options {
		if strings.EqualFold(strings.TrimSpace(opt), ans) {
			return strconv.Itoa(i + 1), nil
		}
	}
	// Fall back to single letter A-Z positional index if options aren't literal letters
	if len(ans) == 1 {
		upper := strings.ToUpper(ans)[0]
		if upper >= 'A' && upper <= 'Z' {
			idx := int(upper-'A') + 1
			if idx >= 1 && idx <= len(options) {
				return strconv.Itoa(idx), nil
			}
		}
	}
	return "", fmt.Errorf("correct_answer %q does not match an option index (1..%d) or option text", ans, len(options))
}

func validateAudioURL(raw string) error {
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, "/uploads/") && !strings.Contains(raw, "..") {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("must be a /uploads/... path or http(s):// URL")
	}
	return nil
}

// GradeAnswer checks one submitted string against a TestQuestion.
func GradeAnswer(q TestQuestion, submitted string) (bool, float64) {
	pts := q.Points
	if pts <= 0 {
		pts = 1
	}
	sub := strings.TrimSpace(submitted)
	if sub == "" {
		return false, 0
	}

	switch q.Type {
	case QuestionTypeMCQ:
		if strings.EqualFold(sub, strings.TrimSpace(q.CorrectAnswer.Primary())) {
			return true, pts
		}
		return false, 0
	case QuestionTypeNumeric:
		expected, err1 := strconv.ParseFloat(strings.TrimSpace(q.CorrectAnswer.Primary()), 64)
		got, err2 := strconv.ParseFloat(sub, 64)
		if err1 != nil || err2 != nil {
			return false, 0
		}
		if math.Abs(got-expected) <= math.Max(0, q.Tolerance)+1e-9 {
			return true, pts
		}
		return false, 0
	case QuestionTypeText:
		for _, accepted := range q.CorrectAnswer {
			if strings.EqualFold(sub, strings.TrimSpace(accepted)) {
				return true, pts
			}
		}
		return false, 0
	default:
		return false, 0
	}
}

// GradeTestAttempt grades all questions in def against answers keyed by question ID.
func GradeTestAttempt(def TestDefinition, answers map[string]string) AttemptResult {
	var res AttemptResult
	for _, sec := range def.Sections {
		for _, q := range sec.Questions {
			pts := q.Points
			if pts <= 0 {
				pts = 1
			}
			sub := strings.TrimSpace(answers[q.ID])
			ok, earned := GradeAnswer(q, sub)
			res.TotalCount++
			res.MaxScore += pts
			if ok {
				res.CorrectCount++
				res.Score += earned
			}
			correctDisplay := q.CorrectAnswer.Display()
			if q.Type == QuestionTypeMCQ {
				if idx, err := strconv.Atoi(q.CorrectAnswer.Primary()); err == nil && idx >= 1 && idx <= len(q.Options) {
					correctDisplay = fmt.Sprintf("%d. %s", idx, q.Options[idx-1])
				}
			}
			res.Questions = append(res.Questions, QuestionResult{
				QuestionID:    q.ID,
				Prompt:        q.Prompt,
				Type:          q.Type,
				Options:       q.Options,
				Submitted:     sub,
				CorrectAnswer: correctDisplay,
				IsCorrect:     ok,
				PointsEarned:  earned,
				MaxPoints:     pts,
				Explanation:   q.Explanation,
			})
		}
	}
	return res
}

func (def TestDefinition) TotalQuestions() int {
	total := 0
	for _, sec := range def.Sections {
		total += len(sec.Questions)
	}
	return total
}

func (def TestDefinition) TotalDurationSeconds() int {
	total := 0
	for _, sec := range def.Sections {
		total += sec.DurationSeconds
	}
	return total
}
