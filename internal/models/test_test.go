package models_test

import (
	"testing"

	"studyroom/internal/models"
)

func TestParseAndValidateTestJSON_StripsFencesAndNormalizesMCQ(t *testing.T) {
	raw := "Here is the test:\n```json\n" + `{
  "schema_version": "1.0",
  "title": "Sample Quiz",
  "subject": "General",
  "sections": [
    {
      "id": "s1",
      "title": "Part 1",
      "duration_seconds": 300,
      "questions": [
        {
          "id": "q1",
          "type": "mcq",
          "prompt": "Pick Tokyo",
          "options": ["Osaka", "Tokyo", "Kyoto", "Nagoya"],
          "correct_answer": "Tokyo",
          "points": 2
        }
      ]
    }
  ]
}` + "\n```\nHope this helps!"

	def, err := models.ParseAndValidateTestJSON(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if def.Title != "Sample Quiz" {
		t.Fatalf("unexpected title: %q", def.Title)
	}
	got := def.Sections[0].Questions[0].CorrectAnswer
	if len(got) != 1 || got[0] != "2" {
		t.Fatalf("expected MCQ answer normalized to ['2'], got %#v", got)
	}
}

func TestParseAndValidateTestJSON_RejectsInvalidSchemaWithFieldError(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "wrong schema version",
			raw:  `{"schema_version":"2.0","title":"T","sections":[{"id":"s1","title":"S","questions":[{"id":"q1","type":"mcq","prompt":"P","options":["a","b"],"correct_answer":"1"}]}]}`,
		},
		{
			name: "duplicate question ids",
			raw:  `{"schema_version":"1.0","title":"T","sections":[{"id":"s1","title":"S","questions":[{"id":"q1","type":"mcq","prompt":"P1","options":["a","b"],"correct_answer":"1"},{"id":"q1","type":"text","prompt":"P2","correct_answer":"ok"}]}]}`,
		},
		{
			name: "invalid audio url",
			raw:  `{"schema_version":"1.0","title":"T","sections":[{"id":"s1","title":"S","audio_url":"javascript:alert(1)","questions":[{"id":"q1","type":"text","prompt":"P1","correct_answer":"ok"}]}]}`,
		},
		{
			name: "mcq out of bounds index",
			raw:  `{"schema_version":"1.0","title":"T","sections":[{"id":"s1","title":"S","questions":[{"id":"q1","type":"mcq","prompt":"P1","options":["a","b"],"correct_answer":"5"}]}]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := models.ParseAndValidateTestJSON(tc.raw); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}

func TestGradeAnswer_HandlesMCQNumericAndCaseInsensitiveText(t *testing.T) {
	mcqQ := models.TestQuestion{
		ID:            "q1",
		Type:          models.QuestionTypeMCQ,
		Options:       []string{"A", "B", "C", "D"},
		CorrectAnswer: models.StringOrList{"3"},
		Points:        2,
	}
	if ok, pts := models.GradeAnswer(mcqQ, "3"); !ok || pts != 2 {
		t.Fatalf("expected MCQ match with 2 pts, got ok=%v pts=%v", ok, pts)
	}
	if ok, pts := models.GradeAnswer(mcqQ, "1"); ok || pts != 0 {
		t.Fatalf("expected MCQ mismatch with 0 pts, got ok=%v pts=%v", ok, pts)
	}

	numQ := models.TestQuestion{
		ID:            "q2",
		Type:          models.QuestionTypeNumeric,
		CorrectAnswer: models.StringOrList{"3.14"},
		Tolerance:     0.01,
		Points:        1,
	}
	if ok, pts := models.GradeAnswer(numQ, " 3.145 "); !ok || pts != 1 {
		t.Fatalf("expected numeric tolerance match, got ok=%v pts=%v", ok, pts)
	}

	txtQ := models.TestQuestion{
		ID:            "q3",
		Type:          models.QuestionTypeText,
		CorrectAnswer: models.StringOrList{"Nihon", "Nippon"},
		Points:        1.5,
	}
	if ok, pts := models.GradeAnswer(txtQ, "  nippon "); !ok || pts != 1.5 {
		t.Fatalf("expected case-insensitive text match, got ok=%v pts=%v", ok, pts)
	}
}

func TestParseAndValidateTestJSON_PrefersExactOptionMatchOverLetterPosition(t *testing.T) {
	raw := `{
  "schema_version": "1.0",
  "title": "Letter Options",
  "sections": [{
    "id": "s1",
    "title": "S1",
    "questions": [{
      "id": "q1",
      "type": "mcq",
      "prompt": "Pick A",
      "options": ["C", "B", "A", "D"],
      "correct_answer": "A"
    }]
  }]
}`
	def, err := models.ParseAndValidateTestJSON(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := def.Sections[0].Questions[0].CorrectAnswer.Primary()
	if got != "3" {
		t.Fatalf("expected exact match index '3' for option 'A', got %q", got)
	}
}

func TestBuildDefaultSheet_SupportsArbitraryOptionCountsAndLockOnSelect(t *testing.T) {
	sheet := models.BuildDefaultSheet(1, 3, string(models.StyleMCQLetters), 8, 0, true, true, nil)
	if !sheet.LockOnSelect {
		t.Fatal("expected LockOnSelect=true")
	}
	if sheet.OptionCount != 8 {
		t.Fatalf("expected OptionCount=8, got %d", sheet.OptionCount)
	}
	opts := sheet.Questions[0].Options
	if len(opts) != 8 || opts[0] != "A" || opts[7] != "H" {
		t.Fatalf("expected 8 letter options A..H, got %#v", opts)
	}

	numSheet := models.BuildDefaultSheet(1, 2, string(models.StyleMCQNumbers), 10, 0, false, false, nil)
	if len(numSheet.Questions[0].Options) != 10 || numSheet.Questions[0].Options[9] != "10" {
		t.Fatalf("expected 10 numeric options 1..10, got %#v", numSheet.Questions[0].Options)
	}
}

func TestParseQuickAnswerKey_ParsesCommaAndNewlinePairs(t *testing.T) {
	key := models.ParseQuickAnswerKey("1:2, 2:4\n3 = 1\n4: Tokyo")
	if key["1"] != "2" || key["2"] != "4" || key["3"] != "1" || key["4"] != "Tokyo" {
		t.Fatalf("unexpected parsed key: %#v", key)
	}

	seq := models.ParseQuickAnswerKey("2, 4, 1, 3")
	if seq["1"] != "2" || seq["2"] != "4" || seq["3"] != "1" || seq["4"] != "3" {
		t.Fatalf("unexpected sequential key: %#v", seq)
	}
}
