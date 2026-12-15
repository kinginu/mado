package hub

import (
	"bufio"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"
)

// slowRequestAfter is how long a request may take before it is logged. The session
// stream and the worker socket are long-lived by design and are never timed.
const slowRequestAfter = 3 * time.Second

// statusWriter records the status code. Flush, Hijack and Unwrap are forwarded so the
// SSE handlers and the websocket upgrade keep working behind it.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := w.ResponseWriter.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, errors.New("the response writer cannot be hijacked")
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// streamingPath is a request that stays open on purpose.
func streamingPath(p string) bool {
	return strings.HasPrefix(p, "/ws/") || (strings.HasPrefix(p, "/s/") && strings.HasSuffix(p, "/events"))
}

// logRequests logs a request that took longer than slowRequestAfter or ended in a 5xx,
// with method, path, status and duration: the evidence when the hub seems to hang.
func logRequests(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w}
		start := time.Now()
		next.ServeHTTP(sw, r)
		took := time.Since(start).Round(time.Millisecond)
		switch {
		case sw.status >= 500:
			log.Warn("request failed", "method", r.Method, "path", r.URL.Path, "status", sw.status, "took", took)
		case took >= slowRequestAfter && !streamingPath(r.URL.Path):
			log.Warn("slow request", "method", r.Method, "path", r.URL.Path, "status", sw.status, "took", took)
		}
	})
}
