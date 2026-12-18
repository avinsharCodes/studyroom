package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestLoadConfig checks defaults (24h TTL, 5m idle close, 20MB cap), PORT fallback, and .env loading.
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
	if got := parseMaxMB("", 20); got != 20<<20 {
		t.Fatalf("expected default 20MB, got %d", got)
	}

	t.Setenv("STUDYROOM_ADDR", "")
	t.Setenv("PORT", "4321")
	t.Setenv("DATABASE_URL", "postgres://user:pass@host/db")
	t.Setenv("BLOB_READ_WRITE_TOKEN", "vercel_blob_rw_test")
	cfg := LoadFromEnv()
	if cfg.Addr != ":4321" {
		t.Fatalf("expected :4321 from PORT, got %q", cfg.Addr)
	}
	if cfg.DatabaseURL == "" || cfg.BlobToken == "" || cfg.DocMaxBytes != 20<<20 {
		t.Fatalf("unexpected loaded config: %+v", cfg)
	}

	// Verify Vercel Neon POSTGRES_URL & Upstash KV_URL aliases work when DATABASE_URL/REDIS_URL are unset.
	t.Setenv("DATABASE_URL", "")
	t.Setenv("POSTGRES_URL", "postgresql://neon:pass@host/db")
	t.Setenv("REDIS_URL", "")
	t.Setenv("KV_URL", "rediss://default:pass@upstash:6379")
	cfgAlias := LoadFromEnv()
	if cfgAlias.DatabaseURL != "postgresql://neon:pass@host/db" || cfgAlias.RedisURL != "rediss://default:pass@upstash:6379" {
		t.Fatalf("expected POSTGRES_URL/KV_URL fallbacks, got db=%q redis=%q", cfgAlias.DatabaseURL, cfgAlias.RedisURL)
	}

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
