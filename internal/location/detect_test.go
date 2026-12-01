package location

import (
	"database/sql"
	"encoding/json"
	"math"
	"math/rand/v2"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/kinginu/mado/internal/records"
)

var (
	home = [2]float64{35.6812, 139.7671}
	gym  = [2]float64{35.6920, 139.7671} // 1.2 km north
	city = [2]float64{36.0500, 139.7671} // 41 km north
	day0 = time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
)

// track builds points; jitter is the GPS noise in metres.
type track struct {
	pts []Point
	rng *rand.Rand
}

func newTrack() *track { return &track{rng: rand.New(rand.NewPCG(1, 2))} }

func (k *track) at(t time.Time, ll [2]float64, jitter float64) {
	dlat := (k.rng.Float64()*2 - 1) * jitter / 111000
	dlon := (k.rng.Float64()*2 - 1) * jitter / (111000 * math.Cos(ll[0]*math.Pi/180))
	p := NewPoint(t.UnixMilli(), ll[0]+dlat, ll[1]+dlon)
	p.Acc = 10
	k.pts = append(k.pts, p)
}

func (k *track) stay(from, to time.Time, ll [2]float64, every time.Duration) {
	for t := from; !t.After(to); t = t.Add(every) {
		k.at(t, ll, 20)
	}
}

func (k *track) move(from, to time.Time, a, b [2]float64, every time.Duration) {
	n := int(to.Sub(from) / every)
	for i := 1; i < n; i++ {
		f := float64(i) / float64(n)
		k.at(from.Add(time.Duration(i)*every), [2]float64{a[0] + f*(b[0]-a[0]), a[1] + f*(b[1]-a[1])}, 3)
	}
}

func hm(h, m int) time.Time {
	return day0.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
}

// dayTrack: home, walk to the gym, the gym, a fast train to the city, the city, the
// train back, home, a three-hour silence, home again; one jitter outlier and one
// inaccurate fix.
func dayTrack() []Point {
	k := newTrack()
	k.stay(hm(8, 0), hm(9, 0), home, time.Minute)
	k.move(hm(9, 0), hm(9, 15), home, gym, 30*time.Second)
	k.stay(hm(9, 15), hm(10, 15), gym, time.Minute)
	k.move(hm(10, 15), hm(10, 32), gym, city, 30*time.Second)
	k.stay(hm(10, 32), hm(11, 32), city, time.Minute)
	k.move(hm(11, 32), hm(11, 49), city, gym, 30*time.Second)
	k.move(hm(11, 49), hm(12, 4), gym, home, 30*time.Second)
	k.stay(hm(12, 4), hm(12, 40), home, time.Minute)
	k.stay(hm(15, 40), hm(16, 20), home, time.Minute)
	out := NewPoint(hm(8, 30).Add(30*time.Second).UnixMilli(), home[0]+0.003, home[1]) // 330 m off
	out.Acc = 30
	bad := NewPoint(hm(9, 50).Add(30*time.Second).UnixMilli(), 0.1, 0.1)
	bad.Acc = 900
	return append(k.pts, out, bad)
}

func places() []Place {
	return []Place{{ID: 1, Name: "Home", Lat: home[0], Lon: home[1], RadiusM: 100, Kind: "home"},
		{ID: 2, Name: "Gym", Lat: gym[0], Lon: gym[1], RadiusM: 100, Kind: "gym"}}
}

