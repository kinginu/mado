package kb

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Structure changes of a map (DESIGN §33.5, §33.10 kb_propose): a list of operations
// validated on an in-memory copy, laid out (a draft afresh, a frozen map by growth),
// previewed with stability metrics, and written in one transaction.

// Structure operation kinds.
const (
	OpInsert  = "insert"
	OpMove    = "move"
	OpRemove  = "remove"
	OpGroup   = "group"
	OpReorder = "reorder"
	OpLink    = "link"
	OpUnlink  = "unlink"
)

// StructureOp is one change. insert: Item under Parent at At (nil: append), New
// creates the item when it does not exist, and Group, Axis*, Trait*, Expect set the
// new placement; move: Item under Parent at At; remove: Item (Subtree to take its
// descendants); group: Item's Group, Axis*, Trait*, Expect (nil fields keep theirs);
// reorder: the children of Parent in Order; link, unlink: Item to To (Ja, En phrase).
type StructureOp struct {
	Op      string   `json:"op"`
	Item    string   `json:"item,omitempty"`
	Parent  string   `json:"parent,omitempty"`
	At      *int     `json:"at,omitempty"`
	New     *Item    `json:"new,omitempty"`
	Group   *string  `json:"group,omitempty"`
	AxisJa  *string  `json:"axis_ja,omitempty"`
	AxisEn  *string  `json:"axis_en,omitempty"`
	TraitJa *string  `json:"trait_ja,omitempty"`
	TraitEn *string  `json:"trait_en,omitempty"`
	Expect  *int     `json:"expect,omitempty"`
	Subtree bool     `json:"subtree,omitempty"`
	Order   []string `json:"order,omitempty"`
	To      string   `json:"to,omitempty"`
	Ja      string   `json:"ja,omitempty"`
	En      string   `json:"en,omitempty"`
}

// mstate is a map's structure in memory.
type mstate struct {
	m      Map
	ps     map[string]*Placement
	kids   map[string][]string
	links  []Link
	items  map[string]Item // every item the operations name, existing or new
	newIts []Item
}

func stateOf(t *MapTree) *mstate {
	st := &mstate{m: *t.Map, ps: map[string]*Placement{}, kids: map[string][]string{}, items: map[string]Item{}}
	for _, p := range t.Placements {
		p := p
		st.ps[p.ItemID] = &p
	}
	ps := slices.Clone(t.Placements)
	slices.SortStableFunc(ps, func(a, b Placement) int { return a.Ord - b.Ord })
	for _, p := range ps {
		st.kids[p.Parent] = append(st.kids[p.Parent], p.ItemID)
	}
	st.links = slices.Clone(t.Links)
	return st
}

// tree renders the state as a MapTree in tree order with depth, region and block.
func (st *mstate) tree() *MapTree {
	m := st.m
	t := &MapTree{Map: &m, Placements: []Placement{}, Links: slices.Clone(st.links), Regions: []Region{}}
	if t.Links == nil {
		t.Links = []Link{}
	}
	var walk func(parent string, depth int, region, block string)
	walk = func(parent string, depth int, region, block string) {
		for i, id := range st.kids[parent] {
			p := *st.ps[id]
			p.Parent, p.Ord, p.Depth = parent, i, depth
			r, b := region, block
			if depth == 1 {
				r = id
			}
			if depth == 2 {
				b = id
			}
			p.Region, p.Block = r, b
			t.Placements = append(t.Placements, p)
			walk(id, depth+1, r, b)
		}
	}
	walk("", 0, "", "")
	return t
}

func (st *mstate) subtree(id string) []string {
	out := []string{id}
	for _, k := range st.kids[id] {
		out = append(out, st.subtree(k)...)
	}
	return out
}

func (st *mstate) root() string {
	if ks := st.kids[""]; len(ks) > 0 {
		return ks[0]
	}
	return ""
}

func insertAt(list []string, id string, at *int) []string {
	i := len(list)
	if at != nil && *at >= 0 && *at <= len(list) {
		i = *at
	}
	return slices.Insert(list, i, id)
}

