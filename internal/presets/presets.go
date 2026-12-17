package presets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"studyroom/internal/models"
	"studyroom/internal/store"
)

type PromptRequest struct {
	Topic           string
	QuestionCount   int
	Types           []string
	Difficulty      string
	IncludeSections bool
	SourceNotes     string
}

// SeedDefaults idempotently inserts public sample templates spanning general study and multi-section exam styles.
func SeedDefaults(ctx context.Context, ts *store.TestStore) error {
	samples := []struct {
		id  string
		raw string
	}{
		{id: "sample-general", raw: sampleGeneralJSON},
		{id: "sample-lang", raw: sampleLanguageJSON},
	}

	for _, s := range samples {
		if _, err := ts.GetByID(ctx, s.id); err == nil {
			continue
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}

		def, err := models.ParseAndValidateTestJSON(s.raw)
		if err != nil {
			return fmt.Errorf("preset %s invalid: %w", s.id, err)
		}
		if _, err := ts.Create(ctx, s.id, *def, models.HashSecret("preset-"+s.id), true); err != nil {
			return err
		}
	}
	return nil
}

// BuildAIPrompt constructs a strict JSON-output prompt for any external LLM (ChatGPT, Claude, Gemini).
func BuildAIPrompt(req PromptRequest) string {
	topic := strings.TrimSpace(req.Topic)
	if topic == "" {
		topic = "General Study Practice"
	}
	count := req.QuestionCount
	if count <= 0 {
		count = 10
	}
	diff := strings.TrimSpace(req.Difficulty)
	if diff == "" {
		diff = "Intermediate to Advanced"
	}
	typesStr := "mcq"
	if len(req.Types) > 0 {
		typesStr = strings.Join(req.Types, ", ")
	}
	secGuide := "Group questions into 1 clean section."
	if req.IncludeSections {
		secGuide = "Organize questions into 2-3 realistic timed sections (with appropriate duration_seconds per section)."
	}
	notesBlock := ""
	if notes := strings.TrimSpace(req.SourceNotes); notes != "" {
		notesBlock = fmt.Sprintf("\nSource material / focus notes:\n\"\"\"\n%s\n\"\"\"\n", notes)
	}

	return fmt.Sprintf(`Create a practice exam in valid JSON matching StudyRoom schema_version "1.0".

Requirements:
- Topic / Exam Style: %s
- Total Questions: %d
- Allowed Question Types: %s
- Difficulty: %s
- Structure: %s
%s
Strict JSON rules:
1. Return ONLY valid JSON (no commentary outside the JSON).
2. "schema_version" MUST be "1.0".
3. Every question "id" MUST be unique across the whole test (e.g., "q1", "q2", ...).
4. For "mcq": provide 4 options in "options", and set "correct_answer" to the 1-based option number string ("1", "2", "3", or "4").
5. For "numeric": set "correct_answer" to a numeric string (e.g., "42") and optional "tolerance".
6. For "text": set "correct_answer" to a string or array of accepted strings (matched case-insensitively).
7. Include concise "explanation" text for each question so learners can review mistakes.

Exact JSON template to follow:
{
  "schema_version": "1.0",
  "title": "%s — Practice Test",
  "subject": "%s",
  "description": "AI-generated practice exam",
  "tags": ["practice"],
  "config": {
    "allow_section_jump": false,
    "shuffle_questions": false,
    "show_explanations_on_finish": true,
    "lock_on_select": false
  },
  "sections": [
    {
      "id": "sec-1",
      "title": "Section 1",
      "duration_seconds": 600,
      "audio_url": "",
      "questions": [
        {
          "id": "q1",
          "type": "mcq",
          "prompt": "Question text here",
          "passage": "",
          "audio_url": "",
          "options": ["Option 1", "Option 2", "Option 3", "Option 4"],
          "correct_answer": "2",
          "points": 1,
          "explanation": "Why option 2 is correct."
        }
      ]
    }
  ]
}`, topic, count, typesStr, diff, secGuide, notesBlock, topic, topic)
}

