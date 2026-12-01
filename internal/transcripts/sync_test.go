package transcripts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/history"
	"github.com/kinginu/mado/internal/proto"
)

const sidA = "11111111-2222-4333-a444-555555555555"
const sidB = "66666666-7777-4888-a999-000000000000"

// fakeHub stores lines by key, as the hub does: a resent line is a duplicate.
type fakeHub struct {
	mu       sync.Mutex
	keys     map[string]bool
	lines    map[string][]string // per file, in arrival order of new lines
	batches  int
	dups     int
	fail     func(n int) error // n = the batch number (1-based); non-nil fails it
	delay    time.Duration
	inFlight atomic.Int32
	maxInFl  atomic.Int32
	maxBatch int
}

func newFakeHub() *fakeHub { return &fakeHub{keys: map[string]bool{}, lines: map[string][]string{}} }

func (h *fakeHub) send(ctx context.Context, b *proto.IngestBatch) (*proto.IngestAck, error) {
	n := h.inFlight.Add(1)
	defer h.inFlight.Add(-1)
	for {
		m := h.maxInFl.Load()
		if n <= m || h.maxInFl.CompareAndSwap(m, n) {
			break
		}
	}
	if h.delay > 0 {
		time.Sleep(h.delay)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.batches++
	if h.fail != nil {
		if err := h.fail(h.batches); err != nil {
			return nil, err
		}
	}
	size := 0
	for _, l := range b.Lines {
		size += len(l)
		k := string(history.Key(b.File.ClaudeSessionID, []byte(l), history.ParseEntry([]byte(l))))
		if h.keys[k] {
			h.dups++
			continue
		}
		h.keys[k] = true
		h.lines[b.File.Path] = append(h.lines[b.File.Path], l)
	}
	h.maxBatch = max(h.maxBatch, size)
	return &proto.IngestAck{Ref: b.ID, OK: true, SessionID: "s-" + b.File.ClaudeSessionID[:4]}, nil
}

func (h *fakeHub) got(path string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.lines[path]...)
}

type env struct {
	t     *testing.T
	home  string // the fake config dir
	state string
	hub   *fakeHub
}

func newEnv(t *testing.T) *env {
	d := t.TempDir()
	return &env{t: t, home: filepath.Join(d, "claude"), state: filepath.Join(d, "state", "ingest.json"), hub: newFakeHub()}
}

func (e *env) path(project, sid string) string {
	return filepath.Join(e.home, "projects", project, sid+".jsonl")
}

func (e *env) write(p string, lines []string, trailingNewline bool) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		e.t.Fatal(err)
	}
	s := strings.Join(lines, "\n")
	if trailingNewline && len(lines) > 0 {
		s += "\n"
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) appendRaw(p, s string) {
	e.t.Helper()
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) syncer(mod func(*Options)) *Syncer {
	o := Options{Dirs: []Dir{{Path: e.home, Default: true}}, StatePath: e.state, BatchBytes: 64 << 10}
	if mod != nil {
		mod(&o)
	}
	return New(o)
}

func (e *env) scan(s *Syncer) error { return s.Scan(context.Background(), e.hub.send) }

func line(sid string, i int, text string) string {
	return fmt.Sprintf(`{"type":"user","uuid":"%s-%04d","timestamp":"2026-11-30T10:%02d:%02dZ","sessionId":%q,"cwd":"/work/app","message":{"role":"user","content":%q}}`,
		sid[:8], i, i/60%60, i%60, sid, text)
}

func lines(sid string, from, n int) []string {
	var out []string
	for i := from; i < from+n; i++ {
		out = append(out, line(sid, i, fmt.Sprintf("message %d", i)))
	}
	return out
}

func wantLines(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("line %d: got %s, want %s", i, got[i], want[i])
		}
	}
}

func TestAppendPartialLineAndRestart(t *testing.T) {
	e := newEnv(t)
	p := e.path("-work-app", sidA)
	e.write(p, lines(sidA, 0, 3), true)
	e.appendRaw(p, line(sidA, 3, "half")[:20]) // a partial last line is held back
	s := e.syncer(nil)
	if err := e.scan(s); err != nil {
		t.Fatal(err)
	}
	wantLines(t, e.hub.got(p), lines(sidA, 0, 3))
	st, _ := s.State(p)
	if st.CWD != "/work/app" || st.Hub == "" || st.Gen != 0 {
		t.Fatalf("state: %+v", st)
	}
	// The line completes; two more arrive.
	e.appendRaw(p, line(sidA, 3, "half")[20:]+"\n"+strings.Join(lines(sidA, 4, 2), "\n")+"\n")
	if err := e.scan(s); err != nil {
		t.Fatal(err)
	}
	want := append(lines(sidA, 0, 3), line(sidA, 3, "half"))
	want = append(want, lines(sidA, 4, 2)...)
	wantLines(t, e.hub.got(p), want)
	// A new Syncer from the state file starts where the last one stopped.
	e.appendRaw(p, line(sidA, 6, "after restart")+"\n")
	s2 := e.syncer(nil)
	before := e.hub.batches
	if err := e.scan(s2); err != nil {
		t.Fatal(err)
	}
	wantLines(t, e.hub.got(p), append(want, line(sidA, 6, "after restart")))
	if e.hub.dups != 0 || e.hub.batches != before+1 {
		t.Fatalf("dups %d, batches %d (before %d)", e.hub.dups, e.hub.batches, before)
	}
}

