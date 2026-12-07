package kb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// What the map and item views need (DESIGN §33.11, maps-backend notes), maps created
// from an outline, merged items and the editions with their kind and metrics.

// ItemLabel is the part of an item a map draws.
type ItemLabel struct {
	Ja      string `json:"ja"`
	En      string `json:"en"`
	GlossJa string `json:"gloss_ja,omitempty"`
	GlossEn string `json:"gloss_en,omitempty"`
	HomeMap string `json:"home_map,omitempty"`
}

// NodeView is a node's display inputs: the page or section describing it (the first
// link), how many links it has, the unread sections of what it links to, and the
// person's understanding.
type NodeView struct {
	PageID    string `json:"page_id,omitempty"`
	SectionID string `json:"section_id,omitempty"`
	HasPage   bool   `json:"has_page"`
	Links     int    `json:"links"`
	Unread    int    `json:"unread"`
	Level     string `json:"level"`
	// Project maps: the node's status, when and by whom (person or the model) it was set.
	Status   string `json:"status,omitempty"`
	StatusAt int64  `json:"status_at,omitempty"`
	StatusBy string `json:"status_by,omitempty"`
}

// MapView is GET /api/kb/maps/{id}.
type MapView struct {
	Map         *Map                 `json:"map"`
	Kind        string               `json:"kind"` // subject or project
	Placements  []Placement          `json:"placements"`
	Links       []Link               `json:"links"`
	Regions     []Region             `json:"regions"`
	Items       map[string]ItemLabel `json:"items"`
	Nodes       map[string]NodeView  `json:"nodes"`
	Grid        GridParams           `json:"grid"`
	Diagnostics Diagnostics          `json:"diagnostics"`
	Warnings    []string             `json:"warnings"`
	Proposed    []int                `json:"proposed_editions"`
}

// MapView assembles a map's view; root non-empty limits it to that subtree, depth > 0
// to that many levels below it.
func (s *Store) MapView(ctx context.Context, user, mapID, root string, depth int) (*MapView, error) {
	t, err := s.Tree(ctx, user, mapID)
	if err != nil {
		return nil, err
	}
	items, err := s.mapItems(ctx, user, t)
	if err != nil {
		return nil, err
	}
	nodes, err := s.nodeViews(ctx, user, t)
	if err != nil {
		return nil, err
	}
	kind, err := s.MapKind(ctx, user, mapID)
	if err != nil {
		return nil, err
	}
	if kind == MapProject {
		sts, err := s.NodeStatuses(ctx, user, mapID)
		if err != nil {
			return nil, err
		}
		for id, st := range sts {
			n := nodes[id]
			n.Status, n.StatusAt, n.StatusBy = st.Status, st.At, st.ActorKind
			if st.Model != "" {
				n.StatusBy = st.Model
			}
			nodes[id] = n
		}
	}
	l := layoutOf(t, t.Regions)
	d, warn := Diagnose(t, l)
	v := &MapView{Map: t.Map, Kind: kind, Placements: t.Placements, Links: t.Links, Regions: t.Regions, Items: map[string]ItemLabel{},
		Nodes: nodes, Grid: ParamsOf(t.Map), Diagnostics: d, Warnings: warn, Proposed: []int{}}
	if root != "" {
		tr := newLTree(t)
		if tr.n[root] == nil {
			return nil, notFoundf("item %s is not on map %s", root, mapID)
		}
		keep := map[string]bool{}
		base := tr.n[root].depth
		for _, id := range tr.subtree(root) {
			if depth <= 0 || tr.n[id].depth-base <= depth {
				keep[id] = true
			}
		}
		v.Placements = slices.DeleteFunc(slices.Clone(t.Placements), func(p Placement) bool { return !keep[p.ItemID] })
		v.Links = slices.DeleteFunc(slices.Clone(t.Links), func(l Link) bool { return !keep[l.From] && !keep[l.To] })
		v.Regions = slices.DeleteFunc(slices.Clone(t.Regions), func(r Region) bool { return !keep[r.Region] })
		for id := range v.Nodes {
			if !keep[id] {
				delete(v.Nodes, id)
			}
		}
	}
	for _, p := range v.Placements {
		it := items[p.ItemID]
		v.Items[p.ItemID] = ItemLabel{Ja: it.Ja, En: it.En, GlossJa: it.GlossJa, GlossEn: it.GlossEn, HomeMap: it.HomeMap}
	}
	es, err := s.Editions(ctx, user, mapID)
	if err != nil {
		return nil, err
	}
	for _, e := range es {
		if e.State == EditionProposed {
			v.Proposed = append(v.Proposed, e.Edition)
		}
	}
	return v, nil
}

