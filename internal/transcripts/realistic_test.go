package transcripts

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestWriteRealisticConfigDir fills a fake Claude config dir with the realistic corpus
// for a scratch run (progress, priority, line types); only with MADO_REALISTIC_DIR set:
//
//	MADO_REALISTIC_DIR=/tmp/x/claude MADO_REALISTIC_FILES=12 go test -run TestWriteRealisticConfigDir ./internal/transcripts
func TestWriteRealisticConfigDir(t *testing.T) {
	dir := os.Getenv("MADO_REALISTIC_DIR")
	if dir == "" {
		t.Skip("MADO_REALISTIC_DIR not set")
	}
	n, _ := strconv.Atoi(os.Getenv("MADO_REALISTIC_FILES"))
	if n <= 0 {
		n = 8
	}
	r := rand.New(rand.NewSource(11))
	for i := 0; i < n; i++ {
		sid := SynthUUID(r)
		cwd := fmt.Sprintf("/home/demo/work/proj%d", i%3)
		start := time.Now().Add(-time.Duration(n-i) * 20 * time.Hour)
		ls := RealisticLines(RealisticOptions{Seed: int64(500 + i), SessionID: sid, CWD: cwd, Start: start, Lines: 2000})
		path := filepath.Join(dir, "projects", strings.ReplaceAll(cwd, "/", "-"), sid+".jsonl")
		os.MkdirAll(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, []byte(strings.Join(ls, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := start.Add(10 * time.Hour)
		os.Chtimes(path, mt, mt)
	}
	// One file the worker may not read.
	p := filepath.Join(dir, "projects", "-home-demo-work-locked", SynthUUID(r)+".jsonl")
	os.MkdirAll(filepath.Dir(p), 0o700)
	os.WriteFile(p, []byte(`{"type":"user","message":{"content":"locked"}}`+"\n"), 0o000)
}

// TestRealisticCorpusShape checks that the generator reproduces the measured shares
// (DESIGN §34.2) within a few points, and the timestamp irregularities.
func TestRealisticCorpusShape(t *testing.T) {
	counts := map[string]int{}
	var lines, bytes, withTUR, noTS, bigResults, bigTUR, jumps, jumpsHour int
	files, multiCWD := 12, 0
	for f := 0; f < files; f++ {
		ls := RealisticLines(RealisticOptions{Seed: int64(f), SessionID: fmt.Sprintf("%08x-0000-4000-a000-000000000000", f), CWD: "/w/p",
			Start: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Lines: 1800})
		var last time.Time
		cwds := map[string]bool{}
		for _, l := range ls {
			lines++
			bytes += len(l)
			var m map[string]any
			if err := json.Unmarshal([]byte(l), &m); err != nil {
				t.Fatal(err)
			}
			typ, _ := m["type"].(string)
			if c, ok := m["cwd"].(string); ok {
				cwds[c] = true
			}
			_, hasUUID := m["uuid"]
			switch {
			case typ == "attachment" || typ == "custom-title" || typ == "ai-title":
				counts[typ]++
			case !hasUUID:
				counts["bookkeeping"]++
			}
			if tur, ok := m["toolUseResult"]; ok {
				withTUR++
				counts["tool_result"]++
				b, _ := json.Marshal(m["message"])
				tb, _ := json.Marshal(tur)
				if len(b) > 1200 {
					bigResults++
					if len(tb) > 1024 {
						bigTUR++
					}
				}
			}
			ts, _ := m["timestamp"].(string)
			if ts == "" {
				noTS++
				continue
			}
			tt, _ := time.Parse(time.RFC3339Nano, ts)
			if !last.IsZero() && last.Sub(tt) > 5*time.Second {
				jumps++
				if last.Sub(tt) > time.Hour {
					jumpsHour++
				}
			}
			if tt.After(last) {
				last = tt
			}
		}
		if len(cwds) > 1 {
			multiCWD++
		}
	}
	for k, want := range RealisticShares {
		got := float64(counts[k]) / float64(lines)
		t.Logf("%-12s %5.1f %% (measured %5.1f %%)", k, 100*got, 100*want)
		if math.Abs(got-want) > 0.06 {
			t.Errorf("%s share %.3f, want about %.3f", k, got, want)
		}
	}
	t.Logf("%d lines, %.1f MB (%.0f B/line; measured 2180), %.0f %% without a timestamp (measured 31 %%), %d backward jumps over 5 s (%d over an hour), "+
		"%d/%d files with several cwds, %d of %d results over 1 KiB also over 1 KiB in toolUseResult",
		lines, float64(bytes)/1e6, float64(bytes)/float64(lines), 100*float64(noTS)/float64(lines), jumps, jumpsHour, multiCWD, files, bigTUR, bigResults)
	if jumps == 0 || noTS == 0 || withTUR == 0 {
		t.Fatal("no irregularities generated")
	}
}
