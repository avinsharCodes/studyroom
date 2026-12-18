package app

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"studyroom/internal/config"
	"studyroom/internal/db"
	"studyroom/internal/presets"
	"studyroom/internal/realtime"
	"studyroom/internal/server"
	"studyroom/internal/store"
)

// Run bootstraps configuration, database, Redis hub, HTTP routes, and lifecycle schedulers.
func Run() {
	cfg := config.LoadFromEnv()
	if cfg.BlobToken == "" && cfg.UploadDir != "" {
		if err := os.MkdirAll(cfg.UploadDir, 0o755); err != nil {
			log.Fatalf("create upload dir: %v", err)
		}
	}

	conn, isPG, err := db.OpenDSN(cfg.DatabaseURL, cfg.DBPath)
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	defer func() { _ = conn.Close() }()

	testStore := store.NewTestStore(conn)
	if err := presets.SeedDefaults(context.Background(), testStore); err != nil {
		log.Fatalf("seed sample presets: %v", err)
	}

	roomStore := store.NewRoomStore(conn)
	hub := realtime.NewHub(roomStore, testStore)
	if cfg.RedisURL != "" {
		if err := hub.EnableRedis(cfg.RedisURL); err != nil {
			log.Fatalf("connect redis: %v", err)
		}
		defer hub.Close()
	}

	srv, err := server.New(cfg, testStore, roomStore, hub)
	if err != nil {
		log.Fatalf("init server: %v", err)
	}

	cleanCtx, stopClean := context.WithCancel(context.Background())
	defer stopClean()
	srv.CleanDocs(cleanCtx)
	srv.CleanEmptyRooms(cleanCtx)
	if os.Getenv("VERCEL") != "1" {
		go runCleaner(cleanCtx, srv)
	}

	httpServer := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		modeLabel := "sqlite"
		if isPG {
			modeLabel = "postgres"
		}
		log.Printf("StudyRoom listening on %s (db=%s redis=%v blob=%v)", cfg.Addr, modeLabel, cfg.RedisURL != "", cfg.BlobToken != "")
		errCh <- httpServer.ListenAndServe()
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	case sig := <-sigCh:
		log.Printf("received %s, shutting down...", sig)
		stopClean()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(ctx)
	}
}

// runCleaner sweeps expired temporary uploads and idle empty rooms every minute locally.
func runCleaner(ctx context.Context, srv *server.Server) {
	tk := time.NewTicker(1 * time.Minute)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			if n := srv.CleanDocs(ctx); n > 0 {
				log.Printf("cleaned temporary docs for %d room(s)", n)
			}
			if n := srv.CleanEmptyRooms(ctx); n > 0 {
				log.Printf("auto-closed %d empty room(s)", n)
			}
		}
	}
}
