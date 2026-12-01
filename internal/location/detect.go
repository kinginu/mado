package location

import (
	"math"
	"slices"
	"sort"
	"time"
)

// Point is one stored location fix. Unknown optional values are NaN.
type Point struct {
	TS       int64 // Unix ms, UTC
	Lat, Lon float64
	Acc      float64 // horizontal accuracy, m
	Alt      float64 // m
	Speed    float64 // m/s
	Course   float64 // degrees
	Battery  float64 // 0..1
	Motion   string  // a mode of the trip vocabulary or "stationary"; "" unknown
	Source   string
}

// NewPoint is a point with every optional value unknown.
func NewPoint(ts int64, lat, lon float64) Point {
	n := math.NaN()
	return Point{TS: ts, Lat: lat, Lon: lon, Acc: n, Alt: n, Speed: n, Course: n, Battery: n}
}

func known(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }

// Trip modes, shared by detection, the Google importers and the trip record type.
const (
	ModeWalking = "walking"
	ModeRunning = "running"
	ModeCycling = "cycling"
	ModeDriving = "driving"
	ModeTransit = "transit"
	ModeFlying  = "flying"
	ModeBoat    = "boat"
	ModeUnknown = "unknown"

	MotionStationary = "stationary"
)

// Place is a named place of a user.
type Place struct {
	ID            int64   `json:"id"`
	Name          string  `json:"name"`
	Lat           float64 `json:"lat"`
	Lon           float64 `json:"lon"`
	RadiusM       float64 `json:"radius_m"`
	Kind          string  `json:"kind"`
	GooglePlaceID string  `json:"google_place_id"`
	CreatedAt     int64   `json:"created_at"`
	UpdatedAt     int64   `json:"updated_at"`
}

// Snap is the nearest place whose radius contains the coordinates, or nil.
func Snap(lat, lon float64, places []Place) *Place {
	var best *Place
	bd := math.Inf(1)
	for i := range places {
		p := &places[i]
		if d := Distance(lat, lon, p.Lat, p.Lon); d <= p.RadiusM && d < bd {
			best, bd = p, d
		}
	}
	return best
}

// Params are the detection thresholds ([location] in hub.toml).
type Params struct {
	MaxAccuracyM float64       // points with a worse accuracy are dropped
	RadiusM      float64       // R: a stay's points are within this of its running centroid
	MinStay      time.Duration // T
	MergeGap     time.Duration // G: consecutive stays at one place closer than this merge
	Silence      time.Duration // a gap without points this long closes a stay
	// A trip splits into legs of different modes; shorter or nearer runs are absorbed
	// into their neighbours (0 = LegMinDefault, LegMinMDefault).
	LegMin  time.Duration
	LegMinM float64
}

// Leg defaults: a mode must hold this long and this far to become a leg of its own.
const (
	LegMinDefault  = 3 * time.Minute
	LegMinMDefault = 250.0
)

// DefaultParams are the documented defaults.
func DefaultParams() Params {
	return Params{MaxAccuracyM: 200, RadiusM: 100, MinStay: 5 * time.Minute, MergeGap: 15 * time.Minute, Silence: 60 * time.Minute,
		LegMin: LegMinDefault, LegMinM: LegMinMDefault}
}

// Stay is a detected stay.
type Stay struct {
	Start, End int64 // Unix ms
	Lat, Lon   float64
	PlaceID    int64 // 0: no place within its radius
	N          int   // points
	first      int
	last       int
}

// Trip is the movement between two stays (or before the first, after the last).
type Trip struct {
	Start, End         int64
	StartLat, StartLon float64
	EndLat, EndLon     float64
	DistanceM          float64
	Mode               string
	FromPlaceID        int64
	ToPlaceID          int64
}

// Result is the output of Detect, both lists by start time.
type Result struct {
	Stays []Stay
	Trips []Trip
}

