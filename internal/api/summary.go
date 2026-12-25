package api

import (
	"net/http"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// summary returns a site's totals to anyone, and counts nothing.
func (h *handler) summary(w http.ResponseWriter, r *http.Request) {
	// Set first, because a browser hides even the status of an answer without it. It is the same for
	// every website, so the edge cache needs only one copy.
	w.Header().Set("Access-Control-Allow-Origin", "*")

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
	if _, err := h.sites.Find(r.Context(), siteID); err != nil {
		fail(w, r, err)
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
