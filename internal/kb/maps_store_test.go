package kb_test

import (
	"context"
	"errors"
	"testing"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/kb/kbtest"
)

func laidOut(t *testing.T) *kb.Store {
	t.Helper()
	st := kbtest.WithFixtures(t)
	if err := kb.LayOutFixtures(context.Background(), st, kbtest.User); err != nil {
		t.Fatal(err)
	}
	return st
}

func person() kb.Author { return kb.Author{Kind: kb.ActorPerson} }

func ptr[T any](v T) *T { return &v }

func TestLayOutFixtures(t *testing.T) {
	st := laidOut(t)
	ctx := context.Background()
	for _, id := range []string{"ca", "os"} {
		m, _ := st.Map(ctx, kbtest.User, id)
		if m.State != kb.MapFrozen || m.Edition != 1 {
			t.Fatalf("%s %+v", id, m)
		}
		v, err := st.MapView(ctx, kbtest.User, id, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(v.Diagnostics.Unplaced) != 0 || len(v.Diagnostics.Overlaps) != 0 || v.Grid.LaneWidth == 0 || len(v.Items) != len(v.Placements) {
			t.Fatalf("%s view %+v", id, v.Diagnostics)
		}
		es, _ := st.EditionViews(ctx, kbtest.User, id)
		if len(es) != 1 || es[0].State != kb.EditionAdopted || es[0].Edition.Edition != 1 {
			t.Fatalf("%s editions %+v", id, es)
		}
	}
	v, _ := st.MapView(ctx, kbtest.User, "ca", "", 0)
	if !v.Diagnostics.OverLimit || len(v.Warnings) == 0 {
		t.Fatalf("ca has 155 nodes: %+v", v.Diagnostics)
	}
	var vm, ilp bool
	for _, r := range v.Diagnostics.Regions {
		vm = vm || (r.Region == "vm" && r.Level == "over" && r.Overflow)
	}
	for _, ri := range v.Diagnostics.Reserve {
		ilp = ilp || (ri.Item == "ilp" && ri.Children == 22 && ri.Expect == 21)
	}
	if !vm || !ilp {
		t.Fatalf("vm overflow %v, ilp reserve %v: %+v", vm, ilp, v.Diagnostics)
	}
	n := v.Nodes["vm-tlb"]
	if !n.HasPage || n.PageID != "tlb" || n.Links == 0 || n.Level == "" {
		t.Fatalf("node %+v", n)
	}
	sub, _ := st.MapView(ctx, kbtest.User, "ca", "vm", 1)
	if len(sub.Placements) != 7 || len(sub.Regions) != 1 {
		t.Fatalf("subtree %d %d", len(sub.Placements), len(sub.Regions))
	}
}

func TestStructureOpsFrozen(t *testing.T) {
	st := laidOut(t)
	ctx := context.Background()
	u := kbtest.User
	// A sibling in the middle of a list moves the later ones down one row.
	res, err := st.ApplyStructure(ctx, u, "ca", []kb.StructureOp{{Op: kb.OpInsert, Item: "bp-local", Parent: "bp-dir", At: ptr(1),
		New: &kb.Item{Ja: "局所予測器", En: "Local predictor"}}}, person())
	if err != nil {
		t.Fatal(err)
	}
	if res.Metrics.OrderViolations != 0 || res.Metrics.MaxRows > 1 || res.Metrics.Moved < 2 || res.Metrics.MaxLanes != 0 {
		t.Fatalf("metrics %+v", res.Metrics)
	}
	p, _ := st.Placement(ctx, u, "ca", "bp-local")
	if p.Row == nil || p.Ord != 1 {
		t.Fatalf("placement %+v", p)
	}
	if it, _ := st.Item(ctx, u, "bp-local"); it == nil || it.HomeMap != "ca" {
		t.Fatalf("item %+v", it)
	}
	if evs, _ := st.MapEvents(ctx, u, "ca"); len(evs) == 0 || evs[len(evs)-1].Kind != kb.EventEdited {
		t.Fatalf("events %+v", evs)
	}
	// A trade-off keeps its two sides.
	if _, err := st.ApplyStructure(ctx, u, "ca", []kb.StructureOp{{Op: kb.OpInsert, Item: "c-amat", Parent: "c-write"}}, person()); err == nil {
		t.Fatal("third side accepted")
	}
	// All or nothing: the second change fails, so the first is not stored.
	_, err = st.ApplyStructure(ctx, u, "ca", []kb.StructureOp{
		{Op: kb.OpInsert, Item: "x-one", Parent: "perf", New: &kb.Item{Ja: "一"}},
		{Op: kb.OpMove, Item: "ca", Parent: "perf"}}, person())
	if err == nil {
		t.Fatal("moving the root accepted")
	}
	if _, err := st.Placement(ctx, u, "ca", "x-one"); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("partial change stored: %v", err)
	}
	if _, err := st.Item(ctx, u, "x-one"); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("item of a failed change stored: %v", err)
	}
	// Move, regroup, reorder, link, unlink, remove.
	ops := []kb.StructureOp{
		{Op: kb.OpMove, Item: "perf-amdahl", Parent: "perf-ironlaw"},
		{Op: kb.OpGroup, Item: "perf-bench", Group: ptr(kb.GroupSequence), Expect: ptr(6)},
		{Op: kb.OpReorder, Parent: "pipe-hazards", Order: []string{"pipe-forward", "pipe-stall", "pipe-flush"}},
		{Op: kb.OpLink, Item: "perf-amdahl", To: "mp-coherence", Ja: "並列化の限界"},
		{Op: kb.OpUnlink, Item: "vm-tlb", To: "c-vipt"},
		{Op: kb.OpRemove, Item: "c-misses", Subtree: true},
	}
	res, err = st.ApplyStructure(ctx, u, "ca", ops, person())
	if err != nil {
		t.Fatal(err)
	}
	tree, _ := st.Tree(ctx, u, "ca")
	byID := map[string]kb.Placement{}
	for _, p := range tree.Placements {
		byID[p.ItemID] = p
	}
	if byID["perf-amdahl"].Parent != "perf-ironlaw" || byID["perf-bench"].Group != kb.GroupSequence || byID["pipe-forward"].Ord != 0 {
		t.Fatalf("tree %+v %+v %+v", byID["perf-amdahl"], byID["perf-bench"], byID["pipe-forward"])
	}
	if _, ok := byID["c-compulsory"]; ok {
		t.Fatal("subtree not removed")
	}
	if !(*byID["pipe-forward"].Row < *byID["pipe-stall"].Row && *byID["pipe-stall"].Row < *byID["pipe-flush"].Row) {
		t.Fatal("reorder not laid out")
	}
	links := map[string]bool{}
	for _, l := range tree.Links {
		links[l.From+">"+l.To] = true
	}
	if !links["perf-amdahl>mp-coherence"] || links["vm-tlb>c-vipt"] {
		t.Fatalf("links %v", links)
	}
	v, _ := st.MapView(ctx, u, "ca", "", 0)
	if len(v.Diagnostics.Overlaps) > 0 || len(v.Diagnostics.Unplaced) > 0 {
		t.Fatalf("diagnostics %+v", v.Diagnostics)
	}
	// Another user sees nothing of it.
	if _, err := st.Tree(ctx, "someone-else", "ca"); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("isolation %v", err)
	}
	if _, err := st.ApplyStructure(ctx, "someone-else", "ca", ops[:1], person()); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("isolation apply %v", err)
	}
}

