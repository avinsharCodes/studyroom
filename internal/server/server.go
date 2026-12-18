package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"studyroom/internal/blob"
	"studyroom/internal/config"
	"studyroom/internal/realtime"
	"studyroom/internal/store"
	"studyroom/web"
)

type Server struct {
	cfg        config.Config
	tests      *store.TestStore
	rooms      *store.RoomStore
	hub        *realtime.Hub
	blob       *blob.Client
	pinLimiter *PINRateLimiter
	mux        *http.ServeMux
	pages      map[string]*template.Template
	partials   *template.Template
	iceJSON    string
}

func New(cfg config.Config, tests *store.TestStore, rooms *store.RoomStore, hub *realtime.Hub) (*Server, error) {
	if cfg.UploadDir != "" {
		if err := os.MkdirAll(cfg.UploadDir, 0o755); err != nil {
			return nil, fmt.Errorf("create upload dir: %w", err)
		}
	}

	iceServers := buildICEServers(cfg)
	iceBytes, err := json.Marshal(iceServers)
	if err != nil {
		return nil, err
	}

	s := &Server{
		cfg:        cfg,
		tests:      tests,
		rooms:      rooms,
		hub:        hub,
		blob:       blob.New(cfg.BlobToken),
		pinLimiter: NewPINRateLimiter(10, 5*time.Minute),
		mux:        http.NewServeMux(),
		pages:      make(map[string]*template.Template),
		iceJSON:    string(iceBytes),
	}

	if err := s.loadTemplates(); err != nil {
		return nil, err
	}
	s.registerBaseRoutes()
	s.registerTestRoutes()
	s.registerPageAndRoomRoutes()
	s.mux.HandleFunc("GET /api/cron/clean", s.handleCronClean)
	return s, nil
}

// SetBlobBaseURL overrides the Vercel Blob API base URL for testing.
func (s *Server) SetBlobBaseURL(raw string) {
	if s.blob != nil {
		s.blob.SetBaseURL(raw)
	}
}

func (s *Server) Handler() http.Handler {
	return securityHeaders(s.mux)
}

func (s *Server) loadTemplates() error {
	funcMap := template.FuncMap{
		"add1": func(i int) int { return i + 1 },
		"sub1": func(i int) int { return i - 1 },
		"jsonPretty": func(v any) string {
			b, err := json.MarshalIndent(v, "", "  ")
			if err != nil {
				return ""
			}
			return string(b)
		},
		"join": strings.Join,
		"upper": strings.ToUpper,
		"formatDur": func(sec int) string {
			if sec <= 0 {
				return "Untimed"
			}
			m := sec / 60
			rem := sec % 60
			if rem == 0 {
				return fmt.Sprintf("%dm", m)
			}
			return fmt.Sprintf("%dm %ds", m, rem)
		},
		"derefBool": func(b *bool) bool {
			return b != nil && *b
		},
		"isNilBool": func(b *bool) bool {
			return b == nil
		},
		"seqInt": func(n int) []int {
			out := make([]int, n)
			for i := 0; i < n; i++ {
				out[i] = i
			}
			return out
		},
	}

	partialPaths, err := fs.Glob(web.FS, "templates/partials/*.html")
	if err != nil {
		return err
	}
	if len(partialPaths) > 0 {
		pt, err := template.New("partials").Funcs(funcMap).ParseFS(web.FS, partialPaths...)
		if err != nil {
			return fmt.Errorf("parse partials: %w", err)
		}
		s.partials = pt
	}

	pagePaths, err := fs.Glob(web.FS, "templates/*.html")
	if err != nil {
		return err
	}
	for _, p := range pagePaths {
		name := filepath.Base(p)
		if name == "layout.html" {
			continue
		}
		files := append([]string{"templates/layout.html", p}, partialPaths...)
		tmpl, err := template.New("layout.html").Funcs(funcMap).ParseFS(web.FS, files...)
		if err != nil {
			return fmt.Errorf("parse page %s: %w", name, err)
		}
		s.pages[name] = tmpl
	}
	return nil
}

func (s *Server) renderPage(w http.ResponseWriter, status int, pageName string, data any) {
	tmpl, ok := s.pages[pageName]
	if !ok {
		http.Error(w, "template not found: "+pageName, http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "layout.html", data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func (s *Server) renderPartial(w http.ResponseWriter, status int, partialName string, data any) {
	if s.partials == nil {
		http.Error(w, "partials not loaded", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := s.partials.ExecuteTemplate(&buf, partialName, data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) registerBaseRoutes() {
	staticSub, err := fs.Sub(web.FS, "static")
	if err == nil {
		s.mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticSub))))
	}
	if s.cfg.UploadDir != "" {
		s.mux.HandleFunc("GET /uploads/{file}", s.handleServeUpload)
	}
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		dbKind := "sqlite"
		if s.cfg.DatabaseURL != "" {
			dbKind = "postgres"
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "ok db=%s redis=%v blob=%v", dbKind, s.cfg.RedisURL != "", s.cfg.BlobToken != "")
	})
}

func (s *Server) handleServeUpload(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(r.PathValue("file"))
	if name == "." || name == "/" || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".mp3", ".wav", ".m4a", ".ogg":
	default:
		http.NotFound(w, r)
		return
	}
	full := filepath.Join(s.cfg.UploadDir, name)
	http.ServeFile(w, r, full)
}

type iceServerConfig struct {
	URLs       any    `json:"urls"`
	Username   string `json:"username,omitempty"`
	Credential string `json:"credential,omitempty"`
}

func buildICEServers(cfg config.Config) []iceServerConfig {
	var out []iceServerConfig
	if len(cfg.STUNServers) > 0 {
		out = append(out, iceServerConfig{URLs: cfg.STUNServers})
	}
	if cfg.TURNURL != "" {
		out = append(out, iceServerConfig{
			URLs:       cfg.TURNURL,
			Username:   cfg.TURNUser,
			Credential: cfg.TURNPass,
		})
	}
	return out
}