func MustMarshal(def models.TestDefinition) string {
	b, err := json.Marshal(def)
	if err != nil {
		panic(err)
	}
	return string(b)
}

const sampleGeneralJSON = `{
  "schema_version": "1.0",
  "title": "Quick General Study Mix (MCQ, Numeric & Text)",
  "subject": "General / Mixed",
  "description": "A short sample demonstrating multiple-choice, numeric tolerance, and short-text auto-grading.",
  "tags": ["sample", "mixed"],
  "config": {
    "allow_section_jump": true,
    "shuffle_questions": false,
    "show_explanations_on_finish": true
  },
  "sections": [
    {
      "id": "sec-core",
      "title": "Core Drills",
      "duration_seconds": 300,
      "questions": [
        {
          "id": "g1",
          "type": "mcq",
          "prompt": "Which HTTP status code indicates the client sent too many requests (rate limited)?",
          "options": ["401 Unauthorized", "403 Forbidden", "429 Too Many Requests", "503 Service Unavailable"],
          "correct_answer": "3",
          "points": 1,
          "explanation": "429 Too Many Requests signals rate limiting."
        },
        {
          "id": "g2",
          "type": "numeric",
          "prompt": "What is 15% of 240?",
          "correct_answer": "36",
          "tolerance": 0.01,
          "points": 1,
          "explanation": "0.15 * 240 = 36."
        },
        {
          "id": "g3",
          "type": "text",
          "prompt": "In SQLite, which journal mode enables concurrent readers with a writer?",
          "correct_answer": ["WAL", "wal"],
          "points": 2,
          "explanation": "Write-Ahead Logging (WAL) allows readers without blocking writes."
        }
      ]
    }
  ]
}`

const sampleLanguageJSON = `{
  "schema_version": "1.0",
  "title": "Language Exam Simulator Template (2 Timed Sections)",
  "subject": "Japanese / JLPT Style",
  "description": "Multi-section timed simulation template showing vocabulary, grammar, and reading passage layout.",
  "tags": ["template", "language", "timed"],
  "config": {
    "allow_section_jump": false,
    "shuffle_questions": false,
    "show_explanations_on_finish": true,
    "lock_on_select": false
  },
  "sections": [
    {
      "id": "sec-vocab",
      "title": "Section 1: Vocabulary & Grammar",
      "duration_seconds": 240,
      "questions": [
        {
          "id": "l1",
          "type": "mcq",
          "prompt": "次の文の（　）に入れるのに最もよいものを、1・2・3・4から一つ選びなさい。\n\n新しい方針をめぐって、会議では活発な議論が（　　）。",
          "options": ["行われた", "作られた", "置かれた", "通された"],
          "correct_answer": "1",
          "points": 1,
          "explanation": "「議論が行われる」is the natural collocation for 'discussions take place'."
        },
        {
          "id": "l2",
          "type": "mcq",
          "prompt": "どんなに忙しい（　　）、毎日の復習は欠かさないようにしている。",
          "options": ["ばかりに", "ところで", "にせよ", "ものを"],
          "correct_answer": "3",
          "points": 1,
          "explanation": "「〜にせよ」expresses 'even if / regardless of how busy'."
        }
      ]
    },
    {
      "id": "sec-reading",
      "title": "Section 2: Short Reading Comprehension",
      "duration_seconds": 300,
      "questions": [
        {
          "id": "l3",
          "type": "mcq",
          "passage": "一人で勉強を続けるのは自由度が高い反面、疑問点を放置しやすい。仲間と時間を決めて問題を解き、互いの答えを見せ合って議論することで、自分一人では気づかない思考の癖が見えてくる。",
          "prompt": "筆者がグループ学習の利点として述べているものはどれか。",
          "options": [
            "勉強時間を自由に減らせること",
            "自分では気づきにくい考え方の癖に気づけること",
            "一人で解くより必ず点数が上がること",
            "教科書を読む必要がなくなること"
          ],
          "correct_answer": "2",
          "points": 2,
          "explanation": "The passage highlights discovering blind spots in one's own thinking habits through comparing answers."
        }
      ]
    }
  ]
}`
