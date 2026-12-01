package kb

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
)

// The sheet's geometry while the layouter works: node positions, region lanes and
// the free cells around them. Region rows are decoded from and encoded to the stored
// Region (box, shape) so that a stored layout is the whole state: reservations are
// the free rows between a node's subtree and whatever follows it.

// lane is a column of rows [top, bot) a region owns. piece: a detached part (an
// annex or an extension that is not next to the region's lanes).
type lane struct {
	col, top, bot int
	piece         bool
}

type rgeo struct {
	id, side string
	ord      int
	lanes    []lane
	overflow bool
}

func isStanding(side string) bool { return side == "top" }

type geo struct {
	p      *GridParams
	tr     *ltree
	arr    string
	pos    map[string]Position
	reg    map[string]*rgeo
	events []string
}

func newGeo(p *GridParams, tr *ltree, arr string) *geo {
	return &geo{p: p, tr: tr, arr: arr, pos: map[string]Position{}, reg: map[string]*rgeo{}}
}

// regularLane is lane i of a region in its stored order, anchored at the heading.
func regularLane(arr, side string, head Position, i, h int) lane {
	c := head.Col + i
	if arr == ArrangeHybrid && side == "left" {
		c = head.Col - i
	}
	if arr == ArrangeHybrid && isStanding(side) {
		return lane{col: c, top: head.Row - 1 - h, bot: head.Row - 1}
	}
	return lane{col: c, top: head.Row + 2, bot: head.Row + 2 + h}
}

type pieceJSON struct {
	Col  int `json:"col"`
	Row  int `json:"row"`
	Rows int `json:"rows"`
}

func decodeGeo(p *GridParams, tr *ltree, arr string, l *Layout) *geo {
	g := newGeo(p, tr, arr)
	if l == nil {
		return g
	}
	for _, ps := range l.Positions {
		if tr.n[ps.ItemID] != nil {
			g.pos[ps.ItemID] = ps
		}
	}
	for _, r := range l.Regions {
		n := tr.n[r.Region]
		head, ok := g.pos[r.Region]
		if n == nil || n.depth != 1 || !ok {
			continue
		}
		rg := &rgeo{id: r.Region, side: r.Side, ord: r.Ord, overflow: r.Overflow}
		var entries []json.RawMessage
		_ = json.Unmarshal(r.Shape, &entries)
		i := 0
		for _, e := range entries {
			var h int
			if json.Unmarshal(e, &h) == nil {
				rg.lanes = append(rg.lanes, regularLane(arr, r.Side, head, i, h))
				i++
				continue
			}
			var pc pieceJSON
			if json.Unmarshal(e, &pc) == nil {
				rg.lanes = append(rg.lanes, lane{col: pc.Col, top: pc.Row, bot: pc.Row + pc.Rows, piece: true})
			}
		}
		g.reg[r.Region] = rg
	}
	return g
}

// layout encodes the geometry; regions follow the tree's region order.
func (g *geo) layout() *Layout {
	l := &Layout{Positions: []Position{}, Regions: []Region{}}
	for _, id := range g.tr.order {
		if ps, ok := g.pos[id]; ok {
			ps.ItemID = id
			l.Positions = append(l.Positions, ps)
		}
	}
	for _, id := range g.tr.regions() {
		rg := g.reg[id]
		head, ok := g.pos[id]
		if rg == nil || !ok {
			continue
		}
		var shape []any
		r0, r1, c0, c1 := head.Row, head.Row+1, head.Col, head.Col
		res := 0
		for _, ln := range rg.lanes {
			if ln.piece {
				shape = append(shape, pieceJSON{Col: ln.col, Row: ln.top, Rows: ln.bot - ln.top})
			} else {
				shape = append(shape, ln.bot-ln.top)
			}
			r0, r1 = min(r0, ln.top), max(r1, ln.bot)
			c0, c1 = min(c0, ln.col), max(c1, ln.col)
			res += ln.bot - ln.top
		}
		if shape == nil {
			shape = []any{}
		}
		sb, _ := json.Marshal(shape)
		l.Regions = append(l.Regions, Region{Region: id, Side: rg.side, Ord: rg.ord, Row: r0, Col: c0, Rows: r1 - r0, Cols: c1 - c0 + 1,
			Shape: sb, ReservedRows: res, UsedRows: g.usedRows(rg), Overflow: rg.overflow})
	}
	return l
}

// usedRows counts, per lane, the rows from the lane's anchored edge to its farthest
// occupied row.
func (g *geo) usedRows(rg *rgeo) int {
	u := 0
	for i := range rg.lanes {
		ln := rg.lanes[i]
		lo, hi := math.MaxInt, math.MinInt
		for _, id := range g.laneNodes(rg, i) {
			lo, hi = min(lo, g.pos[id].Row), max(hi, g.pos[id].Row)
		}
		if hi == math.MinInt {
			continue
		}
		if isStanding(rg.side) && g.arr == ArrangeHybrid && !ln.piece {
			u += ln.bot - lo
		} else {
			u += hi + 1 - ln.top
		}
	}
	return u
}

