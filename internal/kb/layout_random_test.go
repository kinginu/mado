package kb

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

// Randomised growth: thousands of seeded insertion sequences on random trees, in
// both arrangements.

// randomTree builds a random map: 3 to 7 regions, topics nested up to depth 4 with
// random group kinds and expects that are sometimes too small.
func randomTree(r *rand.Rand, n *int) ([]PlacementSpec, map[string]bool) {
	groups := []string{GroupPlain, GroupAlternatives, GroupSequence, GroupParts, GroupTradeoff}
	var specs []PlacementSpec
	present := map[string]bool{}
	var add func(parent string, depth int)
	add = func(parent string, depth int) {
		*n++
		me := fmt.Sprintf("n%d", *n)
		sp := PlacementSpec{ItemID: me, Parent: parent, Group: groups[r.Intn(len(groups))]}
		if depth == 0 {
			sp.Group = GroupPlain
		}
		specs = append(specs, sp)
		present[me] = true
		i := len(specs) - 1
		k := 0
		switch depth {
		case 0:
			k = 3 + r.Intn(5)
		case 1:
			k = 1 + r.Intn(5)
		case 2, 3:
			if r.Intn(3) > 0 {
				k = r.Intn(4)
			}
		}
		if sp.Group == GroupTradeoff {
			k = min(k, 2)
		}
		for j := 0; j < k; j++ {
			add(me, depth+1)
		}
		desc := len(specs) - 1 - i
		if depth > 0 && r.Intn(4) > 0 {
			specs[i].Expect = max(0, desc+r.Intn(6)-1)
		}
	}
	add("", 0)
	return specs, present
}

// insertRandom adds one new node under a random parent at a random index and returns
// the new id ("" when there is no parent to take it).
func insertRandom(r *rand.Rand, specs []PlacementSpec, present map[string]bool, n *int) ([]PlacementSpec, string) {
	kids := map[string]int{}
	depth := map[string]int{}
	for _, s := range specs {
		if present[s.ItemID] {
			kids[s.Parent]++
			if s.Parent != "" {
				depth[s.ItemID] = depth[s.Parent] + 1
			}
		}
	}
	var cands []PlacementSpec
	for _, s := range specs {
		if present[s.ItemID] && depth[s.ItemID] >= 1 && depth[s.ItemID] <= 4 && !(s.Group == GroupTradeoff && kids[s.ItemID] >= 2) {
			cands = append(cands, s)
		}
	}
	if len(cands) == 0 {
		return specs, ""
	}
	par := cands[r.Intn(len(cands))]
	if depth[par.ItemID] == 1 && r.Intn(3) > 0 {
		par = cands[r.Intn(len(cands))] // new topics are rarer
	}
	*n++
	me := fmt.Sprintf("n%d", *n)
	sp := PlacementSpec{ItemID: me, Parent: par.ItemID, Group: GroupPlain}
	var sib []int
	for i, s := range specs {
		if present[s.ItemID] && s.Parent == par.ItemID {
			sib = append(sib, i)
		}
	}
	at := len(specs)
	if k := r.Intn(len(sib) + 1); par.Group != GroupTradeoff && k < len(sib) {
		at = sib[k]
	}
	specs = slices.Insert(specs, at, sp)
	present[me] = true
	return specs, me
}

func TestRandomGrowth(t *testing.T) {
	seqs, steps := 1500, 15
	if testing.Short() {
		seqs = 200
	}
	for _, arr := range []string{ArrangeHybrid, ArrangeBlocks} {
		r := rand.New(rand.NewSource(20261201))
		var total, inBlock, lanePush, otherRegion, cumViol int
		for q := 0; q < seqs; q++ {
			n := 0
			specs, present := randomTree(r, &n)
			m := &Map{ID: "rnd", Arrangement: arr}
			m.Layout = NewGridParams(treeOf(m, specs, present), nil).JSON()
			base := treeOf(m, specs, present)
			cur, params := InitialWithParams(base)
			m.Layout = params.JSON()
			if bad := checkLayout(base, cur); len(bad) > 0 {
				t.Fatalf("%s seq %d initial: %v", arr, q, bad)
			}
			first := cur
			for k := 0; k < steps; k++ {
				var id string
				if specs, id = insertRandom(r, specs, present, &n); id == "" {
					break
				}
				tree := treeOf(m, specs, present)
				after, ev, err := PlaceEvents(tree, cur, id)
				if err != nil {
					t.Fatalf("%s seq %d insert %s: %v", arr, q, id, err)
				}
				s := GrowthStep{Item: id, Tree: tree, Before: cur, After: after, Events: ev}
				st := StabilityDetail(cur, after, params)
				total++
				if st.OrderViolations != 0 || st.MaxRows > 1 || st.MaxLanes != 0 {
					t.Fatalf("%s seq %d insert %s: %+v %v", arr, q, id, st, ev)
				}
				if bad := checkLayout(tree, after); len(bad) > 0 {
					t.Fatalf("%s seq %d insert %s: %v %v\n%s", arr, q, id, bad, ev, dump(tree, cur, after, id))
				}
				tr := newLTree(tree)
				topic, region := tr.topicOf(id), tr.regionOf(id)
				out, outRegion := false, false
				for _, mv := range st.MovedIDs {
					if topic != "" && tr.inSubtree(mv, topic) {
						continue
					}
					out = true
					if tr.regionOf(mv) != region {
						outRegion = true
					} else if !sameLane(s, mv, topic) {
						t.Fatalf("%s seq %d insert %s (topic %s) moved %s outside its lane: %v %v", arr, q, id, topic, mv, ev, tree.Placements)
					}
				}
				switch {
				case outRegion:
					otherRegion++
					if !slices.ContainsFunc(ev, func(e string) bool { return strings.Contains(e, "moved down one row") }) {
						t.Fatalf("%s seq %d insert %s moved another region without saying so: %v", arr, q, id, ev)
					}
				case out:
					lanePush++
				default:
					inBlock++
				}
				cur = after
			}
			if StabilityDetail(first, cur, params).OrderViolations > 0 {
				cumViol++
			}
		}
		t.Logf("%s: %d insertions: %d inside their block, %d pushed later blocks of their lane one row, %d moved another region one row; %d of %d sequences have cumulative flips",
			arr, total, inBlock, lanePush, otherRegion, cumViol, seqs)
		// The last resort (a lane that cannot grow pushes the regions below it) stays rare.
		if otherRegion*50 > total {
			t.Errorf("%s: other regions moved in %d of %d insertions", arr, otherRegion, total)
		}
	}
}

// dump describes the nodes of id's region with their positions before and after.
func dump(tree *MapTree, before, after *Layout, id string) string {
	tr := newLTree(tree)
	pb, pa := map[string]Position{}, map[string]Position{}
	for _, p := range before.Positions {
		pb[p.ItemID] = p
	}
	for _, p := range after.Positions {
		pa[p.ItemID] = p
	}
	out := fmt.Sprintf("regions %+v\n", after.Regions)
	for _, n := range tr.subtree(tr.regionOf(id)) {
		x := tr.n[n]
		out += fmt.Sprintf("  %s d%d par %s %s e%d kids %v: %v -> %v\n", n, x.depth, x.parent, x.group, x.expect, x.kids, pb[n], pa[n])
	}
	return out
}
