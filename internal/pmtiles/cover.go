package pmtiles

import (
	"cmp"
	"slices"
	"sort"
)

// idRange is the half-open tile id interval [lo, hi).
type idRange struct{ lo, hi uint64 }

// idSet is a set of tile ids as sorted, disjoint, non-adjacent ranges.
type idSet []idRange

// coverBBox returns the ids of the tiles sharing area with bbox at zooms minZ..maxZ.
// Every aligned quadtree square maps to one contiguous Hilbert id range, so a
// rectangle splits into few ranges: about its perimeter, not its area.
func coverBBox(bbox [4]float64, minZ, maxZ uint8) idSet {
	var out []idRange
	for z := minZ; z <= maxZ; z++ {
		x0, y0, x1, y1 := tileRect(bbox, z)
		out = coverRect(out, z, x0, y0, x1, y1)
	}
	slices.SortFunc(out, func(a, b idRange) int { return cmp.Compare(a.lo, b.lo) })
	merged := out[:0]
	for _, r := range out {
		if n := len(merged); n > 0 && merged[n-1].hi >= r.lo {
			merged[n-1].hi = max(merged[n-1].hi, r.hi)
			continue
		}
		merged = append(merged, r)
	}
	return idSet(merged)
}

// coverRect appends the id ranges of the tiles x0..x1, y0..y1 (inclusive) at zoom z.
func coverRect(out []idRange, z uint8, x0, y0, x1, y1 uint32) []idRange {
	base := zoomBase(z)
	var rec func(level uint8, qx, qy uint64)
	rec = func(level uint8, qx, qy uint64) {
		k := z - level
		lx, hx := qx<<k, (qx+1)<<k-1
		ly, hy := qy<<k, (qy+1)<<k-1
		if hx < uint64(x0) || lx > uint64(x1) || hy < uint64(y0) || ly > uint64(y1) {
			return
		}
		if lx >= uint64(x0) && hx <= uint64(x1) && ly >= uint64(y0) && hy <= uint64(y1) {
			d := hilbertD(level, qx, qy) << (2 * uint64(k))
			out = append(out, idRange{base + d, base + d + uint64(1)<<(2*uint64(k))})
			return
		}
		for _, c := range [4][2]uint64{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
			rec(level+1, qx*2+c[0], qy*2+c[1])
		}
	}
	rec(0, 0, 0)
	return out
}

// count returns the number of ids in s.
func (s idSet) count() uint64 {
	var n uint64
	for _, r := range s {
		n += r.hi - r.lo
	}
	return n
}

// overlaps reports whether s holds any id in [lo, hi).
func (s idSet) overlaps(lo, hi uint64) bool {
	i := sort.Search(len(s), func(i int) bool { return s[i].hi > lo })
	return i < len(s) && s[i].lo < hi
}

// clip calls fn with each maximal piece of [lo, hi) that lies in s.
func (s idSet) clip(lo, hi uint64, fn func(lo, hi uint64)) {
	i := sort.Search(len(s), func(i int) bool { return s[i].hi > lo })
	for ; i < len(s) && s[i].lo < hi; i++ {
		fn(max(lo, s[i].lo), min(hi, s[i].hi))
	}
}
