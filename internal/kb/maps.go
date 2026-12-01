package kb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

const mapCols = `id, title_ja, title_en, root_item, arrangement, state, edition, hues, layout, created_at, updated_at, frozen_at`

func scanMap(sc interface{ Scan(...any) error }) (*Map, error) {
	var m Map
	var hues, layout string
	if err := sc.Scan(&m.ID, &m.TitleJa, &m.TitleEn, &m.RootItem, &m.Arrangement, &m.State, &m.Edition, &hues, &layout,
		&m.CreatedAt, &m.UpdatedAt, &m.FrozenAt); err != nil {
		return nil, err
	}
	m.Hues = map[string]int{}
	_ = json.Unmarshal([]byte(hues), &m.Hues)
	if layout != "" && layout != "{}" {
		m.Layout = json.RawMessage(layout)
	}
	return &m, nil
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func getMap(ctx context.Context, q querier, user, id string) (*Map, error) {
	m, err := scanMap(q.QueryRowContext(ctx, `SELECT `+mapCols+` FROM kb_maps WHERE user_id=? AND id=?`, user, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFoundf("no map %s", id)
	}
	return m, err
}

// CreateMap stores an empty draft map; its root is the first placement inserted.
func (s *Store) CreateMap(ctx context.Context, user string, m Map) (*Map, error) {
	if err := checkSlug("map", m.ID); err != nil {
		return nil, err
	}
	if m.TitleJa == "" && m.TitleEn == "" {
		return nil, errorf("map %s: a title is required", m.ID)
	}
	if m.Arrangement == "" {
		m.Arrangement = ArrangeHybrid
	}
	if m.Arrangement != ArrangeHybrid && m.Arrangement != ArrangeBlocks {
		return nil, errorf("arrangement %q: expected hybrid or blocks", m.Arrangement)
	}
	hues, _ := json.Marshal(nonNilHues(m.Hues))
	now := s.now()
	_, err := s.DB.ExecContext(ctx, `INSERT INTO kb_maps(user_id, id, title_ja, title_en, root_item, arrangement, state, edition,
		hues, layout, created_at, updated_at) VALUES(?,?,?,?,'',?,'draft',1,?,?,?,?)`,
		user, m.ID, m.TitleJa, m.TitleEn, m.Arrangement, string(hues), metaText(m.Layout), now, now)
	if err != nil {
		if isUnique(err) {
			return nil, existsf("map %s already exists", m.ID)
		}
		return nil, err
	}
	return s.Map(ctx, user, m.ID)
}

func nonNilHues(h map[string]int) map[string]int {
	if h == nil {
		return map[string]int{}
	}
	return h
}

// Map returns one map.
func (s *Store) Map(ctx context.Context, user, id string) (*Map, error) {
	return getMap(ctx, s.DB, user, id)
}

// Maps lists the user's maps by id.
func (s *Store) Maps(ctx context.Context, user string) ([]Map, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+mapCols+` FROM kb_maps WHERE user_id=? ORDER BY id`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Map{}
	for rows.Next() {
		m, err := scanMap(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

// UpdateMapTitles changes a map's titles.
func (s *Store) UpdateMapTitles(ctx context.Context, user, id, ja, en string) error {
	return s.mapExec(ctx, user, id, `UPDATE kb_maps SET title_ja=?, title_en=?, updated_at=? WHERE user_id=? AND id=?`, ja, en, s.now(), user, id)
}

// SetMapState switches a map between draft and frozen.
func (s *Store) SetMapState(ctx context.Context, user, id, state string) error {
	if state != MapDraft && state != MapFrozen {
		return errorf("state %q: expected draft or frozen", state)
	}
	now := s.now()
	frozen := int64(0)
	if state == MapFrozen {
		frozen = now
	}
	return s.mapExec(ctx, user, id, `UPDATE kb_maps SET state=?, frozen_at=?, updated_at=? WHERE user_id=? AND id=?`, state, frozen, now, user, id)
}

// SetHues stores the region hues of a map (DESIGN §33.6: never recomputed silently).
func (s *Store) SetHues(ctx context.Context, user, id string, hues map[string]int) error {
	b, _ := json.Marshal(nonNilHues(hues))
	return s.mapExec(ctx, user, id, `UPDATE kb_maps SET hues=?, updated_at=? WHERE user_id=? AND id=?`, string(b), s.now(), user, id)
}

// SetLayoutParams stores the maps track's arrangement parameters (opaque JSON).
func (s *Store) SetLayoutParams(ctx context.Context, user, id string, params json.RawMessage) error {
	if len(params) > 0 && !json.Valid(params) {
		return errorf("layout parameters are not JSON")
	}
	return s.mapExec(ctx, user, id, `UPDATE kb_maps SET layout=?, updated_at=? WHERE user_id=? AND id=?`, metaText(params), s.now(), user, id)
}

func (s *Store) mapExec(ctx context.Context, user, id, q string, args ...any) error {
	r, err := s.DB.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return notFoundf("no map %s", id)
	}
	return nil
}

// DeleteMap removes a map with its placements, links, regions, editions and branch
// labels. Items stay.
func (s *Store) DeleteMap(ctx context.Context, user, id string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `DELETE FROM kb_maps WHERE user_id=? AND id=?`, user, id)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return notFoundf("no map %s", id)
		}
		for _, t := range []string{"kb_placements", "kb_map_links", "kb_map_regions", "kb_map_editions", "kb_branch_labels"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+t+` WHERE user_id=? AND map_id=?`, user, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// --- placements

const placementCols = `map_id, item_id, parent, ord, grp, axis_ja, axis_en, trait_ja, trait_en, expect, region, block, depth, row, col, indent`

func scanPlacement(sc interface{ Scan(...any) error }) (Placement, error) {
	var p Placement
	var row, col, indent sql.NullInt64
	err := sc.Scan(&p.MapID, &p.ItemID, &p.Parent, &p.Ord, &p.Group, &p.AxisJa, &p.AxisEn, &p.TraitJa, &p.TraitEn, &p.Expect,
		&p.Region, &p.Block, &p.Depth, &row, &col, &indent)
	p.Row, p.Col, p.Indent = nullInt(row), nullInt(col), nullInt(indent)
	return p, err
}

func nullInt(n sql.NullInt64) *int {
	if !n.Valid {
		return nil
	}
	v := int(n.Int64)
	return &v
}

func placements(ctx context.Context, q querier, user, mapID string) ([]Placement, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+placementCols+` FROM kb_placements WHERE user_id=? AND map_id=?`, user, mapID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Placement
	for rows.Next() {
		p, err := scanPlacement(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return treeOrder(all), nil
}

// treeOrder sorts placements depth first: a parent before its children, siblings by ord.
func treeOrder(all []Placement) []Placement {
	kids := map[string][]Placement{}
	for _, p := range all {
		kids[p.Parent] = append(kids[p.Parent], p)
	}
	for k := range kids {
		slices.SortFunc(kids[k], func(a, b Placement) int { return a.Ord - b.Ord })
	}
	out := make([]Placement, 0, len(all))
	var walk func(string)
	walk = func(parent string) {
		for _, p := range kids[parent] {
			out = append(out, p)
			walk(p.ItemID)
		}
	}
	walk("")
	return out
}

// Placements lists a map's placements depth first (parent, then children by order).
func (s *Store) Placements(ctx context.Context, user, mapID string) ([]Placement, error) {
	if _, err := s.Map(ctx, user, mapID); err != nil {
		return nil, err
	}
	return placements(ctx, s.DB, user, mapID)
}

// Placement returns one placement.
func (s *Store) Placement(ctx context.Context, user, mapID, item string) (*Placement, error) {
	p, err := scanPlacement(s.DB.QueryRowContext(ctx, `SELECT `+placementCols+` FROM kb_placements WHERE user_id=? AND map_id=? AND item_id=?`, user, mapID, item))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFoundf("item %s is not on map %s", item, mapID)
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// ItemPlacements lists every placement of an item, on all maps.
func (s *Store) ItemPlacements(ctx context.Context, user, item string) ([]Placement, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+placementCols+` FROM kb_placements WHERE user_id=? AND item_id=? ORDER BY map_id`, user, item)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Placement{}
	for rows.Next() {
		p, err := scanPlacement(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Tree returns a map with its placements, links and regions.
func (s *Store) Tree(ctx context.Context, user, mapID string) (*MapTree, error) {
	m, err := s.Map(ctx, user, mapID)
	if err != nil {
		return nil, err
	}
	ps, err := placements(ctx, s.DB, user, mapID)
	if err != nil {
		return nil, err
	}
	ls, err := s.Links(ctx, user, mapID)
	if err != nil {
		return nil, err
	}
	rs, err := s.Regions(ctx, user, mapID)
	if err != nil {
		return nil, err
	}
	if ps == nil {
		ps = []Placement{}
	}
	return &MapTree{Map: m, Placements: ps, Links: ls, Regions: rs}, nil
}

func validSpec(sp *PlacementSpec) error {
	if sp.Group == "" {
		sp.Group = GroupPlain
	}
	if !slices.Contains(groupKinds, sp.Group) {
		return errorf("group %q: expected one of plain, alternatives, sequence, tradeoff, parts", sp.Group)
	}
	if sp.Group != GroupTradeoff && (sp.AxisJa != "" || sp.AxisEn != "" || sp.TraitJa != "" || sp.TraitEn != "") {
		return errorf("axis and shared trait are for tradeoff groups only")
	}
	if sp.Expect < 0 {
		return errorf("expect must not be negative")
	}
	return nil
}

func siblings(ctx context.Context, q querier, user, mapID, parent string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT item_id FROM kb_placements WHERE user_id=? AND map_id=? AND parent=? ORDER BY ord`, user, mapID, parent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func writeOrder(ctx context.Context, q querier, user, mapID string, ids []string, now int64) error {
	for i, id := range ids {
		if _, err := q.ExecContext(ctx, `UPDATE kb_placements SET ord=?, updated_at=? WHERE user_id=? AND map_id=? AND item_id=? AND ord!=?`,
			i, now, user, mapID, id, i); err != nil {
			return err
		}
	}
	return nil
}

func clampAt(at, n int) int {
	if at < 0 || at > n {
		return n
	}
	return at
}

// InsertPlacement places an item on a map under parent at sibling index at (<0 or
// past the end: append). An empty parent makes the root, allowed only on an empty
// map. Later siblings move down by one; the new placement has no position yet.
func (s *Store) InsertPlacement(ctx context.Context, user, mapID string, sp PlacementSpec, at int) (*Placement, error) {
	if err := validSpec(&sp); err != nil {
		return nil, err
	}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		m, err := getMap(ctx, tx, user, mapID)
		if err != nil {
			return err
		}
		var home string
		if err := tx.QueryRowContext(ctx, `SELECT home_map FROM kb_items WHERE user_id=? AND id=?`, user, sp.ItemID).Scan(&home); errors.Is(err, sql.ErrNoRows) {
			return notFoundf("no item %s", sp.ItemID)
		} else if err != nil {
			return err
		}
		if sp.Parent == "" {
			if m.RootItem != "" {
				return errorf("map %s already has the root %s; give a parent", mapID, m.RootItem)
			}
		} else if _, err := placementTx(ctx, tx, user, mapID, sp.Parent); err != nil {
			return err
		}
		sibs, err := siblings(ctx, tx, user, mapID, sp.Parent)
		if err != nil {
			return err
		}
		now := s.now()
		_, err = tx.ExecContext(ctx, `INSERT INTO kb_placements(user_id, map_id, item_id, parent, ord, grp, axis_ja, axis_en, trait_ja,
			trait_en, expect, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			user, mapID, sp.ItemID, sp.Parent, len(sibs), sp.Group, sp.AxisJa, sp.AxisEn, sp.TraitJa, sp.TraitEn, sp.Expect, now, now)
		if isUnique(err) {
			return existsf("item %s is already on map %s", sp.ItemID, mapID)
		} else if err != nil {
			return err
		}
		sibs = slices.Insert(sibs, clampAt(at, len(sibs)), sp.ItemID)
		if err := writeOrder(ctx, tx, user, mapID, sibs, now); err != nil {
			return err
		}
		if sp.Parent == "" {
			if _, err := tx.ExecContext(ctx, `UPDATE kb_maps SET root_item=?, updated_at=? WHERE user_id=? AND id=?`, sp.ItemID, now, user, mapID); err != nil {
				return err
			}
		}
		if home == "" {
			if _, err := tx.ExecContext(ctx, `UPDATE kb_items SET home_map=? WHERE user_id=? AND id=?`, mapID, user, sp.ItemID); err != nil {
				return err
			}
		}
		return s.touchMap(ctx, tx, user, mapID, now)
	})
	if err != nil {
		return nil, err
	}
	return s.Placement(ctx, user, mapID, sp.ItemID)
}

func placementTx(ctx context.Context, q querier, user, mapID, item string) (Placement, error) {
	p, err := scanPlacement(q.QueryRowContext(ctx, `SELECT `+placementCols+` FROM kb_placements WHERE user_id=? AND map_id=? AND item_id=?`, user, mapID, item))
	if errors.Is(err, sql.ErrNoRows) {
		return p, notFoundf("item %s is not on map %s", item, mapID)
	}
	return p, err
}

// touchMap recomputes depth, region and block of every placement and bumps updated_at.
func (s *Store) touchMap(ctx context.Context, tx *sql.Tx, user, mapID string, now int64) error {
	all, err := placements(ctx, tx, user, mapID)
	if err != nil {
		return err
	}
	type derived struct {
		depth         int
		region, block string
	}
	d := map[string]derived{}
	for _, p := range all { // parents come first
		var x derived
		if p.Parent != "" {
			par := d[p.Parent]
			x = derived{depth: par.depth + 1, region: par.region, block: par.block}
			if x.depth == 1 {
				x.region = p.ItemID
			}
			if x.depth == 2 {
				x.block = p.ItemID
			}
		}
		d[p.ItemID] = x
		if x.depth != p.Depth || x.region != p.Region || x.block != p.Block {
			if _, err := tx.ExecContext(ctx, `UPDATE kb_placements SET depth=?, region=?, block=? WHERE user_id=? AND map_id=? AND item_id=?`,
				x.depth, x.region, x.block, user, mapID, p.ItemID); err != nil {
				return err
			}
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE kb_maps SET updated_at=? WHERE user_id=? AND id=?`, now, user, mapID)
	return err
}

// UpdatePlacement changes a placement's group kind, axis, shared trait and expect.
func (s *Store) UpdatePlacement(ctx context.Context, user, mapID string, sp PlacementSpec) (*Placement, error) {
	if err := validSpec(&sp); err != nil {
		return nil, err
	}
	r, err := s.DB.ExecContext(ctx, `UPDATE kb_placements SET grp=?, axis_ja=?, axis_en=?, trait_ja=?, trait_en=?, expect=?, updated_at=?
		WHERE user_id=? AND map_id=? AND item_id=?`, sp.Group, sp.AxisJa, sp.AxisEn, sp.TraitJa, sp.TraitEn, sp.Expect, s.now(), user, mapID, sp.ItemID)
	if err != nil {
		return nil, err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return nil, notFoundf("item %s is not on map %s", sp.ItemID, mapID)
	}
	return s.Placement(ctx, user, mapID, sp.ItemID)
}

// MovePlacement moves a placement (with its subtree) under newParent at sibling index
// at. The old sibling list closes the gap; the root cannot move.
func (s *Store) MovePlacement(ctx context.Context, user, mapID, item, newParent string, at int) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		p, err := placementTx(ctx, tx, user, mapID, item)
		if err != nil {
			return err
		}
		if p.Parent == "" {
			return errorf("the root of a map cannot move")
		}
		if newParent == "" {
			return errorf("a parent is required")
		}
		// The new parent must exist and not be inside the moved subtree.
		for anc := newParent; anc != ""; {
			if anc == item {
				return errorf("cannot move %s under its own subtree", item)
			}
			ap, err := placementTx(ctx, tx, user, mapID, anc)
			if err != nil {
				return err
			}
			anc = ap.Parent
		}
		now := s.now()
		old, err := siblings(ctx, tx, user, mapID, p.Parent)
		if err != nil {
			return err
		}
		old = slices.DeleteFunc(old, func(id string) bool { return id == item })
		if p.Parent == newParent {
			old = slices.Insert(old, clampAt(at, len(old)), item)
			if err := writeOrder(ctx, tx, user, mapID, old, now); err != nil {
				return err
			}
			return s.touchMap(ctx, tx, user, mapID, now)
		}
		if err := writeOrder(ctx, tx, user, mapID, old, now); err != nil {
			return err
		}
		sibs, err := siblings(ctx, tx, user, mapID, newParent)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE kb_placements SET parent=?, ord=?, updated_at=? WHERE user_id=? AND map_id=? AND item_id=?`,
			newParent, len(sibs), now, user, mapID, item); err != nil {
			return err
		}
		sibs = slices.Insert(sibs, clampAt(at, len(sibs)), item)
		if err := writeOrder(ctx, tx, user, mapID, sibs, now); err != nil {
			return err
		}
		return s.touchMap(ctx, tx, user, mapID, now)
	})
}

// ReorderChildren sets the order of parent's children; order must name each exactly once.
func (s *Store) ReorderChildren(ctx context.Context, user, mapID, parent string, order []string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := getMap(ctx, tx, user, mapID); err != nil {
			return err
		}
		cur, err := siblings(ctx, tx, user, mapID, parent)
		if err != nil {
			return err
		}
		a, b := slices.Clone(cur), slices.Clone(order)
		slices.Sort(a)
		slices.Sort(b)
		if !slices.Equal(a, b) {
			return errorf("the order must name each child of %q exactly once", parent)
		}
		now := s.now()
		if err := writeOrder(ctx, tx, user, mapID, order, now); err != nil {
			return err
		}
		return s.touchMap(ctx, tx, user, mapID, now)
	})
}

// RemovePlacement removes a placement. With children it fails unless subtree is
// set, which removes the descendants too. Cross-links touching removed placements go.
func (s *Store) RemovePlacement(ctx context.Context, user, mapID, item string, subtree bool) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		p, err := placementTx(ctx, tx, user, mapID, item)
		if err != nil {
			return err
		}
		all, err := placements(ctx, tx, user, mapID)
		if err != nil {
			return err
		}
		gone := map[string]bool{item: true}
		for _, q := range all { // parents first, so one pass finds every descendant
			if gone[q.Parent] {
				gone[q.ItemID] = true
			}
		}
		if len(gone) > 1 && !subtree {
			return wrapped{"item " + item + " has children on map " + mapID + "; move them or remove the subtree", ErrInUse}
		}
		for id := range gone {
			if _, err := tx.ExecContext(ctx, `DELETE FROM kb_map_links WHERE user_id=? AND map_id=? AND (from_item=? OR to_item=?)`,
				user, mapID, id, id); err != nil {
				return err
			}
			for _, q := range []string{`DELETE FROM kb_placements WHERE user_id=? AND map_id=? AND item_id=?`,
				`DELETE FROM kb_branch_labels WHERE user_id=? AND map_id=? AND item_id=?`,
				`DELETE FROM kb_map_regions WHERE user_id=? AND map_id=? AND region=?`} {
				if _, err := tx.ExecContext(ctx, q, user, mapID, id); err != nil {
					return err
				}
			}
		}
		now := s.now()
		if p.Parent == "" {
			if _, err := tx.ExecContext(ctx, `UPDATE kb_maps SET root_item='' WHERE user_id=? AND id=?`, user, mapID); err != nil {
				return err
			}
		} else {
			sibs, err := siblings(ctx, tx, user, mapID, p.Parent)
			if err != nil {
				return err
			}
			if err := writeOrder(ctx, tx, user, mapID, sibs, now); err != nil {
				return err
			}
		}
		return s.touchMap(ctx, tx, user, mapID, now)
	})
}

// --- cross-links

// AddLink stores (or replaces the phrase of) a cross-link between two placements.
func (s *Store) AddLink(ctx context.Context, user string, l Link) error {
	if l.From == l.To {
		return errorf("a cross-link needs two different items")
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, id := range []string{l.From, l.To} {
			if _, err := placementTx(ctx, tx, user, l.MapID, id); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO kb_map_links(user_id, map_id, from_item, to_item, ja, en, created_at) VALUES(?,?,?,?,?,?,?)
			ON CONFLICT(user_id, map_id, from_item, to_item) DO UPDATE SET ja=excluded.ja, en=excluded.en`,
			user, l.MapID, l.From, l.To, l.Ja, l.En, s.now())
		return err
	})
}

// RemoveLink deletes a cross-link.
func (s *Store) RemoveLink(ctx context.Context, user, mapID, from, to string) error {
	r, err := s.DB.ExecContext(ctx, `DELETE FROM kb_map_links WHERE user_id=? AND map_id=? AND from_item=? AND to_item=?`, user, mapID, from, to)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return notFoundf("no link %s → %s on map %s", from, to, mapID)
	}
	return nil
}

// Links lists a map's cross-links ("" = every map) in insertion order.
func (s *Store) Links(ctx context.Context, user, mapID string) ([]Link, error) {
	q := `SELECT map_id, from_item, to_item, ja, en FROM kb_map_links WHERE user_id=?`
	args := []any{user}
	if mapID != "" {
		q += ` AND map_id=?`
		args = append(args, mapID)
	}
	rows, err := s.DB.QueryContext(ctx, q+` ORDER BY map_id, created_at, rowid`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Link{}
	for rows.Next() {
		var l Link
		if err := rows.Scan(&l.MapID, &l.From, &l.To, &l.Ja, &l.En); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// --- layout and editions

// Regions lists a map's region blocks by order.
func (s *Store) Regions(ctx context.Context, user, mapID string) ([]Region, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT region, side, ord, row, col, rows, cols, shape, reserved_rows, used_rows, overflow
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

// CurrentLayout reads the stored positions (laid-out placements only) and regions.
func (s *Store) CurrentLayout(ctx context.Context, user, mapID string) (*Layout, error) {
	ps, err := s.Placements(ctx, user, mapID)
	if err != nil {
		return nil, err
	}
	l := &Layout{Positions: []Position{}}
	for _, p := range ps {
		if p.Row != nil && p.Col != nil {
			ind := 0
			if p.Indent != nil {
				ind = *p.Indent
			}
			l.Positions = append(l.Positions, Position{ItemID: p.ItemID, Row: *p.Row, Col: *p.Col, Indent: ind})
		}
	}
	if l.Regions, err = s.Regions(ctx, user, mapID); err != nil {
		return nil, err
	}
	return l, nil
}

// SetLayout stores positions (placements not listed keep theirs) and replaces the
// region blocks when regions is non-nil, in one transaction.
func (s *Store) SetLayout(ctx context.Context, user, mapID string, l *Layout) error {
	return s.tx(ctx, func(tx *sql.Tx) error { return setLayout(ctx, tx, user, mapID, l, s.now()) })
}

func setLayout(ctx context.Context, tx *sql.Tx, user, mapID string, l *Layout, now int64) error {
	if _, err := getMap(ctx, tx, user, mapID); err != nil {
		return err
	}
	for _, p := range l.Positions {
		r, err := tx.ExecContext(ctx, `UPDATE kb_placements SET row=?, col=?, indent=? WHERE user_id=? AND map_id=? AND item_id=?`,
			p.Row, p.Col, p.Indent, user, mapID, p.ItemID)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return notFoundf("item %s is not on map %s", p.ItemID, mapID)
		}
	}
	if l.Regions != nil {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kb_map_regions WHERE user_id=? AND map_id=?`, user, mapID); err != nil {
			return err
		}
		for _, r := range l.Regions {
			shape := string(r.Shape)
			if shape == "" {
				shape = "[]"
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO kb_map_regions(user_id, map_id, region, side, ord, row, col, rows, cols, shape,
				reserved_rows, used_rows, overflow) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, user, mapID, r.Region, r.Side, r.Ord, r.Row, r.Col,
				r.Rows, r.Cols, shape, r.ReservedRows, r.UsedRows, boolInt(r.Overflow)); err != nil {
				return err
			}
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE kb_maps SET updated_at=? WHERE user_id=? AND id=?`, now, user, mapID)
	return err
}

// ProposeEdition stores a layout as the next edition number, state proposed.
func (s *Store) ProposeEdition(ctx context.Context, user, mapID, arrangement string, snap *Layout, m Metrics) (*Edition, error) {
	if arrangement != ArrangeHybrid && arrangement != ArrangeBlocks {
		return nil, errorf("arrangement %q: expected hybrid or blocks", arrangement)
	}
	var ed int
	err := s.tx(ctx, func(tx *sql.Tx) error {
		cur, err := getMap(ctx, tx, user, mapID)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(edition), 0) FROM kb_map_editions WHERE user_id=? AND map_id=?`, user, mapID).Scan(&ed); err != nil {
			return err
		}
		ed = max(ed, cur.Edition) + 1
		sb, _ := json.Marshal(snap)
		mb, _ := json.Marshal(m)
		_, err = tx.ExecContext(ctx, `INSERT INTO kb_map_editions(user_id, map_id, edition, arrangement, state, snapshot, metrics, created_at)
			VALUES(?,?,?,?,?,?,?,?)`, user, mapID, ed, arrangement, EditionProposed, string(sb), string(mb), s.now())
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.Edition(ctx, user, mapID, ed)
}

// Edition returns one stored edition.
func (s *Store) Edition(ctx context.Context, user, mapID string, ed int) (*Edition, error) {
	es, err := s.editions(ctx, s.DB, user, mapID, ed)
	if err != nil {
		return nil, err
	}
	if len(es) == 0 {
		return nil, notFoundf("no edition %d of map %s", ed, mapID)
	}
	return &es[0], nil
}

// Editions lists a map's stored editions, newest first.
func (s *Store) Editions(ctx context.Context, user, mapID string) ([]Edition, error) {
	return s.editions(ctx, s.DB, user, mapID, 0)
}

func (s *Store) editions(ctx context.Context, q querier, user, mapID string, only int) ([]Edition, error) {
	query := `SELECT map_id, edition, arrangement, state, snapshot, metrics, created_at, decided_at FROM kb_map_editions WHERE user_id=? AND map_id=?`
	args := []any{user, mapID}
	if only > 0 {
		query += ` AND edition=?`
		args = append(args, only)
	}
	rows, err := q.QueryContext(ctx, query+` ORDER BY edition DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Edition{}
	for rows.Next() {
		var e Edition
		var snap, met string
		if err := rows.Scan(&e.MapID, &e.Edition, &e.Arrangement, &e.State, &snap, &met, &e.CreatedAt, &e.DecidedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(snap), &e.Snapshot)
		_ = json.Unmarshal([]byte(met), &e.Metrics)
		out = append(out, e)
	}
	return out, rows.Err()
}

// DecideEdition adopts or discards a proposed edition. Adopting stores its snapshot
// as the map's layout, its arrangement and number as the map's, in one transaction.
func (s *Store) DecideEdition(ctx context.Context, user, mapID string, ed int, adopt bool) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		es, err := s.editions(ctx, tx, user, mapID, ed)
		if err != nil {
			return err
		}
		if len(es) == 0 {
			return notFoundf("no edition %d of map %s", ed, mapID)
		}
		e := es[0]
		if e.State != EditionProposed {
			return errorf("edition %d is already %s", ed, e.State)
		}
		now := s.now()
		state := EditionDiscarded
		if adopt {
			state = EditionAdopted
		}
		if _, err := tx.ExecContext(ctx, `UPDATE kb_map_editions SET state=?, decided_at=? WHERE user_id=? AND map_id=? AND edition=?`,
			state, now, user, mapID, ed); err != nil {
			return err
		}
		if !adopt {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE kb_map_editions SET state=?, decided_at=? WHERE user_id=? AND map_id=? AND state=?`,
			EditionDiscarded, now, user, mapID, EditionProposed); err != nil {
			return err
		}
		snap := e.Snapshot
		if snap.Regions == nil {
			snap.Regions = []Region{}
		}
		if err := setLayout(ctx, tx, user, mapID, &snap, now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE kb_maps SET edition=?, arrangement=? WHERE user_id=? AND id=?`, ed, e.Arrangement, user, mapID)
		return err
	})
}
