package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"regexp"

	"github.com/kritagya20/Visitor-Counter-Service/internal/store"
	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// maxBody is the largest request body, in bytes.
const maxBody = 2 << 10

// ipHeader is set by Vercel, which overwrites any value the client sends.
const ipHeader = "X-Vercel-Forwarded-For"

// countryHeader is also set by Vercel, from the visitor's address.
const countryHeader = "X-Vercel-IP-Country"

// noCountry is the code that address databases use when they know no country.
const noCountry = "XX"

var countryPattern = regexp.MustCompile(`^[A-Z]{2}$`)

// totalsResponse is the body sent with a site's totals.
type totalsResponse struct {
	SiteID         string `json:"siteId"`
	TotalViews     int64  `json:"totalViews"`
	UniqueVisitors int64  `json:"uniqueVisitors"`
	RefreshSeconds int    `json:"refreshSeconds"`
	WindowMinutes  int    `json:"windowMinutes"`
}

// newTotalsResponse joins a site's ID and its totals.
func newTotalsResponse(siteID string, totals store.Totals) totalsResponse {
	return totalsResponse{
		SiteID:         siteID,
		TotalViews:     totals.TotalViews,
		UniqueVisitors: totals.UniqueVisitors,
		RefreshSeconds: totals.RefreshSeconds,
		WindowMinutes:  totals.WindowMinutes,
	}
}

// recordVisit counts one page load. The checks that need no database come first.
func (h *handler) recordVisit(w http.ResponseWriter, r *http.Request) {
	// The allowed origin differs per site, so caches must keep the answers apart.
	w.Header().Set("Vary", "Origin")
	if !isPlainURL(r) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	siteID := r.PathValue("siteId")
	if !visits.ValidSiteID(siteID) {
		writeError(w, http.StatusNotFound, "unknown_site")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			w.Header().Set("Connection", "close") // otherwise the server reads the rest of the body
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	referrer, err := parseVisit(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}

	site, err := h.sites.Find(r.Context(), siteID)
	if err != nil {
		fail(w, r, err)
		return
	}
	if !fromSite(w, r, site) {
		return
	}

	ip, err := clientIP(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if !h.withinLimit(w, r, visits.VisitsPerMinute, ip) {
		return
	}
	var totals store.Totals
	if site.Paused || visits.IsBot(r.UserAgent()) {
		// The answer looks like any other, so a bot does not learn that it was not counted.
		totals, err = h.db.SiteTotals(r.Context(), site.ID)
	} else {
		visitor := visits.NewVisitor(h.hashKey, site.ID, ip, r.UserAgent())
		visitor.Country, visitor.Device, visitor.Referrer = country(r), visits.Device(r.UserAgent()), visits.Unknown
		if referrer != nil {
			visitor.Referrer = visits.Referrer(*referrer, site.Origin)
		}
		totals, err = h.db.RecordVisit(r.Context(), site, visitor)
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, "no-store", newTotalsResponse(site.ID, totals))
}

// parseVisit reads the page's JSON. The referrer is nil if the page did not send one, which is not the same as
// an empty one. Only the form is checked here: a strange referrer must not stop a visit from counting.
func parseVisit(body []byte) (referrer *string, err error) {
	var visit struct {
		Referrer *string `json:"referrer"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&visit); err == io.EOF {
		return nil, nil // no body
	} else if err != nil {
		return nil, fmt.Errorf("parse visit: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("text after the visit")
	}
	return visit.Referrer, nil
}

// country reads the visitor's country, and refuses to guess when the host did not send exactly one.
func country(r *http.Request) string {
	values := r.Header.Values(countryHeader)
	if len(values) != 1 || !countryPattern.MatchString(values[0]) || values[0] == noCountry {
		return visits.Unknown
	}
	return values[0]
}

// fromSite lets only the site's own pages go on. If it returns false, it has sent the answer. This stops other
// websites. Scripts can fake an origin.
func fromSite(w http.ResponseWriter, r *http.Request, site visits.Site) bool {
	if r.Header.Get("Origin") != site.Origin {
		writeError(w, http.StatusForbidden, "origin_not_allowed")
		return false
	}
	w.Header().Set("Access-Control-Allow-Origin", site.Origin)
	return true
}

// withinLimit counts a request against its address's limit. If it returns false, it has sent the answer.
func (h *handler) withinLimit(w http.ResponseWriter, r *http.Request, limit visits.Limit, ip netip.Addr) bool {
	allowed, err := h.db.UseUnit(r.Context(), limit, visits.NetworkHash(h.hashKey, "", ip))
	if err != nil {
		// Letting the request through would remove the limit exactly when the database is in trouble.
		fail(w, r, err)
		return false
	}
	if !allowed {
		requestLogger(r).Warn("rate limit reached", "limit", limit.Name)
		writeError(w, http.StatusTooManyRequests, "rate_limited")
		return false
	}
	return true
}

// clientIP reads the visitor's address, and refuses to guess when the host did not send exactly one.
func clientIP(r *http.Request) (netip.Addr, error) {
	values := r.Header.Values(ipHeader)
	if len(values) != 1 {
		return netip.Addr{}, fmt.Errorf("want one %s header, got %d", ipHeader, len(values))
	}
	ip, err := netip.ParseAddr(values[0])
	if err != nil {
		// The parse error quotes the address, which must stay out of the logs.
		return netip.Addr{}, fmt.Errorf("%s is not an IP address", ipHeader)
	}
	return ip, nil
}

// fail turns an error into a response, and logs it when the service is at fault.
func fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, visits.ErrUnknownSite) {
		writeError(w, http.StatusNotFound, "unknown_site")
		return
	}
	requestLogger(r).Error("request failed", "err", err)
	writeError(w, http.StatusInternalServerError, "internal")
}

// writeError sends one of the error codes listed in openapi.yaml.
func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, "no-store", map[string]string{"error": code})
}

// writeJSON sends a response as JSON.
func writeJSON(w http.ResponseWriter, status int, cacheControl string, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", cacheControl)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // nothing useful to do if the client hung up
}
