package kb

import (
	"math"
	"slices"
)

// The blocks arrangement (a newspaper page): a masthead (the root at row 0), then
// bands of rectangular region blocks across a page of PageLanes lanes. Bands run left
// to right, then right to left, so consecutive regions share an edge. The band split
// and the block widths are chosen by search; a block's topics are split into its
// lanes so that the tallest lane is as short as possible, with the region's slack at
// the end of its last lane.

const (
	blockHead  = 2 // heading row and a spacer
	mastRows   = 3
	bandGapRow = 1
)

// blocksPlan fixes what an edition keeps: the regions per band and, per region, the
// previous width and lane of each topic.
type blocksPlan struct {
	bands    []int
	prevW    map[string]int
	prevLane map[string]int
}

type blockFit struct {
	rows  int // the block's height including the heading
	lanes [][]string
	used  []int
}

func pageLanes(tr *ltree, p *GridParams) int {
	if p.PageLanes > 0 {
		return p.PageLanes
	}
	tot := 0
	for _, r := range tr.regions() {
		tot += blockHead + 1
		for _, t := range tr.n[r].kids {
			tot += tr.blockRows(p, t) + 1
		}
	}
	n := int(math.Round(math.Sqrt(0.14 * float64(tot))))
	return min(max(n, 4), 8)
}

// fitBlock splits a region's topics into w lanes minimising the tallest lane (the
// region's slack counts on the last lane), then lane moves against prevLane.
func (g *geo) fitBlock(rid string, w int, prevLane map[string]int) blockFit {
	tr := g.tr
	topics := tr.n[rid].kids
	sizes := make([]int, len(topics))
	acc := 0
	for i, t := range topics {
		sizes[i] = tr.blockRows(g.p, t)
		acc += 1 + tr.reservedDesc(t)
	}
	tail := 0
	if e, ok := tr.expectOf(rid); ok && e > acc {
		tail = e - acc + 1
	}
	n := len(topics)
	k := max(1, min(w, n))
	type cand struct {
		key, spread float64
		mx          int
		bounds      []int
	}
	var best *cand
	eval := func(cuts []int) {
		bounds := append(append([]int{0}, cuts...), n)
		used := make([]int, k)
		dev := 0
		for i := 0; i < k; i++ {
			for j := bounds[i]; j < bounds[i+1]; j++ {
				if j > bounds[i] {
					used[i]++
				}
				used[i] += sizes[j]
				if pl, ok := prevLane[topics[j]]; ok && pl != i {
					dev++
				}
			}
			if i == k-1 {
				used[i] += tail
			}
		}
		mx, mn := slices.Max(used), slices.Min(used)
		key := float64(mx) + 0.75*float64(dev)
		if best == nil || key < best.key || (key == best.key && float64(mx-mn) < best.spread) {
			best = &cand{key: key, spread: float64(mx - mn), mx: mx, bounds: bounds}
		}
	}
	if n == 0 {
		return blockFit{rows: blockHead + max(2, tail), lanes: make([][]string, w), used: make([]int, w)}
	}
	var rec func(cuts []int, from int)
	rec = func(cuts []int, from int) {
		if len(cuts) == k-1 {
			eval(cuts)
			return
		}
		for c := from; c <= n-(k-1-len(cuts)); c++ {
			rec(append(cuts, c), c+1)
		}
	}
	rec(nil, 1)
	f := blockFit{rows: blockHead + max(best.mx, 2), lanes: make([][]string, w), used: make([]int, w)}
	for i := 0; i < k; i++ {
		f.lanes[i] = topics[best.bounds[i]:best.bounds[i+1]]
	}
	return f
}

func compositions(n, lo, hi int) [][]int {
	var out [][]int
	var rec func(left int, acc []int)
	rec = func(left int, acc []int) {
		if left == 0 {
			out = append(out, slices.Clone(acc))
			return
		}
		for p := lo; p <= min(hi, left); p++ {
			rec(left-p, append(acc, p))
		}
	}
	rec(n, nil)
	return out
}

type bandChoice struct {
	regions []string // left to right
	widths  []int
	h       int
}

