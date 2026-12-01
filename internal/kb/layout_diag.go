package kb

import (
	"fmt"
	"slices"
)

// Diagnostics of a laid-out map (DESIGN §33.5 soft limit, §33.6 reservations).

// SoftLimit is the node count above which a sheet gets a warning.
const SoftLimit = 150

// RegionCapacity is a region's count against its expect: level ok, near (85 % or
// more) or over.
type RegionCapacity struct {
	Region   string  `json:"region"`
	Count    int     `json:"count"`
	Expect   int     `json:"expect"`
	Ratio    float64 `json:"ratio"`
	Level    string  `json:"level"`
	Overflow bool    `json:"overflow"`
}

// Diagnostics is what the map view reports besides the layout.
type Diagnostics struct {
	Nodes      int              `json:"nodes"`
	SoftLimit  int              `json:"soft_limit"`
	OverLimit  bool             `json:"over_soft_limit"`
	Regions    []RegionCapacity `json:"regions"`
	Reserve    []ReserveIssue   `json:"reserve"`      // child lists reserving more than their parent's expect
	Unplaced   []string         `json:"unplaced"`     // placements without a position
	OutOfOrder []string         `json:"out_of_order"` // topics whose block is not in reading order
	Overlaps   []string         `json:"overlaps"`     // pairs of nodes on one cell
	Tradeoffs  []string         `json:"tradeoffs"`    // trade-offs with more than two sides
}

// Diagnose checks a map against its layout and returns the warnings in words.
func Diagnose(t *MapTree, l *Layout) (Diagnostics, []string) {
	tr := newLTree(t)
	d := Diagnostics{SoftLimit: SoftLimit, Regions: []RegionCapacity{}, Reserve: tr.reserveIssues(),
		Unplaced: []string{}, OutOfOrder: []string{}, Overlaps: []string{}, Tradeoffs: []string{}}
	if d.Reserve == nil {
		d.Reserve = []ReserveIssue{}
	}
	d.Nodes = len(tr.order)
	d.OverLimit = d.Nodes > SoftLimit
	var warn []string
	if d.OverLimit {
		warn = append(warn, fmt.Sprintf("this sheet has %d nodes, more than about %d; consider splitting it", d.Nodes, SoftLimit))
	}
	over := map[string]bool{}
	pos := map[string]Position{}
	if l != nil {
		for _, r := range l.Regions {
			over[r.Region] = r.Overflow
		}
		for _, p := range l.Positions {
			pos[p.ItemID] = p
		}
	}
	for _, r := range tr.regions() {
		c := RegionCapacity{Region: r, Count: tr.descendants(r), Expect: tr.n[r].expect, Level: "ok", Overflow: over[r]}
		if c.Expect > 0 {
			c.Ratio = float64(c.Count) / float64(c.Expect)
			switch {
			case c.Ratio > 1:
				c.Level = "over"
				warn = append(warn, fmt.Sprintf("region %s holds %d nodes, more than its expected %d", r, c.Count, c.Expect))
			case c.Ratio >= 0.85:
				c.Level = "near"
			}
		}
		if c.Overflow {
			warn = append(warn, fmt.Sprintf("region %s ran out of reserved rows and extended; the next edition re-sizes it", r))
		}
		d.Regions = append(d.Regions, c)
	}
	for _, ri := range d.Reserve {
		warn = append(warn, fmt.Sprintf("the children of %s reserve %d rows, more than its expect %d; laid out with the larger", ri.Item, ri.Children, ri.Expect))
	}
	cell := map[[2]int]string{}
	for _, id := range tr.order {
		p, ok := pos[id]
		if !ok {
			d.Unplaced = append(d.Unplaced, id)
			continue
		}
		if n := tr.n[id]; n.group == GroupTradeoff && len(n.kids) > 2 {
			d.Tradeoffs = append(d.Tradeoffs, id)
		}
		k := [2]int{p.Row, p.Col}
		if o, dup := cell[k]; dup && !sharesPair(tr, o, id) {
			d.Overlaps = append(d.Overlaps, o+" "+id)
		}
		cell[k] = id
	}
	for _, r := range tr.regions() {
		var placed []string
		for _, k := range tr.n[r].kids {
			if _, ok := pos[k]; ok {
				placed = append(placed, k)
			}
		}
		read := slices.Clone(placed)
		slices.SortStableFunc(read, func(a, b string) int {
			pa, pb := pos[a], pos[b]
			if pa.Col != pb.Col {
				return colOrder(l, r, pa.Col) - colOrder(l, r, pb.Col)
			}
			return pa.Row - pb.Row
		})
		for i := range placed {
			if placed[i] != read[i] {
				d.OutOfOrder = append(d.OutOfOrder, placed[i])
			}
		}
	}
	if len(d.Unplaced) > 0 {
		warn = append(warn, fmt.Sprintf("%d placements have no position yet", len(d.Unplaced)))
	}
	if warn == nil {
		warn = []string{}
	}
	return d, warn
}

// sharesPair: two sides of a trade-off share a row but not a cell; the check above
// works on (row, lane), so the pair is not an overlap.
func sharesPair(tr *ltree, a, b string) bool {
	na, nb := tr.n[a], tr.n[b]
	return na != nil && nb != nil && na.parent == nb.parent && tr.isPair(na.parent)
}

// colOrder is a lane's reading position in its region: from the hub side outward in
// hybrid, left to right in blocks.
func colOrder(l *Layout, region string, col int) int {
	for _, r := range l.Regions {
		if r.Region == region && r.Side == "left" {
			return -col
		}
	}
	return col
}
