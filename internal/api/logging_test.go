package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

// logLines reads JSON log output, one map per line.
func logLines(t *testing.T, logs string) (lines []map[string]any) {
	t.Helper()
	for line := range strings.Lines(logs) {
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatalf("log line %q is not JSON: %v", line, err)
		}
		lines = append(lines, fields)
	}
	return lines
}

// serveBroken runs a handler behind the middleware on a real port, and returns what the client and both logs saw.
func serveBroken(t *testing.T, next http.HandlerFunc) (body string, clientErr error, logs []map[string]any, serverLog string) {
	t.Helper()
	var requests, server bytes.Buffer
	s := httptest.NewUnstartedServer(withLogging(slog.New(slog.NewJSONHandler(&requests, nil)), next))
	s.Config.ErrorLog = log.New(&server, "", 0)
	s.Start()
	response, err := s.Client().Get(s.URL)
	if err == nil {
		var raw []byte
		raw, err = io.ReadAll(response.Body)
		body = string(raw)
		_ = response.Body.Close()
	}
	s.Close() // waits for the request, so the logs are complete
	return body, err, logLines(t, requests.String()), server.String()
}

func TestEveryRequestLogsOneLine(t *testing.T) {
	const visit = "POST /v1/sites/{siteId}/visits"
	tests := []struct {
		name, method, target string
		dbErr                error
		wantRoute            string
		wantStatus           int
		refuse               bool
	}{
		{"healthy", "GET", "/health", nil, "GET /health", 200, false},
		{"counted", "POST", "/v1/sites/portfolio/visits", nil, visit, 200, false},
		{"over the limit", "POST", "/v1/sites/portfolio/visits", nil, visit, 429, true},
		{"refused", "POST", "/v1/sites/portfolio/visits?private=1", nil, visit, 400, false},
		{"unknown path", "GET", "/private", nil, "", 404, false},
		{"analytics", "GET", "/v1/sites/portfolio/stats", nil, "GET /v1/sites/{siteId}/stats", 401, false},
		{"wrong method", "GET", "/v1/sites/private/visits", nil, "", 405, false},
		{"untidy path", "GET", "/private/../health", nil, "GET /health", 307, false},
		{"database down", "GET", "/health", errors.New("down"), "GET /health", 503, false},
		{"visit not saved", "POST", "/v1/sites/portfolio/visits", errors.New("down"), visit, 500, false},
	}
	seen := map[any]bool{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			h := New(&fakeDB{err: tt.dbErr, recordErr: tt.dbErr, refuse: tt.refuse}, []byte("key"), slog.New(slog.NewJSONHandler(&logs, nil)))
			r := visitRequest(tt.target, "")
			r.Method = tt.method
			r.Header.Set("User-Agent", "PrivateBrowser")
			r.Header.Set("X-Request-Id", "private-id")
			h.ServeHTTP(httptest.NewRecorder(), r)

			lines := logLines(t, logs.String())
			want := 1
			if tt.dbErr != nil || tt.refuse {
				want = 2 // the reason comes first
			}
			if len(lines) != want {
				t.Fatalf("logged %d lines, want %d: %s", len(lines), want, &logs)
			}
			if tt.refuse && (lines[0]["level"] != "WARN" || lines[0]["limit"] != "visits_minute" || len(lines[0]) != 5) {
				t.Errorf("warning = %v, want only the name of the limit", lines[0])
			}
			last := lines[len(lines)-1]
			if got := slices.Sorted(maps.Keys(last)); !slices.Equal(got, []string{"duration_ms", "level", "msg", "request_id", "route", "status", "time"}) {
				t.Errorf("fields = %v", got)
			}
			if last["route"] != tt.wantRoute || last["status"] != float64(tt.wantStatus) {
				t.Errorf("route = %q, status = %v, want %q and %d", last["route"], last["status"], tt.wantRoute, tt.wantStatus)
			}
			id, _ := last["request_id"].(string)
			if len(id) < 26 || seen[id] {
				t.Errorf("request ID %q is short or was used before", id)
			}
			seen[id] = true
			if lines[0]["request_id"] != id {
				t.Errorf("the error line has the request ID %v, want %s", lines[0]["request_id"], id)
			}
			for _, private := range []string{"rivate", "203.0.113", "192.0.2.1", testOrigin} {
				if strings.Contains(logs.String(), private) {
					t.Errorf("log contains %q: %s", private, &logs)
				}
			}
		})
	}
}

func TestPanicGivesFixedAnswer(t *testing.T) {
	for name, tt := range map[string]struct {
		next      http.HandlerFunc
		wantCause string
	}{
		"Go's own error": {func(http.ResponseWriter, *http.Request) {
			var sites map[string]int
			sites["a"] = 1
		}, "assignment to entry in nil map"},
		"text with private data": {func(http.ResponseWriter, *http.Request) { panic("visit from 203.0.113.7") }, "string"},
		"error with private data": {func(http.ResponseWriter, *http.Request) {
			_, err := netip.ParseAddr("203.0.113.7x")
			panic(err)
		}, "netip.parseAddrError"},
	} {
		t.Run(name, func(t *testing.T) {
			body, err, lines, serverLog := serveBroken(t, tt.next)
			if err != nil || strings.TrimSpace(body) != `{"error":"internal"}` {
				t.Errorf("answer = %q, %v", body, err)
			}
			if serverLog != "" {
				t.Errorf("the server logged the panic too: %s", serverLog)
			}
			if len(lines) != 2 || lines[0]["level"] != "ERROR" || lines[1]["status"] != 500.0 || lines[0]["request_id"] != lines[1]["request_id"] {
				t.Fatalf("log = %v, want the panic, then the request with status 500", lines)
			}
			if cause, _ := lines[0]["cause"].(string); !strings.Contains(cause, tt.wantCause) {
				t.Errorf("cause = %q, want %q", cause, tt.wantCause)
			}
			text, _ := json.Marshal(lines)
			if !strings.Contains(string(text), "api.TestPanicGivesFixedAnswer") {
				t.Errorf("the log does not say where it happened: %s", text)
			}
			// 0x marks a function's arguments in Go's own stack trace, which can be the bytes of an address.
			for _, private := range []string{"203.0.113", "127.0.0.1", "0x"} {
				if strings.Contains(string(text), private) {
					t.Errorf("log contains %q: %s", private, text)
				}
			}
		})
	}
}