// apply validates and applies one operation. lookup finds an existing item.
func (st *mstate) apply(op StructureOp, lookup func(id string) (*Item, error)) error {
	need := func(id string) (*Placement, error) {
		if p := st.ps[id]; p != nil {
			return p, nil
		}
		return nil, notFoundf("item %s is not on map %s", id, st.m.ID)
	}
	tradeoffFull := func(parent, except string) bool {
		p := st.ps[parent]
		n := 0
		for _, k := range st.kids[parent] {
			if k != except {
				n++
			}
		}
		return p != nil && p.Group == GroupTradeoff && n >= 2
	}
	switch op.Op {
	case OpInsert:
		if err := checkSlug("item", op.Item); err != nil {
			return err
		}
		if st.ps[op.Item] != nil {
			return existsf("item %s is already on map %s", op.Item, st.m.ID)
		}
		if _, ok := st.items[op.Item]; !ok {
			it, err := lookup(op.Item)
			switch {
			case err == nil:
				st.items[op.Item] = *it
			case op.New != nil:
				n := *op.New
				n.ID = op.Item
				if err := validItem(&n); err != nil {
					return err
				}
				st.items[op.Item] = n
				st.newIts = append(st.newIts, n)
			default:
				return err
			}
		}
		sp := PlacementSpec{ItemID: op.Item, Parent: op.Parent}
		setSpec(&sp, op)
		if err := validSpec(&sp); err != nil {
			return err
		}
		if op.Parent == "" {
			if st.root() != "" {
				return errorf("map %s already has the root %s; give a parent", st.m.ID, st.root())
			}
		} else if _, err := need(op.Parent); err != nil {
			return err
		} else if tradeoffFull(op.Parent, "") {
			return errorf("%s is a trade-off and already has its two sides", op.Parent)
		}
		at := op.At
		if p := st.ps[op.Parent]; p != nil && p.Group == GroupTradeoff {
			at = nil // a new side goes after the existing one, so no side changes place
		}
		st.ps[op.Item] = &Placement{MapID: st.m.ID, ItemID: op.Item, Parent: op.Parent, Group: sp.Group, AxisJa: sp.AxisJa,
			AxisEn: sp.AxisEn, TraitJa: sp.TraitJa, TraitEn: sp.TraitEn, Expect: sp.Expect}
		st.kids[op.Parent] = insertAt(st.kids[op.Parent], op.Item, at)
	case OpMove:
		p, err := need(op.Item)
		if err != nil {
			return err
		}
		if p.Parent == "" {
			return errorf("the root of a map cannot move")
		}
		if op.Parent == "" {
			return errorf("a parent is required")
		}
		for anc := op.Parent; anc != ""; {
			if anc == op.Item {
				return errorf("cannot move %s under its own subtree", op.Item)
			}
			ap, err := need(anc)
			if err != nil {
				return err
			}
			anc = ap.Parent
		}
		if tradeoffFull(op.Parent, op.Item) {
			return errorf("%s is a trade-off and already has its two sides", op.Parent)
		}
		st.kids[p.Parent] = slices.DeleteFunc(st.kids[p.Parent], func(k string) bool { return k == op.Item })
		p.Parent = op.Parent
		st.kids[op.Parent] = insertAt(st.kids[op.Parent], op.Item, op.At)
	case OpRemove:
		p, err := need(op.Item)
		if err != nil {
			return err
		}
		gone := st.subtree(op.Item)
		if len(gone) > 1 && !op.Subtree {
			return wrapped{"item " + op.Item + " has children on map " + st.m.ID + "; move them or remove the subtree", ErrInUse}
		}
		st.kids[p.Parent] = slices.DeleteFunc(st.kids[p.Parent], func(k string) bool { return k == op.Item })
		for _, id := range gone {
			delete(st.ps, id)
			delete(st.kids, id)
		}
		st.links = slices.DeleteFunc(st.links, func(l Link) bool { return slices.Contains(gone, l.From) || slices.Contains(gone, l.To) })
	case OpGroup:
		p, err := need(op.Item)
		if err != nil {
			return err
		}
		sp := PlacementSpec{ItemID: p.ItemID, Group: p.Group, AxisJa: p.AxisJa, AxisEn: p.AxisEn, TraitJa: p.TraitJa, TraitEn: p.TraitEn, Expect: p.Expect}
		setSpec(&sp, op)
		if sp.Group != GroupTradeoff {
			sp.AxisJa, sp.AxisEn, sp.TraitJa, sp.TraitEn = "", "", "", ""
			if op.AxisJa != nil || op.AxisEn != nil || op.TraitJa != nil || op.TraitEn != nil {
				return errorf("axis and shared trait are for tradeoff groups only")
			}
		}
		if err := validSpec(&sp); err != nil {
			return err
		}
		if sp.Group == GroupTradeoff && len(st.kids[op.Item]) > 2 {
			return errorf("%s has %d children; a trade-off has exactly two sides", op.Item, len(st.kids[op.Item]))
		}
		p.Group, p.AxisJa, p.AxisEn, p.TraitJa, p.TraitEn, p.Expect = sp.Group, sp.AxisJa, sp.AxisEn, sp.TraitJa, sp.TraitEn, sp.Expect
	case OpReorder:
		cur := slices.Clone(st.kids[op.Parent])
		if op.Parent != "" {
			if _, err := need(op.Parent); err != nil {
				return err
			}
		}
		a, b := slices.Clone(cur), slices.Clone(op.Order)
		slices.Sort(a)
		slices.Sort(b)
		if !slices.Equal(a, b) {
			return errorf("the order must name each child of %q exactly once", op.Parent)
		}
		st.kids[op.Parent] = slices.Clone(op.Order)
	case OpLink:
		if op.Item == op.To {
			return errorf("a cross-link needs two different items")
		}
		for _, id := range []string{op.Item, op.To} {
			if _, err := need(id); err != nil {
				return err
			}
		}
		l := Link{MapID: st.m.ID, From: op.Item, To: op.To, Ja: op.Ja, En: op.En}
		if i := slices.IndexFunc(st.links, func(x Link) bool { return x.From == op.Item && x.To == op.To }); i >= 0 {
			st.links[i] = l
		} else {
			st.links = append(st.links, l)
		}
	case OpUnlink:
		i := slices.IndexFunc(st.links, func(x Link) bool { return x.From == op.Item && x.To == op.To })
		if i < 0 {
			return notFoundf("no link %s → %s on map %s", op.Item, op.To, st.m.ID)
		}
		st.links = slices.Delete(st.links, i, i+1)
	default:
		return errorf("op %q: expected insert, move, remove, group, reorder, link or unlink", op.Op)
	}
	return nil
}

