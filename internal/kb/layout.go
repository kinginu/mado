package kb

import (
	"context"
	"math"
)

// Seam owned by the maps-backend track (DESIGN §33.12): map layout on the row grid
// (DESIGN §33.6). Layouters compute; the store only stores (Store.SetLayout).

// Layouter lays out maps. Every method is pure: it reads the tree and the current
// layout and returns a new layout, never touching the database.
type Layouter interface {
	// Initial lays out a whole map from scratch (a draft, or the first edition).
	Initial(ctx context.Context, t *MapTree) (*Layout, error)
	// Place positions the placement of item, just inserted or moved, moving only nodes
	// inside the affected block. Overflowing regions are flagged in the result.
	Place(ctx context.Context, t *MapTree, cur *Layout, item string) (*Layout, error)
	// Overflow lists the regions whose used rows exceed their reservation.
	Overflow(ctx context.Context, t *MapTree, cur *Layout) ([]string, error)
	// Edition computes a new edition in the given arrangement.
	Edition(ctx context.Context, t *MapTree, cur *Layout, arrangement string) (*Layout, error)
	// Stability compares two layouts of the same map.
	Stability(before, after *Layout) Metrics
}

// Edition kinds of GridLayouter.EditionKind.
const (
	EditionConservative = "conservative" // re-size every region, keep sides, lanes and order
	EditionGrowOnly     = "grow-only"    // only overflowing regions change; no node moves
)

// GridLayouter is the layouter of DESIGN §33.6 (maps-backend notes).
type GridLayouter struct{}

// DefaultLayouter is the layouter the hub uses.
var DefaultLayouter Layouter = GridLayouter{}

func arrangementOf(t *MapTree) string {
	if t.Map != nil && t.Map.Arrangement == ArrangeBlocks {
		return ArrangeBlocks
	}
	return ArrangeHybrid
}

// Initial lays out the map from scratch in its arrangement.
func (GridLayouter) Initial(_ context.Context, t *MapTree) (*Layout, error) {
	l, _ := InitialWithParams(t)
	return l, nil
}

// InitialWithParams lays out the map and returns the parameters to store with it
// (the page width of the blocks arrangement is chosen here).
func InitialWithParams(t *MapTree) (*Layout, GridParams) {
	p := ParamsOf(t.Map)
	return initialIn(t, &p, arrangementOf(t), nil), p
}

func initialIn(t *MapTree, p *GridParams, arr string, tune func(*ltree)) *Layout {
	tr := newLTree(t)
	if tune != nil {
		tune(tr)
	}
	g := newGeo(p, tr, arr)
	if tr.root == "" {
		return g.layout()
	}
	if arr == ArrangeBlocks {
		g.blocksInitial(nil)
	} else {
		g.hybridInitial(defaultHybridPlan(tr, p))
	}
	return g.layout()
}

// Place positions item (a new or moved placement with its subtree) in cur.
func (GridLayouter) Place(_ context.Context, t *MapTree, cur *Layout, item string) (*Layout, error) {
	l, _, err := PlaceEvents(t, cur, item)
	return l, err
}

// PlaceEvents is Place with what happened in words (lane growth, borrowing).
func PlaceEvents(t *MapTree, cur *Layout, item string) (*Layout, []string, error) {
	p := ParamsOf(t.Map)
	tr := newLTree(t)
	if tr.n[item] == nil {
		return nil, nil, notFoundf("item %s is not on map %s", item, t.Map.ID)
	}
	g := decodeGeo(&p, tr, arrangementOf(t), cur)
	for _, id := range tr.subtree(item) {
		delete(g.pos, id)
	}
	if tr.n[item].parent == "" || len(g.pos) == 0 {
		l, _ := InitialWithParams(t)
		return l, nil, nil
	}
	if err := g.placeSubtree(item); err != nil {
		return nil, nil, err
	}
	return g.layout(), g.events, nil
}

// Overflow lists the regions flagged as extended or holding more than their expect.
func (GridLayouter) Overflow(_ context.Context, t *MapTree, cur *Layout) ([]string, error) {
	tr := newLTree(t)
	out := []string{}
	flag := map[string]bool{}
	if cur != nil {
		for _, r := range cur.Regions {
			flag[r.Region] = r.Overflow || r.UsedRows > r.ReservedRows
		}
	}
	for _, r := range tr.regions() {
		e, ok := tr.expectOf(r)
		if flag[r] || (ok && tr.descendants(r) > e) {
			out = append(out, r)
		}
	}
	return out, nil
}

// Edition computes a conservative new edition (DESIGN §33.6).
func (l GridLayouter) Edition(ctx context.Context, t *MapTree, cur *Layout, arrangement string) (*Layout, error) {
	return l.EditionKind(ctx, t, cur, arrangement, EditionConservative)
}

