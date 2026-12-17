package presets_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"studyroom/internal/db"
	"studyroom/internal/models"
	"studyroom/internal/presets"
	"studyroom/internal/store"
)

func TestSeedDefaults_IsIdempotentAndProducesValidTests(t *testing.T) {
	conn, err := db.Open(filepath.Join(t.TempDir(), "presets.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer conn.Close()

	ts := store.NewTestStore(conn)
	ctx := context.Background()

	if err := presets.SeedDefaults(ctx, ts); err != nil {
		t.Fatalf("first SeedDefaults: %v", err)
	}
	if err := presets.SeedDefaults(ctx, ts); err != nil {
		t.Fatalf("second SeedDefaults (idempotent): %v", err)
	}

	list, err := ts.ListPublic(ctx, "")
	if err != nil {
		t.Fatalf("ListPublic: %v", err)
	}
	if len(list) < 2 {
		t.Fatalf("expected at least 2 seeded public tests, got %d", len(list))
	}

	for _, item := range list {
		rec, err := ts.GetByID(ctx, item.ID)
		if err != nil {
			t.Fatalf("GetByID %s: %v", item.ID, err)
		}
		if rec.Definition.SchemaVersion != "1.0" || rec.Definition.TotalQuestions() == 0 {
			t.Fatalf("invalid seeded test %s: %#v", item.ID, rec.Definition)
		}
		if _, err := models.ParseAndValidateTestJSON(presets.MustMarshal(rec.Definition)); err != nil {
			t.Fatalf("seeded test %s failed validation: %v", item.ID, err)
		}
	}
}

func TestBuildAIPrompt_IncludesSchemaContractAndUserParameters(t *testing.T) {
	prompt := presets.BuildAIPrompt(presets.PromptRequest{
		Topic:           "JLPT N1 Grammar & Reading",
		QuestionCount:   10,
		Types:           []string{"mcq", "text"},
		Difficulty:      "Hard",
		IncludeSections: true,
		SourceNotes:     "Focus on formal written expressions",
	})

	for _, expected := range []string{
		"JLPT N1 Grammar & Reading",
		"10",
		"Hard",
		`"schema_version": "1.0"`,
		`"correct_answer"`,
		"Focus on formal written expressions",
	} {
		if !strings.Contains(prompt, expected) {
			t.Fatalf("expected prompt to contain %q, got:\n%s", expected, prompt)
		}
	}
}