func setSpec(sp *PlacementSpec, op StructureOp) {
	if op.Group != nil {
		sp.Group = *op.Group
	}
	for _, f := range []struct {
		dst *string
		src *string
	}{{&sp.AxisJa, op.AxisJa}, {&sp.AxisEn, op.AxisEn}, {&sp.TraitJa, op.TraitJa}, {&sp.TraitEn, op.TraitEn}} {
		if f.src != nil {
			*f.dst = *f.src
		}
	}
	if op.Expect != nil {
		sp.Expect = *op.Expect
	}
}

// StructureResult is a structure change laid out: the map after it, its layout, the
// stability against the layout before, the placements whose position changed, what
// the layouter did, and the regions now overflowing.
type StructureResult struct {
	Tree     *MapTree   `json:"tree"`
	Layout   *Layout    `json:"layout"`
	Before   *Layout    `json:"before"`
	Metrics  Stab       `json:"metrics"`
	Changed  []Position `json:"positions"`
	Affected []string   `json:"affected"`
	Events   []string   `json:"events"`
	Overflow []string   `json:"overflow"`
	Params   GridParams `json:"-"`
	Created  []Item     `json:"created_items"`
}

func (s *Store) treeTx(ctx context.Context, q querier, user, mapID string) (*MapTree, error) {
	m, err := getMap(ctx, q, user, mapID)
	if err != nil {
		return nil, err
	}
	ps, err := placements(ctx, q, user, mapID)
	if err != nil {
		return nil, err
	}
	t := &MapTree{Map: m, Placements: ps, Links: []Link{}, Regions: []Region{}}
	if t.Placements == nil {
		t.Placements = []Placement{}
	}
	rows, err := q.QueryContext(ctx, `SELECT from_item, to_item, ja, en FROM kb_map_links WHERE user_id=? AND map_id=? ORDER BY created_at, rowid`, user, mapID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		l := Link{MapID: mapID}
		if err := rows.Scan(&l.From, &l.To, &l.Ja, &l.En); err != nil {
			rows.Close()
			return nil, err
		}
		t.Links = append(t.Links, l)
	}
	rows.Close()
	return t, nil
}

