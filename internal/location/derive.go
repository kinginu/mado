package location

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/records"
)

// Stays and trips as records (DESIGN §30.5). Detection writes records of source_kind
// job keyed by source_ref "det:stay:<ms>" / "det:trip:<ms>" (the start); imports write
// source_kind import keyed by "gtl:stay:<s>" / "gtl:trip:<s>". A record whose latest
// revision is a person's is never changed, removed or restored, and it, like every
// imported or hand-written stay or trip, covers its span: detection leaves it alone.

// Record types of the location history.
const (
	TypeStay = "stay"
	TypeTrip = "trip"
)

const (
	refDetStay = "det:stay:"
	refDetTrip = "det:trip:"
	refGStay   = "gtl:stay:"
	refGTrip   = "gtl:trip:"
)

var (
	jobEditor    = records.Editor{Kind: records.EditorJob}
	importEditor = records.Editor{Kind: records.EditorImport}
)

// Deriver turns points into stay and trip records.
type Deriver struct {
	Loc    *Store
	Rec    *records.Store
	Params Params
	// Chunk is the span detection handles at once (default 3 days); Lookback how far
	// before a window it looks for the stay to restart from (default 3 days).
	Chunk, Lookback time.Duration
}

// Stats count what a derivation did.
type Stats struct {
	Created   int `json:"created"`
	Updated   int `json:"updated"`
	Unchanged int `json:"unchanged"`
	Protected int `json:"protected"`
	Deleted   int `json:"deleted"`
}

func (s *Stats) add(r records.DeriveResult) {
	switch r {
	case records.DeriveCreated, records.DeriveRestored:
		s.Created++
	case records.DeriveUpdated:
		s.Updated++
	case records.DeriveUnchanged:
		s.Unchanged++
	case records.DeriveProtected:
		s.Protected++
	}
}

func (s *Stats) plus(o Stats) {
	s.Created += o.Created
	s.Updated += o.Updated
	s.Unchanged += o.Unchanged
	s.Protected += o.Protected
	s.Deleted += o.Deleted
}

// Span is a record's [Start, End] in Unix ms: the record time and data.end (else the
// record time plus data.duration).
func Span(r *records.Record) (int64, int64) {
	var d struct {
		End      string   `json:"end"`
		Duration *float64 `json:"duration"`
	}
	_ = json.Unmarshal(r.Data, &d)
	if t, err := time.Parse(time.RFC3339, d.End); err == nil && t.UnixMilli() >= r.TS {
		return r.TS, t.UnixMilli()
	}
	if d.Duration != nil && *d.Duration >= 0 {
		return r.TS, r.TS + int64(*d.Duration*1000)
	}
	return r.TS, r.TS
}

// isDerived: a detection record no person has touched, which recomputation owns.
func isDerived(r *records.Record) bool {
	return r.SourceKind == records.SourceJob && !r.Protected()
}

// covers: a record detection must not overlap.
func covers(r *records.Record) bool {
	if r.Protected() {
		return true // live or deleted: a person decided about this span
	}
	return r.DeletedAt == 0 && r.SourceKind != records.SourceJob
}

func (d *Deriver) chunk() int64 {
	if d.Chunk > 0 {
		return d.Chunk.Milliseconds()
	}
	return (72 * time.Hour).Milliseconds()
}

func (d *Deriver) lookback() int64 {
	if d.Lookback > 0 {
		return d.Lookback.Milliseconds()
	}
	return (72 * time.Hour).Milliseconds()
}

func (d *Deriver) find(user string, from, to int64, deleted bool) ([]*records.Record, error) {
	var out []*records.Record
	for off := 0; ; off += 5000 {
		rs, more, err := d.Rec.Find(user, records.Query{Types: []string{TypeStay, TypeTrip}, FromTS: from, ToTS: to, Asc: true,
			Deleted: deleted, Limit: 5000, Offset: off})
		if err != nil {
			return nil, err
		}
		out = append(out, rs...)
		if !more {
			return out, nil
		}
	}
}