func (s *Store) nodeViews(ctx context.Context, user string, t *MapTree) (map[string]NodeView, error) {
	links, err := s.ItemLinks(ctx, user, "")
	if err != nil {
		return nil, err
	}
	by := map[string][]ItemLink{}
	for _, l := range links {
		by[l.ItemID] = append(by[l.ItemID], l)
	}
	unread, err := s.unreadSet(ctx, user)
	if err != nil {
		return nil, err
	}
	us, err := s.Understandings(ctx, user)
	if err != nil {
		return nil, err
	}
	level := map[string]string{}
	for _, u := range us {
		level[u.ItemID] = u.Level
	}
	out := map[string]NodeView{}
	for _, p := range t.Placements {
		n := NodeView{Level: Unrated}
		if l, ok := level[p.ItemID]; ok {
			n.Level = l
		}
		seen := map[[2]string]bool{}
		for i, l := range by[p.ItemID] {
			if i == 0 {
				n.HasPage, n.PageID, n.SectionID = true, l.PageID, l.SectionID
			}
			n.Links++
			if l.SectionID == "" {
				for sec := range unread[l.PageID] {
					if !seen[[2]string{l.PageID, sec}] {
						seen[[2]string{l.PageID, sec}] = true
						n.Unread++
					}
				}
			} else if unread[l.PageID][l.SectionID] && !seen[[2]string{l.PageID, l.SectionID}] {
				seen[[2]string{l.PageID, l.SectionID}] = true
				n.Unread++
			}
		}
		out[p.ItemID] = n
	}
	return out, nil
}

// OutlineNode is one node of a map created from an outline: an existing item named
// by ID, or a new one with its labels (ID optional: derived from the English label).
type OutlineNode struct {
	ID       string        `json:"id,omitempty"`
	Ja       string        `json:"ja,omitempty"`
	En       string        `json:"en,omitempty"`
	GlossJa  string        `json:"gloss_ja,omitempty"`
	GlossEn  string        `json:"gloss_en,omitempty"`
	Group    string        `json:"group,omitempty"`
	AxisJa   string        `json:"axis_ja,omitempty"`
	AxisEn   string        `json:"axis_en,omitempty"`
	TraitJa  string        `json:"trait_ja,omitempty"`
	TraitEn  string        `json:"trait_en,omitempty"`
	Expect   int           `json:"expect,omitempty"`
	Children []OutlineNode `json:"children,omitempty"`
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// CreateMapFromOutline creates a draft map and its placements in one call: items
// named by id are reused (created with the given labels when missing), nodes without
// an id get a fresh one from their English label. The map is laid out.
func (s *Store) CreateMapFromOutline(ctx context.Context, user string, m Map, root OutlineNode, a Author) (*MapTree, error) {
	if _, err := s.CreateMap(ctx, user, m); err != nil {
		return nil, err
	}
	used := map[string]bool{}
	var ops []StructureOp
	var walk func(n OutlineNode, parent string) error
	walk = func(n OutlineNode, parent string) error {
		id := n.ID
		if id == "" {
			base := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(n.En), "-"), "-")
			if base == "" {
				base = m.ID + "-item"
			}
			if len(base) > 56 {
				base = strings.TrimRight(base[:56], "-")
			}
			id = base
			for i := 2; used[id] || s.itemExists(ctx, user, id); i++ {
				id = fmt.Sprintf("%s-%d", base, i)
			}
		}
		if used[id] {
			return errorf("item %s appears twice in the outline", id)
		}
		used[id] = true
		op := StructureOp{Op: OpInsert, Item: id, Parent: parent, New: &Item{Ja: n.Ja, En: n.En, GlossJa: n.GlossJa, GlossEn: n.GlossEn}}
		for _, f := range []struct {
			dst **string
			v   string
		}{{&op.Group, n.Group}, {&op.AxisJa, n.AxisJa}, {&op.AxisEn, n.AxisEn}, {&op.TraitJa, n.TraitJa}, {&op.TraitEn, n.TraitEn}} {
			if f.v != "" {
				v := f.v
				*f.dst = &v
			}
		}
		if n.Expect > 0 {
			e := n.Expect
			op.Expect = &e
		}
		ops = append(ops, op)
		for _, c := range n.Children {
			if err := walk(c, id); err != nil {
				return err
			}
		}
		return nil
	}
	err := walk(root, "")
	if err == nil && len(ops) > 1000 {
		err = errorf("an outline holds at most 1000 nodes")
	}
	if err == nil {
		if len(ops) <= 200 {
			_, err = s.ApplyStructure(ctx, user, m.ID, ops, a)
		} else {
			for i := 0; i < len(ops) && err == nil; i += 200 {
				_, err = s.ApplyStructure(ctx, user, m.ID, ops[i:min(i+200, len(ops))], a)
			}
		}
	}
	if err != nil {
		_ = s.DeleteMap(ctx, user, m.ID)
		return nil, err
	}
	return s.Tree(ctx, user, m.ID)
}

