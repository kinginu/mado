package kb

import (
	"fmt"
	"math"
	"slices"
)

// Growth: placing a new placement (or a moved subtree) into a stored layout.

func (g *geo) placeSubtree(item string) error {
	n := g.tr.n[item]
	if n.parent == "" {
		return errorf("the root is laid out with the whole map")
	}
	if _, ok := g.pos[n.parent]; !ok {
		return errorf("the parent %s of %s has no position yet", n.parent, item)
	}
	switch n.depth {
	case 1:
		g.placeRegion(item)
		return nil
	case 2:
		return g.placeTopic(item)
	}
	g.placeNode(item)
	for _, k := range n.kids {
		if err := g.placeSubtree(k); err != nil {
			return err
		}
	}
	return nil
}

// placeNode inserts one node inside a block: the later siblings of its group (and
// what follows them in the block) move down one row, or, when the block and its lane
// are full, the lane grows (DESIGN §33.6).
func (g *geo) placeNode(item string) {
	n := g.tr.n[item]
	par := g.pos[n.parent]
	others := slices.DeleteFunc(g.posKids(n.parent), func(k string) bool { return k == item })
	idx := slices.Index(g.tr.n[n.parent].kids, item)
	ind := par.Indent + 1
	if g.tr.isPair(n.parent) && (len(others) == 0 || (len(others) == 1 && g.laidAsPair(n.parent))) {
		second := pairIndent(par.Indent, g.rightOf(n.parent))
		if len(others) == 1 {
			// The free side of the pair: the existing side keeps its place.
			o := g.pos[others[0]]
			in := ind
			if o.Indent == ind {
				in = second
			}
			g.pos[item] = Position{ItemID: item, Row: o.Row, Col: par.Col, Indent: in}
			return
		}
		if idx == 1 {
			ind = second
		}
	}
	// The row: that of the next laid-out sibling, else after the previous one's subtree.
	r := par.Row + 1
	kids := g.tr.n[n.parent].kids
	next := ""
	for _, k := range kids[idx+1:] {
		if _, ok := g.pos[k]; ok {
			next = k
			break
		}
	}
	if next != "" {
		r = g.pos[next].Row
	} else {
		for j := idx - 1; j >= 0; j-- {
			if _, ok := g.pos[kids[j]]; ok {
				r = g.occ(kids[j]) + 1
				break
			}
		}
	}
	if g.tr.n[n.parent].depth == 1 {
		r = max(r, par.Row+2)
	}
	tries := []func() (*shift, bool, int){
		func() (*shift, bool, int) { s, ok := g.pushDown(n.parent, r, 0); return s, ok, r },
		func() (*shift, bool, int) { s, ok := g.pushUp(n.parent, r, false); return s, ok, r - 1 },
		func() (*shift, bool, int) { s, ok := g.pushDown(n.parent, r, 1); return s, ok, r },
		func() (*shift, bool, int) { s, ok := g.pushUp(n.parent, r, true); return s, ok, r - 1 },
		func() (*shift, bool, int) { s, ok := g.pushDown(n.parent, r, 2); return s, ok, r },
	}
	for i, try := range tries {
		s, ok, row := try()
		if ok || i == len(tries)-1 {
			if !ok {
				g.events = append(g.events, fmt.Sprintf("no free cell for %s: its lane overlaps a neighbour", item))
			}
			topic := g.tr.topicOf(item)
			for id := range s.nodes {
				if !g.tr.inSubtree(id, topic) {
					g.events = append(g.events, fmt.Sprintf("block %s was full: other blocks of its lane moved one row", topic))
					g.reg[g.tr.regionOf(item)].overflow = true
					break
				}
			}
			if len(s.grow) > 0 {
				g.events = append(g.events, fmt.Sprintf("region %s: a lane grew by one row for %s", g.tr.regionOf(item), item))
			}
			g.apply(s)
			if i > 0 {
				g.reg[g.tr.regionOf(item)].overflow = true
			}
			g.pos[item] = Position{ItemID: item, Row: row, Col: par.Col, Indent: ind}
			return
		}
	}
}

