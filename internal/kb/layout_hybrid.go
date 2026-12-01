package kb

import "slices"

// The hybrid arrangement (hub and territories): the root is a hub at row 0, each
// region a territory on a side of it. A territory's topic blocks are split into
// lanes whose heights follow the territory's lane profile; top territories stand on
// their heading and grow upward, the others hang below it.

const (
	gutRows     = 2 // rows between territories stacked on one side
	hybridTopHd = -4
	hybridBotHd = 4
)

// terrPlan says where a territory goes and, for editions, which topics each lane
// keeps.
type terrPlan struct {
	side  string
	ord   int
	shape []float64
	lanes [][]string
	head  *int // editions: the stored heading row
}

// terr is one territory before it is placed: lanes of topics with their heights.
type terr struct {
	id     string
	plan   *terrPlan
	lanes  [][]string
	used   []int
	fp     []int // rows each lane reserves
	rows   map[string]int
	slackN int
}

func ceil2(n int) int { return n + n%2 }

// defaultHybridPlan puts the first region on top, the last at the bottom and splits
// the others between left and right (the first half left), unless the map's
// parameters pin a region.
func defaultHybridPlan(tr *ltree, p *GridParams) map[string]*terrPlan {
	regs := tr.regions()
	n := len(regs)
	out := map[string]*terrPlan{}
	sides := make([]string, n)
	switch {
	case n == 0: // only the root
	case n == 1:
		sides[0] = "right"
	case n == 2:
		sides[0], sides[1] = "left", "right"
	case n == 3:
		sides[0], sides[1], sides[2] = "top", "left", "right"
	default:
		sides[0], sides[n-1] = "top", "bottom"
		m := n - 2
		for i := 1; i < n-1; i++ {
			if i-1 < (m+1)/2 {
				sides[i] = "left"
			} else {
				sides[i] = "right"
			}
		}
	}
	ords := map[string]int{}
	for i, r := range regs {
		pl := &terrPlan{side: sides[i], ord: ords[sides[i]]}
		ords[sides[i]]++
		if pin, ok := p.Plan[r]; ok && pin.Side != "" {
			pl.side, pl.ord, pl.shape = pin.Side, pin.Ord, slices.Clone(pin.Shape)
		}
		out[r] = pl
	}
	return out
}

// laneProfile is the default lane profile for a territory of the given rows.
func laneProfile(side string, rows int) []float64 {
	k := min(max((rows+21)/22, 1), 4)
	out := make([]float64, k)
	for i := range out {
		if k == 1 {
			out[i] = 1
		} else {
			out[i] = 1 - 0.3*float64(i)/float64(k-1)
		}
	}
	if side == "top" {
		slices.Reverse(out)
	}
	return out
}

// splitLanes splits sizes contiguously into at most len(shape) lanes whose heights
// best match the shape (least squares against the profile scaled to the total).
func splitLanes(sizes []int, shape []float64) [][2]int {
	n := len(sizes)
	k := min(len(shape), n)
	if k <= 1 {
		return [][2]int{{0, n}}
	}
	heights := func(cuts []int) []int {
		var hs []int
		i0 := 0
		for _, i1 := range append(slices.Clone(cuts), n) {
			h := i1 - i0 - 1
			for _, s := range sizes[i0:i1] {
				h += s
			}
			hs = append(hs, h)
			i0 = i1
		}
		return hs
	}
	var best []int
	bestCost := 0.0
	var rec func(cuts []int, from int)
	rec = func(cuts []int, from int) {
		if len(cuts) == k-1 {
			hs := heights(cuts)
			tot, sh := 0, 0.0
			for i, h := range hs {
				tot += h
				sh += shape[i]
			}
			cost := 0.0
			for i, h := range hs {
				d := float64(h) - shape[i]*float64(tot)/sh
				cost += d * d
			}
			if best == nil || cost < bestCost-1e-9 {
				best, bestCost = slices.Clone(cuts), cost
			}
			return
		}
		for i := from; i <= n-(k-1-len(cuts)); i++ {
			rec(append(cuts, i), i+1)
		}
	}
	rec(nil, 1)
	var out [][2]int
	i0 := 0
	for _, i1 := range append(best, n) {
		out = append(out, [2]int{i0, i1})
		i0 = i1
	}
	return out
}