func TestDraftOutlineFreeze(t *testing.T) {
	st := kbtest.WithFixtures(t)
	ctx := context.Background()
	u := kbtest.User
	outline := kb.OutlineNode{Ja: "ネットワーク", En: "Networks", Expect: 12, Children: []kb.OutlineNode{
		{Ja: "層", En: "Layers", Group: kb.GroupSequence, Expect: 4, Children: []kb.OutlineNode{{Ja: "物理層", En: "Physical"}, {Ja: "リンク層", En: "Link"}}},
		{ID: "vm-tlb"},
		{Ja: "遅延", En: "Latency", Group: kb.GroupTradeoff, AxisJa: "速さ ⇄ 確実さ", Children: []kb.OutlineNode{{En: "UDP"}, {En: "TCP"}}},
	}}
	tree, err := st.CreateMapFromOutline(ctx, u, kb.Map{ID: "net", TitleJa: "ネットワーク"}, outline, person())
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Placements) != 8 || tree.Map.State != kb.MapDraft || tree.Map.RootItem != "networks" {
		t.Fatalf("tree %+v", tree.Map)
	}
	for _, p := range tree.Placements {
		if p.Row == nil {
			t.Fatalf("unplaced %s", p.ItemID)
		}
	}
	if it, _ := st.Item(ctx, u, "vm-tlb"); it.HomeMap != "ca" {
		t.Fatal("reused item changed home")
	}
	// A draft is laid out afresh after a change.
	if _, err := st.ApplyStructure(ctx, u, "net", []kb.StructureOp{{Op: kb.OpInsert, Item: "net-app", Parent: "layers", New: &kb.Item{En: "Application"}}}, person()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Relayout(ctx, u, "net"); err != nil {
		t.Fatal(err)
	}
	if err := st.Freeze(ctx, u, "net"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Relayout(ctx, u, "net"); !errors.Is(err, kb.ErrInUse) {
		t.Fatalf("relayout of a frozen map %v", err)
	}
	if err := st.Unfreeze(ctx, u, "net"); err != nil {
		t.Fatal(err)
	}
	if err := st.Freeze(ctx, u, "net"); err != nil {
		t.Fatal(err)
	}
	m, _ := st.Map(ctx, u, "net")
	es, _ := st.EditionViews(ctx, u, "net")
	if m.Edition != 2 || len(es) != 2 {
		t.Fatalf("refreeze %d %d", m.Edition, len(es))
	}
	// A failed outline leaves no map behind.
	if _, err := st.CreateMapFromOutline(ctx, u, kb.Map{ID: "bad", TitleJa: "x"}, kb.OutlineNode{ID: "no-such-item"}, person()); err == nil {
		t.Fatal("unknown id accepted")
	}
	if _, err := st.Map(ctx, u, "bad"); !errors.Is(err, kb.ErrNotFound) {
		t.Fatal("failed outline left a map")
	}
}

func TestEditions(t *testing.T) {
	st := laidOut(t)
	ctx := context.Background()
	u := kbtest.User
	before, _ := st.Tree(ctx, u, "ca")
	grow, err := st.ProposeLayoutEdition(ctx, u, "ca", "", kb.EditionGrowOnly)
	if err != nil {
		t.Fatal(err)
	}
	if grow.Metrics.Moved != 0 || grow.Metrics.OrderViolations != 0 || grow.Kind != kb.EditionGrowOnly || grow.Current == nil {
		t.Fatalf("grow-only %+v", grow.Metrics)
	}
	for _, r := range grow.Snapshot.Regions {
		if r.Overflow {
			t.Fatalf("grow-only kept the flag of %s", r.Region)
		}
	}
	cons, err := st.ProposeLayoutEdition(ctx, u, "ca", "", kb.EditionConservative)
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.ProposeLayoutEdition(ctx, u, "ca", kb.ArrangeBlocks, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("ca editions: grow-only %+v; conservative %+v; to blocks %+v", grow.Detail.Metrics, cons.Detail, other.Detail.Metrics)
	if cons.Metrics.Moved == 0 || cons.Metrics.Moved > cons.Metrics.Common || cons.Detail.MaxLanes > 1 {
		t.Fatalf("conservative %+v", cons.Detail)
	}
	// Sides, stack order and every sibling order survive the conservative edition.
	side := map[string]string{}
	for _, r := range before.Regions {
		side[r.Region] = r.Side
	}
	for _, r := range cons.Snapshot.Regions {
		if side[r.Region] != r.Side {
			t.Fatalf("region %s changed side", r.Region)
		}
	}
	pos := map[string]kb.Position{}
	for _, p := range cons.Snapshot.Positions {
		pos[p.ItemID] = p
	}
	kids := map[string][]string{}
	for _, p := range before.Placements {
		kids[p.Parent] = append(kids[p.Parent], p.ItemID)
	}
	for par, ks := range kids {
		if par == "" || par == "ca" {
			continue
		}
		for i := 1; i < len(ks); i++ {
			a, b := pos[ks[i-1]], pos[ks[i]]
			if a.Col == b.Col && a.Row > b.Row {
				t.Fatalf("order of %s and %s", ks[i-1], ks[i])
			}
		}
	}
	// Adopting one discards the others; the map takes its positions.
	if err := st.DecideLayoutEdition(ctx, u, "ca", cons.Edition.Edition, true); err != nil {
		t.Fatal(err)
	}
	m, _ := st.Map(ctx, u, "ca")
	if m.Edition != cons.Edition.Edition {
		t.Fatalf("edition %d", m.Edition)
	}
	if err := st.DecideLayoutEdition(ctx, u, "ca", other.Edition.Edition, true); err == nil {
		t.Fatal("a discarded edition adopted")
	}
	after, _ := st.CurrentLayout(ctx, u, "ca")
	if s := (kb.GridLayouter{}).Stability(&cons.Snapshot, after); s.Moved != 0 {
		t.Fatalf("adopted layout differs %+v", s)
	}
	// An edition proposed before a structure change cannot be adopted after it.
	e, _ := st.ProposeLayoutEdition(ctx, u, "ca", "", kb.EditionGrowOnly)
	if _, err := st.ApplyStructure(ctx, u, "ca", []kb.StructureOp{{Op: kb.OpInsert, Item: "x-new", Parent: "perf", New: &kb.Item{Ja: "新"}}}, person()); err != nil {
		t.Fatal(err)
	}
	if err := st.DecideLayoutEdition(ctx, u, "ca", e.Edition.Edition, true); !errors.Is(err, kb.ErrInUse) {
		t.Fatalf("stale edition %v", err)
	}
}

func TestItemContextsAndMerge(t *testing.T) {
	st := laidOut(t)
	ctx := context.Background()
	u := kbtest.User
	cs, err := st.ItemContexts(ctx, u, "vm-fault")
	if err != nil || len(cs) != 2 {
		t.Fatalf("contexts %+v %v", cs, err)
	}
	for _, c := range cs {
		if c.MapID == "os" && (c.Group != kb.GroupSequence || c.Index != 3 || c.Siblings != 3 || len(c.Breadcrumb) != 3 || c.Hue == nil) {
			t.Fatalf("os context %+v", c)
		}
	}
	if _, err := st.MergeItems(ctx, u, "vm-tlb", "os-walk"); !errors.Is(err, kb.ErrInUse) {
		t.Fatalf("merge of a described item %v", err)
	}
	if _, err := st.CreateItem(ctx, u, kb.Item{ID: "walker", Ja: "ページウォーカ"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplyStructure(ctx, u, "ca", []kb.StructureOp{{Op: kb.OpInsert, Item: "walker", Parent: "vm-pt"}}, person()); err != nil {
		t.Fatal(err)
	}
	it, err := st.MergeItems(ctx, u, "walker", "os-walk")
	if err != nil || it.ID != "os-walk" {
		t.Fatalf("merge %v", err)
	}
	if p, err := st.Placement(ctx, u, "ca", "os-walk"); err != nil || p.Parent != "vm-pt" {
		t.Fatalf("merged placement %+v %v", p, err)
	}
	if _, err := st.Item(ctx, u, "walker"); !errors.Is(err, kb.ErrNotFound) {
		t.Fatal("merged item still there")
	}
}
