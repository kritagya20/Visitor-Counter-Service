package api

import (
	"log/slog"
	"net/http"
)

// Paused answers every request with 503 while the operator has paused the whole service. It has no database.
func Paused(logger *slog.Logger) http.Handler {
	return withLogging(logger, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Without this, a page could not tell a pause from a network fault.
		w.Header().Set("Access-Control-Allow-Origin", "*")
		writeError(w, http.StatusServiceUnavailable, "paused")
	}))
}
