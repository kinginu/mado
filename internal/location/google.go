package location

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
)

// Google Timeline exports (DESIGN §30.4), parsed as a stream: a file of hundreds of
// megabytes is decoded one element at a time.

// Formats of Google Timeline files.
const (
	FormatIOS      = "google_ios"      // location-history.json from the iPhone app
	FormatAndroid  = "google_android"  // Timeline.json from an Android phone
	FormatRecords  = "google_records"  // Takeout Records.json
	FormatSemantic = "google_semantic" // Takeout Semantic Location History, one month
)

// Visit is a Google place visit.
type Visit struct {
	Start, End    time.Time
	Lat, Lon      float64 // NaN when absent
	GooglePlaceID string
	Name, Address string
	SemanticType  string
}

// Activity is a Google activity segment.
type Activity struct {
	Start, End         time.Time
	StartLat, StartLon float64 // NaN when absent
	EndLat, EndLon     float64
	DistanceM          float64 // NaN when absent
	Mode               string
}

// FrequentPlace is a labelled place of the Android export's profile.
type FrequentPlace struct {
	GooglePlaceID string
	Lat, Lon      float64
	Label         string
}

// Sink receives what a parser finds. Returning an error stops the parse.
type Sink interface {
	Format(f string)
	Point(Point) error
	Visit(Visit) error
	Activity(Activity) error
	FrequentPlace(FrequentPlace) error
	Skip()
}

// fnum is a number that may come as a JSON number or a string ("0.95"); absent is NaN.
type fnum float64

func (f *fnum) UnmarshalJSON(b []byte) error {
	*f = fnum(math.NaN())
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return nil
		}
		b = []byte(strings.TrimSpace(s))
	}
	if x, err := strconv.ParseFloat(string(b), 64); err == nil {
		*f = fnum(x)
	}
	return nil
}

func (f *fnum) get() float64 {
	if f == nil {
		return math.NaN()
	}
	return float64(*f)
}

// latLng is "geo:lat,lng", "lat°, lng°" or an object {"latLng": ...}; ok is false when
// absent or unreadable.
type latLng struct {
	lat, lon float64
	ok       bool
}

func (l *latLng) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	var s string
	switch {
	case len(b) > 0 && b[0] == '"':
		_ = json.Unmarshal(b, &s)
	case len(b) > 0 && b[0] == '{':
		var o struct {
			LatLng string `json:"latLng"`
		}
		_ = json.Unmarshal(b, &o)
		s = o.LatLng
	}
	l.lat, l.lon, l.ok = ParseLatLng(s)
	return nil
}

func parseTime(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	return t, err == nil
}

func msTime(f *fnum) (time.Time, bool) {
	x := f.get()
	if math.IsNaN(x) || x <= 0 {
		return time.Time{}, false
	}
	return time.UnixMilli(int64(x)), true
}

// GoogleMode maps a Google activity type ("IN_PASSENGER_VEHICLE", "in passenger
// vehicle") to a trip mode.
func GoogleMode(t string) string {
	switch strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(t), " ", "_")) {
	case "WALKING", "ON_FOOT", "HIKING", "WALKING_NORDIC":
		return ModeWalking
	case "RUNNING":
		return ModeRunning
	case "CYCLING", "ON_BICYCLE", "MOUNTAIN_BIKING", "BIKING":
		return ModeCycling
	case "IN_PASSENGER_VEHICLE", "IN_VEHICLE", "IN_ROAD_VEHICLE", "DRIVING", "IN_CAR", "IN_TAXI", "MOTORCYCLING":
		return ModeDriving
	case "IN_BUS", "IN_TRAIN", "IN_SUBWAY", "IN_TRAM", "IN_RAIL_VEHICLE", "IN_CABLECAR", "IN_FUNICULAR", "IN_GONDOLA_LIFT":
		return ModeTransit
	case "FLYING", "IN_AIRPLANE":
		return ModeFlying
	case "IN_FERRY", "SAILING", "KAYAKING", "ROWING", "IN_BOAT":
		return ModeBoat
	}
	return ModeUnknown
}

// googleMotion maps a Records.json activity type to a motion hint.
func googleMotion(t string) string {
	if strings.EqualFold(t, "STILL") {
		return MotionStationary
	}
	if m := GoogleMode(t); m != ModeUnknown {
		return m
	}
	return ""
}

// PlaceKindOf is the place kind of a Google semantic type or label.
func PlaceKindOf(semantic string) string {
	switch strings.ToUpper(strings.TrimSpace(semantic)) {
	case "HOME", "INFERRED_HOME", "TYPE_HOME", "SEARCHED_ADDRESS_HOME":
		return "home"
	case "WORK", "INFERRED_WORK", "TYPE_WORK":
		return "work"
	}
	return ""
}

