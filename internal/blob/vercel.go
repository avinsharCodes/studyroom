package blob

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const defaultBaseURL = "https://blob.vercel-storage.com"

// Client interacts with Vercel Blob storage via BLOB_READ_WRITE_TOKEN.
type Client struct {
	token   string
	baseURL string
	http    *http.Client
}

type ticketClaim struct {
	Path  string   `json:"p"`
	Max   int64    `json:"max"`
	Types []string `json:"types,omitempty"`
	Exp   int64    `json:"exp"`
}

// New constructs a Vercel Blob client; returns nil when token is empty (local disk mode).
func New(token string) *Client {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return nil
	}
	return &Client{
		token:   trimmed,
		baseURL: defaultBaseURL,
		http:    &http.Client{Timeout: 30 * time.Second},
	}
}

// SetBaseURL overrides the Vercel Blob API base URL (used in tests).
func (c *Client) SetBaseURL(raw string) {
	if c != nil && strings.TrimSpace(raw) != "" {
		c.baseURL = strings.TrimRight(strings.TrimSpace(raw), "/")
	}
}

// SignTicket creates a short-lived HMAC ticket validated by /api/blob-upload.js.
func (c *Client) SignTicket(path string, maxBytes int64, types []string, ttl time.Duration) (string, error) {
	if c == nil || c.token == "" {
		return "", errors.New("blob client not configured")
	}
	claim := ticketClaim{
		Path:  strings.TrimLeft(path, "/"),
		Max:   maxBytes,
		Types: types,
		Exp:   time.Now().UTC().Add(ttl).Unix(),
	}
	raw, err := json.Marshal(claim)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, []byte(c.token))
	_, _ = mac.Write([]byte(payload))
	sig := hex.EncodeToString(mac.Sum(nil))
	return payload + "." + sig, nil
}

// ValidURL verifies the target URL belongs to Vercel Blob storage (preventing SSRF).
func (c *Client) ValidURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "https" && (host == "blob.vercel-storage.com" || strings.HasSuffix(host, ".blob.vercel-storage.com")) {
		return true
	}
	if base, err := url.Parse(c.baseURL); err == nil && base.Host != "" {
		return u.Scheme == base.Scheme && strings.EqualFold(u.Host, base.Host)
	}
	return false
}

// FetchHead reads the first limit bytes from a Vercel Blob URL for server-side magic-byte inspection.
func (c *Client) FetchHead(ctx context.Context, blobURL string, limit int) ([]byte, error) {
	if c == nil || !c.ValidURL(blobURL) {
		return nil, errors.New("invalid blob url")
	}
	if limit <= 0 {
		limit = 512
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, blobURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", limit-1))
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return nil, fmt.Errorf("blob fetch status %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, int64(limit)))
}

// Put uploads raw file bytes directly to Vercel Blob using BLOB_READ_WRITE_TOKEN.
func (c *Client) Put(ctx context.Context, path, contentType string, data []byte) (string, error) {
	if c == nil || c.token == "" {
		return "", errors.New("blob client not configured")
	}
	parts := strings.Split(strings.TrimLeft(path, "/"), "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	target := c.baseURL + "/" + strings.Join(parts, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("x-api-version", "7")
	req.Header.Set("x-add-random-suffix", "0")
	if strings.TrimSpace(contentType) != "" {
		req.Header.Set("x-content-type", strings.TrimSpace(contentType))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("blob put status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &out); err != nil || strings.TrimSpace(out.URL) == "" {
		return "", fmt.Errorf("blob put missing url: %s", strings.TrimSpace(string(body)))
	}
	return out.URL, nil
}

// DeleteURLs removes one or more uploaded blob URLs from Vercel Blob storage.
func (c *Client) DeleteURLs(ctx context.Context, urls []string) error {
	if c == nil || len(urls) == 0 {
		return nil
	}
	var valid []string
	for _, u := range urls {
		if c.ValidURL(u) {
			valid = append(valid, u)
		}
	}
	if len(valid) == 0 {
		return nil
	}
	body, err := json.Marshal(map[string]any{"urls": valid})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/delete", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("x-api-version", "7")
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("blob delete status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}