func (s *Store) itemExists(ctx context.Context, user, id string) bool {
	_, err := s.Item(ctx, user, id)
	return err == nil
}

// Crumb is one ancestor in an item's breadcrumb.
type Crumb struct {
	ID string `json:"id"`
	Ja string `json:"ja"`
	En string `json:"en"`
}

// ItemContext is one placement of an item seen from the item: the map, the path
// from the root, the kind of its sibling list and its place in it (Index from 1).
type ItemContext struct {
	MapID      string  `json:"map_id"`
	TitleJa    string  `json:"title_ja"`
	TitleEn    string  `json:"title_en"`
	Breadcrumb []Crumb `json:"breadcrumb"`
	Group      string  `json:"group"`
	Index      int     `json:"index"`
	Siblings   int     `json:"siblings"`
	Depth      int     `json:"depth"`
	Region     string  `json:"region"`
	Hue        *int    `json:"hue"`
	Children   int     `json:"children"`
	ChildGroup string  `json:"child_group"`
}

// ItemContexts lists every placement of an item with its context.
func (s *Store) ItemContexts(ctx context.Context, user, item string) ([]ItemContext, error) {
	ps, err := s.ItemPlacements(ctx, user, item)
	if err != nil {
		return nil, err
	}
	out := []ItemContext{}
	for _, p := range ps {
		t, err := s.Tree(ctx, user, p.MapID)
		if err != nil {
			return nil, err
		}
		items, err := s.mapItems(ctx, user, t)
		if err != nil {
			return nil, err
		}
		tr := newLTree(t)
		c := ItemContext{MapID: p.MapID, TitleJa: t.Map.TitleJa, TitleEn: t.Map.TitleEn, Breadcrumb: []Crumb{}, Depth: p.Depth,
			Region: p.Region, Group: GroupPlain, Children: len(tr.n[item].kids), ChildGroup: p.Group}
		if h, ok := t.Map.Hues[p.Region]; ok {
			c.Hue = &h
		}
		var chain []string
		for n := tr.n[tr.n[item].parent]; n != nil; n = tr.n[n.parent] {
			chain = append(chain, n.id)
		}
		slices.Reverse(chain)
		for _, id := range chain {
			c.Breadcrumb = append(c.Breadcrumb, Crumb{ID: id, Ja: items[id].Ja, En: items[id].En})
		}
		if par := tr.n[p.Parent]; par != nil {
			c.Group = par.group
			c.Index = slices.Index(par.kids, item) + 1
			c.Siblings = len(par.kids)
		}
		out = append(out, c)
	}
	return out, nil
}

