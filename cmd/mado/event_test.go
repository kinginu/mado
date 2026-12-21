package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/hub"
)

func TestEventJobCLI(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "hub.toml")
	os.WriteFile(cfg, []byte("base_url = \"https://mado.example.org\"\ndb_path = \""+filepath.Join(dir, "hub.db")+"\"\n"), 0o600)
	var out strings.Builder
	run := func(args ...string) (string, error) {
		out.Reset()
		err := runEvent(context.Background(), append(args, "--config", cfg), &out)
		return out.String(), err
	}
	if o, err := run("job", "set", "nightly", "--event", "timer.hour.03", "--user", "u1", "--page", "runbook", "--section", "nightly",
		"--kind", "code", "--item", "7"); err != nil || !strings.Contains(o, "rev 1") {
		t.Fatalf("set: %q %v", o, err)
	}
	if o, err := run("job", "set", "nightly", "--item", "7"); err != nil || !strings.Contains(o, "unchanged") {
		t.Fatalf("same again: %q %v", o, err)
	}
	if o, err := run("job", "set", "nightly", "--folder", "Notes/cron"); err != nil || !strings.Contains(o, "rev 2") {
		t.Fatalf("change: %q %v", o, err)
	}
	if _, err := run("job", "set", "bad", "--event", "timer.hour.03", "--kind", "code"); err == nil {
		t.Fatal("an incomplete job was saved")
	}
	if o, err := run("job", "list"); err != nil || !strings.Contains(o, "nightly  event=timer.hour.03  runbook#nightly  code item=7") ||
		!strings.Contains(o, "folder=Notes/cron  rev=2  unapproved") {
		t.Fatalf("list: %q %v", o, err)
	}
	if o, err := run("log"); err != nil || o != "" {
		t.Fatalf("empty log: %q %v", o, err)
	}
	if o, err := run("job", "rm", "nightly"); err != nil || !strings.Contains(o, "removed") {
		t.Fatalf("rm: %q %v", o, err)
	}
	if _, err := run("job", "rm", "nightly"); err == nil {
		t.Fatal("removed twice")
	}
}

// The client sends the bearer token and the time as given; a failed job, a refusal and a
// missing token are errors (a non-zero exit).
func TestEventEmitClient(t *testing.T) {
	var got struct{ auth, body string }
	outcome := hub.EventStarted
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got.auth, got.body = r.Header.Get("Authorization"), string(b)
		if r.URL.Path != "/api/events/emit" || got.auth != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		json.NewEncoder(w).Encode(hub.EmitResult{Event: "timer.hour.03", At: "2026-12-09T18:00:00Z", Done: true,
			Results: []hub.EventLogRow{{Job: "nightly", Outcome: outcome, SessionID: "s1"}}})
	}))
	defer srv.Close()
	var out strings.Builder
	ctx := context.Background()
	t.Setenv("MADO_HUB_URL", srv.URL+"/")
	t.Setenv("MADO_EVENT_TOKEN", "tok")
	if err := runEvent(ctx, []string{"emit", "timer.hour.03", "--at", "2026-12-10T03:00:00+09:00"}, &out); err != nil {
		t.Fatal(err)
	}
	if got.body != `{"at":"2026-12-10T03:00:00+09:00","name":"timer.hour.03"}` || !strings.Contains(out.String(), "nightly") {
		t.Fatalf("sent %q, printed %q", got.body, out.String())
	}
	outcome = hub.EventFailed
	if err := runEvent(ctx, []string{"emit", "timer.hour.03", "--at", "2026-12-10T03:00:00+09:00"}, &out); err == nil {
		t.Fatal("a failed job exited 0")
	}
	if err := runEvent(ctx, []string{"emit", "timer.hour.03", "--at", "2026-12-10T03:00:00+09:00", "--token", "wrong"}, &out); err == nil ||
		!strings.Contains(err.Error(), "401") {
		t.Fatalf("refused: %v", err)
	}
	t.Setenv("MADO_EVENT_TOKEN", "")
	if err := runEvent(ctx, []string{"emit", "timer.hour.03", "--at", "2026-12-10T03:00:00+09:00"}, &out); err == nil {
		t.Fatal("no token accepted")
	}
	if err := runEvent(ctx, []string{"emit", "timer.hour.03", "--at", "noon", "--token", "tok"}, &out); err == nil {
		t.Fatal("a bad time accepted")
	}
}
