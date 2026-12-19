package server_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"studyroom/internal/config"
	"studyroom/internal/db"
	"studyroom/internal/realtime"
	"studyroom/internal/server"
	"studyroom/internal/store"
)

func TestPINRateLimiter_BlocksAfterTenFailuresInFiveMinutes(t *testing.T) {
	now := time.Now()
	lim := server.NewPINRateLimiter(10, 5*time.Minute)
	lim.SetClock(func() time.Time { return now })

	for i := 0; i < 10; i++ {
		if !lim.Allow("10.0.0.1", "ABC123") {
			t.Fatalf("attempt %d should still be allowed", i+1)
		}
		lim.RecordFailure("10.0.0.1", "ABC123")
	}

	if lim.Allow("10.0.0.1", "ABC123") {
		t.Fatal("11th attempt after 10 failures should be blocked")
	}
	// Different room should remain allowed.
	if !lim.Allow("10.0.0.1", "XYZ999") {
		t.Fatal("different room code should not share rate limit bucket")
	}
	// Advance clock past window -> allowed again.
	now = now.Add(6 * time.Minute)
	if !lim.Allow("10.0.0.1", "ABC123") {
		t.Fatal("expected rate limit to reset after 5 minute window")
	}
}

func TestClientIP_IgnoresSpoofedXForwardedForByDefault(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/r/ABC123/join", nil)
	req.RemoteAddr = "198.51.100.2:4444"
	req.Header.Set("X-Forwarded-For", "203.0.113.99")
	if got := server.ClientIP(req); got != "198.51.100.2" {
		t.Fatalf("expected RemoteAddr IP 198.51.100.2 when TrustProxy=false, got %q", got)
	}
}

func TestServer_ServesEmbeddedStaticAndSecurityHeaders(t *testing.T) {
	tmp := t.TempDir()
	conn, err := db.Open(filepath.Join(tmp, "srv.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer conn.Close()

	cfg := config.Config{
		Addr:      ":0",
		DBPath:    filepath.Join(tmp, "srv.db"),
		UploadDir: filepath.Join(tmp, "uploads"),
	}
	ts := store.NewTestStore(conn)
	rs := store.NewRoomStore(conn)
	hub := realtime.NewHub(rs, ts)

	srv, err := server.New(cfg, ts, rs, hub)
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/static/css/app.css", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for embedded css, got %d", rec.Code)
	}
	hReq := httptest.NewRequest(http.MethodGet, "/healthz/", nil)
	hRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(hRec, hReq)
	if hRec.Code != http.StatusOK || !strings.Contains(hRec.Body.String(), "db=sqlite") {
		t.Fatalf("expected trailing-slash /healthz/ to return 200 db=sqlite, got %d (%q)", hRec.Code, hRec.Body.String())
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options=nosniff, got %q", rec.Header().Get("X-Content-Type-Options"))
	}
	if !strings.Contains(rec.Body.String(), `[data-theme="dark"]`) {
		t.Fatal("expected app.css to include dark theme tokens")
	}
	if !strings.Contains(rec.Body.String(), "max-width: none") || !strings.Contains(rec.Body.String(), "overflow-y: auto") {
		t.Fatal("expected app.css to use full width and scrollable answer sheet")
	}
	if !strings.Contains(rec.Body.String(), "--space-6") {
		t.Fatal("expected app.css to define design spacing tokens")
	}
	if !strings.Contains(rec.Body.String(), "minmax(0, 1fr) auto") || !strings.Contains(rec.Body.String(), "--opt-cols") {
		t.Fatal("expected app.css to size stage full remaining width and answer sheet dynamically via --opt-cols")
	}
	if rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("expected Content-Security-Policy header on responses")
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "worker-src") {
		t.Fatal("expected Content-Security-Policy to include worker-src for PDF.js worker")
	}
	if !strings.Contains(csp, "font-src 'self' data: blob:") {
		t.Fatalf("expected Content-Security-Policy to include font-src 'self' data: blob:, got %q", csp)
	}

	for _, asset := range []string{
		"/static/js/hardening.js",
		"/static/js/pdf.min.js",
		"/static/js/pdf.worker.min.js",
		"/static/js/doc_viewer.js",
		"/static/pdfjs/cmaps/UniJIS-UTF16-H.bcmap",
		"/static/pdfjs/standard_fonts/FoxitSerif.pfb",
	} {
		aReq := httptest.NewRequest(http.MethodGet, asset, nil)
		aRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(aRec, aReq)
		if aRec.Code != http.StatusOK || aRec.Body.Len() < 200 {
			t.Fatalf("expected %s to serve 200, got code=%d len=%d", asset, aRec.Code, aRec.Body.Len())
		}
	}

	htmxReq := httptest.NewRequest(http.MethodGet, "/static/js/htmx.min.js", nil)
	htmxRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(htmxRec, htmxReq)
	if htmxRec.Code != http.StatusOK || htmxRec.Body.Len() < 1000 {
		t.Fatalf("expected vendored htmx.min.js to serve cleanly, got code=%d len=%d", htmxRec.Code, htmxRec.Body.Len())
	}
}