// MergeItems folds item from into item into: every placement, cross-link, branch
// label and region of from becomes into's, its understanding moves when into has
// none, and from is deleted. Refused while a page describes from (its HTML names it)
// or when both are on one map.
func (s *Store) MergeItems(ctx context.Context, user, from, into string) (*Item, error) {
	if from == into {
		return nil, errorf("an item cannot be merged into itself")
	}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		for _, id := range []string{from, into} {
			var x string
			if err := tx.QueryRowContext(ctx, `SELECT id FROM kb_items WHERE user_id=? AND id=?`, user, id).Scan(&x); errors.Is(err, sql.ErrNoRows) {
				return notFoundf("no item %s", id)
			} else if err != nil {
				return err
			}
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM kb_item_links WHERE user_id=? AND item_id=?`, user, from).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return wrapped{"a page describes " + from + "; change the page's data-item first", ErrInUse}
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM kb_placements a JOIN kb_placements b ON a.user_id=b.user_id AND a.map_id=b.map_id
			WHERE a.user_id=? AND a.item_id=? AND b.item_id=?`, user, from, into).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return wrapped{"both items are on the same map; remove one placement first", ErrInUse}
		}
		maps := map[string]bool{}
		rows, err := tx.QueryContext(ctx, `SELECT map_id FROM kb_placements WHERE user_id=? AND item_id=?`, user, from)
		if err != nil {
			return err
		}
		for rows.Next() {
			var m string
			rows.Scan(&m)
			maps[m] = true
		}
		rows.Close()
		for _, q := range []string{
			`UPDATE kb_placements SET item_id=? WHERE user_id=? AND item_id=?`,
			`UPDATE kb_placements SET parent=? WHERE user_id=? AND parent=?`,
			`UPDATE kb_placements SET region=? WHERE user_id=? AND region=?`,
			`UPDATE kb_placements SET block=? WHERE user_id=? AND block=?`,
			`UPDATE kb_map_links SET from_item=? WHERE user_id=? AND from_item=?`,
			`UPDATE kb_map_links SET to_item=? WHERE user_id=? AND to_item=?`,
			`UPDATE kb_branch_labels SET item_id=? WHERE user_id=? AND item_id=?`,
			`UPDATE kb_map_regions SET region=? WHERE user_id=? AND region=?`,
			`UPDATE kb_maps SET root_item=? WHERE user_id=? AND root_item=?`,
			`UPDATE OR IGNORE kb_understanding SET item_id=? WHERE user_id=? AND item_id=?`,
			`UPDATE kb_item_edits SET item_id=? WHERE user_id=? AND item_id=?`,
		} {
			if _, err := tx.ExecContext(ctx, q, into, user, from); err != nil {
				return err
			}
		}
		for m := range maps {
			mp, err := getMap(ctx, tx, user, m)
			if err != nil {
				return err
			}
			if h, ok := mp.Hues[from]; ok {
				delete(mp.Hues, from)
				mp.Hues[into] = h
				b, _ := json.Marshal(mp.Hues)
				if _, err := tx.ExecContext(ctx, `UPDATE kb_maps SET hues=? WHERE user_id=? AND id=?`, string(b), user, m); err != nil {
					return err
				}
			}
			p := ParamsOf(mp)
			if w, ok := p.Widths[from]; ok {
				delete(p.Widths, from)
				p.Widths[into] = w
				if _, err := tx.ExecContext(ctx, `UPDATE kb_maps SET layout=? WHERE user_id=? AND id=?`, string(p.JSON()), user, m); err != nil {
					return err
				}
			}
		}
		for _, q := range []string{`DELETE FROM kb_understanding WHERE user_id=? AND item_id=?`, `DELETE FROM kb_items WHERE user_id=? AND id=?`} {
			if _, err := tx.ExecContext(ctx, q, user, from); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE kb_items SET home_map=CASE WHEN home_map='' THEN ? ELSE home_map END, updated_at=? WHERE user_id=? AND id=?`,
			firstKey(maps), s.now(), user, into)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.Item(ctx, user, into)
}

func firstKey(m map[string]bool) string {
	ks := sortedKeys(m)
	if len(ks) == 0 {
		return ""
	}
	return ks[0]
}

// SetHomeMap sets an item's home map (a map it is placed on).
func (s *Store) SetHomeMap(ctx context.Context, user, item, mapID string) error {
	if _, err := s.Placement(ctx, user, mapID, item); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE kb_items SET home_map=?, updated_at=? WHERE user_id=? AND id=?`, mapID, s.now(), user, item)
	return err
}