// Detect finds stays and trips in a track. It is a pure function of its inputs.
func Detect(in []Point, places []Place, p Params) Result {
	pts := make([]Point, 0, len(in))
	for _, x := range in {
		if known(x.Acc) && p.MaxAccuracyM > 0 && x.Acc > p.MaxAccuracyM {
			continue
		}
		if !ValidLatLon(x.Lat, x.Lon) {
			continue
		}
		pts = append(pts, x)
	}
	sort.SliceStable(pts, func(i, j int) bool { return pts[i].TS < pts[j].TS })
	pts = slices.CompactFunc(pts, func(a, b Point) bool { return a.TS == b.TS })
	n := len(pts)
	if n == 0 {
		return Result{}
	}
	silence, minStay, gap := p.Silence.Milliseconds(), p.MinStay.Milliseconds(), p.MergeGap.Milliseconds()
	var stays []Stay
	for i := 0; i < n; {
		sLat, sLon, cnt := pts[i].Lat, pts[i].Lon, 1.0
		k := i + 1
		for ; k < n; k++ {
			if silence > 0 && pts[k].TS-pts[k-1].TS > silence {
				break
			}
			if Distance(sLat/cnt, sLon/cnt, pts[k].Lat, pts[k].Lon) > p.RadiusM {
				break
			}
			sLat, sLon, cnt = sLat+pts[k].Lat, sLon+pts[k].Lon, cnt+1
		}
		if pts[k-1].TS-pts[i].TS >= minStay {
			stays = append(stays, Stay{Start: pts[i].TS, End: pts[k-1].TS, Lat: sLat / cnt, Lon: sLon / cnt, N: k - i, first: i, last: k - 1})
			i = k
			continue
		}
		i++
	}
	for i := range stays {
		if pl := Snap(stays[i].Lat, stays[i].Lon, places); pl != nil {
			stays[i].PlaceID = pl.ID
		}
	}
	stays = mergeStays(stays, places, p.RadiusM, gap)
	var trips []Trip
	addTrip := func(a, b int, from, to int64) {
		if b <= a {
			return
		}
		if pathLength(pts[a:b+1]) < p.RadiusM {
			return
		}
		trips = append(trips, legs(pts[a:b+1], from, to, places, p)...)
	}
	if len(stays) == 0 {
		addTrip(0, n-1, 0, 0)
		return Result{Trips: trips}
	}
	addTrip(0, stays[0].first, 0, stays[0].PlaceID)
	for i := 1; i < len(stays); i++ {
		addTrip(stays[i-1].last, stays[i].first, stays[i-1].PlaceID, stays[i].PlaceID)
	}
	last := stays[len(stays)-1]
	addTrip(last.last, n-1, last.PlaceID, 0)
	return Result{Stays: stays, Trips: trips}
}

func mergeStays(stays []Stay, places []Place, radius float64, gap int64) []Stay {
	var out []Stay
	for _, s := range stays {
		if len(out) > 0 {
			o := &out[len(out)-1]
			same := (o.PlaceID != 0 && o.PlaceID == s.PlaceID) ||
				(o.PlaceID == 0 && s.PlaceID == 0 && Distance(o.Lat, o.Lon, s.Lat, s.Lon) <= radius)
			if same && s.Start-o.End < gap {
				w1, w2 := float64(o.N), float64(s.N)
				o.Lat, o.Lon = (o.Lat*w1+s.Lat*w2)/(w1+w2), (o.Lon*w1+s.Lon*w2)/(w1+w2)
				o.End, o.N, o.last = s.End, o.N+s.N, s.last
				if pl := Snap(o.Lat, o.Lon, places); pl != nil {
					o.PlaceID = pl.ID
				} else {
					o.PlaceID = 0
				}
				continue
			}
		}
		out = append(out, s)
	}
	return out
}

func pathLength(pts []Point) float64 {
	var d float64
	for i := 1; i < len(pts); i++ {
		d += Distance(pts[i-1].Lat, pts[i-1].Lon, pts[i].Lat, pts[i].Lon)
	}
	return d
}

