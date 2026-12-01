package location

import (
	"context"
	"errors"
	"io"
	"math"
	"strconv"
	"time"

	"github.com/kinginu/mado/internal/records"
)

// Importer runs one Google Timeline import into the store.
type Importer struct {
	D       *Deriver
	User    string
	TZ      string
	Thin    Thinning
	Import  *Import
	Size    int64
	Context context.Context
	// Progress is called now and then with the import's counters filled in.
	Progress func(*Import)

	places   []Place
	buf      []Point
	minTS    int64
	maxTS    int64
	lastSave time.Time
	read     *countingReader
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// Run parses r and writes what it finds. Detection over Span should follow, so the
// detected stays and trips the import now covers are removed.
func (im *Importer) Run(r io.Reader) error {
	var err error
	if im.places, err = im.D.Loc.Places(im.User); err != nil {
		return err
	}
	im.read = &countingReader{r: r}
	if err := ParseGoogle(im.read, im); err != nil {
		return err
	}
	if err := im.flush(); err != nil {
		return err
	}
	im.Import.BytesDone = im.read.n
	im.progress(true)
	return nil
}

// Span is the time range the import wrote to, in Unix ms; 0, 0 when nothing.
func (im *Importer) Span() (int64, int64) { return im.minTS, im.maxTS }

func (im *Importer) span(a, b int64) {
	if im.minTS == 0 || a < im.minTS {
		im.minTS = a
	}
	im.maxTS = max(im.maxTS, b)
}

func (im *Importer) check() error {
	if im.Context != nil && im.Context.Err() != nil {
		return errStop
	}
	im.progress(false)
	return nil
}

func (im *Importer) progress(force bool) {
	if im.Progress == nil || (!force && time.Since(im.lastSave) < time.Second) {
		return
	}
	im.lastSave = time.Now()
	if im.read != nil {
		im.Import.BytesDone = im.read.n
	}
	im.Progress(im.Import)
}

func (im *Importer) Format(f string) { im.Import.Format = f }

func (im *Importer) Skip() { im.Import.Skipped++ }

func (im *Importer) Point(p Point) error {
	im.buf = append(im.buf, p)
	if len(im.buf) >= 2000 {
		if err := im.flush(); err != nil {
			return err
		}
	}
	return im.check()
}

func (im *Importer) flush() error {
	if len(im.buf) == 0 {
		return nil
	}
	res, err := im.D.Loc.InsertPoints(im.User, "", GoogleStream, im.buf, im.Thin)
	im.buf = im.buf[:0]
	if err != nil {
		return err
	}
	im.Import.Points += res.Added
	im.Import.PointsDropped += res.Dropped
	if res.Added > 0 {
		im.span(res.MinTS, res.MaxTS)
	}
	return nil
}

// placeFor finds or creates the place of a Google visit or frequent place: by Google
// place id, then by proximity; a new row only when there is a name or a home/work label.
func (im *Importer) placeFor(gid, name, semantic string, lat, lon float64) (*Place, error) {
	if gid != "" {
		for i := range im.places {
			if im.places[i].GooglePlaceID == gid {
				return &im.places[i], nil
			}
		}
	}
	if !ValidLatLon(lat, lon) {
		return nil, nil
	}
	if p := Snap(lat, lon, im.places); p != nil {
		return p, nil
	}
	kind := PlaceKindOf(semantic)
	name = trimName(name)
	if name == "" {
		switch kind {
		case "home":
			name = "Home"
		case "work":
			name = "Work"
		default:
			return nil, nil
		}
	}
	if kind == "" {
		kind = "other"
	}
	p := Place{Name: name, Lat: lat, Lon: lon, RadiusM: 100, Kind: kind, GooglePlaceID: gid}
	if err := im.D.Loc.SavePlace(im.User, &p); err != nil {
		if _, ok := err.(Error); ok {
			return nil, nil
		}
		return nil, err
	}
	im.places = append(im.places, p)
	return &im.places[len(im.places)-1], nil
}

func (im *Importer) FrequentPlace(f FrequentPlace) error {
	if PlaceKindOf(f.Label) == "" {
		im.Import.Skipped++
		return nil
	}
	_, err := im.placeFor(f.GooglePlaceID, "", f.Label, f.Lat, f.Lon)
	return err
}

// duplicate reports a covering record of the type that overlaps [a, b] by at least
// half of the shorter span: the same segment from another export.
func (im *Importer) duplicate(typ string, a, b int64) (bool, error) {
	rs, err := im.D.find(im.User, a-2*24*3600*1000, b+1, true)
	if err != nil {
		return false, err
	}
	for _, r := range rs {
		if r.Type != typ || !covers(r) {
			continue
		}
		s, e := Span(r)
		ov := min(e, b) - max(s, a)
		short := min(e-s, b-a)
		if ov > 0 && (short <= 0 || float64(ov) >= 0.5*float64(short)) {
			return true, nil
		}
		if short == 0 && s == a {
			return true, nil
		}
	}
	return false, nil
}

func (im *Importer) segment(typ, ref string, a, b int64, data map[string]any) (bool, error) {
	if _, err := im.D.Rec.ByRef(im.User, typ, ref); err != nil {
		if dup, err := im.duplicate(typ, a, b); err != nil || dup {
			return false, err
		}
	}
	_, err := im.D.derive(im.User, im.TZ, typ, ref, a, data, importEditor)
	if err != nil {
		if _, ok := err.(records.Error); ok {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (im *Importer) Visit(v Visit) error {
	a, b := v.Start.UnixMilli(), v.End.UnixMilli()
	if b < a {
		im.Import.Skipped++
		return im.check()
	}
	p, err := im.placeFor(v.GooglePlaceID, v.Name, v.SemanticType, v.Lat, v.Lon)
	if err != nil {
		return err
	}
	lat, lon := v.Lat, v.Lon
	if !ValidLatLon(lat, lon) {
		if p == nil {
			im.Import.Skipped++
			return im.check()
		}
		lat, lon = p.Lat, p.Lon
	}
	s := Stay{Start: a, End: b, Lat: lat, Lon: lon}
	names := map[int64]string{}
	if p != nil {
		s.PlaceID, names[p.ID] = p.ID, p.Name
	}
	data := stayData(s, names, im.TZ, "google")
	if v.GooglePlaceID != "" {
		data["google_place_id"] = v.GooglePlaceID
	}
	ok, err := im.segment(TypeStay, refGStay+strconv.FormatInt(v.Start.Unix(), 10), a, b, data)
	if err != nil {
		return err
	}
	if ok {
		im.Import.Visits++
		im.span(a, b)
	} else {
		im.Import.Skipped++
	}
	return im.check()
}

func (im *Importer) Activity(act Activity) error {
	a, b := act.Start.UnixMilli(), act.End.UnixMilli()
	if b < a {
		im.Import.Skipped++
		return im.check()
	}
	t := Trip{Start: a, End: b, StartLat: act.StartLat, StartLon: act.StartLon, EndLat: act.EndLat, EndLon: act.EndLon,
		DistanceM: act.DistanceM, Mode: act.Mode}
	if !known(t.DistanceM) && ValidLatLon(t.StartLat, t.StartLon) && ValidLatLon(t.EndLat, t.EndLon) {
		t.DistanceM = Distance(t.StartLat, t.StartLon, t.EndLat, t.EndLon)
	}
	if t.DistanceM < 0 {
		t.DistanceM = math.NaN()
	}
	names := map[int64]string{}
	if ValidLatLon(t.StartLat, t.StartLon) {
		if p := Snap(t.StartLat, t.StartLon, im.places); p != nil {
			t.FromPlaceID, names[p.ID] = p.ID, p.Name
		}
	}
	if ValidLatLon(t.EndLat, t.EndLon) {
		if p := Snap(t.EndLat, t.EndLon, im.places); p != nil {
			t.ToPlaceID, names[p.ID] = p.ID, p.Name
		}
	}
	if t.Mode == "" {
		t.Mode = ModeUnknown
	}
	ok, err := im.segment(TypeTrip, refGTrip+strconv.FormatInt(act.Start.Unix(), 10), a, b, tripData(t, names, im.TZ, "google"))
	if err != nil {
		return err
	}
	if ok {
		im.Import.Activities++
		im.span(a, b)
	} else {
		im.Import.Skipped++
	}
	return im.check()
}

// Stopped reports the error of an import that was cancelled.
func Stopped(err error) bool { return errors.Is(err, errStop) }