// ParseGoogle reads one Google Timeline file of any supported format, detected from
// its content. It reports the format to the sink before the first item.
func ParseGoogle(r io.Reader, sink Sink) error {
	br := bufio.NewReaderSize(r, 64<<10)
	if b, err := br.Peek(3); err == nil && bytes.Equal(b, []byte{0xEF, 0xBB, 0xBF}) {
		br.Discard(3)
	}
	first := byte(0)
	for {
		c, err := br.ReadByte()
		if err != nil {
			return Error("the file is empty or not JSON")
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			continue
		}
		first = c
		br.UnreadByte()
		break
	}
	dec := json.NewDecoder(br)
	switch first {
	case '[':
		sink.Format(FormatIOS)
		return eachElement(dec, func() error { return segment(dec, sink, FormatIOS) })
	case '{':
		return googleObject(dec, sink)
	}
	return Error("not a Google Timeline export: the file is not a JSON object or array")
}

// eachElement calls fn for every element of the array the decoder is at.
func eachElement(dec *json.Decoder, fn func() error) error {
	t, err := dec.Token()
	if err != nil {
		return jsonErr(err)
	}
	if d, ok := t.(json.Delim); !ok || d != '[' {
		return Error("expected an array")
	}
	for dec.More() {
		if err := fn(); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return jsonErr(err)
}

func jsonErr(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := err.(Error); ok {
		return err
	}
	return Error("the file is not valid JSON: " + err.Error())
}

func googleObject(dec *json.Decoder, sink Sink) error {
	if _, err := dec.Token(); err != nil {
		return jsonErr(err)
	}
	format := ""
	set := func(f string) {
		if format == "" {
			format = f
			sink.Format(f)
		}
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return jsonErr(err)
		}
		key, _ := t.(string)
		switch key {
		case "semanticSegments":
			set(FormatAndroid)
			err = eachElement(dec, func() error { return segment(dec, sink, FormatAndroid) })
		case "rawSignals":
			set(FormatAndroid)
			err = eachElement(dec, func() error { return rawSignal(dec, sink) })
		case "userLocationProfile":
			set(FormatAndroid)
			err = profile(dec, sink)
		case "locations":
			set(FormatRecords)
			err = eachElement(dec, func() error { return recordsLocation(dec, sink) })
		case "timelineObjects":
			set(FormatSemantic)
			err = eachElement(dec, func() error { return timelineObject(dec, sink) })
		default:
			var skip json.RawMessage
			err = jsonErr(dec.Decode(&skip))
		}
		if err != nil {
			return err
		}
	}
	if format == "" {
		return Error("not a Google Timeline export: no semanticSegments, locations or timelineObjects")
	}
	return nil
}

// segment is one semantic segment of the iOS (strings for numbers) and Android exports.
type gSegment struct {
	StartTime string `json:"startTime"`
	EndTime   string `json:"endTime"`
	Visit     *struct {
		HierarchyLevel *fnum `json:"hierarchyLevel"`
		TopCandidate   struct {
			PlaceID       string `json:"placeID"` // also matches placeId
			SemanticType  string `json:"semanticType"`
			PlaceLocation latLng `json:"placeLocation"`
		} `json:"topCandidate"`
	} `json:"visit"`
	Activity *struct {
		Start          latLng `json:"start"`
		End            latLng `json:"end"`
		DistanceMeters *fnum  `json:"distanceMeters"`
		TopCandidate   struct {
			Type string `json:"type"`
		} `json:"topCandidate"`
	} `json:"activity"`
	TimelinePath []struct {
		Point  latLng `json:"point"`
		Time   string `json:"time"`
		Offset *fnum  `json:"durationMinutesOffsetFromStartTime"`
	} `json:"timelinePath"`
}