// placeTopic places a new topic block in free rows of its territory: after the
// previous topic's block when it fits, else at the end of the outer lane, else the
// territory extends (free cells below its outer lane, a new outer lane; in blocks
// the page margin below the bottom band, an annex borrowed from a neighbour, or the
// margin right of the page). Nothing already placed moves.
func (g *geo) placeTopic(item string) error {
	n := g.tr.n[item]
	rg := g.reg[n.parent]
	if rg == nil || len(rg.lanes) == 0 {
		return errorf("region %s has no lanes; lay out the map again", n.parent)
	}
	h := g.tr.blockRows(g.p, item)
	put := func(i, start int) {
		g.tr.layBlock(g.p, item, start, rg.lanes[i].col, g.pos)
	}
	// After the previous topic, in the gap before the next block of that lane.
	kids := g.tr.n[n.parent].kids
	for j := slices.Index(kids, item) - 1; j >= 0; j-- {
		prev := kids[j]
		if _, ok := g.pos[prev]; !ok {
			continue
		}
		i := g.laneIndex(rg, g.pos[prev])
		if i < 0 {
			break
		}
		start := g.blockEnd(prev) + 1
		if start+h <= g.end(prev) {
			put(i, start)
			return nil
		}
		break
	}
	standing := g.arr == ArrangeHybrid && isStanding(rg.side)
	// The end of a lane with room: the outer lane in hybrid, any lane in blocks.
	order := []int{len(rg.lanes) - 1}
	if g.arr == ArrangeBlocks {
		order = order[:0]
		for i := range rg.lanes {
			order = append(order, i)
		}
	}
	for _, i := range order {
		ln := rg.lanes[i]
		bs := g.blocksIn(rg, i)
		if standing && !ln.piece {
			start := ln.bot - h
			if len(bs) > 0 {
				start = g.pos[bs[0]].Row - 1 - h
			}
			if start >= ln.top {
				put(i, start)
				return nil
			}
			continue
		}
		start := ln.top
		if len(bs) > 0 {
			start = g.blockEnd(bs[len(bs)-1]) + 1
		}
		if start+h <= ln.bot {
			put(i, start)
			return nil
		}
	}
	rg.overflow = true
	if g.arr == ArrangeBlocks {
		return g.placeTopicBlocks(rg, item, h, put)
	}
	// Hybrid: free cells beyond the outer lane inside the territory's band, else a
	// new lane on the outer side.
	i := len(rg.lanes) - 1
	ln := rg.lanes[i]
	bs := g.blocksIn(rg, i)
	_, bandBot := g.bandOf(rg.id)
	if rg.side == "bottom" {
		bandBot = math.MaxInt / 2
	}
	if standing && !ln.piece {
		start := ln.bot - h
		if len(bs) > 0 {
			start = g.pos[bs[0]].Row - 1 - h
		}
		nt := ln.bot - ceil2(ln.bot-start)
		if g.freeCells(ln.col, nt, ln.top, rg.id) {
			rg.lanes[i].top = nt
			put(i, start)
			g.events = append(g.events, fmt.Sprintf("region %s: lane %d grew upward for %s", rg.id, i, item))
			return nil
		}
	} else {
		start := ln.top
		if len(bs) > 0 {
			start = g.blockEnd(bs[len(bs)-1]) + 1
		}
		nb := ln.top + ceil2(start+h-ln.top)
		if nb <= bandBot && g.freeCells(ln.col, ln.bot, nb, rg.id) {
			rg.lanes[i].bot = nb
			put(i, start)
			g.events = append(g.events, fmt.Sprintf("region %s: lane %d grew into free cells for %s", rg.id, i, item))
			return nil
		}
	}
	g.newOuterLane(rg, item, h)
	return nil
}

// newOuterLane adds a lane on the territory's outer side (left territories grow
// left, the others right), as a regular lane when it is the next column, else as a
// detached piece further out.
func (g *geo) newOuterLane(rg *rgeo, item string, h int) {
	head := g.pos[rg.id]
	nreg := 0
	for _, ln := range rg.lanes {
		if !ln.piece {
			nreg++
		}
	}
	dir := 1
	if rg.side == "left" {
		dir = -1
	}
	outer := head.Col
	for _, ln := range rg.lanes {
		if dir*(ln.col-outer) > 0 {
			outer = ln.col
		}
	}
	fp := ceil2(h)
	for step := 1; step < 64; step++ {
		col := outer + dir*step
		cand := regularLane(ArrangeHybrid, rg.side, head, 0, fp)
		cand.col = col
		if !g.freeCells(col, min(cand.top, head.Row), max(cand.bot, head.Row+1), rg.id) {
			continue
		}
		reg := regularLane(ArrangeHybrid, rg.side, head, nreg, fp)
		cand.piece = reg.col != col || slices.ContainsFunc(rg.lanes, func(l lane) bool { return l.piece })
		if cand.piece {
			cand.top, cand.bot = max(cand.top, head.Row+1), max(cand.bot, head.Row+1+fp)
			if isStanding(rg.side) {
				cand.top, cand.bot = head.Row-1-fp, head.Row-1
			}
		}
		rg.lanes = append(rg.lanes, cand)
		start := cand.top
		if isStanding(rg.side) {
			start = cand.bot - h
		}
		g.tr.layBlock(g.p, item, start, col, g.pos)
		g.events = append(g.events, fmt.Sprintf("region %s: a new lane on its outer side for %s", rg.id, item))
		return
	}
}

