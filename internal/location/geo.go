// Package location is mado's location history (DESIGN §30): points from phones and
// Google Timeline exports, places, and the stays and trips derived from them.
package location

import (
	"math"
	"strconv"
	"strings"
)

const earthRadiusM = 6371008.8

// Distance is the great-circle distance in metres.
func Distance(lat1, lon1, lat2, lon2 float64) float64 {
	const rad = math.Pi / 180
	dlat := (lat2 - lat1) * rad
	dlon := (lon2 - lon1) * rad
	a := math.Sin(dlat/2)*math.Sin(dlat/2) + math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dlon/2)*math.Sin(dlon/2)
	return 2 * earthRadiusM * math.Asin(math.Min(1, math.Sqrt(a)))
}

// ValidLatLon reports finite coordinates in range, and not the null island.
func ValidLatLon(lat, lon float64) bool {
	if math.IsNaN(lat) || math.IsNaN(lon) || math.IsInf(lat, 0) || math.IsInf(lon, 0) {
		return false
	}
	return lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180 && !(lat == 0 && lon == 0)
}

// ParseLatLng reads "geo:lat,lng", "lat°, lng°" or "lat,lng".
func ParseLatLng(s string) (lat, lon float64, ok bool) {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "geo:"))
	s = strings.ReplaceAll(s, "°", "")
	a, b, found := strings.Cut(s, ",")
	if !found {
		return 0, 0, false
	}
	lat, err1 := strconv.ParseFloat(strings.TrimSpace(a), 64)
	lon, err2 := strconv.ParseFloat(strings.TrimSpace(b), 64)
	if err1 != nil || err2 != nil || !ValidLatLon(lat, lon) {
		return 0, 0, false
	}
	return lat, lon, true
}

// E7 turns a Takeout E7 integer into degrees; values that overflowed a signed 32-bit
// integer are corrected when that brings them into range.
func E7(v int64, limit float64) (float64, bool) {
	d := float64(v) / 1e7
	if d > limit {
		d = float64(v-1<<32) / 1e7
	} else if d < -limit {
		d = float64(v+1<<32) / 1e7
	}
	return d, d >= -limit && d <= limit
}

// Simplify reduces a path with Douglas-Peucker until at most limit points remain,
// doubling the tolerance (starting at eps metres) as needed. The ends are kept.
func Simplify(pts []PathPoint, eps float64, limit int) []PathPoint {
	limit = max(limit, 2)
	if len(pts) <= 2 {
		return pts
	}
	for {
		keep := make([]bool, len(pts))
		keep[0], keep[len(pts)-1] = true, true
		dp(pts, 0, len(pts)-1, eps, keep)
		out := make([]PathPoint, 0, len(pts))
		for i, k := range keep {
			if k {
				out = append(out, pts[i])
			}
		}
		if len(out) <= limit || eps > 1e7 {
			return out
		}
		eps *= 2
	}
}

// PathPoint is one point of a drawn path.
type PathPoint struct {
	Lat, Lon float64
	TS       int64
}

func dp(pts []PathPoint, a, b int, eps float64, keep []bool) {
	stack := [][2]int{{a, b}}
	for len(stack) > 0 {
		s := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		i, j := s[0], s[1]
		if j <= i+1 {
			continue
		}
		far, idx := -1.0, -1
		for k := i + 1; k < j; k++ {
			if d := segDist(pts[k], pts[i], pts[j]); d > far {
				far, idx = d, k
			}
		}
		if far > eps {
			keep[idx] = true
			stack = append(stack, [2]int{i, idx}, [2]int{idx, j})
		}
	}
}

// segDist is the distance in metres from p to the segment ab, on a local plane.
func segDist(p, a, b PathPoint) float64 {
	const rad = math.Pi / 180
	kx := math.Cos(a.Lat*rad) * rad * earthRadiusM
	ky := rad * earthRadiusM
	px, py := (p.Lon-a.Lon)*kx, (p.Lat-a.Lat)*ky
	bx, by := (b.Lon-a.Lon)*kx, (b.Lat-a.Lat)*ky
	l2 := bx*bx + by*by
	t := 0.0
	if l2 > 0 {
		t = math.Max(0, math.Min(1, (px*bx+py*by)/l2))
	}
	dx, dy := px-t*bx, py-t*by
	return math.Hypot(dx, dy)
}
