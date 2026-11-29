package server

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"time"
)

// response remembers what was sent and the details that may be logged.
type response struct {
	http.ResponseWriter
	code   int
	bytes  int64
	reason string // why the request was refused or failed; never contains request data
}

func (w *response) WriteHeader(code int) {
	if w.code == 0 && code >= 200 {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *response) Write(p []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the connection.
func (w *response) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func setReason(w http.ResponseWriter, reason string) {
	if r, ok := w.(*response); ok {
		r.reason = reason
	}
}

// observe logs requests, recovers from panics and bounds the time a client may take.
// Only the fields allowed by the protocol are logged. The path is not, because its
// pattern is enough and a mistyped link could put a secret there.
func observe(next http.Handler, t timeouts) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		start := time.Now()
		w := &response{ResponseWriter: rw}
		// The note endpoints replace these. The write deadline must be set for every request:
		// the one of the previous request on the connection would stay otherwise.
		rc := http.NewResponseController(w)
		setDeadlines(rc, start.Add(t.request))

		aborted := false
		defer func() {
			if v := recover(); v != nil {
				aborted = true
				if v != http.ErrAbortHandler { //nolint:errorlint // compared as net/http does
					slog.Error("panic", "value", panicText(v), "stack", stack())
					if w.code == 0 {
						writeError(w, http.StatusInternalServerError, "internal")
						aborted = false
					}
				}
			}
			if r.Pattern == healthRoute && w.code == http.StatusOK {
				return // probes would hide everything else
			}
			attrs := []any{
				"method", knownMethod(r.Method), "route", r.Pattern, "code", w.code,
				"duration_ms", time.Since(start).Milliseconds(), "bytes", w.bytes,
			}
			if id, ok := decodeID(r.PathValue("id")); ok {
				attrs = append(attrs, "id", encode(id[:]))
			}
			if w.reason != "" {
				attrs = append(attrs, "reason", w.reason)
			}
			slog.Info("request", attrs...)
			if aborted {
				panic(http.ErrAbortHandler)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// setDeadlines ignores errors: they mean that the connection is already closed.
func setDeadlines(rc *http.ResponseController, at time.Time) {
	_ = rc.SetReadDeadline(at)
	_ = rc.SetWriteDeadline(at)
}

// panicText omits values that may hold request data.
func panicText(v any) string {
	var err runtime.Error
	if e, ok := v.(error); ok && errors.As(e, &err) {
		return err.Error()
	}
	return fmt.Sprintf("%T", v)
}

// stack lists functions and lines only: debug.Stack prints argument words, such as tokens.
func stack() []string {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(4, pcs)])
	var lines []string
	for {
		f, more := frames.Next()
		lines = append(lines, fmt.Sprintf("%s:%d", f.Function, f.Line))
		if !more {
			return lines
		}
	}
}

func knownMethod(m string) string {
	switch m {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE":
		return m
	}
	return "OTHER"
}

func securityHeaders(next http.Handler) http.Handler {
	const csp = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; " +
		"base-uri 'none'; form-action 'none'; frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}
