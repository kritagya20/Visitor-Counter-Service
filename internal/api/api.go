// Package api holds the HTTP routes, input checks and responses.
package api

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// dbTimeout leaves time for a sleeping database to wake.
const dbTimeout = 5 * time.Second

// Database is what the API needs from the store.
type Database interface {
	Ping(ctx context.Context) error
	VerifiedSites(ctx context.Context) ([]visits.Site, error)
	SiteTotals(ctx context.Context, siteID string) (store.Totals, error)
	UseUnit(ctx context.Context, limit visits.Limit, addressHash []byte) (allowed bool, err error)
	ReadAccess(ctx context.Context, siteID string, keyHash []byte) (public, allowed bool, err error)
	Stats(ctx context.Context, siteID string, from, to *time.Time) (store.Stats, error)
	RecordVisit(ctx context.Context, site visits.Site, visitor visits.Visitor) (store.Totals, error)
}

// handler carries what the routes share.
type handler struct {
	db      Database
	sites   *visits.SiteCache
	hashKey []byte
}

// New connects each path to its handler.
func New(db Database, hashKey []byte, logger *slog.Logger) http.Handler {
	h := &handler{db: db, sites: visits.NewSiteCache(db.VerifiedSites), hashKey: hashKey}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", h.health)
	mux.HandleFunc("GET /v1/sites/{siteId}/summary", h.summary)
	mux.HandleFunc("GET /v1/sites/{siteId}/stats", h.stats)
	mux.HandleFunc("POST /v1/sites/{siteId}/visits", h.recordVisit)
	return withTimeout(withoutCaching(withoutRedirects(withLogging(logger, mux))))
}

// withTimeout gives every request a time limit, so none waits on the database for long. The limit replaces
// the client's own cancelling, because a page load counts even if the visitor leaves before the answer.
func withTimeout(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), dbTimeout)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// withoutCaching covers the answers that the router writes itself, such as 404. Handlers set their own value.
func withoutCaching(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// withoutRedirects stops the router from tidying paths such as /v1/sites/../visits, which it does with a
// redirect. An empty part, "." or ".." becomes "_", which is never a valid name, so the usual 404 follows.
func withoutRedirects(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The decoded path, because the router also treats /%761/ as /v1/.
		if !strings.HasPrefix(r.URL.Path, "/v1/") {
			next.ServeHTTP(w, r)
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
		for i, part := range parts {
			if part == "" || part == "." || part == ".." {
				parts[i] = "_"
			}
		}
		// The router compares the encoded form, so both forms must change. The caller's request stays as it is.
		changed := *r
		changed.URL = new(*r.URL)
		changed.URL.RawPath = "/" + strings.Join(parts, "/")
		changed.URL.Path, _ = url.PathUnescape(changed.URL.RawPath) // cannot fail: EscapedPath is always valid
		next.ServeHTTP(w, &changed)
	})
}

// health reports whether the service can reach its database.
func (h *handler) health(w http.ResponseWriter, r *http.Request) {
	// Random parameters and encoded letters would skip the edge cache and keep the free database awake.
	if !isPlainURL(r) {
		writeText(w, http.StatusBadRequest, "no-store", "bad request")
		return
	}

	if err := h.db.Ping(r.Context()); err != nil {
		requestLogger(r).Error("health check failed", "err", err)
		writeText(w, http.StatusServiceUnavailable, "no-store", "unavailable")
		return
	}
	writeText(w, http.StatusOK, "public, max-age=0, s-maxage=15", "ok")
}

// isPlainURL reports whether a URL has no parameters and no encoded characters. Only the analytics take
// parameters.
func isPlainURL(r *http.Request) bool {
	return r.URL.RawQuery == "" && isPlainPath(r)
}

// isPlainPath reports whether a path has no encoded characters, which no endpoint needs.
func isPlainPath(r *http.Request) bool {
	return !strings.Contains(r.URL.EscapedPath(), "%")
}

// writeText sends a short plain-text response.
func writeText(w http.ResponseWriter, status int, cacheControl, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", cacheControl)
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body)) // nothing useful to do if the client hung up
}
