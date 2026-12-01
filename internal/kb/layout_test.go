package kb

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"testing"
)

// Layout properties (DESIGN §33.6): one node per cell, every node inside its
// region's lanes, sibling order equal to vertical order, determinism, and growth
// that moves at most one row inside the affected block with no ordering flips.

// checkLayout returns the property violations of a laid-out tree.
func checkLayout(t *MapTree, l *Layout) []string {
	tr := newLTree(t)
	p := ParamsOf(t.Map)
	g := decodeGeo(&p, tr, arrangementOf(t), l)
	var bad []string
	cell := map[[3]int]string{}
	for _, id := range tr.order {
		ps, ok := g.pos[id]
		if !ok {
			bad = append(bad, "unplaced "+id)
			continue
		}
		// A row of a lane holds one node, or one per side of a trade-off pair.
		k := [3]int{ps.Row, ps.Col, 0}
		if side := pairSide(tr, id); side != "" {
			k[2] = g.pos[side].Indent
		}
		if o, dup := cell[k]; dup {
			bad = append(bad, "shared cell "+o+" "+id)
		}
		cell[k] = id
		if tr.n[id].depth >= 2 {
			rg := g.reg[tr.regionOf(id)]
			if rg == nil || g.laneIndex(rg, ps) < 0 {
				bad = append(bad, "outside its region "+id)
			}
		}
	}
	// Cells of different regions never overlap.
	owner := map[[2]int]string{}
	for _, r := range tr.regions() {
		rg := g.reg[r]
		if rg == nil {
			bad = append(bad, "no region row "+r)
			continue
		}
		for _, ln := range rg.lanes {
			for row := ln.top; row < ln.bot; row++ {
				k := [2]int{ln.col, row}
				if o, dup := owner[k]; dup && o != r {
					bad = append(bad, fmt.Sprintf("regions %s and %s share cell %v", o, r, k))
				}
				owner[k] = r
			}
		}
	}
	for _, id := range tr.order {
		n := tr.n[id]
		if n.depth < 2 || len(n.kids) < 2 {
			continue
		}
		for i := 1; i < len(n.kids); i++ {
			a, b := g.pos[n.kids[i-1]], g.pos[n.kids[i]]
			if tr.isPair(id) {
				if a.Row != b.Row || a.Indent >= b.Indent {
					bad = append(bad, "pair order "+id)
				}
			} else if a.Row >= b.Row || a.Col != b.Col {
				bad = append(bad, "sibling order "+id)
			}
		}
	}
	return bad
}

// pairSide is the trade-off side id belongs to (the innermost), "" outside pairs.
func pairSide(tr *ltree, id string) string {
	for n := tr.n[id]; n != nil && n.depth >= 3; n = tr.n[n.parent] {
		if tr.isPair(n.parent) {
			return n.id
		}
	}
	return ""
}

func fixtureTree(t *testing.T, mapID, arr string) *MapTree {
	t.Helper()
	gr, err := FixtureGrowth(mapID, arr)
	if err != nil {
		t.Fatal(err)
	}
	if len(gr.Steps) == 0 {
		return gr.Base
	}
	return gr.Steps[len(gr.Steps)-1].Tree
}

// stepOK checks one insertion: no flips, nothing moved more than a row or across
// lanes, and movement inside the inserted node's block unless the block was full.
func stepOK(t *testing.T, s GrowthStep) Stab {
	t.Helper()
	p := ParamsOf(s.Tree.Map)
	st := StabilityDetail(s.Before, s.After, p)
	if st.OrderViolations != 0 || st.MaxRows > 1 || st.MaxLanes != 0 {
		t.Errorf("insert %s (session %d): %+v", s.Item, s.Session, st)
	}
	tr := newLTree(s.Tree)
	topic := tr.topicOf(s.Item)
	for _, id := range st.MovedIDs {
		if topic == "" || !tr.inSubtree(id, topic) {
			if len(s.Events) == 0 && !sameLane(s, id, topic) {
				t.Errorf("insert %s moved %s outside its block", s.Item, id)
			}
		}
	}
	if bad := checkLayout(s.Tree, s.After); len(bad) > 0 {
		t.Errorf("after %s: %v", s.Item, bad)
	}
	return st
}

// sameLane: id is in the lane of topic's block (a full block pushes later blocks of
// its lane down one row, or earlier ones up in a standing lane).
func sameLane(s GrowthStep, id, topic string) bool {
	if topic == "" {
		return false
	}
	var a, b *Position
	for i := range s.Before.Positions {
		if s.Before.Positions[i].ItemID == id {
			a = &s.Before.Positions[i]
		}
		if s.Before.Positions[i].ItemID == topic {
			b = &s.Before.Positions[i]
		}
	}
	tr := newLTree(s.Tree)
	return a != nil && b != nil && a.Col == b.Col && tr.regionOf(id) == tr.regionOf(topic)
}

func TestFixtureGrowth(t *testing.T) {
	for _, arr := range []string{ArrangeHybrid, ArrangeBlocks} {
		for _, id := range []string{"ca", "os"} {
			gr, err := FixtureGrowth(id, arr)
			if err != nil {
				t.Fatal(err)
			}
			if bad := checkLayout(gr.Base, gr.Initial); len(bad) > 0 {
				t.Fatalf("%s %s initial: %v", arr, id, bad)
			}
			per := map[int][]int{}
			for _, s := range gr.Steps {
				st := stepOK(t, s)
				per[s.Session] = append(per[s.Session], st.Moved)
			}
			p := gr.Params
			for s := 1; s < len(gr.Sessions); s++ {
				st := StabilityDetail(gr.Sessions[s-1], gr.Sessions[s], p)
				cum := StabilityDetail(gr.Sessions[0], gr.Sessions[s], p)
				t.Logf("%s %s session %d: moved %d/%d max %d rows, violations %d (x %d, y %d); since 0: moved %d, violations %d",
					arr, id, s, st.Moved, st.Common, st.MaxRows, st.OrderViolations, st.XFlips, st.YFlips, cum.Moved, cum.OrderViolations)
				if st.OrderViolations != 0 || cum.OrderViolations != 0 {
					t.Errorf("%s %s session %d: violations", arr, id, s)
				}
			}
			for _, s := range gr.Steps {
				if len(s.Events) > 0 {
					t.Logf("%s %s s%d %s: %v", arr, id, s.Session, s.Item, s.Events)
				}
			}
		}
	}
}

func TestLayoutDeterministic(t *testing.T) {
	for _, arr := range []string{ArrangeHybrid, ArrangeBlocks} {
		tree := fixtureTree(t, "ca", arr)
		a, _ := InitialWithParams(tree)
		b, _ := InitialWithParams(tree)
		ja, _ := json.Marshal(a)
		jb, _ := json.Marshal(b)
		if string(ja) != string(jb) {
			t.Fatalf("%s: two runs differ", arr)
		}
		if bad := checkLayout(tree, a); len(bad) > 0 {
			t.Fatalf("%s final tree: %v", arr, bad)
		}
	}
}

var _ = context.Background
var _ = rand.New
var _ = slices.Clone[[]int]
