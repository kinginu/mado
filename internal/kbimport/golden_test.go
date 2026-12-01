package kbimport

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/kb/kbtest"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// checkGolden compares every stored page of a report with testdata/golden/<set>/<id>.html.
func checkGolden(t *testing.T, st *kb.Store, rep *Report, set string) {
	t.Helper()
	dir := filepath.Join("testdata", "golden", set)
	if *update {
		os.RemoveAll(dir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, pr := range rep.Pages {
		p, err := st.Page(context.Background(), kbtest.User, pr.ID)
		if err != nil {
			t.Errorf("%s: %v", pr.ID, err)
			continue
		}
		file := filepath.Join(dir, pr.ID+".html")
		if *update {
			if err := os.WriteFile(file, []byte(p.HTML), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(file)
		if err != nil {
			t.Errorf("%s: no golden file (run with -update)", pr.ID)
			continue
		}
		if string(want) != p.HTML {
			t.Errorf("%s differs from %s:\n%s", pr.ID, file, p.HTML)
		}
	}
}