// --- editions

// EditionView is a stored edition with its kind, the full stability detail and the
// layout it was measured against.
type EditionView struct {
	Edition
	Kind    string     `json:"kind"`
	Detail  Stab       `json:"detail"`
	Params  GridParams `json:"grid"`
	Current *Layout    `json:"current,omitempty"`
}

// ProposeLayoutEdition computes an edition of the given kind (and arrangement) for a
// frozen map and stores it as proposed with its metrics.
func (s *Store) ProposeLayoutEdition(ctx context.Context, user, mapID, arrangement, kind string) (*EditionView, error) {
	t, err := s.Tree(ctx, user, mapID)
	if err != nil {
		return nil, err
	}
	if t.Map.State != MapFrozen {
		return nil, errorf("map %s is a draft: it is laid out afresh after every change; freeze it first", mapID)
	}
	if arrangement == "" {
		arrangement = t.Map.Arrangement
	}
	if kind == "" {
		kind = EditionConservative
	}
	cur := layoutOf(t, t.Regions)
	l, err := GridLayouter{}.EditionKind(ctx, t, cur, arrangement, kind)
	if err != nil {
		return nil, err
	}
	p := ParamsOf(t.Map)
	if arrangement == ArrangeBlocks {
		p.PageLanes = pageLanesOf(l, p)
	}
	st := StabilityDetail(cur, l, p)
	e, err := s.ProposeEdition(ctx, user, mapID, arrangement, l, st.Metrics)
	if err != nil {
		return nil, err
	}
	db, _ := json.Marshal(st)
	if _, err := s.DB.ExecContext(ctx, `UPDATE kb_map_editions SET kind=?, detail=?, params=? WHERE user_id=? AND map_id=? AND edition=?`,
		kind, string(db), string(p.JSON()), user, mapID, e.Edition); err != nil {
		return nil, err
	}
	return s.EditionView(ctx, user, mapID, e.Edition)
}

// pageLanesOf is the page width of a blocks layout: its widest band of regular lanes.
func pageLanesOf(l *Layout, p GridParams) int {
	n := 0
	for _, r := range l.Regions {
		var shape []json.RawMessage
		_ = json.Unmarshal(r.Shape, &shape)
		k := 0
		for _, e := range shape {
			var h int
			if json.Unmarshal(e, &h) == nil {
				k++
			}
		}
		n = max(n, r.Col+k)
	}
	if n == 0 {
		return p.PageLanes
	}
	return n
}

// EditionView returns one edition with its kind, detail and the current layout.
func (s *Store) EditionView(ctx context.Context, user, mapID string, ed int) (*EditionView, error) {
	e, err := s.Edition(ctx, user, mapID, ed)
	if err != nil {
		return nil, err
	}
	v := &EditionView{Edition: *e}
	var detail, params string
	if err := s.DB.QueryRowContext(ctx, `SELECT kind, detail, params FROM kb_map_editions WHERE user_id=? AND map_id=? AND edition=?`,
		user, mapID, ed).Scan(&v.Kind, &detail, &params); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(detail), &v.Detail)
	if v.Detail.MovedIDs == nil {
		v.Detail.MovedIDs = []string{}
	}
	v.Detail.Metrics = e.Metrics
	v.Params = ParamsOf(&Map{Layout: json.RawMessage(params)})
	if cur, err := s.CurrentLayout(ctx, user, mapID); err == nil {
		v.Current = cur
	}
	return v, nil
}

