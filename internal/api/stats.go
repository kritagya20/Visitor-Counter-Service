package api

import (
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/kritagya20/Visitor-Counter-Service/internal/access"
	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// maxRange is the longest range of days, both ends included.
const maxRange = 365

// rangePattern allows only one way to write the same dates, apart from their order. Encoded letters or empty
// parts would skip the edge cache.
var rangePattern = regexp.MustCompile(`^(from|to)=(\d{4}-\d{2}-\d{2})&(from|to)=(\d{4}-\d{2}-\d{2})$`)

var errBadRange = errors.New("bad range of dates")

type dayResponse struct {
	Date           string `json:"date"`
	TotalViews     int64  `json:"totalViews"`
	UniqueVisitors int64  `json:"uniqueVisitors"`
}

type namedResponse struct {
	Name       string `json:"name"`
	TotalViews int64  `json:"totalViews"`
}

// statsResponse is the body sent with a site's analytics.
type statsResponse struct {
	SiteID    string          `json:"siteId"`
	From      string          `json:"from"`
	To        string          `json:"to"`
	Daily     []dayResponse   `json:"daily"`
	Countries []namedResponse `json:"countries"`
	Devices   []namedResponse `json:"devices"`
	Referrers []namedResponse `json:"referrers"`
}

func newStatsResponse(siteID string, stats store.Stats) statsResponse {
	list := func(items []store.NamedViews) []namedResponse {
		named := make([]namedResponse, len(items)) // never nil, which would become null
		for i, item := range items {
			named[i] = namedResponse(item)
		}
		return named
	}
	daily := make([]dayResponse, len(stats.Days))
	for i, day := range stats.Days {
		daily[i] = dayResponse{day.Day.Format(time.DateOnly), day.TotalViews, day.UniqueVisitors}
	}
	return statsResponse{
		SiteID:    siteID,
		From:      daily[0].Date,
		To:        daily[len(daily)-1].Date,
		Daily:     daily,
		Countries: list(stats.Countries),
		Devices:   list(stats.Devices),
		Referrers: list(stats.Referrers),
	}
}

// stats returns a site's analytics to whoever has its key, or to anyone if the owner made them public.
func (h *handler) stats(w http.ResponseWriter, r *http.Request) {
	from, to, err := parseRange(r.URL.RawQuery)
	if err != nil || !isPlainPath(r) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	siteID := r.PathValue("siteId")
	if !visits.ValidSiteID(siteID) {
		writeError(w, http.StatusNotFound, "unknown_site")
		return
	}
	if _, err := h.sites.Find(r.Context(), siteID); err != nil {
		fail(w, r, err)
		return
	}
	ip, err := clientIP(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	// Before the key is checked, so that nobody can try many keys.
	if !h.withinLimit(w, r, visits.StatsPerMinute, ip) {
		return
	}
	public, allowed, err := h.db.ReadAccess(r.Context(), siteID, access.KeyHash(r.Header.Values("Authorization")))
	if err != nil {
		fail(w, r, err)
		return
	}
	if !allowed {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeJSON(w, http.StatusUnauthorized, "private, no-store", map[string]string{"error": "unauthorized"})
		return
	}
	stats, err := h.db.Stats(r.Context(), siteID, from, to)
	if err != nil {
		fail(w, r, err)
		return
	}
	cacheControl := "private, no-store"
	if public {
		cacheControl = "public, max-age=0, s-maxage=15"
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
	writeJSON(w, http.StatusOK, cacheControl, newStatsResponse(siteID, stats))
}

// parseRange reads the dates. Without any, both are nil, and the database chooses them by its own clock.
func parseRange(query string) (from, to *time.Time, err error) {
	if query == "" {
		return nil, nil, nil
	}
	parts := rangePattern.FindStringSubmatch(query)
	if parts == nil || parts[1] == parts[3] {
		return nil, nil, errBadRange
	}
	first, err1 := time.Parse(time.DateOnly, parts[2])
	last, err2 := time.Parse(time.DateOnly, parts[4])
	if err1 != nil || err2 != nil {
		return nil, nil, errBadRange
	}
	if parts[1] == "to" {
		first, last = last, first
	}
	// PostgreSQL knows no year 0.
	if first.Year() == 0 || last.Before(first) || last.Sub(first) >= maxRange*24*time.Hour {
		return nil, nil, errBadRange
	}
	return &first, &last, nil
}