func TestTruncateRewriteRotate(t *testing.T) {
	e := newEnv(t)
	p := e.path("-work-app", sidA)
	e.write(p, lines(sidA, 0, 5), true)
	s := e.syncer(nil)
	if err := e.scan(s); err != nil {
		t.Fatal(err)
	}
	// Truncation: the file shrinks; it starts over, the hub sees only the new line.
	e.write(p, []string{line(sidA, 100, "after truncation")}, true)
	if err := e.scan(s); err != nil {
		t.Fatal(err)
	}
	st, _ := s.State(p)
	if st.Gen != 1 {
		t.Fatalf("gen after truncation: %d", st.Gen)
	}
	want := append(lines(sidA, 0, 5), line(sidA, 100, "after truncation"))
	wantLines(t, e.hub.got(p), want)

	// A rewrite to a larger file whose first bytes differ (a compaction by the CLI):
	// detected by the head hash, everything is sent again, only new lines are stored.
	rewritten := append([]string{`{"type":"summary","summary":"compacted","leafUuid":"x"}`}, lines(sidA, 0, 5)...)
	rewritten = append(rewritten, line(sidA, 100, "after truncation"), line(sidA, 101, "new"))
	e.write(p, rewritten, true)
	if err := e.scan(s); err != nil {
		t.Fatal(err)
	}
	want = append(want, rewritten[0], line(sidA, 101, "new"))
	wantLines(t, e.hub.got(p), want)

	// A rewrite in place that keeps the first bytes but changes the bytes before the
	// acknowledged offset: caught by the tail hash.
	cur, _ := os.ReadFile(p)
	alt := strings.Replace(string(cur), `"new"`, `"NEW"`, 1) + line(sidA, 102, "x") + "\n"
	if err := os.WriteFile(p, []byte(alt), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.scan(s); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.State(p); st.Gen != 3 {
		t.Fatalf("gen after in-place rewrite: %d", st.Gen)
	}
	// Rotation: the file is moved away and a new one takes its path (a new inode).
	if err := os.Rename(p, p+".old"); err != nil {
		t.Fatal(err)
	}
	e.write(p, []string{line(sidA, 200, "rotated")}, true)
	if err := e.scan(s); err != nil {
		t.Fatal(err)
	}
	st, _ = s.State(p)
	if st.Gen != 4 || st.Offset != int64(len(line(sidA, 200, "rotated"))+1) {
		t.Fatalf("after rotation: %+v", st)
	}
	got := e.hub.got(p)
	if got[len(got)-1] != line(sidA, 200, "rotated") {
		t.Fatalf("rotated line missing: %v", got[len(got)-3:])
	}
	// Never a line twice in the hub's store.
	seen := map[string]bool{}
	for _, l := range got {
		if seen[l] {
			t.Fatalf("duplicate %s", l)
		}
		seen[l] = true
	}
}

func TestFailedBatchResumesWithoutGapOrDuplicate(t *testing.T) {
	e := newEnv(t)
	p := e.path("-work-app", sidA)
	var all []string
	for i := 0; i < 400; i++ {
		all = append(all, line(sidA, i, strings.Repeat("x", 300)))
	}
	e.write(p, all, true)
	e.hub.fail = func(n int) error {
		if n == 2 {
			return errors.New("connection lost")
		}
		return nil
	}
	s := e.syncer(func(o *Options) { o.BatchBytes = 16 << 10 })
	err := e.scan(s)
	var se *SendError
	if !errors.As(err, &se) {
		t.Fatalf("want a SendError, got %v", err)
	}
	got1 := len(e.hub.got(p))
	if got1 == 0 || got1 >= len(all) {
		t.Fatalf("first batch: %d lines", got1)
	}
	// The worker restarts (the state was saved after the first batch's ack).
	e.hub.fail = nil
	s2 := e.syncer(func(o *Options) { o.BatchBytes = 16 << 10 })
	if err := e.scan(s2); err != nil {
		t.Fatal(err)
	}
	wantLines(t, e.hub.got(p), all)
	if e.hub.dups != 0 {
		t.Fatalf("%d duplicates", e.hub.dups)
	}
	// Losing the state file entirely re-sends everything: the hub's keys keep it single.
	os.Remove(e.state)
	s3 := e.syncer(nil)
	if err := e.scan(s3); err != nil {
		t.Fatal(err)
	}
	wantLines(t, e.hub.got(p), all)
	if e.hub.dups != len(all) {
		t.Fatalf("dups after state loss: %d", e.hub.dups)
	}
}

func TestSlowHubBackpressure(t *testing.T) {
	e := newEnv(t)
	for i, sid := range []string{sidA, sidB} {
		var ls []string
		for j := 0; j < 60; j++ {
			ls = append(ls, line(sid, j, strings.Repeat("y", 1000+i)))
		}
		e.write(e.path("-work-app", sid), ls, true)
	}
	e.hub.delay = 20 * time.Millisecond
	s := e.syncer(func(o *Options) { o.BatchBytes = 8 << 10; o.BytesPerSec = 200 << 10 })
	start := time.Now()
	if err := e.scan(s); err != nil {
		t.Fatal(err)
	}
	if e.hub.maxInFl.Load() != 1 {
		t.Fatalf("batches overlapped: %d in flight", e.hub.maxInFl.Load())
	}
	if e.hub.maxBatch > 8<<10 {
		t.Fatalf("batch of %d bytes over the 8 KiB bound", e.hub.maxBatch)
	}
	// ~120 KB at 200 KB/s: the rate limit makes it take a while.
	if d := time.Since(start); d < 400*time.Millisecond {
		t.Fatalf("finished in %s; the rate limit did not hold", d)
	}
	if st := s.Status(); st.Tracked != 2 || st.Pending != 0 || st.Backlog != 0 || st.Shipped == 0 {
		t.Fatalf("status: %+v", st)
	}
}

func TestIncludeExcludeBackfillAndDefer(t *testing.T) {
	e := newEnv(t)
	secret := e.path("-work-secret", sidA)
	e.write(secret, []string{strings.Replace(line(sidA, 0, "x"), "/work/app", "/work/secret", 1)}, true)
	old := e.path("-work-app", sidB)
	e.write(old, lines(sidB, 0, 3), true)
	past := time.Now().AddDate(0, 0, -40)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	third := "aaaaaaaa-bbbb-4ccc-addd-eeeeeeeeeeee"
	live := e.path("-work-app", third)
	e.write(live, lines(third, 0, 2), true)
	deferred := true
	s := e.syncer(func(o *Options) {
		o.Exclude = []string{"/work/secret"}
		o.BackfillDays = 30
		o.Defer = func(id string, isNew bool) bool { return deferred && id == third }
	})
	if err := e.scan(s); err != nil {
		t.Fatal(err)
	}
	if len(e.hub.got(secret)) != 0 || len(e.hub.got(old)) != 0 || len(e.hub.got(live)) != 0 {
		t.Fatalf("shipped too much: %d %d %d", len(e.hub.got(secret)), len(e.hub.got(old)), len(e.hub.got(live)))
	}
	st := s.Status()
	if st.Excluded != 1 || st.Skipped != 1 || st.Deferred != 1 {
		t.Fatalf("status: %+v", st)
	}
	// The old file grows: only the new line goes. The live session ends: all of it goes.
	e.appendRaw(old, line(sidB, 3, "new")+"\n")
	deferred = false
	if err := e.scan(s); err != nil {
		t.Fatal(err)
	}
	wantLines(t, e.hub.got(old), []string{line(sidB, 3, "new")})
	wantLines(t, e.hub.got(live), lines(third, 0, 2))

	for _, c := range []struct {
		pat, cwd, path string
		want           bool
	}{
		{"/work/secret", "/work/secret/sub", "", true},
		{"/work/secret/**", "/work/secret", "", true},
		{"/work/sec", "/work/secret", "", false},
		{"/work/*/tmp", "/work/app/tmp", "", true},
		{"/home/me/.claude/projects/-work-x", "", "/home/me/.claude/projects/-work-x/a.jsonl", true},
	} {
		if got := Match(c.pat, c.cwd, c.path); got != c.want {
			t.Errorf("Match(%q, %q, %q) = %v", c.pat, c.cwd, c.path, got)
		}
	}
}

func TestSyntheticLinesParse(t *testing.T) {
	ls := SyntheticLines(SynthOptions{Seed: 1, SessionID: sidA, CWD: "/work/app", Start: time.Now(), Turns: 5, Title: "synthetic"})
	var human, keys int
	seen := map[string]bool{}
	for _, l := range ls {
		e := history.ParseEntry([]byte(l))
		if !e.Valid {
			t.Fatalf("invalid line %s", l[:80])
		}
		if e.Human {
			human++
		}
		k := string(history.Key(sidA, []byte(l), e))
		if !seen[k] {
			keys++
		}
		seen[k] = true
	}
	if human != 5 || keys != len(ls) {
		t.Fatalf("human %d, distinct keys %d of %d", human, keys, len(ls))
	}
}
