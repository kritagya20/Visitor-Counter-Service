// Package api holds the HTTP routes, input checks and responses.
package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// pingTimeout leaves time for a sleeping database to wake.
const pingTimeout = 5 * time.Second

// Database is what the API needs from the store.
type Database interface {
	Ping(ctx context.Context) error
}

// handler carries what the routes share.
type handler struct {
	db     Database
	logger *slog.Logger
}

// New connects each path to its handler.
func New(db Database, logger *slog.Logger) http.Handler {
	h := &handler{db: db, logger: logger}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", h.health)
	return mux
}

// health reports whether the service can reach its database.
func (h *handler) health(w http.ResponseWriter, r *http.Request) {
	// Random parameters would skip the edge cache and keep the free database awake.
	if r.URL.RawQuery != "" {
		writeText(w, http.StatusBadRequest, "no-store", "bad request")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), pingTimeout)
	defer cancel()
	if err := h.db.Ping(ctx); err != nil {
		h.logger.Error("health check failed", "err", err)
		writeText(w, http.StatusServiceUnavailable, "no-store", "unavailable")
		return
	}
	writeText(w, http.StatusOK, "public, max-age=0, s-maxage=15", "ok")
}

// writeText sends a short plain-text response.
func writeText(w http.ResponseWriter, status int, cacheControl, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", cacheControl)
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body)) // nothing useful to do if the client hung up
}
