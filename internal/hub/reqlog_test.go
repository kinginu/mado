package hub

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLogRequests(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("POST /api/sessions/{id}/send", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "machine is offline", http.StatusServiceUnavailable)
	})
	mux.HandleFunc("GET /s/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush through the wrapper: %v", err)
		}
		if _, ok := w.(http.Flusher); !ok {
			t.Error("the wrapper is not a Flusher")
		}
		if _, ok := w.(http.Hijacker); !ok {
			t.Error("the wrapper is not a Hijacker")
		}
	})
	h := logRequests(mux, log)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/ok", nil))
	if rec.Code != 200 || buf.Len() != 0 {
		t.Fatalf("a fast 200 must not be logged: code %d log %q", rec.Code, buf.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/sessions/abc/send", nil))
	if rec.Code != 503 {
		t.Fatalf("status %d", rec.Code)
	}
	if s := buf.String(); !strings.Contains(s, "request failed") || !strings.Contains(s, "status=503") || !strings.Contains(s, "path=/api/sessions/abc/send") {
		t.Fatalf("5xx not logged: %q", s)
	}

	buf.Reset()
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/s/abc/events", nil))
	if buf.Len() != 0 {
		t.Fatalf("the stream must not be logged: %q", buf.String())
	}
	if !streamingPath("/ws/worker") || streamingPath("/api/kb/events") {
		t.Fatal("streamingPath")
	}
}
