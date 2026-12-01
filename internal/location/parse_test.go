package location

import (
	"encoding/base64"
	"math"
	"net/url"
	"strings"
	"testing"
	"time"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestParseOwnTracks(t *testing.T) {
	ot := ParseOwnTracks([]byte(`{"_type":"location","acc":5,"alt":41,"batt":78,"bs":1,"cog":270,"conn":"m","created_at":1763790012,"lat":35.681236,"lon":139.767125,"m":1,"tid":"AL","tst":1763790010,"vac":3,"vel":32,"topic":"owntracks/alice/iphone","motionactivities":["automotive"],"inregions":[],"inrids":[]}`))
	if len(ot.Points) != 1 || ot.Malformed != "" {
		t.Fatalf("%+v", ot)
	}
	p := ot.Points[0]
	if p.TS != 1763790010000 || !near(p.Lat, 35.681236) || !near(p.Lon, 139.767125) || p.Acc != 5 || p.Alt != 41 || p.Course != 270 ||
		!near(p.Speed, 32/3.6) || !near(p.Battery, 0.78) || p.Motion != ModeDriving || p.Source != SourceOwnTracks {
		t.Errorf("point %+v", p)
	}
	ot = ParseOwnTracks([]byte(`{"_type":"location","lat":35.6586,"lon":139.7454,"tst":1763793600,"t":"p","acc":65,"batt":77,"bs":1,"m":1,"tid":"AL","topic":"owntracks/alice/iphone"}`))
	if len(ot.Points) != 1 || !math.IsNaN(ot.Points[0].Speed) || !math.IsNaN(ot.Points[0].Alt) || ot.Points[0].Motion != "" {
		t.Errorf("minimal %+v", ot.Points)
	}
	ot = ParseOwnTracks([]byte(`{"_type":"transition","wtst":1700000000,"lat":35.6895,"lon":139.6917,"tst":1763794000,"acc":20,"tid":"AL","event":"enter","desc":"Home","t":"c","rid":"a1b2c3","topic":"owntracks/alice/iphone/event"}`))
	if len(ot.Points) != 0 || ot.Ignored != 1 || ot.Malformed != "" {
		t.Errorf("transition %+v", ot)
	}
	ot = ParseOwnTracks([]byte(`{"_type":"waypoints","waypoints":[{"_type":"waypoint","desc":"Gym","lat":35.7,"lon":139.7,"rad":80,"tst":1,"rid":"x"},{"_type":"waypoint","lat":1}]}`))
	if len(ot.Waypoints) != 1 || ot.Waypoints[0].Name != "Gym" || ot.Waypoints[0].RadiusM != 80 {
		t.Errorf("waypoints %+v", ot)
	}
	if ot := ParseOwnTracks([]byte(`{"_type":"encrypted","data":"AAAA"}`)); !ot.Encrypted {
		t.Error("encrypted not seen")
	}
	if ot := ParseOwnTracks([]byte(`{"_type":"location","lat":95,"lon":1,"tst":5}`)); len(ot.Points) != 0 || ot.Malformed == "" {
		t.Errorf("out of range %+v", ot)
	}
	if ot := ParseOwnTracks([]byte(`{not json`)); ot.Malformed == "" {
		t.Error("bad JSON not reported")
	}
	if ot := ParseOwnTracks(nil); ot.Malformed != "" || len(ot.Points) != 0 {
		t.Error("empty body")
	}
}

func TestParseOverland(t *testing.T) {
	ol, err := ParseOverland([]byte(`{"locations":[{"type":"Feature","geometry":{"type":"Point","coordinates":[139.7671248,35.6812362]},"properties":{"timestamp":"2026-11-22T00:13:30Z","altitude":40,"speed":11.2,"course":181,"horizontal_accuracy":5,"vertical_accuracy":3,"speed_accuracy":0.5,"course_accuracy":10,"motion":["driving"],"battery_state":"unplugged","battery_level":0.78,"wifi":"","wifi_bssid":"","device_id":"iphone"}}],"trip":{"distance":5210,"mode":"train","start":"2026-11-22T00:01:02Z","start_location":{},"current_location":{}}}`))
	if err != nil || len(ol.Points) != 1 {
		t.Fatalf("%v %+v", err, ol)
	}
	p := ol.Points[0]
	if p.TS != time.Date(2026, 11, 22, 0, 13, 30, 0, time.UTC).UnixMilli() || !near(p.Lat, 35.6812362) || !near(p.Lon, 139.7671248) ||
		p.Speed != 11.2 || p.Course != 181 || p.Acc != 5 || p.Battery != 0.78 || p.Motion != ModeDriving {
		t.Errorf("point %+v", p)
	}
	ol, err = ParseOverland([]byte(`{"locations":[{"type":"Feature","geometry":{"type":"Point","coordinates":[1,2]},"properties":{"timestamp":"2026-11-22T00:13:31Z","speed":-1,"course":-1,"battery_level":-1,"x":1}},
		{"type":"Feature","properties":{"type":"trip","mode":"bicycle","distance":100}},
		{"type":"Feature","geometry":{"coordinates":[1]},"properties":{}}]}`))
	if err != nil || len(ol.Points) != 1 || ol.Skipped != 2 || ol.Malformed == "" || !math.IsNaN(ol.Points[0].Speed) {
		t.Errorf("tolerance %v %+v", err, ol)
	}
	if _, err := ParseOverland([]byte(`[1,2]`)); err == nil {
		t.Error("not a batch")
	}
}

func TestOnboardingLinks(t *testing.T) {
	u := OwnTracksConfigURL("https://mado.example/api/loc/owntracks", "alice", "tok", "iphone")
	inline, ok := strings.CutPrefix(u, "owntracks:///config?inline=")
	if !ok {
		t.Fatal(u)
	}
	inline, _ = url.QueryUnescape(inline)
	b, err := base64.StdEncoding.DecodeString(inline)
	if err != nil || !strings.Contains(string(b), `"mode":3`) || !strings.Contains(string(b), `"password":"tok"`) ||
		!strings.Contains(string(b), `"tid":"IP"`) || !strings.Contains(string(b), `"url":"https://mado.example/api/loc/owntracks"`) {
		t.Errorf("config %s %v", b, err)
	}
	if s := OverlandSetupURL("https://mado.example/api/loc/overland", "t k", "iphone"); s != "overland://setup?device_id=iphone&token=t+k&url=https%3A%2F%2Fmado.example%2Fapi%2Floc%2Foverland" {
		t.Errorf("overland %s", s)
	}
}

type sinkLog struct {
	format  string
	points  []Point
	visits  []Visit
	acts    []Activity
	places  []FrequentPlace
	skipped int
}

func (s *sinkLog) Format(f string)                     { s.format = f }
func (s *sinkLog) Point(p Point) error                 { s.points = append(s.points, p); return nil }
func (s *sinkLog) Visit(v Visit) error                 { s.visits = append(s.visits, v); return nil }
func (s *sinkLog) Activity(a Activity) error           { s.acts = append(s.acts, a); return nil }
func (s *sinkLog) FrequentPlace(f FrequentPlace) error { s.places = append(s.places, f); return nil }
func (s *sinkLog) Skip()                               { s.skipped++ }

func parse(t *testing.T, doc string) *sinkLog {
	t.Helper()
	s := &sinkLog{}
	if err := ParseGoogle(strings.NewReader(doc), s); err != nil {
		t.Fatalf("parse: %v", err)
	}
	return s
}

const iosExample = `[{"endTime":"2023-12-27T13:39:37+01:00","startTime":"2023-12-27T13:32:18+01:00","activity":{"end":"geo:55.6054870,24.7648727","topCandidate":{"type":"in passenger vehicle","probability":"0.000000"},"distanceMeters":"1881.000000","start":"geo:55.5963490,24.7405147"}},
 {"endTime":"2023-12-28T05:43:23+01:00","startTime":"2023-12-27T13:39:37+01:00","visit":{"hierarchyLevel":"0","topCandidate":{"probability":"0.950077","semanticType":"Home","placeID":"ChIJ46eCM-OjU0YRApSt64ssrck","placeLocation":"geo:55.6058430,24.7647107"},"probability":"0.950000"}},
 {"endTime":"2025-07-29T15:00:00.000Z","startTime":"2025-07-29T13:00:00.000Z","timelinePath":[{"point":"geo:29.725358,-95.482259","durationMinutesOffsetFromStartTime":"1"}]}]`

const androidExample = `{"semanticSegments":[{"startTime":"2017-05-02T12:12:04+10:00","endTime":"2017-05-02T18:52:12+10:00","startTimeTimezoneUtcOffsetMinutes":600,"endTimeTimezoneUtcOffsetMinutes":600,"visit":{"hierarchyLevel":0,"probability":0.94,"topCandidate":{"placeId":"ChIJ7czCIfZYkWsRpWBJ8NUZOIs","semanticType":"UNKNOWN","probability":0.299,"placeLocation":{"latLng":"-27.4130260°, 163.5643862°"}}}},
 {"startTime":"2017-05-02T18:52:12+10:00","endTime":"2017-05-02T19:16:01+10:00","activity":{"start":{"latLng":"-27.4131130°, 163.5643022°"},"end":{"latLng":"-27.3454282°, 163.6034986°"},"distanceMeters":8856.0,"topCandidate":{"type":"CYCLING","probability":0.0}}},
 {"startTime":"2017-05-02T17:40:00+10:00","endTime":"2017-05-02T19:40:00+10:00","timelinePath":[{"point":"-27.4128830°, 163.5642178°","time":"2017-05-02T18:52:00+10:00"}]}],
 "rawSignals":[{"position":{"LatLng":"48.8566°, 2.3522°","accuracyMeters":15,"altitudeMeters":35.0,"speedMetersPerSecond":0.0,"source":"WIFI","timestamp":"2024-06-15T09:05:00.000Z"}},{"activityRecord":{"probableActivities":[{"type":"STILL","confidence":0.95}],"timestamp":"2024-06-15T09:05:05.000Z"}}],
 "userLocationProfile":{"frequentPlaces":[{"placeId":"ChIJtest123","placeLocation":"48.8566°, 2.3522°","label":"HOME"}]}}`

func TestParseGoogleIOS(t *testing.T) {
	s := parse(t, "\xef\xbb\xbf"+iosExample)
	if s.format != FormatIOS || len(s.acts) != 1 || len(s.visits) != 1 || len(s.points) != 1 || s.skipped != 0 {
		t.Fatalf("%+v", s)
	}
	a := s.acts[0]
	if a.Mode != ModeDriving || a.DistanceM != 1881 || !near(a.StartLat, 55.596349) || !near(a.EndLon, 24.7648727) ||
		!a.Start.Equal(time.Date(2023, 12, 27, 12, 32, 18, 0, time.UTC)) {
		t.Errorf("activity %+v", a)
	}
	v := s.visits[0]
	if v.GooglePlaceID != "ChIJ46eCM-OjU0YRApSt64ssrck" || v.SemanticType != "Home" || !near(v.Lat, 55.605843) || PlaceKindOf(v.SemanticType) != "home" {
		t.Errorf("visit %+v", v)
	}
	if p := s.points[0]; p.TS != time.Date(2025, 7, 29, 13, 1, 0, 0, time.UTC).UnixMilli() || !near(p.Lon, -95.482259) || p.Source != FormatIOS {
		t.Errorf("path point %+v", p)
	}
}

func TestParseGoogleAndroid(t *testing.T) {
	s := parse(t, androidExample)
	if s.format != FormatAndroid || len(s.visits) != 1 || len(s.acts) != 1 || len(s.points) != 2 || len(s.places) != 1 {
		t.Fatalf("%+v", s)
	}
	if v := s.visits[0]; v.GooglePlaceID != "ChIJ7czCIfZYkWsRpWBJ8NUZOIs" || !near(v.Lat, -27.413026) || !near(v.Lon, 163.5643862) {
		t.Errorf("visit %+v", v)
	}
	if a := s.acts[0]; a.Mode != ModeCycling || a.DistanceM != 8856 || !near(a.EndLat, -27.3454282) {
		t.Errorf("activity %+v", a)
	}
	if p := s.points[0]; p.TS != time.Date(2017, 5, 2, 8, 52, 0, 0, time.UTC).UnixMilli() {
		t.Errorf("path point %+v", p)
	}
	if p := s.points[1]; p.Acc != 15 || p.Alt != 35 || p.Speed != 0 || !near(p.Lat, 48.8566) {
		t.Errorf("raw signal %+v", p)
	}
	if f := s.places[0]; f.GooglePlaceID != "ChIJtest123" || f.Label != "HOME" || !near(f.Lon, 2.3522) {
		t.Errorf("frequent place %+v", f)
	}
	// A nested visit and an unknown segment kind are skipped.
	s = parse(t, `{"semanticSegments":[{"startTime":"2017-05-02T12:12:04+10:00","endTime":"2017-05-02T13:00:00+10:00","visit":{"hierarchyLevel":1,"topCandidate":{"placeLocation":{"latLng":"1°, 1°"}}}},
		{"startTime":"2017-05-02T12:12:04+10:00","endTime":"2017-05-02T13:00:00+10:00","timelineMemory":{}}],"extra":{"a":[1,2]}}`)
	if s.skipped != 2 || len(s.visits) != 0 {
		t.Errorf("skips %+v", s)
	}
}

func TestParseGoogleRecords(t *testing.T) {
	s := parse(t, `{"locations":[
	  {"latitudeE7":356812362,"longitudeE7":1397671248,"accuracy":12,"altitude":40,"verticalAccuracy":3,"velocity":2,"heading":90,"source":"WIFI","deviceTag":1,"platformType":"ANDROID","timestamp":"2014-08-01T10:00:00.123Z","activity":[{"timestamp":"2014-08-01T10:00:01Z","activity":[{"type":"ON_FOOT","confidence":80}]}]},
	  {"latitudeE7":356812362,"longitudeE7":1397671248,"timestampMs":"1406887260000"},
	  {"latitudeE7":4294000000,"longitudeE7":1397671248,"timestampMs":"1406887320000"},
	  {"latitudeE7":2000000000,"longitudeE7":1397671248,"timestampMs":"1406887380000"},
	  {"latitudeE7":356812362,"longitudeE7":1397671248}
	]}`)
	if s.format != FormatRecords || len(s.points) != 3 || s.skipped != 2 {
		t.Fatalf("%+v", s)
	}
	p := s.points[0]
	if p.TS != time.Date(2014, 8, 1, 10, 0, 0, 123e6, time.UTC).UnixMilli() || !near(p.Lat, 35.6812362) || p.Acc != 12 || p.Speed != 2 ||
		p.Course != 90 || p.Motion != ModeWalking {
		t.Errorf("point %+v", p)
	}
	if s.points[1].TS != 1406887260000 || !math.IsNaN(s.points[1].Acc) {
		t.Errorf("timestampMs %+v", s.points[1])
	}
	if !near(s.points[2].Lat, (4294000000.0-4294967296.0)/1e7) {
		t.Errorf("E7 overflow %+v", s.points[2])
	}
}

func TestParseGoogleSemantic(t *testing.T) {
	s := parse(t, `{"timelineObjects":[
	  {"activitySegment":{"startLocation":{"latitudeE7":356812362,"longitudeE7":1397671248},"endLocation":{"latitudeE7":356586000,"longitudeE7":1397454000},
	    "duration":{"startTimestamp":"2022-03-01T08:00:00Z","endTimestamp":"2022-03-01T08:30:00.500Z"},"distance":3200,"activityType":"IN_SUBWAY",
	    "waypointPath":{"waypoints":[{"latE7":356812362,"lngE7":1397671248}]},
	    "simplifiedRawPath":{"points":[{"latE7":356700000,"lngE7":1397600000,"accuracyMeters":10,"timestamp":"2022-03-01T08:10:00Z"}]}}},
	  {"placeVisit":{"location":{"latitudeE7":356586000,"longitudeE7":1397454000,"placeId":"ChIJtower","address":"4 Chome-2-8 Shibakoen","name":"Tokyo Tower","semanticType":"TYPE_UNKNOWN"},
	    "duration":{"startTimestampMs":"1646123400500","endTimestampMs":"1646130600000"},"centerLatE7":356586100,"centerLngE7":1397454100}},
	  {"somethingElse":{}}
	]}`)
	if s.format != FormatSemantic || len(s.acts) != 1 || len(s.visits) != 1 || len(s.points) != 1 || s.skipped != 1 {
		t.Fatalf("%+v", s)
	}
	if a := s.acts[0]; a.Mode != ModeTransit || a.DistanceM != 3200 || !near(a.EndLat, 35.6586) {
		t.Errorf("activity %+v", a)
	}
	if v := s.visits[0]; v.Name != "Tokyo Tower" || v.GooglePlaceID != "ChIJtower" || v.Start.UnixMilli() != 1646123400500 {
		t.Errorf("visit %+v", v)
	}
	if p := s.points[0]; p.Acc != 10 || p.Source != FormatSemantic {
		t.Errorf("raw path %+v", p)
	}
}

func TestParseGoogleRejects(t *testing.T) {
	for _, doc := range []string{"", "   ", `{"foo":1}`, `"x"`, `[{"startTime":`} {
		if err := ParseGoogle(strings.NewReader(doc), &sinkLog{}); err == nil {
			t.Errorf("%q accepted", doc)
		}
	}
}

func TestParseLatLngAndModes(t *testing.T) {
	for _, c := range []struct {
		in       string
		lat, lon float64
		ok       bool
	}{{"geo:55.6,24.7", 55.6, 24.7, true}, {"-27.4130260°, 163.5643862°", -27.413026, 163.5643862, true},
		{"1.5,2.5", 1.5, 2.5, true}, {"91,0", 0, 0, false}, {"geo:", 0, 0, false}} {
		lat, lon, ok := ParseLatLng(c.in)
		if ok != c.ok || (ok && (!near(lat, c.lat) || !near(lon, c.lon))) {
			t.Errorf("%q: %v %v %v", c.in, lat, lon, ok)
		}
	}
	for in, want := range map[string]string{"in passenger vehicle": ModeDriving, "IN_TRAIN": ModeTransit, "walking": ModeWalking,
		"FLYING": ModeFlying, "IN_FERRY": ModeBoat, "SKIING": ModeUnknown} {
		if got := GoogleMode(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}
