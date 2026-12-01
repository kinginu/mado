package kb

import (
	"context"
	"slices"
	"strings"
)

// ItemMaps is an item with the maps it is placed on.
type ItemMaps struct {
	Item
	Maps []string `json:"maps"`
}

// ItemsOnMaps lists items placed on at least min maps, most maps first.
func (s *Store) ItemsOnMaps(ctx context.Context, user string, min int) ([]ItemMaps, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT item_id, group_concat(map_id, ' ') FROM kb_placements WHERE user_id=?
		GROUP BY item_id HAVING COUNT(*) >= ? ORDER BY COUNT(*) DESC, item_id`, user, min)
	if err != nil {
		return nil, err
	}
	type row struct{ id, maps string }
	var rs []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.maps); err != nil {
			rows.Close()
			return nil, err
		}
		rs = append(rs, r)
	}
	rows.Close()
	out := []ItemMaps{}
	for _, r := range rs {
		it, err := s.Item(ctx, user, r.id)
		if err != nil {
			return nil, err
		}
		maps := strings.Fields(r.maps)
		slices.Sort(maps)
		out = append(out, ItemMaps{Item: *it, Maps: maps})
	}
	return out, nil
}

// ItemsWithoutPage lists items that no page or section describes (未作成).
func (s *Store) ItemsWithoutPage(ctx context.Context, user string) ([]Item, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+itemCols+` FROM kb_items i WHERE user_id=?
		AND NOT EXISTS (SELECT 1 FROM kb_item_links l WHERE l.user_id=i.user_id AND l.item_id=i.id) ORDER BY id`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Item{}
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

// PagesOnNoMap lists pages none of whose described items is placed on a map.
func (s *Store) PagesOnNoMap(ctx context.Context, user string) ([]Page, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, path, title, type, '', version, label, lead, item, created_at, updated_at FROM kb_pages p
		WHERE user_id=? AND NOT EXISTS (SELECT 1 FROM kb_item_links l JOIN kb_placements x ON x.user_id=l.user_id AND x.item_id=l.item_id
		WHERE l.user_id=p.user_id AND l.page_id=p.id) ORDER BY path`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Page{}
	for rows.Next() {
		p, err := scanPage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// ItemRelations counts an item's relations over all maps: placements, distinct
// children, and cross-links in either direction.
type ItemRelations struct {
	Item
	Maps     int `json:"maps"`
	Children int `json:"children"`
	Links    int `json:"links"`
	Total    int `json:"total"`
}

// ItemsByRelations lists placed items by their number of relations, most first.
func (s *Store) ItemsByRelations(ctx context.Context, user string, limit int) ([]ItemRelations, error) {
	if limit <= 0 {
		limit = 100
	}
	// grouped once each: a correlated count on parent has no index to use (it scanned
	// every placement per item)
	rows, err := s.DB.QueryContext(ctx, `WITH
		m AS (SELECT item_id id, COUNT(*) n FROM kb_placements WHERE user_id=?1 GROUP BY item_id),
		c AS (SELECT parent id, COUNT(DISTINCT item_id) n FROM kb_placements WHERE user_id=?1 AND parent<>'' GROUP BY parent),
		e AS (SELECT id, COUNT(*) n FROM (SELECT from_item id FROM kb_map_links WHERE user_id=?1
			UNION ALL SELECT to_item FROM kb_map_links WHERE user_id=?1 AND to_item<>from_item) GROUP BY id)
		SELECT m.id, m.n, COALESCE(c.n, 0), COALESCE(e.n, 0) FROM m JOIN kb_items i ON i.user_id=?1 AND i.id=m.id
		LEFT JOIN c ON c.id=m.id LEFT JOIN e ON e.id=m.id`, user)
	if err != nil {
		return nil, err
	}
	var rs []ItemRelations
	for rows.Next() {
		var r ItemRelations
		if err := rows.Scan(&r.ID, &r.Maps, &r.Children, &r.Links); err != nil {
			rows.Close()
			return nil, err
		}
		r.Total = r.Maps + r.Children + r.Links
		rs = append(rs, r)
	}
	rows.Close()
	slices.SortStableFunc(rs, func(a, b ItemRelations) int {
		if a.Total != b.Total {
			return b.Total - a.Total
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(rs) > limit {
		rs = rs[:limit]
	}
	out := make([]ItemRelations, 0, len(rs))
	for _, r := range rs {
		it, err := s.Item(ctx, user, r.ID)
		if err != nil {
			return nil, err
		}
		r.Item = *it
		out = append(out, r)
	}
	return out, nil
}

// NodeState is what a map shows for a node (DESIGN §33.7): the page or section that
// describes it (none: 未作成), whether that has unread text, and the understanding.
type NodeState struct {
	ItemID    string `json:"item_id"`
	Region    string `json:"region"`
	PageID    string `json:"page_id,omitempty"`
	SectionID string `json:"section_id,omitempty"`
	HasPage   bool   `json:"has_page"`
	Unread    bool   `json:"unread"`
	Level     string `json:"level"`
}

// Tally counts nodes by the three display strengths and the page states.
type Tally struct {
	Total  int `json:"total"`
	Known  int `json:"known"`
	Vague  int `json:"vague"`
	Other  int `json:"other"` // unknown and unrated
	NoPage int `json:"no_page"`
	Unread int `json:"unread"`
}

func (t *Tally) add(n NodeState) {
	t.Total++
	switch n.Level {
	case Known:
		t.Known++
	case Vague:
		t.Vague++
	default:
		t.Other++
	}
	if !n.HasPage {
		t.NoPage++
	}
	if n.Unread {
		t.Unread++
	}
}

// MapCounts is a map's tally overall and per region.
type MapCounts struct {
	MapID   string           `json:"map_id"`
	All     Tally            `json:"all"`
	Regions map[string]Tally `json:"regions"`
}

// NodeStates lists the display state of every placement of a map, in tree order.
// The first link of an item (whole page before sections) is its page.
func (s *Store) NodeStates(ctx context.Context, user, mapID string) ([]NodeState, error) {
	ps, err := s.Placements(ctx, user, mapID)
	if err != nil {
		return nil, err
	}
	links, err := s.ItemLinks(ctx, user, "")
	if err != nil {
		return nil, err
	}
	byItem := map[string][]ItemLink{}
	for _, l := range links {
		byItem[l.ItemID] = append(byItem[l.ItemID], l)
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
	out := make([]NodeState, 0, len(ps))
	for _, p := range ps {
		n := NodeState{ItemID: p.ItemID, Region: p.Region, Level: Unrated}
		if l, ok := level[p.ItemID]; ok {
			n.Level = l
		}
		for i, l := range byItem[p.ItemID] {
			if i == 0 {
				n.HasPage, n.PageID, n.SectionID = true, l.PageID, l.SectionID
			}
			if l.SectionID == "" && len(unread[l.PageID]) > 0 || l.SectionID != "" && unread[l.PageID][l.SectionID] {
				n.Unread = true
			}
		}
		out = append(out, n)
	}
	return out, nil
}

func (s *Store) unreadSet(ctx context.Context, user string) (map[string]map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT s.page_id, s.section_id FROM kb_sections s LEFT JOIN kb_read_marks r
		ON r.user_id=s.user_id AND r.page_id=s.page_id AND r.section_id=s.section_id
		WHERE s.user_id=? AND (r.state IS NULL OR r.state!='read' OR r.version < s.version)`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]bool{}
	for rows.Next() {
		var p, sec string
		if err := rows.Scan(&p, &sec); err != nil {
			return nil, err
		}
		if out[p] == nil {
			out[p] = map[string]bool{}
		}
		out[p][sec] = true
	}
	return out, rows.Err()
}

// Counts tallies a map's nodes overall and per region (the root counts only overall).
func (s *Store) Counts(ctx context.Context, user, mapID string) (*MapCounts, error) {
	ns, err := s.NodeStates(ctx, user, mapID)
	if err != nil {
		return nil, err
	}
	c := &MapCounts{MapID: mapID, Regions: map[string]Tally{}}
	for _, n := range ns {
		c.All.add(n)
		if n.Region != "" {
			t := c.Regions[n.Region]
			t.add(n)
			c.Regions[n.Region] = t
		}
	}
	return c, nil
}
