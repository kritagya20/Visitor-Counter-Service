package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// contract is the part of openapi.yaml that the tests compare with real answers.
type contract struct {
	stats, summary, visits, health []string // status codes
	errorCodes                     []string
	totalsFields                   []string
	statsFields, dayFields         []string
	namedFields                    []string
}

// readContract picks out lines by pattern, because the project has no YAML package.
func readContract(t *testing.T) contract {
	t.Helper()
	raw, err := os.ReadFile("../../openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	between := func(from, to string) string {
		_, after, found := strings.Cut(text, from)
		part, _, ended := strings.Cut(after, to)
		if !found || !ended {
			t.Fatalf("openapi.yaml has no part from %q to %q", from, to)
		}
		return part
	}
	matches := func(pattern, part string) (found []string) {
		for _, match := range regexp.MustCompile(pattern).FindAllStringSubmatch(part, -1) {
			found = append(found, match[1])
		}
		slices.Sort(found)
		return found
	}
	fields := func(schema string) []string {
		return matches(`(\w+)`, between("\n    "+schema+":\n      type: object\n      required: [", "]"))
	}
	c := contract{
		stats:        matches(`(?m)^ +"(\d{3})":`, between("/v1/sites/{siteId}/stats:", "\n  /v1/sites/{siteId}/summary:")),
		summary:      matches(`(?m)^ +"(\d{3})":`, between("/v1/sites/{siteId}/summary:", "\n  /v1/sites/{siteId}/visits:")),
		visits:       matches(`(?m)^ +"(\d{3})":`, between("/v1/sites/{siteId}/visits:", "\n  /health:")),
		health:       matches(`(?m)^ +"(\d{3})":`, between("\n  /health:", "\ncomponents:")),
		errorCodes:   matches(`(?m)^ +- (\w+) #`, text),
		totalsFields: fields("Totals"),
		statsFields:  fields("Stats"),
		dayFields:    fields("Day"),
		namedFields:  fields("NamedViews"),
	}
	if len(c.stats) == 0 || len(c.statsFields) == 0 || len(c.dayFields) == 0 || len(c.namedFields) == 0 || len(c.summary) == 0 || len(c.visits) == 0 || len(c.health) == 0 || len(c.errorCodes) == 0 || len(c.totalsFields) == 0 {
		t.Fatalf("openapi.yaml was not understood: %+v", c)
	}
	return c
}

func TestVisitAnswersMatchContract(t *testing.T) {
	want := readContract(t)
	const path = "/v1/sites/portfolio/visits"
	statuses, codes := map[string]bool{}, map[string]bool{}
	for _, tt := range []struct {
		target, body, origin string
		recordErr            error
		refuse               bool
	}{
		{path, "", testOrigin, nil, false},
		{path + "?a=1", "", testOrigin, nil, false},
		{path, "", "https://evil.example", nil, false},
		{"/v1/sites/other/visits", "", testOrigin, nil, false},
		{path, strings.Repeat("a", 2049), testOrigin, nil, false},
		{path, "", testOrigin, errors.New("database down"), false},
		{path, "", testOrigin, nil, true},
	} {
		r := visitRequest(tt.target, tt.body)
		r.Header.Set("Origin", tt.origin)
		rec := httptest.NewRecorder()
		New(&fakeDB{recordErr: tt.recordErr, refuse: tt.refuse}, []byte("key"), slog.New(slog.DiscardHandler)).ServeHTTP(rec, r)
		statuses[strconv.Itoa(rec.Code)] = true

		if got := rec.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("%d has Content-Type %q", rec.Code, got)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%d: %v", rec.Code, err)
		}
		if rec.Code == http.StatusOK {
			if got := slices.Sorted(maps.Keys(body)); !slices.Equal(got, want.totalsFields) {
				t.Errorf("totals have the fields %v, want %v", got, want.totalsFields)
			}
			continue
		}
		code, _ := body["error"].(string)
		if len(body) != 1 || !slices.Contains(want.errorCodes, code) {
			t.Errorf("%d has the body %s, which is not in the contract", rec.Code, rec.Body)
		}
		codes[code] = true
	}
	rec := httptest.NewRecorder()
	Paused(slog.New(slog.DiscardHandler)).ServeHTTP(rec, visitRequest(path, ""))
	statuses[strconv.Itoa(rec.Code)] = true
	if strings.TrimSpace(rec.Body.String()) != `{"error":"paused"}` {
		t.Errorf("paused service answers %s", rec.Body)
	}
	codes["paused"] = true
	for _, status := range want.visits {
		if !statuses[status] {
			t.Errorf("status %s is in the contract but was never returned", status)
		}
	}
	if len(statuses) != len(want.visits) {
		t.Errorf("returned %v, want exactly %v", statuses, want.visits)
	}
	// Visits need no key. Every other code can come from them.
	if len(codes) != len(want.errorCodes)-1 || codes["unauthorized"] {
		t.Errorf("returned the error codes %v, want all of %v except unauthorized", codes, want.errorCodes)
	}
}

func TestHealthAnswersMatchContract(t *testing.T) {
	want := readContract(t)
	for _, tt := range []struct {
		name, target string
		dbErr        error
	}{
		{"working", "/health", nil},
		{"database down", "/health", errors.New("database down")},
		{"unknown parameter", "/health?a=1", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			New(&fakeDB{err: tt.dbErr}, []byte("key"), slog.New(slog.DiscardHandler)).ServeHTTP(rec, httptest.NewRequest("GET", tt.target, nil))
			if status := strconv.Itoa(rec.Code); !slices.Contains(want.health, status) {
				t.Errorf("returned %s, but openapi.yaml lists only %v", status, want.health)
			}
		})
	}
}
