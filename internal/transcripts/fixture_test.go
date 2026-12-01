package transcripts

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestWriteSyntheticConfigDir fills a fake Claude config dir with synthetic
// transcripts for a smoke run of the UI; it only runs with MADO_SYNTH_DIR set:
//
//	MADO_SYNTH_DIR=/tmp/x/claude go test -run TestWriteSyntheticConfigDir ./internal/transcripts
func TestWriteSyntheticConfigDir(t *testing.T) {
	dir := os.Getenv("MADO_SYNTH_DIR")
	if dir == "" {
		t.Skip("MADO_SYNTH_DIR not set")
	}
	r := rand.New(rand.NewSource(7))
	projects := []struct{ cwd, title string }{
		{"/home/demo/work/parser", "Parser: handle nested quotes"},
		{"/home/demo/work/parser", ""},
		{"/home/demo/work/site", "Site: dark mode"},
		{"/home/demo/work/site", ""},
		{"/home/demo/work/infra", "Infra: rotate the backup keys"},
		{"/home/demo/private/notes", "Private notes (excluded)"},
	}
	for i, p := range projects {
		sid := SynthUUID(r)
		start := time.Now().Add(-time.Duration(len(projects)-i) * 26 * time.Hour)
		ls := SyntheticLines(SynthOptions{Seed: int64(i + 10), SessionID: sid, CWD: p.cwd, Start: start, Turns: 4 + i, Title: p.title})
		path := filepath.Join(dir, "projects", strings.ReplaceAll(p.cwd, "/", "-"), sid+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.Join(ls, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := start.Add(time.Duration(len(ls)) * 20 * time.Second)
		os.Chtimes(path, mt, mt)
		fmt.Println(path)
	}
}
