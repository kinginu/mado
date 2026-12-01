package kbimport

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/kb/kbtest"
)

// TestRealBook converts a lecture-notes book copied to KBIMPORT_BOOK (a scratch
// copy, never the repository) into a scratch store; KBIMPORT_TEX=1 compiles figures.
func TestRealBook(t *testing.T) {
	dir := os.Getenv("KBIMPORT_BOOK")
	if dir == "" {
		t.Skip("set KBIMPORT_BOOK to a scratch copy of a lecture-notes book")
	}
	st := openStore(t)
	rep := newReport("latex", "", false)
	opt := LatexOptions{Map: true, Figures: os.Getenv("KBIMPORT_TEX") != "", English: os.Getenv("KBIMPORT_EN") != "",
		Compiler: Compiler{Image: DefaultTeXImage, Scratch: t.TempDir(), Jobs: 8}}
	b, err := ConvertLatex(context.Background(), os.DirFS(dir), opt, rep)
	if err != nil {
		t.Fatal(err)
	}
	rep.Source = b.Source
	if err := Apply(context.Background(), Env{Store: st, Files: memFiles{st}, User: kbtest.User}, b, rep); err != nil {
		t.Fatal(err)
	}
	text := rep.Text()
	if i := strings.Index(text, "approximations:"); i > 0 && os.Getenv("KBIMPORT_DUMP") == "" {
		text = text[:i]
	}
	t.Log(text)
	if d := os.Getenv("KBIMPORT_DUMP"); d != "" {
		for _, p := range rep.Pages {
			if pg, err := st.Page(context.Background(), kbtest.User, p.ID); err == nil {
				_ = os.WriteFile(d+"/"+p.ID+".html", []byte(pg.HTML), 0o644)
			}
		}
	}
	for _, p := range rep.Pages {
		if p.Status != StatusCreated {
			t.Errorf("%s: %s %s", p.Key, p.Status, p.Error)
		}
	}
}