// chooseBands searches the band split (or uses plan.bands) and each band's widths.
func (g *geo) chooseBands(N int, plan *blocksPlan) []bandChoice {
	regs := g.tr.regions()
	memo := map[[2]any]blockFit{}
	need := func(r string, w int) blockFit {
		key := [2]any{r, w}
		if f, ok := memo[key]; ok {
			return f
		}
		var pl map[string]int
		if plan != nil {
			pl = plan.prevLane
		}
		f := g.fitBlock(r, w, pl)
		memo[key] = f
		return f
	}
	var comps [][]int
	if plan != nil && len(plan.bands) > 0 {
		comps = [][]int{plan.bands}
	} else if len(regs) <= 1 {
		comps = [][]int{{len(regs)}}
	} else {
		comps = compositions(len(regs), 2, min(4, N))
		if len(comps) == 0 {
			comps = compositions(len(regs), 1, min(4, N))
		}
	}
	var best []bandChoice
	bestScore := math.Inf(1)
	for _, comp := range comps {
		idx, total, pen := 0, 0.0, 0.0
		var bands []bandChoice
		var sigs []string
		for bi, m := range comp {
			rs := slices.Clone(regs[idx : idx+m])
			idx += m
			if bi%2 == 1 {
				slices.Reverse(rs)
			}
			var bb *bandChoice
			bbs := 0.0
			waste0, uni0 := 0, 0
			for _, ws := range compositions(N, 1, N) {
				if len(ws) != m {
					continue
				}
				h, waste := 0, 0
				for i, r := range rs {
					h = max(h, need(r, ws[i]).rows)
				}
				for i, r := range rs {
					waste += (h - need(r, ws[i]).rows) * ws[i]
				}
				uni := 1
				for _, v := range ws {
					if v != ws[0] {
						uni = 0
					}
				}
				sc := float64(h)*100 + float64(waste)*0.5 + float64(uni)*150
				if plan != nil {
					for i, r := range rs {
						if pw, ok := plan.prevW[r]; ok {
							sc += 300 * math.Abs(float64(ws[i]-pw))
						}
					}
				}
				if bb == nil || sc < bbs {
					bb = &bandChoice{regions: rs, widths: slices.Clone(ws), h: h}
					bbs, waste0, uni0 = sc, waste, uni
				}
			}
			if bb == nil {
				continue
			}
			bands = append(bands, *bb)
			total += float64(bb.h)
			pen += float64(uni0)*4 + float64(waste0)*0.02
			sig := ""
			for _, w := range bb.widths {
				sig += string(rune('0'+w)) + ","
			}
			if slices.Contains(sigs, sig) {
				pen += 3
			}
			sigs = append(sigs, sig)
		}
		if len(bands) != len(comp) {
			continue
		}
		if s := total + pen; s < bestScore {
			best, bestScore = bands, s
		}
	}
	return best
}

// blocksInitial lays out the whole sheet as a newspaper page.
func (g *geo) blocksInitial(plan *blocksPlan) {
	tr := g.tr
	N := pageLanes(tr, g.p)
	g.p.PageLanes = N
	g.pos[tr.root] = Position{ItemID: tr.root}
	row := mastRows
	var pl map[string]int
	if plan != nil {
		pl = plan.prevLane
	}
	for bi, b := range g.chooseBands(N, plan) {
		c := 0
		for i, r := range b.regions {
			w := b.widths[i]
			f := g.fitBlock(r, w, pl)
			head := Position{ItemID: r, Row: row, Col: c}
			g.pos[r] = head
			rg := &rgeo{id: r, ord: bi*10 + i}
			for li := 0; li < w; li++ {
				ln := regularLane(ArrangeBlocks, "", head, li, b.h-blockHead)
				rg.lanes = append(rg.lanes, ln)
				rr := ln.top
				for _, t := range f.lanes[li] {
					rr += tr.layBlock(g.p, t, rr, ln.col, g.pos) + 1
				}
			}
			g.reg[r] = rg
			c += w
		}
		row += b.h + bandGapRow
	}
	// Reading order: ord counts regions in band order, left to right as drawn.
	ord := 0
	for _, r := range tr.regions() {
		if rg := g.reg[r]; rg != nil {
			rg.ord = ord
			ord++
		}
	}
}