// EditionViews lists a map's editions newest first, without the current layout.
func (s *Store) EditionViews(ctx context.Context, user, mapID string) ([]EditionView, error) {
	es, err := s.Editions(ctx, user, mapID)
	if err != nil {
		return nil, err
	}
	out := []EditionView{}
	for _, e := range es {
		v, err := s.EditionView(ctx, user, mapID, e.Edition)
		if err != nil {
			return nil, err
		}
		v.Current = nil
		out = append(out, *v)
	}
	return out, nil
}

// DecideLayoutEdition adopts or discards a proposed edition. Adopting needs the map
// to hold the same placements as when the edition was proposed; the edition's
// parameters (the page width of blocks) become the map's.
func (s *Store) DecideLayoutEdition(ctx context.Context, user, mapID string, ed int, adopt bool) error {
	v, err := s.EditionView(ctx, user, mapID, ed)
	if err != nil {
		return err
	}
	if adopt {
		ps, err := s.Placements(ctx, user, mapID)
		if err != nil {
			return err
		}
		have := map[string]bool{}
		for _, p := range v.Snapshot.Positions {
			have[p.ItemID] = true
		}
		if len(have) != len(ps) {
			return wrapped{fmt.Sprintf("map %s changed since edition %d was proposed; propose a new one", mapID, ed), ErrInUse}
		}
		for _, p := range ps {
			if !have[p.ItemID] {
				return wrapped{fmt.Sprintf("map %s changed since edition %d was proposed; propose a new one", mapID, ed), ErrInUse}
			}
		}
	}
	if err := s.DecideEdition(ctx, user, mapID, ed, adopt); err != nil {
		return err
	}
	if !adopt {
		return nil
	}
	m, err := s.Map(ctx, user, mapID)
	if err != nil {
		return err
	}
	p := ParamsOf(m)
	p.PageLanes = v.Params.PageLanes
	return s.SetLayoutParams(ctx, user, mapID, p.JSON())
}

// Unfreeze returns a frozen map to draft: from then on every structure change lays it
// out afresh, until it is frozen again as the next edition.
func (s *Store) Unfreeze(ctx context.Context, user, mapID string) error {
	m, err := s.Map(ctx, user, mapID)
	if err != nil {
		return err
	}
	if m.State != MapFrozen {
		return errorf("map %s is not frozen", mapID)
	}
	return s.SetMapState(ctx, user, mapID, MapDraft)
}

// Relayout lays a draft map out afresh and stores the result.
func (s *Store) Relayout(ctx context.Context, user, mapID string) (*Layout, error) {
	t, err := s.Tree(ctx, user, mapID)
	if err != nil {
		return nil, err
	}
	if t.Map.State == MapFrozen {
		return nil, wrapped{"map " + mapID + " is frozen: positions change only by growth or a new edition", ErrInUse}
	}
	items, err := s.mapItems(ctx, user, t)
	if err != nil {
		return nil, err
	}
	p := ParamsOf(t.Map).withWidths(items)
	p.FitLane(t)
	p.PageLanes = 0
	t.Map.Layout = p.JSON()
	l, p := InitialWithParams(t)
	if err := s.SetLayoutParams(ctx, user, mapID, p.JSON()); err != nil {
		return nil, err
	}
	if err := s.SetLayout(ctx, user, mapID, l); err != nil {
		return nil, err
	}
	return l, nil
}

// RefreshWidths updates an item's label width in the parameters of every map it is
// on (after a rename); positions do not change.
func (s *Store) RefreshWidths(ctx context.Context, user, item string) error {
	it, err := s.Item(ctx, user, item)
	if err != nil {
		return err
	}
	ps, err := s.ItemPlacements(ctx, user, item)
	if err != nil {
		return err
	}
	for _, p := range ps {
		m, err := s.Map(ctx, user, p.MapID)
		if err != nil {
			return err
		}
		pr := ParamsOf(m).withWidths(map[string]Item{item: *it})
		if err := s.SetLayoutParams(ctx, user, p.MapID, pr.JSON()); err != nil {
			return err
		}
	}
	return nil
}