// EditionKind computes a new edition of the given kind. Changing the arrangement
// lays the map out afresh in the other arrangement (expects raised to the counts).
func (GridLayouter) EditionKind(_ context.Context, t *MapTree, cur *Layout, arrangement, kind string) (*Layout, error) {
	if arrangement == "" {
		arrangement = arrangementOf(t)
	}
	if arrangement != ArrangeHybrid && arrangement != ArrangeBlocks {
		return nil, errorf("arrangement %q: expected hybrid or blocks", arrangement)
	}
	p := ParamsOf(t.Map)
	if arrangement != arrangementOf(t) {
		if kind == EditionGrowOnly {
			return nil, errorf("a grow-only edition keeps the arrangement")
		}
		p.PageLanes = 0
		return initialIn(t, &p, arrangement, func(tr *ltree) { tr.cur = true }), nil
	}
	switch kind {
	case EditionGrowOnly:
		return growOnly(t, &p, cur), nil
	case EditionConservative, "":
		return conservative(t, &p, cur), nil
	}
	return nil, errorf("edition kind %q: expected conservative or grow-only", kind)
}

// Stability compares two layouts as the mock-ups' stability does (DESIGN §33.6).
func (GridLayouter) Stability(before, after *Layout) Metrics {
	return StabilityDetail(before, after, defaultParams()).Metrics
}

// Stab is Metrics with the flips split by axis, displacement in rows and lanes
// separately, and the moved items.
type Stab struct {
	Metrics
	XFlips    int      `json:"x_flips"`
	YFlips    int      `json:"y_flips"`
	MeanRows  float64  `json:"mean_rows"`
	MaxRows   int      `json:"max_rows"`
	MeanLanes float64  `json:"mean_lanes"`
	MaxLanes  int      `json:"max_lanes"`
	MovedIDs  []string `json:"moved_items"`
}

// StabilityDetail counts the common placements, the moved ones (displacement over
// half a row), the mean and largest displacement (a lane counts p.LaneRows rows, an
// indent step p.IndentRows) and the pairs whose left/right or above/below order
// flipped, ties within half a row not counting.
func StabilityDetail(before, after *Layout, p GridParams) Stab {
	const tol = 0.5
	type xy struct{ x, y float64 }
	pb := map[string]Position{}
	if before != nil {
		for _, ps := range before.Positions {
			pb[ps.ItemID] = ps
		}
	}
	var ids []string
	var a, b []xy
	var s Stab
	sum := 0.0
	if after != nil {
		for _, pa := range after.Positions {
			o, ok := pb[pa.ItemID]
			if !ok {
				continue
			}
			ids = append(ids, pa.ItemID)
			b = append(b, xy{float64(o.Col)*p.LaneRows + float64(o.Indent)*p.IndentRows, float64(o.Row)})
			a = append(a, xy{float64(pa.Col)*p.LaneRows + float64(pa.Indent)*p.IndentRows, float64(pa.Row)})
			dr, dc := pa.Row-o.Row, pa.Col-o.Col
			dx, dy := a[len(a)-1].x-b[len(b)-1].x, float64(dr)
			dd := math.Hypot(dx, dy)
			if dd > tol {
				s.Moved++
				s.MovedIDs = append(s.MovedIDs, pa.ItemID)
			}
			sum += dd
			s.MeanRows += math.Abs(float64(dr))
			s.MeanLanes += math.Abs(float64(dc))
			s.MaxRows = max(s.MaxRows, abs(dr))
			s.MaxLanes = max(s.MaxLanes, abs(dc))
			if dd > s.MaxDisplacement {
				s.MaxDisplacement, s.MaxItem = dd, pa.ItemID
			}
		}
	}
	sgn := func(v float64) int {
		if v > tol {
			return 1
		}
		if v < -tol {
			return -1
		}
		return 0
	}
	for i := range ids {
		for j := i + 1; j < len(ids); j++ {
			bx, ax := sgn(b[j].x-b[i].x), sgn(a[j].x-a[i].x)
			by, ay := sgn(b[j].y-b[i].y), sgn(a[j].y-a[i].y)
			fx, fy := bx != 0 && ax == -bx, by != 0 && ay == -by
			if fx {
				s.XFlips++
			}
			if fy {
				s.YFlips++
			}
			if fx || fy {
				s.OrderViolations++
			}
		}
	}
	s.Common = len(ids)
	if n := float64(max(1, len(ids))); len(ids) > 0 {
		s.MeanDisplacement = sum / n
		s.MeanRows /= n
		s.MeanLanes /= n
	}
	if s.MovedIDs == nil {
		s.MovedIDs = []string{}
	}
	return s
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