// Rebuild re-derives the stays and trips of the user's points with from <= ts <= to.
func (d *Deriver) Rebuild(user, tz string, from, to int64) (Stats, error) {
	var st Stats
	for cs := from; cs <= to; {
		// Skip spans without points or derived records: years of imports are sparse.
		n, err := d.nextWork(user, cs)
		if err != nil {
			return st, err
		}
		if n == 0 || n > to {
			break
		}
		cs = max(cs, n)
		ce := min(cs+d.chunk()-1, to)
		s, err := d.window(user, tz, cs, ce)
		if err != nil {
			return st, err
		}
		st.plus(s)
		cs = ce + 1
	}
	return st, nil
}

// nextWork is the earliest time at or after t of a point or a derived record; 0 = none.
func (d *Deriver) nextWork(user string, t int64) (int64, error) {
	var p, r sql.NullInt64
	if err := d.Loc.DB.QueryRow(`SELECT MIN(ts) FROM loc_points WHERE user_id=? AND ts>=?`, user, t).Scan(&p); err != nil {
		return 0, err
	}
	if err := d.Rec.DB.QueryRow(`SELECT MIN(ts) FROM records WHERE user_id=? AND type IN (?,?) AND source_kind=? AND deleted_at=0 AND ts>=?`,
		user, TypeStay, TypeTrip, records.SourceJob, t).Scan(&r); err != nil {
		return 0, err
	}
	switch {
	case !p.Valid:
		return r.Int64, nil
	case !r.Valid:
		return p.Int64, nil
	}
	return min(p.Int64, r.Int64), nil
}

type span struct{ a, b int64 }

func (d *Deriver) window(user, tz string, a, b int64) (Stats, error) {
	var st Stats
	// Restart from the latest derived stay before the window (else the latest journey), so
	// a stay or trip in progress keeps its start and with it its source_ref.
	ws, we := a, b
	before, err := d.find(user, a-d.lookback(), a, false)
	if err != nil {
		return st, err
	}
	var lastStay, lastAny *records.Record
	for _, r := range before {
		if !isDerived(r) {
			continue
		}
		lastAny = r
		if r.Type == TypeStay {
			lastStay = r
		}
	}
	if lastStay != nil {
		ws = lastStay.TS
	} else if lastAny != nil {
		// Back to the first leg of the journey, so its legs are segmented as a whole.
		ws = lastAny.TS
		for i := len(before) - 1; i >= 0; i-- {
			if r := before[i]; isDerived(r) && r.Type == TypeTrip && r.TS < ws {
				if _, e := Span(r); e == ws {
					ws = r.TS
				}
			}
		}
	}
	// Extend the end over derived records that run past it, and the stay after a trip.
	for range 2 {
		in, err := d.find(user, ws, we+1, false)
		if err != nil {
			return st, err
		}
		grown := false
		for _, r := range in {
			if !isDerived(r) {
				continue
			}
			if _, e := Span(r); e > we {
				we, grown = e, true
			}
		}
		if !grown {
			break
		}
	}
	recs, err := d.find(user, ws-7*24*3600*1000, we+1, true)
	if err != nil {
		return st, err
	}
	var covered []span
	old := map[string]*records.Record{}
	for _, r := range recs {
		s, e := Span(r)
		if covers(r) && e >= ws && s <= we {
			covered = append(covered, span{s, e})
		}
		if isDerived(r) && r.DeletedAt == 0 && r.TS >= ws && r.TS <= we {
			old[r.Type+"\x00"+r.SourceRef] = r
		}
	}
	pts, err := d.Loc.Points(user, ws, we+1)
	if err != nil {
		return st, err
	}
	places, err := d.Loc.Places(user)
	if err != nil {
		return st, err
	}
	names := map[int64]string{}
	for _, p := range places {
		names[p.ID] = p.Name
	}
	want := map[string]bool{}
	for _, run := range splitCovered(pts, covered) {
		res := Detect(run, places, d.Params)
		for _, s := range res.Stays {
			ref := refDetStay + strconv.FormatInt(s.Start, 10)
			want[TypeStay+"\x00"+ref] = true
			r, err := d.derive(user, tz, TypeStay, ref, s.Start, stayData(s, names, tz, "detected"), jobEditor)
			if err != nil {
				return st, err
			}
			st.add(r)
		}
		for _, t := range res.Trips {
			ref := refDetTrip + strconv.FormatInt(t.Start, 10)
			want[TypeTrip+"\x00"+ref] = true
			r, err := d.derive(user, tz, TypeTrip, ref, t.Start, tripData(t, names, tz, "detected"), jobEditor)
			if err != nil {
				return st, err
			}
			st.add(r)
		}
	}
	var gone []int64
	for k, r := range old {
		if !want[k] {
			gone = append(gone, r.ID)
		}
	}
	if len(gone) > 0 {
		// Only job revisions exist on these records, so nothing a person wrote is lost.
		n, err := d.Rec.Purge(user, gone)
		if err != nil {
			return st, err
		}
		st.Deleted += n
	}
	return st, nil
}