func segment(dec *json.Decoder, sink Sink, format string) error {
	var s gSegment
	if err := dec.Decode(&s); err != nil {
		return jsonErr(err)
	}
	start, ok1 := parseTime(s.StartTime)
	end, ok2 := parseTime(s.EndTime)
	switch {
	case !ok1 || !ok2:
		sink.Skip()
	case s.Visit != nil:
		v := s.Visit
		if lv := v.HierarchyLevel.get(); !math.IsNaN(lv) && lv > 0 {
			sink.Skip() // a visit inside another one
			return nil
		}
		vis := Visit{Start: start, End: end, Lat: math.NaN(), Lon: math.NaN(), GooglePlaceID: v.TopCandidate.PlaceID,
			SemanticType: v.TopCandidate.SemanticType}
		if l := v.TopCandidate.PlaceLocation; l.ok {
			vis.Lat, vis.Lon = l.lat, l.lon
		}
		return sink.Visit(vis)
	case s.Activity != nil:
		a := s.Activity
		act := Activity{Start: start, End: end, StartLat: math.NaN(), StartLon: math.NaN(), EndLat: math.NaN(), EndLon: math.NaN(),
			DistanceM: a.DistanceMeters.get(), Mode: GoogleMode(a.TopCandidate.Type)}
		if a.Start.ok {
			act.StartLat, act.StartLon = a.Start.lat, a.Start.lon
		}
		if a.End.ok {
			act.EndLat, act.EndLon = a.End.lat, a.End.lon
		}
		return sink.Activity(act)
	case s.TimelinePath != nil:
		for _, tp := range s.TimelinePath {
			if !tp.Point.ok {
				sink.Skip()
				continue
			}
			var t time.Time
			if tt, ok := parseTime(tp.Time); ok {
				t = tt
			} else if off := tp.Offset.get(); !math.IsNaN(off) {
				t = start.Add(time.Duration(off * float64(time.Minute)))
			} else {
				sink.Skip()
				continue
			}
			p := NewPoint(t.UnixMilli(), tp.Point.lat, tp.Point.lon)
			p.Source = format
			if err := sink.Point(p); err != nil {
				return err
			}
		}
	default:
		sink.Skip()
	}
	return nil
}

func rawSignal(dec *json.Decoder, sink Sink) error {
	var s struct {
		Position *struct {
			LatLng    latLng `json:"LatLng"`
			Accuracy  *fnum  `json:"accuracyMeters"`
			Altitude  *fnum  `json:"altitudeMeters"`
			Speed     *fnum  `json:"speedMetersPerSecond"`
			Timestamp string `json:"timestamp"`
		} `json:"position"`
	}
	if err := dec.Decode(&s); err != nil {
		return jsonErr(err)
	}
	if s.Position == nil {
		return nil // wifi scans and activity records carry no position
	}
	t, ok := parseTime(s.Position.Timestamp)
	if !ok || !s.Position.LatLng.ok {
		sink.Skip()
		return nil
	}
	p := NewPoint(t.UnixMilli(), s.Position.LatLng.lat, s.Position.LatLng.lon)
	p.Acc, p.Alt, p.Speed = s.Position.Accuracy.get(), s.Position.Altitude.get(), s.Position.Speed.get()
	p.Source = FormatAndroid
	return sink.Point(p)
}

func profile(dec *json.Decoder, sink Sink) error {
	var pr struct {
		FrequentPlaces []struct {
			PlaceID       string `json:"placeId"`
			PlaceLocation latLng `json:"placeLocation"`
			Label         string `json:"label"`
		} `json:"frequentPlaces"`
	}
	if err := dec.Decode(&pr); err != nil {
		return jsonErr(err)
	}
	for _, f := range pr.FrequentPlaces {
		if !f.PlaceLocation.ok {
			sink.Skip()
			continue
		}
		if err := sink.FrequentPlace(FrequentPlace{GooglePlaceID: f.PlaceID, Lat: f.PlaceLocation.lat, Lon: f.PlaceLocation.lon, Label: f.Label}); err != nil {
			return err
		}
	}
	return nil
}

// e7 reads an E7 pair; ok is false when absent or out of range.
func e7(lat, lon *int64) (float64, float64, bool) {
	if lat == nil || lon == nil {
		return 0, 0, false
	}
	a, ok1 := E7(*lat, 90)
	b, ok2 := E7(*lon, 180)
	return a, b, ok1 && ok2 && ValidLatLon(a, b)
}

func recordsLocation(dec *json.Decoder, sink Sink) error {
	var l struct {
		Lat         *int64 `json:"latitudeE7"`
		Lon         *int64 `json:"longitudeE7"`
		Timestamp   string `json:"timestamp"`
		TimestampMs *fnum  `json:"timestampMs"`
		Accuracy    *fnum  `json:"accuracy"`
		Altitude    *fnum  `json:"altitude"`
		Velocity    *fnum  `json:"velocity"`
		Heading     *fnum  `json:"heading"`
		Activity    []struct {
			Activity []struct {
				Type       string `json:"type"`
				Confidence *fnum  `json:"confidence"`
			} `json:"activity"`
		} `json:"activity"`
	}
	if err := dec.Decode(&l); err != nil {
		return jsonErr(err)
	}
	lat, lon, ok := e7(l.Lat, l.Lon)
	t, okT := parseTime(l.Timestamp)
	if !okT {
		t, okT = msTime(l.TimestampMs)
	}
	if !ok || !okT {
		sink.Skip()
		return nil
	}
	p := NewPoint(t.UnixMilli(), lat, lon)
	p.Acc, p.Alt, p.Speed, p.Course = l.Accuracy.get(), l.Altitude.get(), l.Velocity.get(), l.Heading.get()
	if len(l.Activity) > 0 && len(l.Activity[0].Activity) > 0 {
		p.Motion = googleMotion(l.Activity[0].Activity[0].Type)
	}
	p.Source = FormatRecords
	return sink.Point(p)
}