// A client must not take half an answer for a whole one.
func TestPanicAfterAnswerStartedCutsConnection(t *testing.T) {
	_, err, lines, serverLog := serveBroken(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("half"))
		panic("failed")
	})
	if err == nil {
		t.Error("the client saw a complete answer")
	}
	if len(lines) != 2 || lines[0]["level"] != "ERROR" || lines[1]["status"] != 200.0 {
		t.Errorf("log = %v, want the panic, then the request with the status already sent", lines)
	}
	if serverLog != "" {
		t.Errorf("the server logged: %s", serverLog)
	}
}

// http.ErrAbortHandler ends a request on purpose, so it is not a fault.
func TestAbortedRequestIsNotAnError(t *testing.T) {
	_, err, lines, serverLog := serveBroken(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	if err == nil {
		t.Error("the client got an answer, want a cut connection")
	}
	if len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["status"] != 0.0 {
		t.Errorf("log = %v, want one line with status 0", lines)
	}
	if serverLog != "" {
		t.Errorf("the server logged: %s", serverLog)
	}
}

func TestPanicInRouteIsRecovered(t *testing.T) {
	var logs bytes.Buffer
	rec := httptest.NewRecorder()
	New(panickingDB{}, []byte("key"), slog.New(slog.NewJSONHandler(&logs, nil))).ServeHTTP(rec, httptest.NewRequest("GET", "/health", nil))
	if rec.Code != 500 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("status = %d, Cache-Control = %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if !slices.Contains(readContract(t).health, "500") {
		t.Error("openapi.yaml does not list the 500 of /health")
	}
	if lines := logLines(t, logs.String()); len(lines) != 2 || lines[1]["route"] != "GET /health" {
		t.Errorf("log = %s", &logs)
	}
}

// panickingDB fails in the worst way.
type panickingDB struct{ Database }

func (panickingDB) Ping(context.Context) error { panic("failed") }

// After an oversized body, the server must hang up instead of reading the rest.
func TestTooLargeBodyClosesConnection(t *testing.T) {
	s := httptest.NewServer(New(&fakeDB{}, []byte("key"), slog.New(slog.DiscardHandler)))
	defer s.Close()
	response, err := s.Client().Post(s.URL+"/v1/sites/portfolio/visits", "text/plain", strings.NewReader(strings.Repeat("a", 4096)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusRequestEntityTooLarge || !response.Close {
		t.Errorf("status = %d, connection closes = %v, want 413 and true", response.StatusCode, response.Close)
	}
}

// The leak this prevents: net/http writes "panic serving <client address>" with a stack trace.
func TestServerLogHidesClientAddress(t *testing.T) {
	var logs bytes.Buffer
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("private") }))
	s.Config.ErrorLog = ServerLog(slog.New(slog.NewJSONHandler(&logs, nil)))
	s.Start()
	if response, err := s.Client().Get(s.URL); err == nil {
		_ = response.Body.Close()
		t.Error("the request succeeded, so nothing was logged")
	}
	s.Close()

	lines := logLines(t, logs.String())
	if len(lines) != 1 || lines[0]["level"] != "ERROR" || lines[0]["detail"] != "http: panic serving" {
		t.Errorf("log = %s, want one error that stops before the address", &logs)
	}
	if strings.Contains(logs.String(), "127.0.0.1") || strings.Contains(logs.String(), "private") {
		t.Errorf("log contains client data: %s", &logs)
	}
}

func TestServerLogKeepsUsefulMessages(t *testing.T) {
	for message, want := range map[string]string{
		"http: Accept error: accept tcp [::]:8080: accept: too many open files; retrying in 5ms":      "http: Accept error: accept tcp [::]:8080: accept: too many open files; retrying in 5ms",
		"http: superfluous response.WriteHeader call from api.health (api.go:58)":                     "http: superfluous response.WriteHeader call from api.health (api.go:58)",
		"http: panic serving [2001:db8::1]:5555: failed\ngoroutine 7 [running]:":                      "http: panic serving",
		"http: panic serving [fe80::1%en0]:5555: failed":                                              "http: panic serving",
		"http: TLS handshake error from 203.0.113.7:5555: EOF":                                        "http: TLS handshake error from",
		"http2: server connection error from 203.0.113.7:5555: read tcp 10.0.0.1:1->203.0.113.7:5555": "http2: server connection error from",
	} {
		var logs bytes.Buffer
		ServerLog(slog.New(slog.NewJSONHandler(&logs, nil))).Print(message)
		if lines := logLines(t, logs.String()); len(lines) != 1 || lines[0]["detail"] != want {
			t.Errorf("%q was logged as %s, want %q", message, &logs, want)
		}
	}
}
