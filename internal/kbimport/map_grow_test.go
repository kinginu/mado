package kbimport

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/kb/kbtest"
)

// bookPlan is a book outline with the given chapters, each with two sections.
func bookPlan(chapters ...string) (*Batch, []string) {
	root := kb.OutlineNode{ID: "bk", Ja: "本", En: "Book"}
	items := []kb.Item{{ID: "bk", Ja: "本", En: "Book"}}
	var order []string
	for _, c := range chapters {
		cn := kb.OutlineNode{ID: "bk-" + c}
		items = append(items, kb.Item{ID: cn.ID, Ja: "章" + c, En: "Chapter " + c})
		order = append(order, cn.ID)
		for _, s := range []string{"a", "b"} {
			id := "bk-" + c + s
			items = append(items, kb.Item{ID: id, Ja: "節" + c + s, En: "Section " + c + s})
			cn.Children = append(cn.Children, kb.OutlineNode{ID: id})
		}
		root.Children = append(root.Children, cn)
	}
	return &Batch{Kind: "latex", Source: "latex:BK", Items: items,
		Maps: []MapPlan{{ID: "bk-import", TitleJa: "BK（取り込み下書き）", TitleEn: "BK (imported draft)", Root: root}}}, order
}

func applyPlan(t *testing.T, st *kb.Store, b *Batch) *Report {
	t.Helper()
	rep := newReport("latex", b.Source, false)
	if err := Apply(context.Background(), Env{Store: st, User: kbtest.User}, b, rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Maps) != 1 {
		t.Fatalf("maps %+v", rep.Maps)
	}
	return rep
}

func childrenOf(t *testing.T, st *kb.Store, parent string) []string {
	t.Helper()
	tr, err := st.Tree(context.Background(), kbtest.User, "bk-import")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range tr.Placements {
		if p.Parent == parent {
			out = append(out, p.ItemID)
		}
	}
	return out
}

// TestDraftMapGrows imports one chapter, then the whole book: the importer's draft map
// gains the missing chapters in planned order; a re-import adds nothing.
func TestDraftMapGrows(t *testing.T) {
	st := openStore(t)
	one, _ := bookPlan("02")
	if rep := applyPlan(t, st, one); rep.Maps[0].Status != StatusCreated || rep.Maps[0].Nodes != 4 {
		t.Fatalf("first import %+v", rep.Maps[0])
	}
	all, order := bookPlan("01", "02", "10")
	rep := applyPlan(t, st, all)
	if m := rep.Maps[0]; m.Status != StatusUpdated || m.Added != 6 || m.Nodes != 10 || m.ID != "bk-import" {
		t.Fatalf("full import %+v", m)
	}
	if !strings.Contains(rep.Text(), "updated: 6 nodes added") {
		t.Errorf("text report:\n%s", rep.Text())
	}
	if got := childrenOf(t, st, "bk"); !slices.Equal(got, order) {
		t.Errorf("chapters %v, want %v", got, order)
	}
	if got := childrenOf(t, st, "bk-10"); !slices.Equal(got, []string{"bk-10a", "bk-10b"}) {
		t.Errorf("sections of 10: %v", got)
	}
	if rep := applyPlan(t, st, all); rep.Maps[0].Status != StatusUnchanged || rep.Maps[0].Added != 0 {
		t.Errorf("re-import %+v", rep.Maps[0])
	}
}

// TestDraftMapEditedIsKept: once the person changed the map, a larger plan leaves it
// alone and the report says so.
func TestDraftMapEditedIsKept(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	one, _ := bookPlan("01")
	applyPlan(t, st, one)
	if _, err := st.ApplyStructure(ctx, kbtest.User, "bk-import", []kb.StructureOp{{Op: kb.OpRemove, Item: "bk-01b"}},
		kb.Author{Kind: kb.ActorPerson}); err != nil {
		t.Fatal(err)
	}
	all, _ := bookPlan("01", "02")
	rep := applyPlan(t, st, all)
	if m := rep.Maps[0]; m.Status != StatusConflicted || m.Added != 0 || !strings.Contains(m.Conflict, "edited since the import") {
		t.Fatalf("edited map %+v", m)
	}
	if !strings.Contains(rep.Text(), "conflicted: edited since the import") {
		t.Errorf("text report:\n%s", rep.Text())
	}
	if got := childrenOf(t, st, "bk"); !slices.Equal(got, []string{"bk-01"}) {
		t.Errorf("map changed: %v", got)
	}
}

// TestDraftMapFrozenIsKept: a map frozen since the import is not grown.
func TestDraftMapFrozenIsKept(t *testing.T) {
	st := openStore(t)
	one, _ := bookPlan("01")
	applyPlan(t, st, one)
	if err := st.Freeze(context.Background(), kbtest.User, "bk-import"); err != nil {
		t.Fatal(err)
	}
	all, _ := bookPlan("01", "02")
	if m := applyPlan(t, st, all).Maps[0]; m.Status != StatusConflicted || !strings.Contains(m.Conflict, "frozen") {
		t.Fatalf("frozen map %+v", m)
	}
}

// TestDraftMapLegacyRow: a mapping row from before fingerprints falls back to the map's
// events; the importer's own events do not count as an edit.
func TestDraftMapLegacyRow(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	one, _ := bookPlan("01")
	applyPlan(t, st, one)
	if _, err := st.DB.ExecContext(ctx, `UPDATE kbimport_maps SET fingerprint=''`); err != nil {
		t.Fatal(err)
	}
	all, _ := bookPlan("01", "02")
	if m := applyPlan(t, st, all).Maps[0]; m.Status != StatusUpdated || m.Added != 3 {
		t.Fatalf("legacy untouched %+v", m)
	}
	if _, err := st.DB.ExecContext(ctx, `UPDATE kbimport_maps SET fingerprint=''`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplyStructure(ctx, kbtest.User, "bk-import", []kb.StructureOp{{Op: kb.OpMove, Item: "bk-02", Parent: "bk", At: new(int)}},
		kb.Author{Kind: kb.ActorPerson}); err != nil {
		t.Fatal(err)
	}
	more, _ := bookPlan("01", "02", "03")
	if m := applyPlan(t, st, more).Maps[0]; m.Status != StatusConflicted {
		t.Fatalf("legacy edited %+v", m)
	}
}