// Mode groups split a trip into legs; driving and transit share one group, because
// phones report "automotive" for trains too and speed rarely tells them apart.
const (
	grpFoot = iota + 1
	grpCycle
	grpVehicle
	grpBoat
	grpFlying
)

func hintGroup(m string) int {
	switch m {
	case ModeWalking, ModeRunning:
		return grpFoot
	case ModeCycling:
		return grpCycle
	case ModeDriving, ModeTransit:
		return grpVehicle
	case ModeBoat:
		return grpBoat
	case ModeFlying:
		return grpFlying
	}
	return 0
}

// speedGroup classes a smoothed speed (m/s); leaving the previous group needs a speed
// 20 % past the boundary, so values that hover around it do not flip.
func speedGroup(mps float64, prev int) int {
	bounds := []float64{7, 20, 300} // km/h: foot | cycle | vehicle | flying
	groups := []int{grpFoot, grpCycle, grpVehicle, grpFlying}
	kmh := mps * 3.6
	g := 0
	for g < len(bounds) && kmh > bounds[g] {
		g++
	}
	pi := slices.Index(groups, prev)
	switch {
	case pi < 0 || pi == g:
	case g > pi && kmh <= bounds[g-1]*1.2:
		return prev
	case g < pi && kmh >= bounds[g]*0.8:
		return prev
	}
	return groups[g]
}

// smoothedSpeeds is per point the median speed within a minute either side: the
// reported speed where known, else the speed of the segment to the point.
func smoothedSpeeds(pts []Point) []float64 {
	raw := make([]float64, len(pts))
	for i, x := range pts {
		raw[i] = math.NaN()
		if known(x.Speed) && x.Speed >= 0 {
			raw[i] = x.Speed
			continue
		}
		a, b := i-1, i
		if i == 0 {
			a, b = 0, 1
		}
		if b < len(pts) {
			if dt := float64(pts[b].TS-pts[a].TS) / 1000; dt > 0 {
				raw[i] = Distance(pts[a].Lat, pts[a].Lon, pts[b].Lat, pts[b].Lon) / dt
			}
		}
	}
	const half = 60_000
	out := make([]float64, len(pts))
	lo, hi := 0, 0
	for i := range pts {
		for pts[lo].TS < pts[i].TS-half {
			lo++
		}
		for hi < len(pts) && pts[hi].TS <= pts[i].TS+half {
			hi++
		}
		var w []float64
		for _, v := range raw[lo:hi] {
			if !math.IsNaN(v) {
				w = append(w, v)
			}
		}
		out[i] = median(w)
	}
	return out
}

type run struct{ grp, i0 int }