// placeTopicBlocks handles a new topic of a full block in the blocks arrangement.
func (g *geo) placeTopicBlocks(rg *rgeo, item string, h int, put func(i, start int)) error {
	// The page margin below the bottom band: the last lane grows downward.
	for i := len(rg.lanes) - 1; i >= 0; i-- {
		ln := rg.lanes[i]
		if ln.piece {
			continue
		}
		bs := g.blocksIn(rg, i)
		start := ln.top
		if len(bs) > 0 {
			start = g.blockEnd(bs[len(bs)-1]) + 1
		}
		if g.freeCells(ln.col, ln.bot, start+h+20, rg.id) && g.bottomBand(rg) {
			rg.lanes[i].bot = start + h
			put(i, start)
			g.events = append(g.events, fmt.Sprintf("region %s: grew into the page margin for %s", rg.id, item))
			return nil
		}
	}
	// Borrow the end of the neighbouring lane with the most spare rows.
	need := h + 1
	type cand struct {
		region string
		lane   int
		spare  int
	}
	var best *cand
	for _, nb := range g.sideNeighbours(rg) {
		o := g.reg[nb]
		for _, i := range []int{0, len(o.lanes) - 1} {
			ln := o.lanes[i]
			if ln.piece {
				continue
			}
			last := ln.top - 1
			for _, id := range g.laneNodes(o, i) {
				last = max(last, g.pos[id].Row)
			}
			spare := ln.bot - last - 2
			if i == len(o.lanes)-1 {
				spare -= g.tr.slack(nb)
			}
			if spare >= need && (best == nil || spare > best.spare) {
				best = &cand{nb, i, spare}
			}
		}
	}
	if best != nil {
		o := g.reg[best.region]
		ln := &o.lanes[best.lane]
		ln.bot -= need
		rg.lanes = append(rg.lanes, lane{col: ln.col, top: ln.bot, bot: ln.bot + need, piece: true})
		g.tr.layBlock(g.p, item, ln.bot+1, ln.col, g.pos)
		g.events = append(g.events, fmt.Sprintf("region %s: borrowed %d rows from %s for %s", rg.id, need, best.region, item))
		return nil
	}
	// The margin right of the page, at the block's rows.
	head := g.pos[rg.id]
	for col := g.p.PageLanes; col < g.p.PageLanes+64; col++ {
		if g.freeCells(col, head.Row, head.Row+blockHead+ceil2(h), rg.id) {
			rg.lanes = append(rg.lanes, lane{col: col, top: head.Row + blockHead, bot: head.Row + blockHead + ceil2(h), piece: true})
			g.tr.layBlock(g.p, item, head.Row+blockHead, col, g.pos)
			g.events = append(g.events, fmt.Sprintf("region %s: a lane in the right margin for %s", rg.id, item))
			return nil
		}
	}
	return errorf("no free cells for topic %s", item)
}

// bottomBand: nothing lies below the region's lanes.
func (g *geo) bottomBand(rg *rgeo) bool {
	_, bot := g.bandOf(rg.id)
	for id, o := range g.reg {
		if id != rg.id && g.pos[id].Row >= bot {
			_ = o
			return false
		}
	}
	return true
}

