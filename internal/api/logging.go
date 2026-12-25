package api

import (
	"context"
	"crypto/rand"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// loggerKey finds the request's logger in its context.
type loggerKey struct{}

// requestLogger returns the logger that adds the request ID to every line.
func requestLogger(r *http.Request) *slog.Logger {
	return r.Context().Value(loggerKey{}).(*slog.Logger)
}

// statusRecorder remembers the status that was sent, or 0 while nothing was.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(status int) {
	if s.status == 0 {
		s.status = status
	}
	s.ResponseWriter.WriteHeader(status)
}

func (s *statusRecorder) Write(body []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK // what net/http sends when no status was set
	}
	return s.ResponseWriter.Write(body)
}

// withLogging gives each request a random ID, logs one line when it ends and turns a panic into a 500.
// Next must be the router itself, if there is one: it stores the route in the request it receives.
func withLogging(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		logger := logger.With("request_id", rand.Text())
		r = r.WithContext(context.WithValue(r.Context(), loggerKey{}, logger))
		rec := &statusRecorder{ResponseWriter: w}

		defer func() {
			cause := recover()
			cutOff := cause == http.ErrAbortHandler // a handler's way to hang up on purpose
			if cause != nil && !cutOff {
				logger.Error("request panicked", "cause", describePanic(cause), "stack", panicStack())
				if rec.status == 0 {
					writeError(rec, http.StatusInternalServerError, "internal")
				} else {
					// Part of the answer is out. Hanging up tells the client that the rest is missing.
					cutOff = true
				}
			}
			// The route is the pattern, never the path, because a path can hold anything.
			logger.Info("request finished", "route", r.Pattern, "status", rec.status, "duration_ms", time.Since(start).Milliseconds())
			if cutOff {
				panic(http.ErrAbortHandler) // net/http closes the connection and logs nothing
			}
		}()
		next.ServeHTTP(rec, r)
	})
}

// describePanic quotes only Go's own errors. Any other value may contain a visitor's data, so only its type is named.
func describePanic(cause any) string {
	if err, ok := cause.(runtime.Error); ok {
		return err.Error()
	}
	return fmt.Sprintf("%T", cause)
}

// panicStack lists functions and line numbers. Go's own stack trace also prints arguments, such as the bytes of an address.
func panicStack() []string {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)]) // skip this function and its caller
	var stack []string
	for {
		frame, more := frames.Next()
		stack = append(stack, fmt.Sprintf("%s:%d", frame.Function, frame.Line))
		if !more {
			return stack
		}
	}
}

// addressPattern finds a client address the way net/http prints it: 203.0.113.7:5555 or [2001:db8::1]:5555.
var addressPattern = regexp.MustCompile(`\d+\.\d+\.\d+\.\d+|\[[^\]]*\]:\d+`)

// ServerLog returns the log for the HTTP server's own messages, which would otherwise be plain text.
func ServerLog(logger *slog.Logger) *log.Logger {
	return log.New(serverLog{logger}, "", 0)
}

// serverLog writes each message it receives as one JSON line.
type serverLog struct{ logger *slog.Logger }

func (s serverLog) Write(message []byte) (int, error) {
	detail := string(message)
	// Accept errors name only the server's own address, and say why nobody can connect. In any other
	// message, the text after an address can be a panic and its stack, so it is dropped as well.
	if !strings.HasPrefix(detail, "http: Accept error: ") {
		if at := addressPattern.FindStringIndex(detail); at != nil {
			detail = detail[:at[0]]
		}
	}
	s.logger.Error("http server error", "detail", strings.TrimSpace(detail))
	return len(message), nil
}
