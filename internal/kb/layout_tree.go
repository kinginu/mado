package kb

import "slices"

// The tree the layouter works on, the reservations taken from expect, and the
// interior layout of a topic block shared by both arrangements.

type lnode struct {
	id, parent string
	kids       []string
	group      string
	expect     int
	depth      int
}

type ltree struct {
	root  string
	n     map[string]*lnode
	order []string // pre-order, siblings by ord
	desc  map[string]int
	eff   map[string]int // expect overrides (editions)
	cur   bool           // editions: expect is at least the current count
}

func newLTree(t *MapTree) *ltree {
	tr := &ltree{n: map[string]*lnode{}, desc: map[string]int{}}
	ps := slices.Clone(t.Placements)
	slices.SortStableFunc(ps, func(a, b Placement) int { return a.Ord - b.Ord })
	for _, p := range ps {
		tr.n[p.ItemID] = &lnode{id: p.ItemID, parent: p.Parent, group: p.Group, expect: p.Expect}
	}
	for _, p := range ps {
		if p.Parent == "" {
			if tr.root == "" {
				tr.root = p.ItemID
			}
			continue
		}
		if par := tr.n[p.Parent]; par != nil {
			par.kids = append(par.kids, p.ItemID)
		}
	}
	var walk func(id string, d int)
	walk = func(id string, d int) {
		n := tr.n[id]
		n.depth = d
		tr.order = append(tr.order, id)
		for _, k := range n.kids {
			walk(k, d+1)
		}
	}
	if tr.root != "" {
		walk(tr.root, 0)
	}
	return tr
}

func (tr *ltree) descendants(id string) int {
	if v, ok := tr.desc[id]; ok {
		return v
	}
	s := 0
	for _, k := range tr.n[id].kids {
		s += 1 + tr.descendants(k)
	}
	tr.desc[id] = s
	return s
}

func (tr *ltree) regions() []string {
	if tr.root == "" {
		return nil
	}
	return tr.n[tr.root].kids
}

// regionOf is the depth-1 ancestor of id (id itself for a region), topicOf the depth-2.
func (tr *ltree) regionOf(id string) string {
	for n := tr.n[id]; n != nil; n = tr.n[n.parent] {
		if n.depth == 1 {
			return n.id
		}
	}
	return ""
}

func (tr *ltree) topicOf(id string) string {
	for n := tr.n[id]; n != nil; n = tr.n[n.parent] {
		if n.depth == 2 {
			return n.id
		}
	}
	return ""
}

func (tr *ltree) inSubtree(id, root string) bool {
	for n := tr.n[id]; n != nil; n = tr.n[n.parent] {
		if n.id == root {
			return true
		}
	}
	return false
}

func (tr *ltree) subtree(id string) []string {
	out := []string{id}
	for _, k := range tr.n[id].kids {
		out = append(out, tr.subtree(k)...)
	}
	return out
}

// isPair: the node's children are laid out as a trade-off pair sharing one row; the
// axis and shared trait are drawn on the parent's row. A trade-off inside a side of
// another pair has no room for a second column and is laid out as a list.
func (tr *ltree) isPair(id string) bool {
	n := tr.n[id]
	if n == nil || n.group != GroupTradeoff || len(n.kids) > 2 || n.depth < 2 {
		return false
	}
	for a := tr.n[n.parent]; a != nil && a.depth >= 2; a = tr.n[a.parent] {
		if a.group == GroupTradeoff && len(a.kids) <= 2 {
			return false
		}
	}
	return true
}

func (tr *ltree) expectOf(id string) (int, bool) {
	n := tr.n[id]
	e, ok := n.expect, n.expect > 0
	if v, has := tr.eff[id]; has {
		e, ok = v, true
	}
	if ok && tr.cur {
		e = max(e, tr.descendants(id))
	}
	return e, ok
}

func (tr *ltree) reservedDesc(id string) int {
	e, ok := tr.expectOf(id)
	if !ok {
		return tr.descendants(id)
	}
	return max(e, tr.descendants(id))
}

func (tr *ltree) childReserve(id string) int {
	acc := 0
	for _, k := range tr.n[id].kids {
		acc += 1 + tr.reservedDesc(k)
	}
	return acc
}

// slack is the rows a node keeps free for descendants its children do not reserve;
// a child list that reserves more than its parent's expect is repaired to zero slack.
func (tr *ltree) slack(id string) int {
	e, ok := tr.expectOf(id)
	if !ok {
		return 0
	}
	return max(0, e-tr.childReserve(id))
}

// ReserveIssue is a child list that reserves more rows than its parent's expect.
type ReserveIssue struct {
	Item     string `json:"item"`
	Expect   int    `json:"expect"`
	Children int    `json:"children_reserve"`
}

func (tr *ltree) reserveIssues() []ReserveIssue {
	var out []ReserveIssue
	for _, id := range tr.order {
		if e, ok := tr.expectOf(id); ok && len(tr.n[id].kids) > 0 {
			if c := tr.childReserve(id); c > e {
				out = append(out, ReserveIssue{Item: id, Expect: e, Children: c})
			}
		}
	}
	return out
}

// pairIndent is the indent of a trade-off's second item: one step past the axis,
// which sits halfway between the first item's indent and the right edge available
// (the lane's, or the axis of an enclosing pair for its first side).
func pairIndent(ind, right int) int {
	first := ind + 1
	axis := first + max(2, (right-first)/2)
	return axis + 1
}

// body lays out the children of id below it from row0, with the parent at indent
// ind, writing into pos; it returns the rows taken including the node's slack.
func (tr *ltree) body(p *GridParams, id string, row0, ind, right, col int, pos map[string]Position, withSlack bool) int {
	n := tr.n[id]
	used := 0
	if tr.isPair(id) && len(n.kids) > 0 {
		second := pairIndent(ind, right)
		ins, rights := []int{ind + 1, second}, []int{second - 1, right}
		best := 0
		for i, k := range n.kids {
			pos[k] = Position{ItemID: k, Row: row0, Col: col, Indent: ins[i]}
			best = max(best, tr.body(p, k, row0+1, ins[i], rights[i], col, pos, withSlack))
		}
		used = 1 + best
	} else {
		r := row0
		for _, k := range n.kids {
			pos[k] = Position{ItemID: k, Row: r, Col: col, Indent: ind + 1}
			r += 1 + tr.body(p, k, r+1, ind+1, right, col, pos, withSlack)
		}
		used = r - row0
	}
	if withSlack {
		used += tr.slack(id)
	}
	return used
}

// blockRows is a topic block's height with its reservations.
func (tr *ltree) blockRows(p *GridParams, topic string) int {
	return 1 + tr.body(p, topic, 1, 0, p.LaneSteps, 0, map[string]Position{}, true)
}

// layBlock writes a topic block at row, lane col.
func (tr *ltree) layBlock(p *GridParams, topic string, row, col int, pos map[string]Position) int {
	pos[topic] = Position{ItemID: topic, Row: row, Col: col}
	return 1 + tr.body(p, topic, row+1, 0, p.LaneSteps, col, pos, true)
}