// sideNeighbours are the blocks of the same band next to rg.
func (g *geo) sideNeighbours(rg *rgeo) []string {
	head := g.pos[rg.id]
	c0, c1 := math.MaxInt, math.MinInt
	for _, ln := range rg.lanes {
		if !ln.piece {
			c0, c1 = min(c0, ln.col), max(c1, ln.col)
		}
	}
	var out []string
	for _, id := range sortedKeys(g.reg) {
		o := g.reg[id]
		if id == rg.id || g.pos[id].Row != head.Row {
			continue
		}
		for _, ln := range o.lanes {
			if !ln.piece && (ln.col == c0-1 || ln.col == c1+1) {
				out = append(out, id)
				break
			}
		}
	}
	return out
}

// placeRegion lays out a new region as a whole: in hybrid on the emptier of the
// left and right stacks (or where the parameters pin it), below its last territory;
// in blocks as a new band under the page.
func (g *geo) placeRegion(item string) {
	if g.arr == ArrangeBlocks {
		bot := mastRows
		for id := range g.reg {
			_, b := g.bandOf(id)
			bot = max(bot, b)
		}
		w := min(2, max(1, g.p.PageLanes))
		f := g.fitBlock(item, w, nil)
		head := Position{ItemID: item, Row: bot + bandGapRow, Col: 0}
		g.pos[item] = head
		rg := &rgeo{id: item, ord: len(g.reg), overflow: false}
		for li := 0; li < w; li++ {
			ln := regularLane(ArrangeBlocks, "", head, li, f.rows-blockHead)
			rg.lanes = append(rg.lanes, ln)
			r := ln.top
			for _, t := range f.lanes[li] {
				r += g.tr.layBlock(g.p, t, r, ln.col, g.pos) + 1
			}
		}
		g.reg[item] = rg
		return
	}
	count := map[string]int{}
	ord := map[string]int{}
	colOf := map[string]int{"left": 0, "right": 0}
	set := map[string]bool{}
	for id, rg := range g.reg {
		count[rg.side]++
		ord[rg.side] = max(ord[rg.side], rg.ord+1)
		for _, ln := range rg.lanes {
			if rg.side == "left" || rg.side == "right" {
				if !set[rg.side] || (rg.side == "left" && g.pos[id].Col > colOf["left"]) || (rg.side == "right" && g.pos[id].Col < colOf["right"]) {
					colOf[rg.side] = g.pos[id].Col
					set[rg.side] = true
				}
			} else {
				if !set["left"] {
					colOf["left"] = min(colOf["left"], ln.col-1)
				}
				if !set["right"] {
					colOf["right"] = max(colOf["right"], ln.col+1)
				}
			}
		}
	}
	if !set["left"] && colOf["left"] == 0 {
		colOf["left"] = -1
	}
	if !set["right"] && colOf["right"] == 0 {
		colOf["right"] = 1
	}
	side := "right"
	if count["left"] < count["right"] {
		side = "left"
	}
	pl := &terrPlan{side: side, ord: ord[side]}
	if pin, ok := g.p.Plan[item]; ok && (pin.Side == "left" || pin.Side == "right") {
		pl.side, pl.shape = pin.Side, pin.Shape
	}
	T := g.localTerritory(item, pl)
	row := 0
	for id, rg := range g.reg {
		if rg.side == pl.side {
			_, b := g.bandOf(id)
			row = max(row, b+gutRows)
		}
	}
	col := colOf[pl.side]
	for tries := 0; tries < 200; tries++ {
		ok := true
		for i := range T.lanes {
			ln := regularLane(ArrangeHybrid, pl.side, Position{Row: row, Col: col}, i, T.fp[i])
			if !g.freeCells(ln.col, row, ln.bot, "") {
				ok = false
			}
		}
		if ok {
			break
		}
		row++
	}
	g.placeTerr(T, row, col)
}

// blockEnd is the first row after a topic block's reservation: its rows from expect
// (as the initial layout reserved them) or its occupied rows, whichever is longer.
func (g *geo) blockEnd(topic string) int {
	return max(g.occ(topic)+1, g.pos[topic].Row+g.tr.blockRows(g.p, topic))
}

// rightOf is the indent limit of id's subtree: the axis of the nearest enclosing pair
// whose first side holds id, else the lane's width.
func (g *geo) rightOf(id string) int {
	for n := g.tr.n[id]; n != nil && n.depth >= 3; n = g.tr.n[n.parent] {
		par := g.pos[n.parent]
		if g.tr.isPair(n.parent) && g.pos[n.id].Indent == par.Indent+1 {
			return pairIndent(par.Indent, g.rightOf(n.parent)) - 1
		}
	}
	return g.p.LaneSteps
}