type semDuration struct {
	Start   string `json:"startTimestamp"`
	End     string `json:"endTimestamp"`
	StartMs *fnum  `json:"startTimestampMs"`
	EndMs   *fnum  `json:"endTimestampMs"`
}

func (d semDuration) times() (time.Time, time.Time, bool) {
	a, ok1 := parseTime(d.Start)
	if !ok1 {
		a, ok1 = msTime(d.StartMs)
	}
	b, ok2 := parseTime(d.End)
	if !ok2 {
		b, ok2 = msTime(d.EndMs)
	}
	return a, b, ok1 && ok2
}

type e7Loc struct {
	Lat *int64 `json:"latitudeE7"`
	Lon *int64 `json:"longitudeE7"`
}

func timelineObject(dec *json.Decoder, sink Sink) error {
	var o struct {
		PlaceVisit *struct {
			Location struct {
				e7Loc
				PlaceID      string `json:"placeId"`
				Address      string `json:"address"`
				Name         string `json:"name"`
				SemanticType string `json:"semanticType"`
			} `json:"location"`
			Duration  semDuration `json:"duration"`
			CenterLat *int64      `json:"centerLatE7"`
			CenterLng *int64      `json:"centerLngE7"`
		} `json:"placeVisit"`
		ActivitySegment *struct {
			StartLocation     e7Loc       `json:"startLocation"`
			EndLocation       e7Loc       `json:"endLocation"`
			Duration          semDuration `json:"duration"`
			Distance          *fnum       `json:"distance"`
			ActivityType      string      `json:"activityType"`
			SimplifiedRawPath struct {
				Points []struct {
					Lat         *int64 `json:"latE7"`
					Lng         *int64 `json:"lngE7"`
					Accuracy    *fnum  `json:"accuracyMeters"`
					Timestamp   string `json:"timestamp"`
					TimestampMs *fnum  `json:"timestampMs"`
				} `json:"points"`
			} `json:"simplifiedRawPath"`
		} `json:"activitySegment"`
	}
	if err := dec.Decode(&o); err != nil {
		return jsonErr(err)
	}
	switch {
	case o.PlaceVisit != nil:
		v := o.PlaceVisit
		start, end, ok := v.Duration.times()
		if !ok {
			sink.Skip()
			return nil
		}
		vis := Visit{Start: start, End: end, Lat: math.NaN(), Lon: math.NaN(), GooglePlaceID: v.Location.PlaceID,
			Name: strings.TrimSpace(v.Location.Name), Address: v.Location.Address, SemanticType: v.Location.SemanticType}
		if lat, lon, ok := e7(v.Location.Lat, v.Location.Lon); ok {
			vis.Lat, vis.Lon = lat, lon
		} else if lat, lon, ok := e7(v.CenterLat, v.CenterLng); ok {
			vis.Lat, vis.Lon = lat, lon
		}
		return sink.Visit(vis)
	case o.ActivitySegment != nil:
		a := o.ActivitySegment
		start, end, ok := a.Duration.times()
		if !ok {
			sink.Skip()
			return nil
		}
		act := Activity{Start: start, End: end, StartLat: math.NaN(), StartLon: math.NaN(), EndLat: math.NaN(), EndLon: math.NaN(),
			DistanceM: a.Distance.get(), Mode: GoogleMode(a.ActivityType)}
		if lat, lon, ok := e7(a.StartLocation.Lat, a.StartLocation.Lon); ok {
			act.StartLat, act.StartLon = lat, lon
		}
		if lat, lon, ok := e7(a.EndLocation.Lat, a.EndLocation.Lon); ok {
			act.EndLat, act.EndLon = lat, lon
		}
		for _, rp := range a.SimplifiedRawPath.Points {
			lat, lon, ok := e7(rp.Lat, rp.Lng)
			t, okT := parseTime(rp.Timestamp)
			if !okT {
				t, okT = msTime(rp.TimestampMs)
			}
			if !ok || !okT {
				sink.Skip()
				continue
			}
			p := NewPoint(t.UnixMilli(), lat, lon)
			p.Acc = rp.Accuracy.get()
			p.Source = FormatSemantic
			if err := sink.Point(p); err != nil {
				return err
			}
		}
		return sink.Activity(act)
	}
	sink.Skip()
	return nil
}
