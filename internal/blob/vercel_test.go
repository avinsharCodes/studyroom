package blob

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestSignFetchDelete verifies HMAC ticket signing, SSRF URL filtering, header reads, and batch delete.
func TestSignFetchDelete(t *testing.T) {
	var deleted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/file.pdf" {
			_, _ = w.Write([]byte("%PDF-1.4\ntest-body"))
			return
		}
		if r.URL.Path == "/delete" && r.Method == http.MethodPost {
			if r.Header.Get("Authorization") != "Bearer rw_secret" || r.Header.Get("x-api-version") != "7" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			var body struct {
				URLs []string `json:"urls"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			deleted = append(deleted, body.URLs...)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := New("rw_secret")
	c.SetBaseURL(srv.URL)

	ticket, err := c.SignTicket("room_docs/ABCD/test.pdf", 20<<20, []string{"application/pdf"}, 5*time.Minute)
	if err != nil {
		t.Fatalf("SignTicket: %v", err)
	}
	parts := strings.Split(ticket, ".")
	if len(parts) != 2 {
		t.Fatalf("expected payload.sig, got %q", ticket)
	}
	mac := hmac.New(sha256.New, []byte("rw_secret"))
	_, _ = mac.Write([]byte(parts[0]))
	if hex.EncodeToString(mac.Sum(nil)) != parts[1] {
		t.Fatal("HMAC mismatch on ticket")
	}

	if c.ValidURL("https://evil.example.com/a.pdf") {
		t.Fatal("expected non-Vercel URL rejected")
	}
	if !c.ValidURL("https://abc123.public.blob.vercel-storage.com/doc.pdf") {
		t.Fatal("expected Vercel Blob URL accepted")
	}

	head, err := c.FetchHead(context.Background(), srv.URL+"/file.pdf", 8)
	if err != nil || string(head) != "%PDF-1.4" {
		t.Fatalf("FetchHead got %q err=%v", string(head), err)
	}

	if err := c.DeleteURLs(context.Background(), []string{srv.URL + "/file.pdf", "https://evil.example.com/skip"}); err != nil {
		t.Fatalf("DeleteURLs: %v", err)
	}
	if len(deleted) != 1 || deleted[0] != srv.URL+"/file.pdf" {
		t.Fatalf("expected 1 deleted URL, got %#v", deleted)
	}
}