// laneNodes are the region's positioned nodes inside lane i.
func (g *geo) laneNodes(rg *rgeo, i int) []string {
	ln := rg.lanes[i]
	var out []string
	for _, id := range g.tr.subtree(rg.id)[1:] {
		if ps, ok := g.pos[id]; ok && ps.Col == ln.col && ps.Row >= ln.top && ps.Row < ln.bot {
			out = append(out, id)
		}
	}
	return out
}

func (g *geo) laneIndex(rg *rgeo, ps Position) int {
	for i, ln := range rg.lanes {
		if ps.Col == ln.col && ps.Row >= ln.top && ps.Row < ln.bot {
			return i
		}
	}
	return -1
}

// blocksIn lists the topic blocks of lane i by row.
func (g *geo) blocksIn(rg *rgeo, i int) []string {
	var out []string
	for _, t := range g.tr.n[rg.id].kids {
		if ps, ok := g.pos[t]; ok && g.laneIndex(rg, ps) == i {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return g.pos[a].Row - g.pos[b].Row })
	return out
}

// --- free cells

// owner returns the region owning cell (col,row) ("" = free). A region owns its
// lanes and the rows between its heading and its regular lanes.
func (g *geo) owner(col, row int) string {
	for _, id := range sortedKeys(g.reg) {
		rg := g.reg[id]
		head := g.pos[id]
		for _, ln := range rg.lanes {
			if ln.col != col {
				continue
			}
			top, bot := ln.top, ln.bot
			if !ln.piece {
				top, bot = min(top, head.Row), max(bot, head.Row+1)
			}
			if row >= top && row < bot {
				return id
			}
		}
		if col == head.Col && row == head.Row {
			return id
		}
	}
	return ""
}

func (g *geo) freeCells(col, r0, r1 int, except string) bool {
	for r := r0; r < r1; r++ {
		if o := g.owner(col, r); o != "" && o != except {
			return false
		}
	}
	return true
}

// --- spans inside a block

func (g *geo) posKids(id string) []string {
	var out []string
	for _, k := range g.tr.n[id].kids {
		if _, ok := g.pos[k]; ok {
			out = append(out, k)
		}
	}
	return out
}

// laidAsPair: the node's positioned children share a row (a trade-off pair).
func (g *geo) laidAsPair(id string) bool {
	if !g.tr.isPair(id) {
		return false
	}
	ks := g.posKids(id)
	return len(ks) < 2 || g.pos[ks[0]].Row == g.pos[ks[1]].Row
}

// occ is the last row of id's positioned subtree.
func (g *geo) occ(id string) int {
	r := g.pos[id].Row
	for _, k := range g.posKids(id) {
		r = max(r, g.occ(k))
	}
	return r
}

// end is the first row after id's span: the next sibling's row, the parent's end
// for the last child or a trade-off side, the next block (less its separator row)
// or the lane's end for a topic.
func (g *geo) end(id string) int {
	n := g.tr.n[id]
	if n.depth <= 1 {
		return math.MaxInt / 2
	}
	if n.depth == 2 {
		rg := g.reg[n.parent]
		if rg == nil {
			return math.MaxInt / 2
		}
		i := g.laneIndex(rg, g.pos[id])
		if i < 0 {
			return math.MaxInt / 2
		}
		bs := g.blocksIn(rg, i)
		j := slices.Index(bs, id)
		if j+1 < len(bs) {
			return g.pos[bs[j+1]].Row - 1
		}
		return rg.lanes[i].bot
	}
	if !g.laidAsPair(n.parent) {
		ks := g.posKids(n.parent)
		if j := slices.Index(ks, id); j >= 0 && j+1 < len(ks) {
			return g.pos[ks[j+1]].Row
		}
	}
	return g.end(n.parent)
}

// --- pushing rows

// shift is a set of nodes to move by dir rows, and lane edges to move with it.
type shift struct {
	nodes map[string]bool
	dir   int
	grow  []laneGrow
	other []string // other regions moved as a whole (the last resort)
}

type laneGrow struct {
	region string
	lane   int
	top    bool // the top edge moves up instead of the bottom edge down
}

func (s *shift) addSubtree(g *geo, root string, from int, below bool) {
	for _, id := range g.tr.subtree(root) {
		ps, ok := g.pos[id]
		if ok && ((below && ps.Row >= from) || (!below && ps.Row < from)) {
			s.nodes[id] = true
		}
	}
}

func (g *geo) rowAfter(id string, s *shift) int {
	r := g.pos[id].Row
	if s.nodes[id] {
		r += s.dir
	}
	return r
}

