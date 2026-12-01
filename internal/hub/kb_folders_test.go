package hub

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/kb"
)

// TestKBFoldersNaturalOrder: the home tree's routes list numbered folders and pages
// by number (2 before 10) and mark an imported chapter folder.
func TestKBFoldersNaturalOrder(t *testing.T) {
	x, sub := newKBHub(t)
	st := x.store.KBStore()
	html := fixtureHTML(t, "tlb")
	imp := kb.Author{Kind: kb.ActorImport, SessionID: "import-1"}
	for _, c := range []struct{ id, path string }{{"n10", "本/10-分岐/00 概要"}, {"n2", "本/2-性能/00 概要"},
		{"n2b", "本/2-性能/10 後"}, {"n2a", "本/2-性能/9 前"}} {
		if _, err := st.CreatePage(context.Background(), sub, kb.NewPage{ID: c.id, Path: c.path, HTML: html}, imp); err != nil {
			t.Fatal(err)
		}
	}
	var folders struct{ Folders []kb.Folder }
	if code := x.getJSON(t, "/api/kb/folders", &folders); code != 200 {
		t.Fatalf("folders %d", code)
	}
	var got []string
	for _, f := range folders.Folders {
		if strings.HasPrefix(f.Path, "本/") {
			got = append(got, f.Path)
			if f.Imported != f.Total || f.Num == "" {
				t.Errorf("folder %+v", f)
			}
		}
	}
	if want := []string{"本/2-性能", "本/10-分岐"}; !slices.Equal(got, want) {
		t.Errorf("folders %q, want %q", got, want)
	}
	var list struct{ Pages []kb.Page }
	if code := x.getJSON(t, "/api/kb/pages?prefix=本", &list); code != 200 {
		t.Fatalf("pages %d", code)
	}
	var ids []string
	for _, p := range list.Pages {
		ids = append(ids, p.ID)
	}
	if want := []string{"n2", "n2a", "n2b", "n10"}; !slices.Equal(ids, want) {
		t.Errorf("pages %q, want %q", ids, want)
	}
}
