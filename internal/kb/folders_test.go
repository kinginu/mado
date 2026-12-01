package kb_test

import (
	"slices"
	"testing"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/kb/kbtest"
)

func TestComparePaths(t *testing.T) {
	want := []string{
		"講義/CS6290/2-intro",
		"講義/CS6290/02-パイプライン",
		"講義/CS6290/10-分岐",
		"講義/CS6290/Alpha",
		"講義/CS6290/beta",
		"講義/CS6290/かな",
		"講義/CS6290/漢字",
		"講義/cs7295",
		"講義/CS7295/01 x",
		"講義 2",
	}
	got := slices.Clone(want)
	slices.Reverse(got)
	slices.SortFunc(got, kb.ComparePaths)
	if !slices.Equal(got, want) {
		t.Errorf("order\n got %q\nwant %q", got, want)
	}
	if kb.ComparePaths("a/2", "a/10") >= 0 || kb.ComparePaths("a", "a/b") >= 0 || kb.ComparePaths("x", "x") != 0 {
		t.Error("basic comparisons")
	}
}

func TestFoldersNumberedAndImported(t *testing.T) {
	st := kbtest.Open(t)
	for _, c := range []struct {
		id, path string
		a        kb.Author
	}{
		{"p10", "本/10-分岐/00 概要", kb.Author{Kind: kb.ActorImport, SessionID: "import-1"}},
		{"p2", "本/2-性能/00 概要", kb.Author{Kind: kb.ActorImport, SessionID: "import-1"}},
		{"p2b", "本/2-性能/メモ", kb.Author{Kind: kb.ActorPerson}},
		{"own", "本/分岐/メモ", kb.Author{Kind: kb.ActorPerson}},
	} {
		must[*kb.SaveResult](t)(st.CreatePage(ctx, u, kb.NewPage{ID: c.id, Path: c.path, HTML: pageHTML}, c.a))
	}
	fs := must[[]kb.Folder](t)(st.Folders(ctx, u))
	var paths []string
	by := map[string]kb.Folder{}
	for _, f := range fs {
		paths = append(paths, f.Path)
		by[f.Path] = f
	}
	if want := []string{"本", "本/2-性能", "本/10-分岐", "本/分岐"}; !slices.Equal(paths, want) {
		t.Errorf("folders %q, want %q", paths, want)
	}
	if f := by["本/10-分岐"]; f.Num != "10" || f.Title != "分岐" || f.Imported != 1 || f.Total != 1 {
		t.Errorf("imported chapter %+v", f)
	}
	if f := by["本/2-性能"]; f.Imported != 1 || f.Total != 2 {
		t.Errorf("mixed folder %+v", f)
	}
	if f := by["本/分岐"]; f.Num != "" || f.Title != "" || f.Imported != 0 {
		t.Errorf("own folder %+v", f)
	}
}