func layoutOf(t *MapTree, regions []Region) *Layout {
	l := &Layout{Positions: []Position{}, Regions: regions}
	for _, p := range t.Placements {
		if p.Row != nil && p.Col != nil {
			ind := 0
			if p.Indent != nil {
				ind = *p.Indent
			}
			l.Positions = append(l.Positions, Position{ItemID: p.ItemID, Row: *p.Row, Col: *p.Col, Indent: ind})
		}
	}
	return l
}

// planStructure applies ops to t and lays the result out.
func (s *Store) planStructure(ctx context.Context, q querier, user string, t *MapTree, regions []Region, ops []StructureOp) (*StructureResult, error) {
	if len(ops) == 0 {
		return nil, errorf("no changes")
	}
	if len(ops) > 200 {
		return nil, errorf("at most 200 changes at once")
	}
	st := stateOf(t)
	before := layoutOf(t, regions)
	lookup := func(id string) (*Item, error) {
		it, err := scanItem(q.QueryRowContext(ctx, `SELECT `+itemCols+` FROM kb_items WHERE user_id=? AND id=?`, user, id))
		if err == sql.ErrNoRows {
			return nil, notFoundf("no item %s", id)
		}
		return it, err
	}
	frozen := t.Map.State == MapFrozen
	params := ParamsOf(t.Map)
	cur := before
	var events []string
	for i, op := range ops {
		if err := st.apply(op, lookup); err != nil {
			if len(ops) > 1 {
				return nil, errorf("change %d (%s %s): %s", i+1, op.Op, op.Item, err.Error())
			}
			return nil, err
		}
		if op.Op == OpInsert {
			params = params.withWidths(map[string]Item{op.Item: st.items[op.Item]})
		}
		st.m.Layout = params.JSON()
		if !frozen {
			continue
		}
		nt := st.tree()
		var err error
		var ev []string
		switch op.Op {
		case OpInsert, OpMove:
			cur, ev, err = PlaceEvents(nt, cur, op.Item)
		case OpRemove, OpLink, OpUnlink:
			cur = Recode(nt, cur)
		case OpGroup:
			cur, ev, err = RelayChildren(nt, cur, op.Item)
		case OpReorder:
			if op.Parent == "" || st.ps[op.Parent].Parent == "" {
				cur = Recode(nt, cur) // region order: the next edition places them
			} else {
				cur, ev, err = RelayChildren(nt, cur, op.Parent)
			}
		}
		if err != nil {
			return nil, err
		}
		events = append(events, ev...)
	}
	nt := st.tree()
	if !frozen {
		params.FitLane(nt)
		params.PageLanes = 0
		nt.Map.Layout = params.JSON()
		cur, params = InitialWithParams(nt)
		nt.Map.Layout = params.JSON()
	}
	res := &StructureResult{Tree: nt, Layout: cur, Before: before, Params: params, Events: events, Created: st.newIts}
	if res.Events == nil {
		res.Events = []string{}
	}
	if res.Created == nil {
		res.Created = []Item{}
	}
	res.Metrics = StabilityDetail(before, cur, params)
	old := map[string]Position{}
	for _, p := range before.Positions {
		old[p.ItemID] = p
	}
	res.Changed, res.Affected = []Position{}, []string{}
	for _, p := range cur.Positions {
		if o, ok := old[p.ItemID]; !ok || o != p {
			res.Changed = append(res.Changed, p)
			res.Affected = append(res.Affected, p.ItemID)
		}
	}
	res.Overflow, _ = GridLayouter{}.Overflow(ctx, nt, cur)
	return res, nil
}

