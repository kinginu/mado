package kb

import (
	"context"
	"fmt"
	"slices"
)

// The fixture maps laid out (DESIGN §33.13): map ca is laid out from its session-0
// placements and grown by replaying the mock-up's growth sessions as insertions, so
// that the stored result shows growth and overflow; map os is laid out at once.

// fixturePlan is the mock-up's territory plan for map ca (hybrid.js PLAN).
var fixturePlan = map[string]map[string]RegionPlan{
	"ca": {
		"perf":   {Side: "top", Shape: []float64{0.6, 1}},
		"pipe":   {Side: "left", Ord: 0, Shape: []float64{1, 1, 1}},
		"branch": {Side: "left", Ord: 1, Shape: []float64{1, 0.7}},
		"ilp":    {Side: "left", Ord: 2, Shape: []float64{1, 0.55}},
		"cache":  {Side: "right", Ord: 0, Shape: []float64{1, 0.6}},
		"vm":     {Side: "right", Ord: 1, Shape: []float64{1, 0.85}},
		"ms":     {Side: "right", Ord: 2, Shape: []float64{1, 0.7}},
		"mp":     {Side: "bottom", Shape: []float64{1, 0.75}},
	},
}

// GrowthStep is one insertion of a replayed growth script.
type GrowthStep struct {
	Session int
	Item    string
	Tree    *MapTree
	Before  *Layout
	After   *Layout
	Events  []string
}

// Growth is a fixture map laid out at session 0 and grown insertion by insertion.
type Growth struct {
	Params  GridParams
	Initial *Layout
	Base    *MapTree
	Steps   []GrowthStep
	// Sessions[s] is the layout at the end of session s (0 = the initial one).
	Sessions []*Layout
}

// treeOf builds a MapTree of the fixture map holding the placements in present, with
// sibling order taken from the final order.
func treeOf(m *Map, specs []PlacementSpec, present map[string]bool) *MapTree {
	t := &MapTree{Map: m, Placements: []Placement{}, Links: []Link{}, Regions: []Region{}}
	ord := map[string]int{}
	for _, sp := range specs {
		if !present[sp.ItemID] {
			continue
		}
		t.Placements = append(t.Placements, Placement{MapID: m.ID, ItemID: sp.ItemID, Parent: sp.Parent, Ord: ord[sp.Parent],
			Group: sp.Group, AxisJa: sp.AxisJa, AxisEn: sp.AxisEn, TraitJa: sp.TraitJa, TraitEn: sp.TraitEn, Expect: sp.Expect})
		ord[sp.Parent]++
	}
	return t
}

// FixtureGrowth replays the growth of fixture map mapID in the given arrangement.
func FixtureGrowth(mapID, arrangement string) (*Growth, error) {
	fx, err := Fixtures()
	if err != nil {
		return nil, err
	}
	items := map[string]Item{}
	for _, it := range fx.Items {
		items[it.ID] = it
	}
	for _, fm := range fx.Maps {
		if fm.ID != mapID {
			continue
		}
		m := fm.Map
		m.Arrangement = arrangement
		var specs []PlacementSpec
		present := map[string]bool{}
		type add struct {
			s  int
			id string
		}
		var adds []add
		for _, p := range fm.Placements {
			sp := p.PlacementSpec
			if sp.Group == "" {
				sp.Group = GroupPlain
			}
			specs = append(specs, sp)
			if p.Session == 0 {
				present[sp.ItemID] = true
			} else {
				adds = append(adds, add{p.Session, sp.ItemID})
			}
		}
		slices.SortStableFunc(adds, func(a, b add) int { return a.s - b.s })
		all := map[string]bool{}
		for _, sp := range specs {
			all[sp.ItemID] = true
		}
		p := NewGridParams(treeOf(&m, specs, all), items)
		p.Plan = fixturePlan[mapID]
		m.Layout = p.JSON()
		gr := &Growth{Base: treeOf(&m, specs, present)}
		l, params := InitialWithParams(gr.Base)
		m.Layout = params.JSON()
		gr.Params, gr.Initial = params, l
		maxS := 0
		for _, a := range adds {
			maxS = max(maxS, a.s)
		}
		gr.Sessions = make([]*Layout, maxS+1)
		gr.Sessions[0] = l
		cur := l
		for _, a := range adds {
			present[a.id] = true
			t := treeOf(&m, specs, present)
			after, ev, err := PlaceEvents(t, cur, a.id)
			if err != nil {
				return nil, fmt.Errorf("session %d %s: %w", a.s, a.id, err)
			}
			gr.Steps = append(gr.Steps, GrowthStep{Session: a.s, Item: a.id, Tree: t, Before: cur, After: after, Events: ev})
			cur = after
			gr.Sessions[a.s] = cur
		}
		for s := 1; s <= maxS; s++ {
			if gr.Sessions[s] == nil {
				gr.Sessions[s] = gr.Sessions[s-1]
			}
		}
		return gr, nil
	}
	return nil, notFoundf("no fixture map %s", mapID)
}

// LayOutFixtures lays out and freezes the fixture maps of user's knowledge base
// (after LoadFixtures): ca replayed through its growth sessions, os laid out at
// once; each frozen at edition 1 with its parameters stored.
func LayOutFixtures(ctx context.Context, st *Store, user string) error {
	for _, id := range []string{"ca", "os"} {
		t, err := st.Tree(ctx, user, id)
		if err != nil {
			return err
		}
		var l *Layout
		var params GridParams
		if id == "ca" {
			gr, err := FixtureGrowth(id, arrangementOf(t))
			if err != nil {
				return err
			}
			l, params = gr.Sessions[len(gr.Sessions)-1], gr.Params
		} else {
			items, err := st.mapItems(ctx, user, t)
			if err != nil {
				return err
			}
			params = NewGridParams(t, items)
			t.Map.Layout = params.JSON()
			l, params = InitialWithParams(t)
		}
		if err := st.SetLayoutParams(ctx, user, id, params.JSON()); err != nil {
			return err
		}
		if err := st.SetLayout(ctx, user, id, l); err != nil {
			return err
		}
		if err := st.Freeze(ctx, user, id); err != nil {
			return err
		}
	}
	return nil
}
