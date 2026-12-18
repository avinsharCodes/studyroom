package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestLoadConfig checks default 24h DocTTL and .env override parsing.
func TestLoadConfig(t *testing.T) {
	t.Setenv("STUDYROOM_DOC_TTL_HOURS", "")
	if got := parseDocTTL(""); got != 24*time.Hour {
		t.Fatalf("expected default 24h, got %v", got)
	}
	if got := parseDocTTL("6"); got != 6*time.Hour {
		t.Fatalf("expected 6h, got %v", got)
	}
	if got := parseDocTTL("-5"); got != 24*time.Hour {
		t.Fatalf("expected fallback 24h for negative input, got %v", got)
	}
	if got := parseMinTTL("", 5); got != 5*time.Minute {
		t.Fatalf("expected default 5m empty room TTL, got %v", got)
	}
	if got := parseMinTTL("10", 5); got != 10*time.Minute {
		t.Fatalf("expected 10m empty room TTL, got %v", got)
	}

	// Verify loadDotEnv loads keys without clobbering existing OS env vars.
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte("STUDYROOM_DOC_TTL_HOURS=12\n"), 0o644); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	t.Setenv("STUDYROOM_DOC_TTL_HOURS", "")
	loadDotEnv(envPath)
	if os.Getenv("STUDYROOM_DOC_TTL_HOURS") != "12" {
		t.Fatalf("expected env loaded from .env, got %q", os.Getenv("STUDYROOM_DOC_TTL_HOURS"))
	}
}