func TestDetectDay(t *testing.T) {
	res := Detect(dayTrack(), places(), DefaultParams())
	var got []string
	for _, s := range res.Stays {
		got = append(got, time.UnixMilli(s.Start).UTC().Format("15:04")+"-"+time.UnixMilli(s.End).UTC().Format("15:04")+"@"+itoa(s.PlaceID))
	}
	want := "08:00-09:01@1 09:13-10:15@2 10:32-11:32@0 12:02-12:40@1 15:40-16:20@1"
	if strings.Join(got, " ") != want {
		t.Errorf("stays\n got %v\nwant %s", got, want)
	}
	var trips []string
	for _, tr := range res.Trips {
		trips = append(trips, tr.Mode+":"+itoa(tr.FromPlaceID)+">"+itoa(tr.ToPlaceID))
	}
	// The way back passes the gym without stopping: two legs, the train and the walk,
	// joined at the gym.
	if strings.Join(trips, " ") != "walking:1>2 transit:2>0 transit:0>2 walking:2>1" {
		t.Errorf("trips %v", trips)
	}
	if d := res.Trips[0].DistanceM; d < 900 || d > 1300 {
		t.Errorf("walk distance %v", d)
	}
	// Motion hints win over speed.
	pts := dayTrack()
	for i := range pts {
		if pts[i].TS > hm(10, 15).UnixMilli() && pts[i].TS < hm(10, 32).UnixMilli() {
			pts[i].Motion = ModeDriving
		}
	}
	if m := Detect(pts, places(), DefaultParams()).Trips[1].Mode; m != ModeDriving {
		t.Errorf("hinted mode %s", m)
	}
	if r := Detect(nil, nil, DefaultParams()); len(r.Stays)+len(r.Trips) != 0 {
		t.Error("empty input")
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestSimplifyAndE7(t *testing.T) {
	var path []PathPoint
	for i := range 5000 {
		path = append(path, PathPoint{Lat: 35 + float64(i)*1e-5, Lon: 139 + math.Sin(float64(i)/50)*1e-3, TS: int64(i)})
	}
	s := Simplify(path, 5, 300)
	if len(s) > 300 || len(s) < 10 || s[0] != path[0] || s[len(s)-1] != path[len(path)-1] {
		t.Errorf("simplified to %d", len(s))
	}
	straight := []PathPoint{{0.1, 0.1, 1}, {0.1, 0.10001, 2}, {0.1, 0.10002, 3}}
	if len(Simplify(straight, 5, 100)) != 2 {
		t.Error("collinear points kept")
	}
	if v, ok := E7(-1, 90); !ok || v != -1e-7 {
		t.Error("E7 small negative")
	}
}

// --- the store and the deriver

func newDeriver(t *testing.T) *Deriver {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "l.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if err := records.Migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	return &Deriver{Loc: &Store{DB: db}, Rec: &records.Store{DB: db}, Params: DefaultParams()}
}

var thin = Thinning{MinInterval: 10 * time.Second, MinDistanceM: 15}

func TestThinningAndDedupe(t *testing.T) {
	d := newDeriver(t)
	st := d.Loc
	base := day0.UnixMilli()
	p := func(sec int, dlat float64) Point { return NewPoint(base+int64(sec)*1000, 35+dlat, 139) }
	res, err := st.InsertPoints("alice", "dev1", "dev1", []Point{
		p(0, 0), p(5, 0), p(5, 0.001), p(20, 0), p(25, 0.00005), p(26, 0), {TS: base, Lat: 200, Lon: 1}}, thin)
	if err != nil {
		t.Fatal(err)
	}
	// kept: 0 s; 5 s 111 m away; 20 s. dropped: 5 s same place, 25 s 5 m away, the duplicate second at 26 s is
	// within 10 s and 15 m of 20 s, and the invalid one.
	if res.Added != 3 || res.Dropped != 4 || res.MinTS != base || res.MaxTS != base+20000 {
		t.Errorf("first batch %+v", res)
	}
	// Re-sending adds nothing; another stream has its own history; bob is separate.
	if res, _ := st.InsertPoints("alice", "dev1", "dev1", []Point{p(0, 0), p(20, 0)}, thin); res.Added != 0 {
		t.Errorf("re-send %+v", res)
	}
	if res, _ := st.InsertPoints("alice", "", GoogleStream, []Point{p(0, 0)}, thin); res.Added != 1 {
		t.Errorf("google stream %+v", res)
	}
	if res, _ := st.InsertPoints("bob", "dev2", "dev2", []Point{p(0, 0)}, thin); res.Added != 1 {
		t.Errorf("bob %+v", res)
	}
	if pts, _ := st.Points("alice", 0, math.MaxInt64); len(pts) != 4 {
		t.Errorf("alice has %d points", len(pts))
	}
	if pts, _ := st.Points("bob", 0, math.MaxInt64); len(pts) != 1 {
		t.Errorf("bob has %d points", len(pts))
	}
}

func refs(t *testing.T, d *Deriver, user string) []string {
	t.Helper()
	rs, err := d.find(user, 0, math.MaxInt64, false)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rs {
		var m map[string]any
		json.Unmarshal(r.Data, &m)
		_, e := Span(r)
		out = append(out, r.Type+" "+time.UnixMilli(r.TS).UTC().Format("15:04")+"-"+time.UnixMilli(e).UTC().Format("15:04")+" "+str(m["place"])+str(m["mode"]))
	}
	sort.Strings(out)
	return out
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func savePlaces(t *testing.T, d *Deriver, user string) {
	for _, p := range places() {
		p.ID = 0
		if err := d.Loc.SavePlace(user, &p); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRebuildIsIdempotentChunkedAndIncremental(t *testing.T) {
	full := newDeriver(t)
	savePlaces(t, full, "alice")
	if _, err := full.Loc.InsertPoints("alice", "d", "d", dayTrack(), thin); err != nil {
		t.Fatal(err)
	}
	st, err := full.Rebuild("alice", "UTC", day0.UnixMilli(), day0.Add(24*time.Hour).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	want := refs(t, full, "alice")
	if st.Created != 9 || len(want) != 9 {
		t.Fatalf("created %+v: %v", st, want)
	}
	if !strings.Contains(strings.Join(want, "\n"), "stay 09:13-10:15 Gym") {
		t.Errorf("records %v", want)
	}
	if st, _ := full.Rebuild("alice", "UTC", day0.UnixMilli(), day0.Add(24*time.Hour).UnixMilli()); st.Unchanged != 9 || st.Created+st.Updated+st.Deleted != 0 {
		t.Errorf("second rebuild %+v", st)
	}
	// Small chunks give the same records.
	chunked := newDeriver(t)
	chunked.Chunk = 40 * time.Minute
	savePlaces(t, chunked, "alice")
	chunked.Loc.InsertPoints("alice", "d", "d", dayTrack(), thin)
	chunked.Rebuild("alice", "UTC", day0.UnixMilli(), day0.Add(24*time.Hour).UnixMilli())
	if got := refs(t, chunked, "alice"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("chunked\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Points arriving in batches, each followed by detection over its span only.
	inc := newDeriver(t)
	savePlaces(t, inc, "alice")
	pts := dayTrack()
	sortPoints(pts)
	for i := 0; i < len(pts); i += 37 {
		res, err := inc.Loc.InsertPoints("alice", "d", "d", pts[i:min(i+37, len(pts))], thin)
		if err != nil {
			t.Fatal(err)
		}
		if res.Added > 0 {
			if _, err := inc.Rebuild("alice", "UTC", res.MinTS, res.MaxTS); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := refs(t, inc, "alice"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("incremental\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if refs(t, inc, "bob") != nil {
		t.Error("bob has records")
	}
}

func TestRebuildKeepsUserEdits(t *testing.T) {
	d := newDeriver(t)
	savePlaces(t, d, "alice")
	d.Loc.InsertPoints("alice", "d", "d", dayTrack(), thin)
	from, to := day0.UnixMilli(), day0.Add(24*time.Hour).UnixMilli()
	d.Rebuild("alice", "UTC", from, to)
	rs, _ := d.find("alice", 0, math.MaxInt64, false)
	var city, walk *records.Record
	for _, r := range rs {
		if r.Type == TypeStay && strings.Contains(string(r.Data), `"source":"detected"`) && !strings.Contains(string(r.Data), "place") {
			city = r
		}
		if r.Type == TypeTrip && strings.Contains(string(r.Data), `"walking"`) {
			walk = r
		}
	}
	if city == nil || walk == nil {
		t.Fatalf("records %v", refs(t, d, "alice"))
	}
	user := records.Editor{Kind: records.EditorUser}
	if _, err := d.Rec.Update("alice", city.ID, records.Patch{Data: json.RawMessage(`{"place":"Aunt's house","end":"2026-11-22T11:50:00Z"}`)}, user); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Rec.Delete("alice", walk.ID, user); err != nil {
		t.Fatal(err)
	}
	ws, we := Span(walk)
	// The same and then different thresholds re-derive the rest, around the user's records.
	for _, minStay := range []time.Duration{5 * time.Minute, 2 * time.Minute} {
		d.Params.MinStay = minStay
		if _, err := d.Rebuild("alice", "UTC", from, to); err != nil {
			t.Fatal(err)
		}
		got, _ := d.Rec.Get("alice", city.ID)
		if !strings.Contains(string(got.Data), "Aunt's house") || got.DeletedAt != 0 || got.EditorKind != records.EditorUser {
			t.Errorf("the user's stay changed: %s", got.Data)
		}
		if gw, _ := d.Rec.Get("alice", walk.ID); gw.DeletedAt == 0 {
			t.Error("the deleted trip came back")
		}
		rs, _ := d.find("alice", 0, math.MaxInt64, false)
		for _, r := range rs {
			if r.ID == city.ID {
				continue
			}
			s, e := Span(r)
			if s < hm(11, 50).UnixMilli() && e > hm(10, 32).UnixMilli() {
				t.Errorf("%s overlaps the user's stay: %v", minStay, refs(t, d, "alice"))
			}
			if s < we && e > ws {
				t.Errorf("%s overlaps the deleted walk: %v", minStay, refs(t, d, "alice"))
			}
		}
	}
}

func TestImportGoogleAndIdempotence(t *testing.T) {
	d := newDeriver(t)
	run := func(doc string) *Import {
		m := &Import{FileName: "x.json"}
		if err := d.Loc.CreateImport("alice", m); err != nil {
			t.Fatal(err)
		}
		im := &Importer{D: d, User: "alice", TZ: "Asia/Tokyo", Thin: thin, Import: m}
		if err := im.Run(strings.NewReader(doc)); err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := run(iosExample)
	if m.Format != FormatIOS || m.Visits != 1 || m.Activities != 1 || m.Points != 1 {
		t.Errorf("first import %+v", m)
	}
	before := refs(t, d, "alice")
	ps, _ := d.Loc.Places("alice")
	if len(ps) != 1 || ps[0].Name != "Home" || ps[0].Kind != "home" || ps[0].GooglePlaceID != "ChIJ46eCM-OjU0YRApSt64ssrck" {
		t.Errorf("places %+v", ps)
	}
	m2 := run(iosExample)
	if m2.Points != 0 || len(refs(t, d, "alice")) != len(before) {
		t.Errorf("re-import added: %+v %v", m2, refs(t, d, "alice"))
	}
	if ps, _ := d.Loc.Places("alice"); len(ps) != 1 {
		t.Errorf("re-import added places %+v", ps)
	}
	stays, _, _ := d.Rec.Find("alice", records.Query{Types: []string{TypeStay}})
	if len(stays) != 1 || !strings.Contains(string(stays[0].Data), `"place":"Home"`) || stays[0].SourceKind != records.SourceImport ||
		stays[0].SourceRef != "gtl:stay:1703680777" || stays[0].TZ != "Asia/Tokyo" {
		t.Errorf("stay %+v %s", stays, stays[0].Data)
	}
	// The same visit from another export with shifted times is a duplicate.
	m3 := run(`{"timelineObjects":[{"placeVisit":{"location":{"latitudeE7":556058430,"longitudeE7":247647107,"placeId":"other"},
		"duration":{"startTimestamp":"2023-12-27T12:40:00Z","endTimestamp":"2023-12-28T04:43:00Z"}}}]}`)
	if m3.Visits != 0 || m3.Skipped != 1 {
		t.Errorf("overlapping visit %+v", m3)
	}
	// The Android profile's HOME label makes a place; bob sees none of alice's.
	run(androidExample)
	ps, _ = d.Loc.Places("alice")
	if len(ps) != 2 {
		t.Errorf("places after android %+v", ps)
	}
	if ps, _ := d.Loc.Places("bob"); len(ps) != 0 {
		t.Error("bob sees alice's places")
	}
}

func TestRelabelOnPlaceChange(t *testing.T) {
	d := newDeriver(t)
	d.Loc.InsertPoints("alice", "d", "d", dayTrack(), thin)
	d.Rebuild("alice", "UTC", day0.UnixMilli(), day0.Add(24*time.Hour).UnixMilli())
	p := Place{Name: "Gym", Lat: gym[0], Lon: gym[1]}
	if err := d.Loc.SavePlace("alice", &p); err != nil {
		t.Fatal(err)
	}
	n, err := d.Relabel("alice", p.Lat, p.Lon, p.RadiusM, p.ID)
	if err != nil || n != 5 { // the stay, the walk there, the train from there, the legs back via the gym
		t.Errorf("relabelled %d %v: %v", n, err, refs(t, d, "alice"))
	}
	if !strings.Contains(strings.Join(refs(t, d, "alice"), "\n"), "stay 09:13-10:15 Gym") {
		t.Errorf("not relabelled: %v", refs(t, d, "alice"))
	}
	if st, _ := d.Rebuild("alice", "UTC", day0.UnixMilli(), day0.Add(24*time.Hour).UnixMilli()); st.Unchanged != 9 {
		t.Errorf("rebuild after relabel %+v", st)
	}
	d.Loc.DeletePlace("alice", p.ID)
	if n, _ := d.Relabel("alice", p.Lat, p.Lon, p.RadiusM, p.ID); n != 5 {
		t.Errorf("after delete %d", n)
	}
	if strings.Contains(strings.Join(refs(t, d, "alice"), "\n"), "Gym") {
		t.Errorf("still named: %v", refs(t, d, "alice"))
	}
}
