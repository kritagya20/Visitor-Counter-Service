package api

import (
	"net/http"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// summary returns a site's totals to its own pages, and counts nothing.
func (h *handler) summary(w http.ResponseWriter, r *http.Request) {
	// The edge cache then never gives an answer to another origin than the one it was made for. Set first,
	// so that no answer goes out without it.
	w.Header().Set("Vary", "Origin")

	// Random parameters and encoded letters would skip the edge cache.
	if !isPlainURL(r) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	siteID := r.PathValue("siteId")
	if !visits.ValidSiteID(siteID) {
		writeError(w, http.StatusNotFound, "unknown_site")
		return
	}
	// The list in memory stops made-up IDs from reaching the database.
	site, err := h.sites.Find(r.Context(), siteID)
	if err != nil {
		fail(w, r, err)
		return
	}
	// Before the limit, so that another website cannot use up its visitors' reads.
	if !fromSite(w, r, site) {
		return
	}
	// The edge cache answers most reads. This covers those that get past it.
	ip, err := clientIP(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if !h.withinLimit(w, r, visits.ReadsPerMinute, ip) {
		return
	}
	totals, err := h.db.SiteTotals(r.Context(), siteID)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, "public, max-age=0, s-maxage=15", newTotalsResponse(siteID, totals))
}