// splitCovered drops the points inside covered spans and cuts the track where a
// covered span lies between two points.
func splitCovered(pts []Point, cov []span) [][]Point {
	inside := func(t int64) bool {
		for _, c := range cov {
			if t > c.a && t < c.b {
				return true
			}
		}
		return false
	}
	between := func(a, b int64) bool {
		for _, c := range cov {
			if c.a >= a && c.b <= b {
				return true
			}
		}
		return false
	}
	var runs [][]Point
	var cur []Point
	for _, p := range pts {
		if inside(p.TS) {
			if len(cur) > 0 {
				runs = append(runs, cur)
				cur = nil
			}
			continue
		}
		if len(cur) > 0 && between(cur[len(cur)-1].TS, p.TS) {
			runs = append(runs, cur)
			cur = nil
		}
		cur = append(cur, p)
	}
	if len(cur) > 0 {
		runs = append(runs, cur)
	}
	return runs
}

func (d *Deriver) derive(user, tz, typ, ref string, start int64, data map[string]any, ed records.Editor) (records.DeriveResult, error) {
	b, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	kind := records.SourceJob
	if ed.Kind == records.EditorImport {
		kind = records.SourceImport
	}
	_, res, err := d.Rec.Derive(user, tz, records.NewRecord{Type: typ, Data: b, When: records.MillisTS(time.UnixMilli(start), tz),
		SourceKind: kind, SourceRef: ref}, ed)
	return res, err
}

func round6(x float64) float64 { return math.Round(x*1e6) / 1e6 }

func rfc(ms int64, tz string) string {
	t := time.UnixMilli(ms).UTC()
	if loc, err := records.LoadZone(tz); err == nil {
		t = t.In(loc)
	}
	return t.Format(time.RFC3339)
}

func stayData(s Stay, names map[int64]string, tz, source string) map[string]any {
	m := map[string]any{"lat": round6(s.Lat), "lon": round6(s.Lon), "end": rfc(s.End, tz),
		"duration": (s.End - s.Start) / 1000, "source": source}
	if s.PlaceID != 0 {
		m["place_id"], m["place"] = s.PlaceID, names[s.PlaceID]
	}
	return m
}

func tripData(t Trip, names map[int64]string, tz, source string) map[string]any {
	m := map[string]any{"mode": t.Mode, "end": rfc(t.End, tz), "duration": (t.End - t.Start) / 1000, "source": source}
	if known(t.DistanceM) {
		m["distance_m"] = math.Round(t.DistanceM)
	}
	if ValidLatLon(t.StartLat, t.StartLon) {
		m["start_lat"], m["start_lon"] = round6(t.StartLat), round6(t.StartLon)
	}
	if ValidLatLon(t.EndLat, t.EndLon) {
		m["end_lat"], m["end_lon"] = round6(t.EndLat), round6(t.EndLon)
	}
	if t.FromPlaceID != 0 {
		m["from_place_id"], m["from_place"] = t.FromPlaceID, names[t.FromPlaceID]
	}
	if t.ToPlaceID != 0 {
		m["to_place_id"], m["to_place"] = t.ToPlaceID, names[t.ToPlaceID]
	}
	return m
}