func (g *geo) occAfter(id string, s *shift) int {
	r := g.rowAfter(id, s)
	for _, k := range g.posKids(id) {
		r = max(r, g.occAfter(k, s))
	}
	return r
}

// pushDown makes row r free inside par's span: what is at or below r in the span
// moves down one row, climbing to the enclosing spans only while a span has no free
// row left, then to the lane (later blocks of the lane) and the lane's end.
func (g *geo) pushDown(par string, r int, level int) (*shift, bool) {
	s := &shift{nodes: map[string]bool{}, dir: 1}
	s.addSubtree(g, par, r, true)
	cur := par
	for {
		e := g.end(cur)
		occ := max(g.occAfter(cur, s), r)
		if occ < e {
			return s, true
		}
		if g.tr.n[cur].depth == 2 {
			break
		}
		s.addSubtree(g, g.tr.n[cur].parent, e, true)
		cur = g.tr.n[cur].parent
	}
	// The topic block is full: later blocks of its lane move down.
	topic := cur
	rg := g.reg[g.tr.n[topic].parent]
	i := g.laneIndex(rg, g.pos[topic])
	ln := rg.lanes[i]
	for _, id := range g.laneNodes(rg, i) {
		if !g.tr.inSubtree(id, topic) && g.pos[id].Row > g.pos[topic].Row {
			s.nodes[id] = true
		}
	}
	last := r
	for _, id := range g.laneNodes(rg, i) {
		last = max(last, g.rowAfter(id, s))
	}
	if last < ln.bot {
		return s, true
	}
	standingLane := g.arr == ArrangeHybrid && isStanding(rg.side) && !ln.piece
	if level == 0 || standingLane {
		return s, false
	}
	s.grow = append(s.grow, laneGrow{region: rg.id, lane: i})
	if g.freeCells(ln.col, ln.bot, ln.bot+1, rg.id) {
		return s, true
	}
	if level < 2 {
		return s, false
	}
	s.other = g.pushedRegions(rg.id, ln.col, ln.bot)
	return s, s.other != nil
}

// pushUp makes room above row r instead: everything of the lane above r moves up
// one row into the lane's free rows at the top, or the lane grows upward (standing
// lanes and pieces).
func (g *geo) pushUp(par string, r int, extend bool) (*shift, bool) {
	s := &shift{nodes: map[string]bool{}, dir: -1}
	topic := g.tr.topicOf(par)
	rg := g.reg[g.tr.n[topic].parent]
	i := g.laneIndex(rg, g.pos[topic])
	ln := rg.lanes[i]
	first := math.MaxInt
	for _, id := range g.laneNodes(rg, i) {
		if g.pos[id].Row < r {
			s.nodes[id] = true
			first = min(first, g.pos[id].Row)
		}
	}
	if first == math.MaxInt || first-1 >= ln.top {
		return s, true
	}
	canGrowUp := ln.piece || (g.arr == ArrangeHybrid && isStanding(rg.side))
	if !extend || !canGrowUp || !g.freeCells(ln.col, ln.top-1, ln.top, rg.id) {
		return s, false
	}
	s.grow = append(s.grow, laneGrow{region: rg.id, lane: i, top: true})
	return s, true
}

// pushedRegions is the last resort when a lane cannot grow: the regions in the way
// (and whatever they would run into) move down one row as a whole.
func (g *geo) pushedRegions(self string, col, row int) []string {
	in := map[string]bool{}
	queue := []string{g.owner(col, row)}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if id == "" || in[id] {
			continue
		}
		if id == self {
			return nil
		}
		in[id] = true
		rg := g.reg[id]
		head := g.pos[id]
		for _, ln := range rg.lanes {
			bot := ln.bot
			if !ln.piece {
				bot = max(bot, head.Row+1)
			}
			queue = append(queue, g.owner(ln.col, bot))
		}
		queue = append(queue, g.owner(head.Col, head.Row+1))
	}
	return sortedKeys(in)
}

// apply moves the nodes and lane edges of a shift.
func (g *geo) apply(s *shift) {
	for id := range s.nodes {
		ps := g.pos[id]
		ps.Row += s.dir
		g.pos[id] = ps
	}
	for _, lg := range s.grow {
		rg := g.reg[lg.region]
		if lg.top {
			rg.lanes[lg.lane].top--
		} else {
			rg.lanes[lg.lane].bot++
		}
		rg.overflow = true
	}
	for _, id := range s.other {
		for _, n := range g.tr.subtree(id) {
			if ps, ok := g.pos[n]; ok {
				ps.Row++
				g.pos[n] = ps
			}
		}
		for i := range g.reg[id].lanes {
			g.reg[id].lanes[i].top++
			g.reg[id].lanes[i].bot++
		}
		g.events = append(g.events, fmt.Sprintf("region %s moved down one row: a lane of another region could not grow", id))
	}
}
