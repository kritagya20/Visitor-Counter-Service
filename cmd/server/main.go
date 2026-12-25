// Command server runs the visitor counter API.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/api"
	"github.com/kritagya20/Visitor-Counter-Service/internal/config"
	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
)

// shutdownTimeout is how long open requests get to finish on shutdown.
const shutdownTimeout = 10 * time.Second

// main sets up JSON logging and runs the server.
func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

// run starts the server and blocks until it fails or is told to stop.
func run(logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	// ctx is cancelled on Ctrl+C or the host's stop signal (SIGTERM).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer db.Close()

	srv := newServer(cfg, db, logger)

	// Serve in a goroutine, so this one can wait for the stop signal.
	serveErr := make(chan error, 1)
	go func() {
		logger.Info("server starting", "port", cfg.Port, "paused", cfg.ServicePaused)
		serveErr <- srv.ListenAndServe()
	}()

	select {
	case err := <-serveErr:
		return fmt.Errorf("listen: %w", err)
	case <-ctx.Done():
		logger.Info("shutting down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}

// newServer sets the port, the time limits and the log of the HTTP server.
func newServer(cfg config.Config, db api.Database, logger *slog.Logger) *http.Server {
	handler := api.New(db, cfg.VisitorHashKey, logger)
	if cfg.ServicePaused {
		handler = api.Paused(logger)
	}
	return &http.Server{
		Addr:     fmt.Sprintf(":%d", cfg.Port),
		Handler:  handler,
		ErrorLog: api.ServerLog(logger),
		// Every wait has a limit, so slow clients cannot hold the server.
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}
