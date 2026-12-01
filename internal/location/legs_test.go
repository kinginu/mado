package location

import (
	"strings"
	"testing"
	"time"
)

var (
	station = [2]float64{35.6920, 139.7671} // 1.2 km north of home, a 15-minute walk
	office  = [2]float64{35.9620, 139.7671} // 30 km further, a 30-minute ride
)

func legStr(r Result) string {
	var out []string
	for _, t := range r.Trips {
		out = append(out, t.Mode+" "+time.UnixMilli(t.Start).UTC().Format("15:04")+"-"+time.UnixMilli(t.End).UTC().Format("15:04"))
	}
	return strings.Join(out, ", ")
}

// commute: home, a 15-minute walk, two minutes on the platform, a 30-minute ride, the office.
func commute(hint func(t time.Time) string) []Point {
	k := newTrack()
	k.stay(hm(8, 0), hm(8, 30), home, time.Minute)
	k.move(hm(8, 30), hm(8, 45), home, station, 30*time.Second)
	k.stay(hm(8, 45), hm(8, 47), station, 30*time.Second)
	k.move(hm(8, 47), hm(9, 17), station, office, 30*time.Second)
	k.stay(hm(9, 17), hm(10, 0), office, time.Minute)
	if hint != nil {
		for i := range k.pts {
			k.pts[i].Motion = hint(time.UnixMilli(k.pts[i].TS).UTC())
		}
	}
	return k.pts
}

func TestTripSplitsWalkAndRide(t *testing.T) {
	r := Detect(commute(nil), nil, DefaultParams())
	if len(r.Stays) != 2 || len(r.Trips) != 2 {
		t.Fatalf("stays %d trips %s", len(r.Stays), legStr(r))
	}
	w, v := r.Trips[0], r.Trips[1]
	// 60 km/h by speed alone is driving; the wait on the platform joins the walk.
	if w.Mode != ModeWalking || v.Mode != ModeDriving || w.End != v.Start || w.Start != r.Stays[0].End || v.End != r.Stays[1].Start {
		t.Errorf("legs %s", legStr(r))
	}
	if w.End < hm(8, 44).UnixMilli() || w.End > hm(8, 48).UnixMilli() {
		t.Errorf("split at %s", legStr(r))
	}
	if w.DistanceM < 1000 || w.DistanceM > 1500 || v.DistanceM < 28000 || v.DistanceM > 32000 {
		t.Errorf("distances %v %v", w.DistanceM, v.DistanceM)
	}
	// The inner ends snap to a place there.
	pl := []Place{{ID: 7, Name: "Station", Lat: station[0], Lon: station[1], RadiusM: 150}}
	r = Detect(commute(nil), pl, DefaultParams())
	if r.Trips[0].ToPlaceID != 7 || r.Trips[1].FromPlaceID != 7 {
		t.Errorf("inner places %+v", r.Trips)
	}
	// Hints decide the mode of each leg: a transit hint makes it transit.
	r = Detect(commute(func(tm time.Time) string {
		if tm.After(hm(8, 47)) && tm.Before(hm(9, 17)) {
			return ModeTransit
		}
		if tm.After(hm(8, 30)) && tm.Before(hm(8, 45)) {
			return ModeWalking
		}
		return ""
	}), nil, DefaultParams())
	if legStr(r) == "" || r.Trips[0].Mode != ModeWalking || r.Trips[len(r.Trips)-1].Mode != ModeTransit || len(r.Trips) != 2 {
		t.Errorf("hinted legs %s", legStr(r))
	}
}

