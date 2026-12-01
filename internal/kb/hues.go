package kb

import (
	"context"
	"slices"
)

// Seam owned by the maps-backend track (DESIGN §33.12): region hues (DESIGN §33.6).

// HueAssigner picks a hue (degrees) for each region of a map by majority vote of the
// hues its items already have on the other maps, maximising agreement; regions without
// votes get hues distinct from their neighbours'. The result is stored with the map
// (Store.SetHues) and never recomputed silently.
type HueAssigner interface {
	Assign(ctx context.Context, t *MapTree, others []*MapTree) (map[string]int, error)
}

// KitHues are the region hues in the design kit's order.
var KitHues = []int{255, 65, 165, 345, 110, 290, 200, 25}

const (
	regionVoteWeight = 3  // the region item itself counts more than its descendants
	neighbourMinDeg  = 40 // a filled-in hue differs this much from its neighbours'
)

// VoteHues assigns hues the way the mock-ups' build does: with no votes at all, the
// kit order; else the assignment of distinct kit hues to the voted regions that
// maximises the total vote (ties to the earlier permutation in kit order), keeping a
// hue only where it scores; every other region takes the first free kit hue at least
// 40° from its already coloured neighbours in sheet order (cyclic).
type VoteHues struct{}

// DefaultHues is the hue assigner the hub uses.
var DefaultHues HueAssigner = VoteHues{}

// Assign implements HueAssigner.
func (VoteHues) Assign(_ context.Context, t *MapTree, others []*MapTree) (map[string]int, error) {
	regions := newLTree(t).regions()
	votes := HueVotes(t, others)
	any := false
	for _, v := range votes {
		any = any || len(v) > 0
	}
	if !any {
		out := map[string]int{}
		for i, r := range regions {
			out[r] = KitHues[i%len(KitHues)]
		}
		return out, nil
	}
	h, _ := AssignHues(regions, votes)
	return h, nil
}

// HueVotes counts, per region of t, the hues its items (the region item weighing
// three) have on the other maps.
func HueVotes(t *MapTree, others []*MapTree) map[string]map[int]int {
	tr := newLTree(t)
	type where struct {
		tr   *ltree
		hues map[string]int
	}
	var os []where
	for _, o := range others {
		if o == nil || o.Map == nil || (t.Map != nil && o.Map.ID == t.Map.ID) {
			continue
		}
		os = append(os, where{newLTree(o), o.Map.Hues})
	}
	votes := map[string]map[int]int{}
	for _, r := range tr.regions() {
		v := map[int]int{}
		for _, it := range tr.subtree(r) {
			for _, o := range os {
				if o.tr.n[it] == nil {
					continue
				}
				h, ok := o.hues[o.tr.regionOf(it)]
				if !ok {
					continue
				}
				w := 1
				if it == r {
					w = regionVoteWeight
				}
				v[h] += w
			}
		}
		votes[r] = v
	}
	return votes
}

func hueDist(a, b int) int {
	d := (a - b) % 360
	if d < 0 {
		d = -d
	}
	return min(d, 360-d)
}