// legs splits the movement pts (from the last point of one stay to the first of the
// next) where the mode group changes for at least LegMin and LegMinM, and classifies
// each leg on its own. Legs share their boundary point; inner ends snap to places.
func legs(pts []Point, from, to int64, places []Place, p Params) []Trip {
	minDur, minDist := p.LegMin.Milliseconds(), p.LegMinM
	if minDur <= 0 {
		minDur = LegMinDefault.Milliseconds()
	}
	if minDist <= 0 {
		minDist = LegMinMDefault
	}
	sp := smoothedSpeeds(pts)
	var runs []run
	prev := 0
	for i, x := range pts {
		g := hintGroup(x.Motion)
		if g == 0 {
			if math.IsNaN(sp[i]) {
				g = max(prev, grpFoot)
			} else {
				g = speedGroup(sp[i], prev)
			}
		}
		prev = g
		if len(runs) == 0 || runs[len(runs)-1].grp != g {
			runs = append(runs, run{g, i})
		}
	}
	end := func(k int) int {
		if k+1 < len(runs) {
			return runs[k+1].i0
		}
		return len(pts) - 1
	}
	dur := func(k int) int64 { return pts[end(k)].TS - pts[runs[k].i0].TS }
	for len(runs) > 1 {
		// Absorb the shortest run that is too short or too near into a neighbour.
		k := -1
		for j := range runs {
			if (dur(j) < minDur || pathLength(pts[runs[j].i0:end(j)+1]) < minDist) && (k < 0 || dur(j) < dur(k)) {
				k = j
			}
		}
		if k < 0 {
			break
		}
		into := k - 1
		switch {
		case k == 0:
			into = 1
		case k == len(runs)-1:
		case runs[k-1].grp != runs[k+1].grp && dur(k+1) > dur(k-1):
			into = k + 1
		}
		if into > k {
			runs[k+1].i0 = runs[k].i0
		}
		runs = slices.Delete(runs, k, k+1)
		runs = slices.CompactFunc(runs, func(a, b run) bool { return a.grp == b.grp })
	}
	// A leg ends at the last point of its run: the segment to the next run's first point
	// already moves at the next leg's pace.
	bounds := []int{0}
	for k := 1; k < len(runs); k++ {
		if b := max(runs[k].i0-1, bounds[len(bounds)-1]+1); b < len(pts)-1 {
			bounds = append(bounds, b)
		}
	}
	bounds = append(bounds, len(pts)-1)
	out := make([]Trip, 0, len(bounds)-1)
	for k := 0; k+1 < len(bounds); k++ {
		t := leg(pts[bounds[k]:bounds[k+1]+1], sp[bounds[k]:bounds[k+1]+1])
		t.FromPlaceID, t.ToPlaceID = from, to
		if k > 0 {
			t.FromPlaceID = snapID(t.StartLat, t.StartLon, places)
		}
		if k+2 < len(bounds) {
			t.ToPlaceID = snapID(t.EndLat, t.EndLon, places)
		}
		out = append(out, t)
	}
	return out
}

func snapID(lat, lon float64, places []Place) int64 {
	if pl := Snap(lat, lon, places); pl != nil {
		return pl.ID
	}
	return 0
}

// leg is one leg's trip: the most frequent motion hint gives the mode, else the median
// smoothed speed of its points but the last, which it shares with the next leg.
func leg(pts []Point, sp []float64) Trip {
	a, b := pts[0], pts[len(pts)-1]
	t := Trip{Start: a.TS, End: b.TS, StartLat: a.Lat, StartLon: a.Lon, EndLat: b.Lat, EndLon: b.Lon}
	t.DistanceM = math.Round(pathLength(pts))
	hints := map[string]int{}
	var speeds []float64
	inner := pts[:max(1, len(pts)-1)]
	for i, x := range inner {
		if x.Motion != "" && x.Motion != MotionStationary && x.Motion != ModeUnknown {
			hints[x.Motion]++
		}
		if !math.IsNaN(sp[i]) {
			speeds = append(speeds, sp[i])
		}
	}
	if m := topHint(hints); m != "" {
		t.Mode = m
		return t
	}
	t.Mode = ModeBySpeed(median(speeds))
	return t
}

// topHint is the most frequent motion hint; ties go to the faster mode.
func topHint(h map[string]int) string {
	best, bn := "", 0
	for _, m := range []string{ModeFlying, ModeTransit, ModeDriving, ModeBoat, ModeCycling, ModeRunning, ModeWalking} {
		if h[m] > bn {
			best, bn = m, h[m]
		}
	}
	return best
}

// ModeBySpeed guesses a mode from a median speed in m/s.
func ModeBySpeed(mps float64) string {
	kmh := mps * 3.6
	switch {
	case math.IsNaN(kmh):
		return ModeUnknown
	case kmh <= 7:
		return ModeWalking
	case kmh <= 20:
		return ModeCycling
	case kmh <= 120:
		return ModeDriving
	case kmh <= 300:
		return ModeTransit
	}
	return ModeFlying
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}
