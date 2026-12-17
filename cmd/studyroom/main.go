package main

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

func main() {
	cfg := config.LoadFromEnv()
	if err := os.MkdirAll(cfg.UploadDir, 0o755); err != nil {
		log.Fatalf("create upload dir: %v", err)
	}

	conn, err := db.Open(cfg.DBPath)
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

	srv, err := server.New(cfg, testStore, roomStore, hub)
	if err != nil {
		log.Fatalf("init server: %v", err)
	}

	httpServer := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("StudyRoom listening on http://localhost%s (db=%s)", cfg.Addr, cfg.DBPath)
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
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(ctx)
	}
}
