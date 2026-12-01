package kb

import (
	"math"
	"slices"
)

// Editions (DESIGN §33.6): the conservative edition re-sizes every region from its
// current count and packs again, keeping each region's side and place in its stack
// (hybrid) or its band (blocks), each topic's lane and every sibling order. The
// grow-only edition changes only overflowing regions' reservations; no node moves.

func conservative(t *MapTree, p *GridParams, cur *Layout) *Layout {
	tr := newLTree(t)
	arr := arrangementOf(t)
	old := decodeGeo(p, tr, arr, cur)
	tr.cur = true
	tr.eff = map[string]int{}
	g := newGeo(p, tr, arr)
	if tr.root == "" {
		return g.layout()
	}
	// laneTopics: the topics of each stored lane, top to bottom; topics without a
	// position join the last lane.
	laneTopics := func(rid string) [][]string {
		rg := old.reg[rid]
		var lanes [][]string
		seen := map[string]bool{}
		if rg != nil {
			for i := range rg.lanes {
				bs := old.blocksIn(rg, i)
				for _, b := range bs {
					seen[b] = true
				}
				lanes = append(lanes, bs)
			}
		}
		if len(lanes) == 0 {
			lanes = [][]string{nil}
		}
		for _, k := range tr.n[rid].kids {
			if !seen[k] {
				lanes[len(lanes)-1] = append(lanes[len(lanes)-1], k)
			}
		}
		for i := range lanes {
			slices.SortStableFunc(lanes[i], func(a, b string) int {
				return slices.Index(tr.n[rid].kids, a) - slices.Index(tr.n[rid].kids, b)
			})
		}
		return lanes
	}
	if arr == ArrangeBlocks {
		bp := &blocksPlan{bands: []int{}, prevW: map[string]int{}, prevLane: map[string]int{}}
		lastRow := math.MinInt
		for _, r := range tr.regions() {
			d, e := tr.descendants(r), tr.n[r].expect
			if e > 0 && float64(d) >= 0.85*float64(e) {
				tr.eff[r] = max(e, int(math.Ceil(1.15*float64(d))))
			}
			rg := old.reg[r]
			if rg == nil {
				bp.bands = nil
				break
			}
			n := 0
			for _, ln := range rg.lanes {
				if !ln.piece {
					n++
				}
			}
			bp.prevW[r] = max(1, n)
			for i, l := range laneTopics(r) {
				for _, tp := range l {
					bp.prevLane[tp] = min(i, max(0, n-1))
				}
			}
			// Regions sharing a heading row form a band.
			if hr := old.pos[r].Row; hr != lastRow {
				bp.bands = append(bp.bands, 0)
				lastRow = hr
			}
			bp.bands[len(bp.bands)-1]++
		}
		g.blocksInitial(bp)
		return g.layout()
	}
	plans := defaultHybridPlan(tr, p)
	for _, r := range tr.regions() {
		tr.eff[r] = int(math.Ceil(1.25 * float64(tr.descendants(r))))
		rg := old.reg[r]
		if rg == nil {
			continue
		}
		pl := plans[r]
		pl.side, pl.ord = rg.side, rg.ord
		pl.lanes = laneTopics(r)
		if rg.side == "left" || rg.side == "right" {
			h := old.pos[r].Row
			pl.head = &h
		}
	}
	g.hybridInitial(plans)
	// Stack neighbours move outward only where the territory before them now overlaps.
	for _, side := range []string{"left", "right"} {
		var list []string
		for _, r := range tr.regions() {
			if plans[r].side == side {
				list = append(list, r)
			}
		}
		slices.SortStableFunc(list, func(a, b string) int { return g.reg[a].ord - g.reg[b].ord })
		for i := 1; i < len(list); i++ {
			_, bot := g.bandOf(list[i-1])
			if need := bot + gutRows - g.pos[list[i]].Row; need > 0 {
				g.shiftRegion(list[i], need)
			}
		}
	}
	return g.layout()
}

func growOnly(t *MapTree, p *GridParams, cur *Layout) *Layout {
	tr := newLTree(t)
	g := decodeGeo(p, tr, arrangementOf(t), cur)
	for _, r := range tr.regions() {
		rg := g.reg[r]
		if rg == nil {
			continue
		}
		e, ok := tr.expectOf(r)
		if !rg.overflow && !(ok && tr.descendants(r) > e) {
			continue
		}
		rg.overflow = false
		// Room for a quarter more nodes at the end of the outer lane, as far as free.
		want := int(math.Ceil(0.25 * float64(tr.descendants(r))))
		i := len(rg.lanes) - 1
		for j := len(rg.lanes) - 1; j >= 0; j-- {
			if !rg.lanes[j].piece {
				i = j
				break
			}
		}
		ln := rg.lanes[i]
		standing := g.arr == ArrangeHybrid && isStanding(rg.side) && !ln.piece
		lo, hi := ln.bot, ln.top-1
		for _, id := range g.laneNodes(rg, i) {
			lo, hi = min(lo, g.pos[id].Row), max(hi, g.pos[id].Row)
		}
		if standing {
			for free := lo - ln.top; free < want && g.freeCells(ln.col, rg.lanes[i].top-1, rg.lanes[i].top, r); free++ {
				rg.lanes[i].top--
			}
		} else {
			for free := ln.bot - hi - 1; free < want && g.freeCells(ln.col, rg.lanes[i].bot, rg.lanes[i].bot+1, r); free++ {
				rg.lanes[i].bot++
			}
		}
	}
	return g.layout()
}