// Recode re-encodes a layout for a changed tree (removed placements and regions drop
// out); no position changes.
func Recode(t *MapTree, cur *Layout) *Layout {
	p := ParamsOf(t.Map)
	return decodeGeo(&p, newLTree(t), arrangementOf(t), cur).layout()
}

// RelayChildren lays out the children of item again inside its span (a changed group
// kind or child order), as insertions in the new order.
func RelayChildren(t *MapTree, cur *Layout, item string) (*Layout, []string, error) {
	p := ParamsOf(t.Map)
	tr := newLTree(t)
	g := decodeGeo(&p, tr, arrangementOf(t), cur)
	n := tr.n[item]
	if n == nil {
		return nil, nil, notFoundf("item %s is not on map %s", item, t.Map.ID)
	}
	if _, ok := g.pos[item]; !ok || n.depth < 1 {
		return g.layout(), nil, nil
	}
	for _, k := range n.kids {
		for _, id := range tr.subtree(k) {
			delete(g.pos, id)
		}
	}
	for _, k := range n.kids {
		if err := g.placeSubtree(k); err != nil {
			return nil, nil, err
		}
	}
	return g.layout(), g.events, nil
}

// PreviewStructure validates ops against the current map and returns the result
// without storing anything.
func (s *Store) PreviewStructure(ctx context.Context, user, mapID string, ops []StructureOp) (*StructureResult, error) {
	t, err := s.treeTx(ctx, s.DB, user, mapID)
	if err != nil {
		return nil, err
	}
	rs, err := s.Regions(ctx, user, mapID)
	if err != nil {
		return nil, err
	}
	return s.planStructure(ctx, s.DB, user, t, rs, ops)
}

// ApplyStructure applies ops to a map in one transaction: new items, placements,
// links, positions, regions, the layout parameters and one provenance event (kind
// edited, the map, the author and summary).
func (s *Store) ApplyStructure(ctx context.Context, user, mapID string, ops []StructureOp, a Author) (*StructureResult, error) {
	if err := checkAuthor(a); err != nil {
		return nil, err
	}
	var res *StructureResult
	err := s.tx(ctx, func(tx *sql.Tx) error {
		t, err := s.treeTx(ctx, tx, user, mapID)
		if err != nil {
			return err
		}
		rs, err := regionsTx(ctx, tx, user, mapID)
		if err != nil {
			return err
		}
		if res, err = s.planStructure(ctx, tx, user, t, rs, ops); err != nil {
			return err
		}
		return s.writeStructure(ctx, tx, user, t, res, a, summarise(ops, a.Summary))
	})
	return res, err
}

