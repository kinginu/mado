package kb

import (
	"context"
	"errors"
	"slices"
)

// What a reader may see of the maps (DESIGN §33.19): the visible part of a tree with
// each node's page link and marks, computed with one query per map, not per node.

// VisibleNode is a placement the reader may see. Ask: the branch needs approval, so
// the node is shown alone, without its descendants.
type VisibleNode struct {
	Placement
	Ja, En    string
	Ask       bool
	Kids      []string // visible children in order
	PageID    string   // the readable page or section describing it ("" when none or hidden)
	SectionID string
	Unread    bool
	Level     string
}

// VisibleMap is the part of a map a reader may see, in tree order.
type VisibleMap struct {
	Map   *Map
	Nodes []*VisibleNode
	ByID  map[string]*VisibleNode
	Links []Link // cross-links between visible, non-ask nodes
}

// AccessView decides many subjects for one reader with the rules loaded once and
// page decisions cached.
type AccessView struct {
	S      *Store
	A      Access
	R      Reader
	Rules  []ProviderRule
	pages  map[string]Decision
	labels map[string]map[string]string // map → item → effective branch label
	maps   map[string]*VisibleMap
	open   map[string]bool // "map/item" branches whose ask the owner approved
}

// ApproveBranch opens an ask branch ("map/item") and its subtree for this view, after
// the owner approved it; never still hides.
func (v *AccessView) ApproveBranch(key string) {
	if v.open == nil {
		v.open = map[string]bool{}
	}
	v.open[key] = true
	v.maps = nil // Item's cache of visible parts
}

// NewAccessView loads the reader's provider rules.
func NewAccessView(ctx context.Context, s *Store, a Access, r Reader) (*AccessView, error) {
	rules, err := s.ProviderRules(ctx, r.UserID, "")
	if err != nil {
		return nil, err
	}
	return &AccessView{S: s, A: a, R: r, Rules: rules, pages: map[string]Decision{}, labels: map[string]map[string]string{}}, nil
}

// Page decides a page (cached per view).
func (v *AccessView) Page(ctx context.Context, id string) (Decision, error) {
	if d, ok := v.pages[id]; ok {
		return d, nil
	}
	d, err := v.A.Check(ctx, v.R, Subject{Kind: SubjectPage, PageID: id})
	if err != nil {
		return d, err
	}
	v.pages[id] = d
	return d, nil
}

// RecordType decides a record type.
func (v *AccessView) RecordType(ctx context.Context, typ string) (Decision, error) {
	f, err := v.S.AccessFacts(ctx, v.R.UserID, Subject{Kind: SubjectRecordType, RecordType: typ})
	if err != nil {
		return Decision{Verdict: Deny, Code: ReasonUnknownSubject}, err
	}
	return Decide(v.R.Scope, v.R.Provider, v.Rules, f), nil
}

// branchLabels computes every placement's effective branch label of a tree.
func (v *AccessView) branchLabels(ctx context.Context, t *MapTree) (map[string]string, error) {
	if l, ok := v.labels[t.Map.ID]; ok {
		return l, nil
	}
	own, err := v.S.BranchLabels(ctx, v.R.UserID, t.Map.ID)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, p := range t.Placements { // tree order: the parent is done first
		l := LabelNormal
		if p.Parent != "" {
			l = out[p.Parent]
		}
		if o, ok := own[p.ItemID]; ok {
			l = Stricter(l, o)
		}
		out[p.ItemID] = l
	}
	v.labels[t.Map.ID] = out
	return out, nil
}

// Branch decides one node of a tree.
func (v *AccessView) Branch(ctx context.Context, t *MapTree, item string) (Decision, error) {
	labels, err := v.branchLabels(ctx, t)
	if err != nil {
		return Decision{}, err
	}
	l, ok := labels[item]
	if !ok {
		return Decision{Verdict: Deny, Code: ReasonUnknownSubject, Reason: "not found"}, nil
	}
	return Decide(v.R.Scope, v.R.Provider, v.Rules, Facts{Kind: SubjectBranch, Maps: []string{t.Map.ID}, Label: l,
		LabelFrom: "a branch label on map " + t.Map.ID}), nil
}

