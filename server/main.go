package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kingsword09/server-bench/internal/buildinfo"
)

type service struct {
	db      *pgxpool.Pool
	started time.Time
}

type item struct {
	ID      int32  `json:"id"`
	Payload string `json:"payload,omitempty"`
	Version int64  `json:"version"`
}

func send(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (s service) databaseReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if s.db.Ping(ctx) != nil {
		send(w, http.StatusServiceUnavailable, map[string]string{"status": "database unavailable"})
		return
	}
	send(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s service) getItem(w http.ResponseWriter, r *http.Request) {
	s.serveItem(w, r, false)
}

func (s service) updateItem(w http.ResponseWriter, r *http.Request) {
	s.serveItem(w, r, true)
}

func (s service) serveItem(w http.ResponseWriter, r *http.Request, write bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 32)
	if err != nil || id < 1 {
		send(w, http.StatusBadRequest, map[string]string{"error": "invalid item id"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	result := item{ID: int32(id)}
	if write {
		err = s.db.QueryRow(ctx, "UPDATE bench_items SET version = version + 1 WHERE id = $1 RETURNING version", result.ID).Scan(&result.Version)
	} else {
		err = s.db.QueryRow(ctx, "SELECT payload, version FROM bench_items WHERE id = $1", result.ID).Scan(&result.Payload, &result.Version)
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		send(w, http.StatusNotFound, map[string]string{"error": "item not found"})
	case err != nil:
		send(w, http.StatusServiceUnavailable, map[string]string{"error": "database request failed"})
	default:
		send(w, http.StatusOK, result)
	}
}

func (s service) metrics(w http.ResponseWriter, _ *http.Request) {
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	stat := s.db.Stat()
	send(w, http.StatusOK, map[string]any{
		"started": s.started, "revision": buildinfo.Git(), "go_version": runtime.Version(),
		"os": runtime.GOOS, "arch": runtime.GOARCH, "cpus": runtime.NumCPU(),
		"cpu_seconds": processCPUSeconds(), "heap_bytes": memory.HeapAlloc,
		"goroutines": runtime.NumGoroutine(), "gc_cycles": memory.NumGC,
		"pool_max": stat.MaxConns(), "pool_in_use": stat.AcquiredConns(),
		"pool_wait_count": stat.EmptyAcquireCount(), "pool_wait_ms": stat.EmptyAcquireWaitTime().Milliseconds(),
	})
}

func main() {
	listen := flag.String("listen", ":8080", "HTTP listen address")
	maxConns := flag.Int("pool", 16, "maximum PostgreSQL connections")
	showVersion := flag.Bool("version", false, "print the server build version")
	flag.Parse()
	if *showVersion {
		log.Print(buildinfo.Git())
		return
	}
	if *maxConns < 1 || *maxConns > 1000 {
		log.Fatal("-pool must be between 1 and 1000")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := pgxpool.ParseConfig(os.Getenv("SERVER_BENCH_DATABASE_URL"))
	if err != nil {
		log.Fatal("invalid PostgreSQL connection settings")
	}
	cfg.MaxConns = int32(*maxConns)
	cfg.ConnConfig.ConnectTimeout = 3 * time.Second
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		log.Fatal("could not create PostgreSQL pool")
	}
	defer pool.Close()

	s := service{db: pool, started: time.Now().UTC()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		send(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /http", func(w http.ResponseWriter, _ *http.Request) {
		send(w, http.StatusOK, map[string]string{"message": "server-bench"})
	})
	mux.HandleFunc("GET /db/health", s.databaseReady)
	mux.HandleFunc("GET /items/{id}", s.getItem)
	mux.HandleFunc("POST /items/{id}", s.updateItem)
	mux.HandleFunc("GET /metrics", s.metrics)

	server := &http.Server{Addr: *listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	log.Printf("server-bench HTTP listening on %s", *listen)
	select {
	case err := <-done:
		log.Fatal(err)
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			log.Print(err)
		}
	}
}