// --- relabelling

// Relabel re-snaps the user's unprotected stays near (lat, lon) within radius metres or
// naming the place id, then the trips next to them (and those naming the place id).
// A trip takes its ends from the stays it joins, else from its coordinates.
func (d *Deriver) Relabel(user string, lat, lon, radius float64, placeID int64) (int, error) {
	dLat := radius / 111000 * 1.2
	dLon := dLat / math.Max(0.01, math.Cos(lat*math.Pi/180))
	stayIDs, err := d.ids(`SELECT id FROM records WHERE user_id=? AND type=? AND deleted_at=0 AND (json_extract(data,'$.place_id')=?
	  OR (json_extract(data,'$.lat') BETWEEN ? AND ? AND json_extract(data,'$.lon') BETWEEN ? AND ?))`,
		user, TypeStay, placeID, lat-dLat, lat+dLat, lon-dLon, lon+dLon)
	if err != nil {
		return 0, err
	}
	tripIDs, err := d.ids(`SELECT id FROM records WHERE user_id=? AND type=? AND deleted_at=0 AND (json_extract(data,'$.from_place_id')=?
	  OR json_extract(data,'$.to_place_id')=?
	  OR (json_extract(data,'$.start_lat') BETWEEN ? AND ? AND json_extract(data,'$.start_lon') BETWEEN ? AND ?)
	  OR (json_extract(data,'$.end_lat') BETWEEN ? AND ? AND json_extract(data,'$.end_lon') BETWEEN ? AND ?))`,
		user, TypeTrip, placeID, placeID, lat-dLat, lat+dLat, lon-dLon, lon+dLon, lat-dLat, lat+dLat, lon-dLon, lon+dLon)
	if err != nil {
		return 0, err
	}
	places, err := d.Loc.Places(user)
	if err != nil {
		return 0, err
	}
	n := 0
	trips := map[int64]bool{}
	for _, id := range tripIDs {
		trips[id] = true
	}
	for _, id := range stayIDs {
		r, err := d.Rec.Get(user, id)
		if err != nil || r.DeletedAt != 0 {
			continue
		}
		if !r.Protected() {
			ok, err := d.patch(user, r, stayPatch(r, places))
			if err != nil {
				return n, err
			}
			if ok {
				n++
			}
		}
		s, e := Span(r)
		adj, _, err := d.Rec.Find(user, records.Query{Types: []string{TypeTrip}, FromTS: s - 14*24*3600*1000, ToTS: e + 1, Limit: 5000})
		if err != nil {
			return n, err
		}
		for _, t := range adj {
			if ts, te := Span(t); ts == e || te == s {
				trips[t.ID] = true
			}
		}
	}
	for id := range trips {
		r, err := d.Rec.Get(user, id)
		if err != nil || r.Protected() || r.DeletedAt != 0 {
			continue
		}
		from, to, err := d.tripEnds(user, r, places)
		if err != nil {
			return n, err
		}
		patch := map[string]any{}
		var m map[string]any
		_ = json.Unmarshal(r.Data, &m)
		placeFields(m, patch, "from_place_id", "from_place", from)
		placeFields(m, patch, "to_place_id", "to_place", to)
		ok, err := d.patch(user, r, patch)
		if err != nil {
			return n, err
		}
		if ok {
			n++
		}
	}
	return n, nil
}