// localTerritory sizes a territory: its blocks, the lane split and each lane's
// reserved rows (the region's slack goes to the outermost lane).
func (g *geo) localTerritory(rid string, pl *terrPlan) *terr {
	tr := g.tr
	T := &terr{id: rid, plan: pl, rows: map[string]int{}}
	topics := tr.n[rid].kids
	if pl.lanes != nil {
		topics = nil
		for _, l := range pl.lanes {
			topics = append(topics, l...)
		}
	}
	acc := 0
	sizes := make([]int, len(topics))
	for i, t := range topics {
		T.rows[t] = tr.blockRows(g.p, t)
		sizes[i] = T.rows[t]
		acc += 1 + tr.reservedDesc(t)
	}
	if e, ok := tr.expectOf(rid); ok {
		T.slackN = max(0, e-acc)
	}
	slack := 0
	if T.slackN > 0 {
		slack = T.slackN + 2
	}
	if pl.lanes != nil {
		for _, l := range pl.lanes {
			if len(l) > 0 {
				T.lanes = append(T.lanes, l)
			}
		}
	} else {
		shape := pl.shape
		if len(shape) == 0 {
			tot := slack
			for _, s := range sizes {
				tot += s + 1
			}
			shape = laneProfile(pl.side, tot)
			pl.shape = shape
		}
		for _, b := range splitLanes(sizes, shape) {
			T.lanes = append(T.lanes, topics[b[0]:b[1]])
		}
	}
	if len(T.lanes) == 0 {
		T.lanes = [][]string{nil}
	}
	for i, l := range T.lanes {
		u := 0
		for j, t := range l {
			if j > 0 {
				u++
			}
			u += T.rows[t]
		}
		T.used = append(T.used, u)
		fp := ceil2(u)
		if i == len(T.lanes)-1 {
			fp = ceil2(u + slack)
		}
		T.fp = append(T.fp, max(fp, 2))
	}
	return T
}

func (T *terr) maxFp() int { return slices.Max(T.fp) }

// placeTerr writes a territory with its heading at (head, col); lanes go outward
// (left: decreasing columns).
func (g *geo) placeTerr(T *terr, head, col int) {
	pl := T.plan
	rg := &rgeo{id: T.id, side: pl.side, ord: pl.ord}
	hp := Position{ItemID: T.id, Row: head, Col: col}
	g.pos[T.id] = hp
	for i, l := range T.lanes {
		ln := regularLane(ArrangeHybrid, pl.side, hp, i, T.fp[i])
		rg.lanes = append(rg.lanes, ln)
		r := ln.top
		if isStanding(pl.side) {
			r = ln.bot - T.used[i]
		}
		for _, t := range l {
			r += g.tr.layBlock(g.p, t, r, ln.col, g.pos) + 1
		}
	}
	g.reg[T.id] = rg
}

// hybridInitial lays out the whole sheet in the hybrid arrangement.
func (g *geo) hybridInitial(plans map[string]*terrPlan) {
	tr := g.tr
	g.pos[tr.root] = Position{ItemID: tr.root}
	by := map[string][]*terr{}
	for _, r := range tr.regions() {
		pl := plans[r]
		if pl == nil {
			pl = &terrPlan{side: "right", ord: 1 << 20}
		}
		by[pl.side] = append(by[pl.side], g.localTerritory(r, pl))
	}
	for _, s := range []string{"top", "bottom", "left", "right"} {
		slices.SortStableFunc(by[s], func(a, b *terr) int { return a.plan.ord - b.plan.ord })
	}
	cMin, cMax := 0, 0
	hr := hybridTopHd
	for _, T := range by["top"] {
		c0 := -len(T.lanes) / 2
		g.placeTerr(T, headRow(T, hr), c0)
		cMin, cMax = min(cMin, c0), max(cMax, c0+len(T.lanes)-1)
		hr -= 3 + T.maxFp() + gutRows
	}
	hr = hybridBotHd
	for _, T := range by["bottom"] {
		c0 := -len(T.lanes) / 2
		g.placeTerr(T, headRow(T, hr), c0)
		cMin, cMax = min(cMin, c0), max(cMax, c0+len(T.lanes)-1)
		hr += 2 + T.maxFp() + gutRows
	}
	for _, s := range []string{"left", "right"} {
		list := by[s]
		if len(list) == 0 {
			continue
		}
		total := gutRows * (len(list) - 1)
		for _, T := range list {
			total += 2 + T.maxFp()
		}
		row := -total / 2
		if total%2 != 0 && total > 0 {
			row = -(total + 1) / 2
		}
		col := cMin - 1
		if s == "right" {
			col = cMax + 1
		}
		for _, T := range list {
			g.placeTerr(T, headRow(T, row), col)
			row += 2 + T.maxFp() + gutRows
		}
	}
}

func headRow(T *terr, def int) int {
	if T.plan.head != nil {
		return *T.plan.head
	}
	return def
}

// bandOf is the rows a hanging territory takes from its heading to its deepest lane.
func (g *geo) bandOf(id string) (int, int) {
	rg := g.reg[id]
	top, bot := g.pos[id].Row, g.pos[id].Row+1
	for _, ln := range rg.lanes {
		top, bot = min(top, ln.top), max(bot, ln.bot)
	}
	return top, bot
}

// shiftRegion moves a whole region (nodes and lanes) by drow rows.
func (g *geo) shiftRegion(id string, drow int) {
	if drow == 0 {
		return
	}
	for _, n := range g.tr.subtree(id) {
		if ps, ok := g.pos[n]; ok {
			ps.Row += drow
			g.pos[n] = ps
		}
	}
	for i := range g.reg[id].lanes {
		g.reg[id].lanes[i].top += drow
		g.reg[id].lanes[i].bot += drow
	}
}