// Item reports whether the reader may see an item at all: it is a node of a visible
// map part (an ask node itself, not what lies under it), or (normal scope only) it has
// no placement.
func (v *AccessView) Item(ctx context.Context, item string) (bool, error) {
	ps, err := v.S.ItemPlacements(ctx, v.R.UserID, item)
	if err != nil {
		return false, err
	}
	if len(ps) == 0 {
		return v.R.Scope.Mode == ScopeNormal || v.R.Scope.Mode == "", nil
	}
	for _, p := range ps {
		vm, ok := v.maps[p.MapID]
		if !ok {
			if vm, err = v.Visible(ctx, p.MapID); err != nil {
				return false, err
			}
			if v.maps == nil {
				v.maps = map[string]*VisibleMap{}
			}
			v.maps[p.MapID] = vm
		}
		if vm != nil && vm.ByID[item] != nil {
			return true, nil
		}
	}
	return false, nil
}

// Visible returns the part of a map the reader may see; nil when the whole map is
// hidden (out of scope, or its root never).
func (v *AccessView) Visible(ctx context.Context, mapID string) (*VisibleMap, error) {
	t, err := v.S.Tree(ctx, v.R.UserID, mapID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if d := Decide(v.R.Scope, v.R.Provider, v.Rules, Facts{Kind: SubjectMap, Maps: []string{mapID}, Label: LabelNormal}); d.Verdict == Deny {
		return nil, nil
	}
	items, err := v.S.mapItems(ctx, v.R.UserID, t)
	if err != nil {
		return nil, err
	}
	states, err := v.S.NodeStates(ctx, v.R.UserID, mapID)
	if err != nil {
		return nil, err
	}
	st := map[string]NodeState{}
	for _, n := range states {
		st[n.ItemID] = n
	}
	vm := &VisibleMap{Map: t.Map, ByID: map[string]*VisibleNode{}}
	opened := map[string]bool{}
	for _, p := range t.Placements {
		if p.Parent != "" {
			par := vm.ByID[p.Parent]
			if par == nil || par.Ask {
				continue // under a hidden or ask node
			}
		}
		d, err := v.Branch(ctx, t, p.ItemID)
		if err != nil {
			return nil, err
		}
		if d.Verdict == Deny {
			continue
		}
		if v.open[mapID+"/"+p.ItemID] || opened[p.Parent] {
			opened[p.ItemID] = true
			if d.Verdict == Ask {
				d.Verdict = Allow
			}
		}
		it := items[p.ItemID]
		n := &VisibleNode{Placement: p, Ja: it.Ja, En: it.En, Ask: d.Verdict == Ask, Level: Unrated}
		if s, ok := st[p.ItemID]; ok && !n.Ask {
			n.Level = s.Level
			if s.HasPage {
				pd, err := v.Page(ctx, s.PageID)
				if err != nil {
					return nil, err
				}
				if pd.Verdict != Deny {
					n.PageID, n.SectionID, n.Unread = s.PageID, s.SectionID, s.Unread
				}
			}
		}
		vm.Nodes = append(vm.Nodes, n)
		vm.ByID[p.ItemID] = n
		if par := vm.ByID[p.Parent]; par != nil {
			par.Kids = append(par.Kids, p.ItemID)
		}
	}
	if len(vm.Nodes) == 0 {
		return nil, nil
	}
	for _, l := range t.Links {
		a, b := vm.ByID[l.From], vm.ByID[l.To]
		if a != nil && b != nil && !a.Ask && !b.Ask {
			vm.Links = append(vm.Links, l)
		}
	}
	return vm, nil
}

// VisibleMaps lists the visible maps, most recently changed first.
func (v *AccessView) VisibleMaps(ctx context.Context) ([]*VisibleMap, error) {
	ms, err := v.S.Maps(ctx, v.R.UserID)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(ms, func(a, b Map) int {
		if a.UpdatedAt != b.UpdatedAt {
			if a.UpdatedAt > b.UpdatedAt {
				return -1
			}
			return 1
		}
		return 0
	})
	var out []*VisibleMap
	for _, m := range ms {
		vm, err := v.Visible(ctx, m.ID)
		if err != nil {
			return nil, err
		}
		if vm != nil {
			out = append(out, vm)
		}
	}
	return out, nil
}