func regionsTx(ctx context.Context, q querier, user, mapID string) ([]Region, error) {
	rows, err := q.QueryContext(ctx, `SELECT region, side, ord, row, col, rows, cols, shape, reserved_rows, used_rows, overflow
		FROM kb_map_regions WHERE user_id=? AND map_id=? ORDER BY ord, region`, user, mapID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Region{}
	for rows.Next() {
		var r Region
		var shape string
		var over int
		if err := rows.Scan(&r.Region, &r.Side, &r.Ord, &r.Row, &r.Col, &r.Rows, &r.Cols, &shape, &r.ReservedRows, &r.UsedRows, &over); err != nil {
			return nil, err
		}
		r.Shape, r.Overflow = json.RawMessage(shape), over != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func summarise(ops []StructureOp, summary string) string {
	if summary != "" {
		return summary
	}
	var parts []string
	for _, op := range ops {
		parts = append(parts, strings.TrimSpace(op.Op+" "+op.Item))
	}
	s := strings.Join(parts, ", ")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// writeStructure stores the planned map state over the old one.
func (s *Store) writeStructure(ctx context.Context, tx *sql.Tx, user string, old *MapTree, res *StructureResult, a Author, summary string) error {
	now := s.now()
	mapID := old.Map.ID
	for _, it := range res.Created {
		if _, err := tx.ExecContext(ctx, `INSERT INTO kb_items(user_id,`+itemCols+`) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			user, it.ID, it.Ja, it.En, it.GlossJa, it.GlossEn, mapID, metaText(it.Meta), now, now); err != nil {
			if isUnique(err) {
				return existsf("item %s already exists", it.ID)
			}
			return err
		}
	}
	keep := map[string]bool{}
	for _, p := range res.Tree.Placements {
		keep[p.ItemID] = true
	}
	for _, p := range old.Placements {
		if keep[p.ItemID] {
			continue
		}
		for _, q := range []string{`DELETE FROM kb_placements WHERE user_id=? AND map_id=? AND item_id=?`,
			`DELETE FROM kb_branch_labels WHERE user_id=? AND map_id=? AND item_id=?`} {
			if _, err := tx.ExecContext(ctx, q, user, mapID, p.ItemID); err != nil {
				return err
			}
		}
	}
	pos := map[string]Position{}
	for _, p := range res.Layout.Positions {
		pos[p.ItemID] = p
	}
	had := map[string]bool{}
	for _, p := range old.Placements {
		had[p.ItemID] = true
	}
	for _, p := range res.Tree.Placements {
		var row, col, ind any
		if ps, ok := pos[p.ItemID]; ok {
			row, col, ind = ps.Row, ps.Col, ps.Indent
		}
		if had[p.ItemID] {
			if _, err := tx.ExecContext(ctx, `UPDATE kb_placements SET parent=?, ord=?, grp=?, axis_ja=?, axis_en=?, trait_ja=?, trait_en=?, expect=?,
				region=?, block=?, depth=?, row=?, col=?, indent=?, updated_at=? WHERE user_id=? AND map_id=? AND item_id=?`,
				p.Parent, p.Ord, p.Group, p.AxisJa, p.AxisEn, p.TraitJa, p.TraitEn, p.Expect, p.Region, p.Block, p.Depth, row, col, ind, now,
				user, mapID, p.ItemID); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO kb_placements(user_id, map_id, item_id, parent, ord, grp, axis_ja, axis_en, trait_ja, trait_en,
			expect, region, block, depth, row, col, indent, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			user, mapID, p.ItemID, p.Parent, p.Ord, p.Group, p.AxisJa, p.AxisEn, p.TraitJa, p.TraitEn, p.Expect, p.Region, p.Block, p.Depth,
			row, col, ind, now, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE kb_items SET home_map=? WHERE user_id=? AND id=? AND home_map=''`, mapID, user, p.ItemID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM kb_map_links WHERE user_id=? AND map_id=?`, user, mapID); err != nil {
		return err
	}
	for i, l := range res.Tree.Links {
		if _, err := tx.ExecContext(ctx, `INSERT INTO kb_map_links(user_id, map_id, from_item, to_item, ja, en, created_at) VALUES(?,?,?,?,?,?,?)`,
			user, mapID, l.From, l.To, l.Ja, l.En, now+int64(i)); err != nil {
			return err
		}
	}
	root := ""
	for _, p := range res.Tree.Placements {
		if p.Parent == "" {
			root = p.ItemID
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE kb_maps SET root_item=?, layout=?, updated_at=? WHERE user_id=? AND id=?`,
		root, string(res.Params.JSON()), now, user, mapID); err != nil {
		return err
	}
	l := *res.Layout
	l.Positions = nil
	if err := setLayout(ctx, tx, user, mapID, &l, now); err != nil {
		return err
	}
	_, err := appendEvent(ctx, tx, user, Event{MapID: mapID, Kind: EventEdited, ActorKind: a.Kind, Model: a.Model, SessionID: a.SessionID,
		Summary: summary, At: now})
	return err
}

// Describe says what one operation does in plain words, in Japanese ("ja") or
// English; label gives an item's label in that language.
func (op StructureOp) Describe(lang string, label func(id string) string) string {
	q := func(id string) string {
		if id == "" {
			return ""
		}
		if lang == "ja" {
			return "「" + label(id) + "」"
		}
		return "“" + label(id) + "”"
	}
	pos := func() string {
		if op.At == nil {
			if lang == "ja" {
				return "の末尾"
			}
			return " at the end"
		}
		if lang == "ja" {
			return fmt.Sprintf("の %d 番目", *op.At+1)
		}
		return fmt.Sprintf(" as child %d", *op.At+1)
	}
	switch op.Op {
	case OpInsert:
		what := q(op.Item)
		if op.New != nil {
			if lang == "ja" {
				what += "（新しい項目）"
			} else {
				what += " (a new item)"
			}
		}
		if op.Parent == "" {
			if lang == "ja" {
				return what + "を地図の中心に置く"
			}
			return "Place " + what + " as the map's root"
		}
		if lang == "ja" {
			return q(op.Parent) + pos() + "に" + what + "を加える"
		}
		return "Add " + what + " under " + q(op.Parent) + pos()
	case OpMove:
		if lang == "ja" {
			return q(op.Item) + "を" + q(op.Parent) + pos() + "へ移す"
		}
		return "Move " + q(op.Item) + " under " + q(op.Parent) + pos()
	case OpRemove:
		if lang == "ja" {
			if op.Subtree {
				return q(op.Item) + "とその下をすべて地図から外す"
			}
			return q(op.Item) + "を地図から外す"
		}
		if op.Subtree {
			return "Remove " + q(op.Item) + " and everything under it from the map"
		}
		return "Remove " + q(op.Item) + " from the map"
	case OpGroup:
		var parts []string
		if op.Group != nil {
			parts = append(parts, groupWord(*op.Group, lang))
		}
		if op.AxisJa != nil || op.AxisEn != nil {
			ax := deref(op.AxisJa)
			if lang != "ja" && op.AxisEn != nil {
				ax = *op.AxisEn
			}
			if lang == "ja" {
				parts = append(parts, "軸「"+ax+"」")
			} else {
				parts = append(parts, "axis “"+ax+"”")
			}
		}
		if op.Expect != nil {
			if lang == "ja" {
				parts = append(parts, fmt.Sprintf("見込み %d 項目", *op.Expect))
			} else {
				parts = append(parts, fmt.Sprintf("expect %d", *op.Expect))
			}
		}
		if lang == "ja" {
			return q(op.Item) + "の子の並びを" + strings.Join(parts, "，") + "にする"
		}
		return "Set " + q(op.Item) + "'s children to " + strings.Join(parts, ", ")
	case OpReorder:
		var ls []string
		for _, id := range op.Order {
			ls = append(ls, label(id))
		}
		if lang == "ja" {
			return q(op.Parent) + "の子を " + strings.Join(ls, "，") + " の順にする"
		}
		return "Reorder the children of " + q(op.Parent) + ": " + strings.Join(ls, ", ")
	case OpLink:
		ph := op.Ja
		if lang != "ja" && op.En != "" {
			ph = op.En
		}
		if lang == "ja" {
			return q(op.Item) + "から" + q(op.To) + "へ関連線「" + ph + "」を引く"
		}
		return "Link " + q(op.Item) + " to " + q(op.To) + " (“" + ph + "”)"
	case OpUnlink:
		if lang == "ja" {
			return q(op.Item) + "から" + q(op.To) + "への関連線を消す"
		}
		return "Remove the link from " + q(op.Item) + " to " + q(op.To)
	}
	return op.Op
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func groupWord(g, lang string) string {
	ja := map[string]string{GroupPlain: "ふつうの並び", GroupAlternatives: "選択肢", GroupSequence: "手順", GroupTradeoff: "トレードオフ", GroupParts: "構成要素"}
	en := map[string]string{GroupPlain: "a plain list", GroupAlternatives: "alternatives", GroupSequence: "a sequence", GroupTradeoff: "a trade-off", GroupParts: "parts"}
	if lang == "ja" {
		return ja[g]
	}
	return en[g]
}