func (d *Deriver) ids(q string, args ...any) ([]int64, error) {
	rows, err := d.Rec.DB.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (d *Deriver) patch(user string, r *records.Record, patch map[string]any) (bool, error) {
	if len(patch) == 0 {
		return false, nil
	}
	b, _ := json.Marshal(patch)
	_, err := d.Rec.Update(user, r.ID, records.Patch{Data: b}, jobEditor)
	return err == nil, err
}

// tripEnds are the places of the stays a trip joins, else of its end coordinates.
func (d *Deriver) tripEnds(user string, r *records.Record, places []Place) (from, to *Place, err error) {
	s, e := Span(r)
	stays, _, err := d.Rec.Find(user, records.Query{Types: []string{TypeStay}, FromTS: s - 14*24*3600*1000, ToTS: e + 1, Limit: 5000})
	if err != nil {
		return nil, nil, err
	}
	byID := func(m map[string]any) *Place {
		id, _ := m["place_id"].(float64)
		for i := range places {
			if places[i].ID == int64(id) {
				return &places[i]
			}
		}
		return nil
	}
	var foundFrom, foundTo bool
	for _, st := range stays {
		ss, se := Span(st)
		var m map[string]any
		_ = json.Unmarshal(st.Data, &m)
		if se == s {
			from, foundFrom = byID(m), true
		}
		if ss == e {
			to, foundTo = byID(m), true
		}
	}
	var m map[string]any
	_ = json.Unmarshal(r.Data, &m)
	coord := func(a, b string) *Place {
		lat, ok1 := m[a].(float64)
		lon, ok2 := m[b].(float64)
		if !ok1 || !ok2 {
			return nil
		}
		return Snap(lat, lon, places)
	}
	if !foundFrom {
		from = coord("start_lat", "start_lon")
	}
	if !foundTo {
		to = coord("end_lat", "end_lon")
	}
	return from, to, nil
}

// snapStay is a stay's place: the one with its Google place id, else the nearest.
func snapStay(lat, lon float64, gid string, places []Place) *Place {
	if gid != "" {
		for i := range places {
			if places[i].GooglePlaceID == gid {
				return &places[i]
			}
		}
	}
	return Snap(lat, lon, places)
}

// placeFields adds to patch what brings the id and name keys of m in line with p.
func placeFields(m, patch map[string]any, idKey, nameKey string, p *Place) {
	curID, _ := m[idKey].(float64)
	curName, _ := m[nameKey].(string)
	if p == nil {
		if _, has := m[idKey]; has {
			patch[idKey], patch[nameKey] = nil, nil
		}
		return
	}
	if int64(curID) != p.ID || curName != p.Name {
		patch[idKey], patch[nameKey] = p.ID, p.Name
	}
}

// stayPatch is the data patch that brings a stay's place in line with the places.
func stayPatch(r *records.Record, places []Place) map[string]any {
	var m map[string]any
	if json.Unmarshal(r.Data, &m) != nil {
		return nil
	}
	lat, ok1 := m["lat"].(float64)
	lon, ok2 := m["lon"].(float64)
	if !ok1 || !ok2 {
		return nil
	}
	gid, _ := m["google_place_id"].(string)
	patch := map[string]any{}
	placeFields(m, patch, "place_id", "place", snapStay(lat, lon, gid, places))
	return patch
}

// --- deletion

// DeleteRange removes the user's points and stay and trip records with from <= ts < to
// (0 = open) for good, revisions included.
func (d *Deriver) DeleteRange(user string, from, to int64) (points, recs int, err error) {
	if points, err = d.Loc.DeletePoints(user, from, to); err != nil {
		return 0, 0, err
	}
	end := to
	if end == 0 {
		end = math.MaxInt64
	}
	rs, err := d.find(user, from, end, true)
	if err != nil {
		return points, 0, err
	}
	ids := make([]int64, 0, len(rs))
	for _, r := range rs {
		ids = append(ids, r.ID)
	}
	recs, err = d.Rec.Purge(user, ids)
	return points, recs, err
}

// errStop ends a parse early.
var errStop = errors.New("stopped")

func trimName(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 100 {
		s = string(r[:100])
	}
	return s
}