func TestTripLegsIgnoreLightsAndNoise(t *testing.T) {
	// A 30-minute drive with a one-minute red light every four minutes is one leg.
	k := newTrack()
	k.stay(hm(8, 0), hm(8, 30), home, time.Minute)
	pos := home
	for m := 30; m < 60; m += 5 {
		next := [2]float64{pos[0] + 0.03, pos[1]} // 3.3 km in four minutes, 50 km/h
		k.move(hm(8, m), hm(8, m+4), pos, next, 20*time.Second)
		k.stay(hm(8, m+4), hm(8, m+5).Add(-time.Second), next, 20*time.Second)
		pos = next
	}
	k.stay(hm(9, 0), hm(9, 30), pos, time.Minute)
	if r := Detect(k.pts, nil, DefaultParams()); len(r.Trips) != 1 || r.Trips[0].Mode != ModeDriving {
		t.Errorf("drive with lights: %s", legStr(r))
	}
	// A walk with a GPS jump (one fix 800 m off) stays one walking leg.
	walkTo := [2]float64{home[0] + 0.0225, home[1]} // 2.5 km in 30 minutes
	k = newTrack()
	k.stay(hm(8, 0), hm(8, 30), home, time.Minute)
	k.move(hm(8, 30), hm(9, 0), home, walkTo, 30*time.Second)
	k.stay(hm(9, 0), hm(9, 30), walkTo, time.Minute)
	for i := range k.pts {
		if k.pts[i].TS == hm(8, 45).UnixMilli() {
			k.pts[i].Lat += 0.0072
		}
	}
	if r := Detect(k.pts, nil, DefaultParams()); len(r.Trips) != 1 || r.Trips[0].Mode != ModeWalking {
		t.Errorf("walk with a jump: %s", legStr(r))
	}
	// A short burst of speed (a one-minute bus hop of 600 m) is absorbed into the walk.
	k = newTrack()
	k.stay(hm(8, 0), hm(8, 30), home, time.Minute)
	mid := [2]float64{home[0] + 0.009, home[1]}
	hop := [2]float64{mid[0] + 0.0054, mid[1]}
	end := [2]float64{hop[0] + 0.009, hop[1]}
	k.move(hm(8, 30), hm(8, 42), home, mid, 30*time.Second)
	k.move(hm(8, 42), hm(8, 43), mid, hop, 10*time.Second)
	k.move(hm(8, 43), hm(8, 55), hop, end, 30*time.Second)
	k.stay(hm(8, 55), hm(9, 30), end, time.Minute)
	if r := Detect(k.pts, nil, DefaultParams()); len(r.Trips) != 1 {
		t.Errorf("walk with a hop: %s", legStr(r))
	}
}

// A journey that starts without a stay before it: incremental and chunked derivations
// restart from its first leg and reach the same records as one rebuild.
func TestLegsChunkedAndIncremental(t *testing.T) {
	pts := commute(nil)
	pts = pts[31:] // start on the walk, no stay at home
	from, to := day0.UnixMilli(), day0.Add(24*time.Hour).UnixMilli()
	full := newDeriver(t)
	full.Loc.InsertPoints("alice", "d", "d", pts, thin)
	full.Rebuild("alice", "UTC", from, to)
	want := strings.Join(refs(t, full, "alice"), "\n")
	if strings.Count(want, "trip ") != 2 || !strings.Contains(want, "walking") || !strings.Contains(want, "driving") {
		t.Fatalf("records\n%s", want)
	}
	for _, chunk := range []time.Duration{7 * time.Minute, 20 * time.Minute} {
		c := newDeriver(t)
		c.Chunk = chunk
		c.Loc.InsertPoints("alice", "d", "d", pts, thin)
		c.Rebuild("alice", "UTC", from, to)
		if got := strings.Join(refs(t, c, "alice"), "\n"); got != want {
			t.Errorf("chunk %s\n%s\nwant\n%s", chunk, got, want)
		}
	}
	for _, batch := range []int{5, 13} {
		inc := newDeriver(t)
		for i := 0; i < len(pts); i += batch {
			res, _ := inc.Loc.InsertPoints("alice", "d", "d", pts[i:min(i+batch, len(pts))], thin)
			if res.Added > 0 {
				if _, err := inc.Rebuild("alice", "UTC", res.MinTS, res.MaxTS); err != nil {
					t.Fatal(err)
				}
			}
		}
		if got := strings.Join(refs(t, inc, "alice"), "\n"); got != want {
			t.Errorf("batches of %d\n%s\nwant\n%s", batch, got, want)
		}
		if st, _ := inc.Rebuild("alice", "UTC", from, to); st.Created+st.Updated+st.Deleted != 0 {
			t.Errorf("rebuild after batches %+v", st)
		}
	}
}
