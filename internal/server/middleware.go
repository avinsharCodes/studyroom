package server

import (
	"crypto/subtle"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"studyroom/internal/models"
)

// PINRateLimiter tracks failed PIN attempts per (clientIP, roomCode).
type PINRateLimiter struct {
	maxFailures int
	window      time.Duration
	now         func() time.Time
	mu          sync.Mutex
	buckets     map[string][]time.Time
}

func NewPINRateLimiter(maxFailures int, window time.Duration) *PINRateLimiter {
	return &PINRateLimiter{
		maxFailures: maxFailures,
		window:      window,
		now:         time.Now,
		buckets:     make(map[string][]time.Time),
	}
}

func (l *PINRateLimiter) SetClock(fn func() time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.now = fn
}

func (l *PINRateLimiter) key(ip, roomCode string) string {
	return strings.TrimSpace(ip) + "|" + strings.ToUpper(strings.TrimSpace(roomCode))
}

func (l *PINRateLimiter) pruneLocked(k string, cutoff time.Time) []time.Time {
	times := l.buckets[k]
	kept := times[:0]
	for _, ts := range times {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) == 0 {
		delete(l.buckets, k)
		return nil
	}
	l.buckets[k] = kept
	return kept
}

func (l *PINRateLimiter) Allow(ip, roomCode string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	k := l.key(ip, roomCode)
	kept := l.pruneLocked(k, l.now().Add(-l.window))
	return len(kept) < l.maxFailures
}

func (l *PINRateLimiter) RecordFailure(ip, roomCode string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	k := l.key(ip, roomCode)
	now := l.now()
	l.pruneLocked(k, now.Add(-l.window))
	l.buckets[k] = append(l.buckets[k], now)
}

func (l *PINRateLimiter) Reset(ip, roomCode string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.buckets, l.key(ip, roomCode))
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.URL.Path) > 1 && strings.HasSuffix(r.URL.Path, "/") && !strings.HasPrefix(r.URL.Path, "/static/") {
			r.URL.Path = strings.TrimRight(r.URL.Path, "/")
			if r.URL.Path == "" {
				r.URL.Path = "/"
			}
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https://*.blob.vercel-storage.com; font-src 'self' data: blob:; worker-src 'self' blob:; media-src 'self' https: http:; connect-src 'self' ws: wss: https://blob.vercel-storage.com https://*.blob.vercel-storage.com; object-src 'none'; base-uri 'self'; frame-ancestors 'none';")
		next.ServeHTTP(w, r)
	})
}

func ClientIP(r *http.Request) string {
	return clientIP(r, false)
}

func clientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			if p := strings.TrimSpace(parts[0]); p != "" {
				return p
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func roomSessionCookieName(roomCode string) string {
	return "sr_room_" + strings.ToUpper(strings.TrimSpace(roomCode))
}

func roomHostCookieName(roomCode string) string {
	return "sr_host_" + strings.ToUpper(strings.TrimSpace(roomCode))
}

func SetRoomSessionCookie(w http.ResponseWriter, r *http.Request, roomCode, rawToken string) {
	http.SetCookie(w, &http.Cookie{
		Name:     roomSessionCookieName(roomCode),
		Value:    rawToken,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil,
		MaxAge:   7 * 24 * 3600,
	})
}

func ReadRoomSessionCookie(r *http.Request, roomCode string) string {
	c, err := r.Cookie(roomSessionCookieName(roomCode))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(c.Value)
}

func SetRoomHostCookie(w http.ResponseWriter, r *http.Request, roomCode, rawHostToken string) {
	http.SetCookie(w, &http.Cookie{
		Name:     roomHostCookieName(roomCode),
		Value:    rawHostToken,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil,
		MaxAge:   7 * 24 * 3600,
	})
}

func ReadRoomHostCookie(r *http.Request, roomCode string) string {
	c, err := r.Cookie(roomHostCookieName(roomCode))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(c.Value)
}

// ClearRoomCookies expires member and host session cookies for a closed room.
func ClearRoomCookies(w http.ResponseWriter, r *http.Request, roomCode string) {
	for _, name := range []string{roomSessionCookieName(roomCode), roomHostCookieName(roomCode)} {
		http.SetCookie(w, &http.Cookie{
			Name:     name,
			Value:    "",
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   r.TLS != nil,
			MaxAge:   -1,
		})
	}
}

func HasHostSecret(rawToken, expectedHash string) bool {
	if strings.TrimSpace(rawToken) == "" || expectedHash == "" {
		return false
	}
	got := models.HashSecret(rawToken)
	return subtle.ConstantTimeCompare([]byte(got), []byte(expectedHash)) == 1
}

// Test edit cookies + "My Tests" browser list (Phase 1 creator continuity without accounts).
func testEditCookieName(testID string) string {
	return "sr_edit_" + strings.TrimSpace(testID)
}

func SetTestEditCookie(w http.ResponseWriter, r *http.Request, testID, rawEditToken string) {
	http.SetCookie(w, &http.Cookie{
		Name:     testEditCookieName(testID),
		Value:    rawEditToken,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil,
		MaxAge:   30 * 24 * 3600,
	})
	AddMyTestCookie(w, r, testID)
}

func HasTestEditAccess(r *http.Request, testID, expectedEditHash string) bool {
	tok := strings.TrimSpace(r.URL.Query().Get("edit_token"))
	if tok == "" {
		if c, err := r.Cookie(testEditCookieName(testID)); err == nil {
			tok = strings.TrimSpace(c.Value)
		}
	}
	if tok == "" || expectedEditHash == "" {
		return false
	}
	got := models.HashSecret(tok)
	return subtle.ConstantTimeCompare([]byte(got), []byte(expectedEditHash)) == 1
}

func AddMyTestCookie(w http.ResponseWriter, r *http.Request, testID string) {
	existing := GetMyTestIDs(r)
	for _, id := range existing {
		if id == testID {
			return
		}
	}
	updated := append([]string{testID}, existing...)
	if len(updated) > 25 {
		updated = updated[:25]
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "sr_my_tests",
		Value:    strings.Join(updated, ","),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil,
		MaxAge:   90 * 24 * 3600,
	})
}

func GetMyTestIDs(r *http.Request) []string {
	c, err := r.Cookie("sr_my_tests")
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(c.Value, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
