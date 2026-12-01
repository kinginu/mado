package kb

import (
	"context"
	"slices"
	"testing"
)

// TestEditionMetrics measures the editions of the grown fixture map ca in both
// arrangements: grow-only moves nothing and clears the flags; the conservative
// edition keeps sides, each topic's lane and every sibling order.
func TestEditionMetrics(t *testing.T) {
	for _, arr := range []string{ArrangeHybrid, ArrangeBlocks} {
		gr, err := FixtureGrowth("ca", arr)
		if err != nil {
			t.Fatal(err)
		}
		last := gr.Steps[len(gr.Steps)-1]
		m := *last.Tree.Map
		m.Layout = gr.Params.JSON()
		tree := *last.Tree
		tree.Map = &m
		other := ArrangeBlocks
		if arr == ArrangeBlocks {
			other = ArrangeHybrid
		}
		for _, k := range []struct{ arr, kind string }{{arr, EditionGrowOnly}, {arr, EditionConservative}, {other, EditionConservative}} {
			ed, err := GridLayouter{}.EditionKind(context.Background(), &tree, last.After, k.arr, k.kind)
			if err != nil {
				t.Fatal(err)
			}
			st := StabilityDetail(last.After, ed, gr.Params)
			t.Logf("%s -> %s %s: moved %d/%d, mean %.2f max %.1f row-equivalents (rows max %d, lanes max %d), violations %d (x %d, y %d)",
				arr, k.arr, k.kind, st.Moved, st.Common, st.MeanDisplacement, st.MaxDisplacement, st.MaxRows, st.MaxLanes, st.OrderViolations, st.XFlips, st.YFlips)
			et := tree
			em := m
			em.Arrangement = k.arr
			et.Map = &em
			if bad := checkLayout(&et, ed); len(bad) > 0 {
				t.Errorf("%s -> %s %s: %v", arr, k.arr, k.kind, bad)
			}
			switch {
			case k.kind == EditionGrowOnly && (st.Moved != 0 || st.OrderViolations != 0):
				t.Errorf("grow-only moved %d", st.Moved)
			case k.kind == EditionConservative && k.arr == arr && (st.XFlips != 0 || st.MaxLanes != 0 || st.Moved == 0):
				t.Errorf("conservative %s: %+v", arr, st.Metrics)
			}
			if k.kind == EditionGrowOnly {
				for _, r := range ed.Regions {
					if r.Overflow {
						t.Errorf("grow-only left %s flagged", r.Region)
					}
				}
			}
		}
	}
}

// TestOverflowAndReserve: vm runs out in session 1 and extends (flagged) without
// moving anything; a child list reserving more than its parent's expect is laid out
// with the larger and reported.
func TestOverflowAndReserve(t *testing.T) {
	for _, arr := range []string{ArrangeHybrid, ArrangeBlocks} {
		gr, err := FixtureGrowth("ca", arr)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range gr.Steps {
			if s.Item != "vm-pagesize" {
				continue
			}
			if len(s.Events) == 0 || StabilityDetail(s.Before, s.After, gr.Params).Moved != 0 {
				t.Fatalf("%s: vm-pagesize %v", arr, s.Events)
			}
			for _, r := range s.After.Regions {
				if r.Overflow != (r.Region == "vm") {
					t.Fatalf("%s: region %s overflow %v", arr, r.Region, r.Overflow)
				}
			}
			ov, _ := GridLayouter{}.Overflow(context.Background(), s.Tree, s.After)
			if len(ov) != 1 || ov[0] != "vm" {
				t.Fatalf("%s: overflow %v", arr, ov)
			}
		}
		last := gr.Steps[len(gr.Steps)-1]
		d, _ := Diagnose(last.Tree, last.After)
		if !slices.ContainsFunc(d.Reserve, func(r ReserveIssue) bool { return r.Item == "ilp" && r.Children == 22 && r.Expect == 21 }) {
			t.Fatalf("%s reserve %+v", arr, d.Reserve)
		}
		tr := newLTree(last.Tree)
		if tr.slack("ilp") != 0 {
			t.Fatalf("ilp slack %d", tr.slack("ilp"))
		}
	}
}