// AssignHues is the assignment of VoteHues for given votes; it returns the hues and
// the total vote they keep.
func AssignHues(regions []string, votes map[string]map[int]int) (map[string]int, int) {
	var voted []string
	for _, r := range regions {
		if len(votes[r]) > 0 {
			voted = append(voted, r)
		}
	}
	best, bestScore := []int(nil), -1
	k := min(len(voted), len(KitHues))
	used := make([]bool, len(KitHues))
	perm := make([]int, 0, k)
	var rec func()
	rec = func() {
		if len(perm) == k {
			sc := 0
			for i, h := range perm {
				sc += votes[voted[i]][h]
			}
			if sc > bestScore {
				best, bestScore = slices.Clone(perm), sc
			}
			return
		}
		for i, h := range KitHues {
			if !used[i] {
				used[i] = true
				perm = append(perm, h)
				rec()
				perm = perm[:len(perm)-1]
				used[i] = false
			}
		}
	}
	rec()
	assign := map[string]int{}
	for i, h := range best {
		if votes[voted[i]][h] > 0 {
			assign[voted[i]] = h
		}
	}
	n := len(regions)
	for i, r := range regions {
		if _, ok := assign[r]; ok {
			continue
		}
		var free []int
		for _, h := range KitHues {
			taken := false
			for _, x := range assign {
				taken = taken || x == h
			}
			if !taken {
				free = append(free, h)
			}
		}
		var near []int
		for _, j := range []int{i - 1, i + 1} {
			if x, ok := assign[regions[(j%n+n)%n]]; ok {
				near = append(near, x)
			}
		}
		pick := -1
		for _, h := range free {
			ok := true
			for _, x := range near {
				ok = ok && hueDist(h, x) >= neighbourMinDeg
			}
			if ok {
				pick = h
				break
			}
		}
		if pick < 0 && len(free) > 0 {
			pick = free[0]
		}
		if pick < 0 {
			pick = KitHues[i%len(KitHues)]
		}
		assign[r] = pick
	}
	return assign, max(bestScore, 0)
}

// HueLoss is an item of a region still coloured differently on another map.
type HueLoss struct {
	Item string `json:"item"`
	Map  string `json:"map"`
	Hue  int    `json:"hue"`
}

// HueReportRow is one region's line of the hue report.
type HueReportRow struct {
	Region   string      `json:"region"`
	Hue      int         `json:"hue"`
	VotesFor int         `json:"votes_for"`
	Votes    map[int]int `json:"votes"`
	Lost     []HueLoss   `json:"lost"`
}

// HueReport explains a map's stored hues against every other map: the votes per
// region, the votes the assigned hue got, and the shared items still coloured
// differently elsewhere.
func HueReport(t *MapTree, others []*MapTree) []HueReportRow {
	tr := newLTree(t)
	votes := HueVotes(t, others)
	out := []HueReportRow{}
	for _, r := range tr.regions() {
		h := t.Map.Hues[r]
		row := HueReportRow{Region: r, Hue: h, VotesFor: votes[r][h], Votes: votes[r], Lost: []HueLoss{}}
		for _, it := range tr.subtree(r) {
			for _, o := range others {
				if o == nil || o.Map == nil || o.Map.ID == t.Map.ID {
					continue
				}
				ot := newLTree(o)
				if ot.n[it] == nil {
					continue
				}
				if oh, ok := o.Map.Hues[ot.regionOf(it)]; ok && oh != h {
					row.Lost = append(row.Lost, HueLoss{Item: it, Map: o.Map.ID, Hue: oh})
				}
			}
		}
		out = append(out, row)
	}
	return out
}

// FillHues keeps a map's stored hues and colours what lacks one: every region by the
// assigner when the map has no hues yet, else each new region by the fill rule. It
// reports whether anything changed (hues of removed regions are dropped).
func FillHues(ctx context.Context, a HueAssigner, t *MapTree, others []*MapTree) (map[string]int, bool) {
	regions := newLTree(t).regions()
	if len(regions) == 0 {
		return t.Map.Hues, false
	}
	if len(t.Map.Hues) == 0 {
		h, err := a.Assign(ctx, t, others)
		if err != nil {
			return t.Map.Hues, false
		}
		return h, true
	}
	out := map[string]int{}
	changed := false
	for _, r := range regions {
		if h, ok := t.Map.Hues[r]; ok {
			out[r] = h
		}
	}
	if len(out) != len(t.Map.Hues) {
		changed = true
	}
	var missing []string
	for _, r := range regions {
		if _, ok := out[r]; !ok {
			missing = append(missing, r)
		}
	}
	if len(missing) > 0 {
		filled, _ := AssignHues(regions, presetVotes(out))
		for _, r := range missing {
			out[r] = filled[r]
		}
		changed = true
	}
	return out, changed
}

// presetVotes turns fixed hues into votes so that AssignHues keeps them.
func presetVotes(h map[string]int) map[string]map[int]int {
	v := map[string]map[int]int{}
	for r, x := range h {
		v[r] = map[int]int{x: 1000}
	}
	return v
}
