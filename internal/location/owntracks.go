package location

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/url"
	"sort"
	"strings"
	"time"
)

func sortPoints(p []Point) { sort.SliceStable(p, func(i, j int) bool { return p[i].TS < p[j].TS }) }

// OwnTracks is what one OwnTracks HTTP request carries (DESIGN §30.3).
type OwnTracks struct {
	Points    []Point
	Waypoints []Place // to store when no place of that name exists
	Encrypted bool
	Ignored   int    // messages of other types
	Malformed string // the first problem with a message, "" when none
}

type otMessage struct {
	Type      string          `json:"_type"`
	Lat       *float64        `json:"lat"`
	Lon       *float64        `json:"lon"`
	Tst       *float64        `json:"tst"`
	Acc       *float64        `json:"acc"`
	Alt       *float64        `json:"alt"`
	Vel       *float64        `json:"vel"`
	Cog       *float64        `json:"cog"`
	Batt      *float64        `json:"batt"`
	Motion    []string        `json:"motionactivities"`
	Desc      string          `json:"desc"`
	Rad       *float64        `json:"rad"`
	Waypoints json.RawMessage `json:"waypoints"`
}

func ptr(p *float64) float64 {
	if p == nil {
		return math.NaN()
	}
	return *p
}

// ParseOwnTracks reads an OwnTracks HTTP body: one JSON object (an array of them is
// tolerated). It never fails; problems are reported in Malformed.
func ParseOwnTracks(body []byte) OwnTracks {
	var out OwnTracks
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return out
	}
	var msgs []json.RawMessage
	if body[0] == '[' {
		if err := json.Unmarshal(body, &msgs); err != nil {
			out.Malformed = "the body is not valid JSON"
			return out
		}
	} else {
		msgs = []json.RawMessage{body}
	}
	for _, raw := range msgs {
		var m otMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			out.note("a message is not a valid OwnTracks JSON object")
			continue
		}
		switch m.Type {
		case "location":
			p, ok := otPoint(m)
			if !ok {
				out.note("a location message without valid lat, lon and tst")
				continue
			}
			out.Points = append(out.Points, p)
		case "waypoint":
			if pl, ok := otWaypoint(m); ok {
				out.Waypoints = append(out.Waypoints, pl)
			}
		case "waypoints":
			var list []otMessage
			if err := json.Unmarshal(m.Waypoints, &list); err != nil {
				out.note("a waypoints message without a waypoints array")
				continue
			}
			for _, w := range list {
				if pl, ok := otWaypoint(w); ok {
					out.Waypoints = append(out.Waypoints, pl)
				}
			}
		case "encrypted":
			out.Encrypted = true
		default:
			out.Ignored++
		}
	}
	return out
}

func (o *OwnTracks) note(s string) {
	if o.Malformed == "" {
		o.Malformed = s
	}
}

func otPoint(m otMessage) (Point, bool) {
	if m.Lat == nil || m.Lon == nil || m.Tst == nil || *m.Tst <= 0 || !ValidLatLon(*m.Lat, *m.Lon) {
		return Point{}, false
	}
	p := NewPoint(int64(*m.Tst)*1000, *m.Lat, *m.Lon)
	p.Acc, p.Alt, p.Course = ptr(m.Acc), ptr(m.Alt), ptr(m.Cog)
	if m.Vel != nil && *m.Vel >= 0 {
		p.Speed = *m.Vel / 3.6
	}
	if m.Batt != nil && *m.Batt >= 0 && *m.Batt <= 100 {
		p.Battery = *m.Batt / 100
	}
	p.Motion = motionHint(m.Motion)
	p.Source = SourceOwnTracks
	return p, true
}

func otWaypoint(m otMessage) (Place, bool) {
	if m.Lat == nil || m.Lon == nil || strings.TrimSpace(m.Desc) == "" {
		return Place{}, false
	}
	p := Place{Name: m.Desc, Lat: *m.Lat, Lon: *m.Lon, RadiusM: ptr(m.Rad)}
	if !known(p.RadiusM) || p.RadiusM <= 0 {
		p.RadiusM = 100
	}
	p.RadiusM = math.Max(10, math.Min(5000, p.RadiusM))
	return p, CheckPlace(&p) == nil
}

// motionHint maps the motion words of OwnTracks and Overland to the trip modes.
func motionHint(words []string) string {
	for _, w := range words {
		switch strings.ToLower(w) {
		case "automotive", "driving":
			return ModeDriving
		case "walking":
			return ModeWalking
		case "running":
			return ModeRunning
		case "cycling":
			return ModeCycling
		case "stationary":
			return MotionStationary
		}
	}
	return ""
}

// OwnTracksConfigURL is the app's remote configuration link for a device.
func OwnTracksConfigURL(endpoint, username, password, deviceID string) string {
	tid := strings.ToUpper(tidOf(deviceID))
	cfg := map[string]any{"_type": "configuration", "mode": 3, "url": endpoint, "auth": true, "username": username,
		"password": password, "deviceId": deviceID, "tid": tid, "monitoring": 1, "extendedData": true}
	b, _ := json.Marshal(cfg)
	return "owntracks:///config?inline=" + url.QueryEscape(base64.StdEncoding.EncodeToString(b))
}

func tidOf(s string) string {
	var r []rune
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			r = append(r, c)
			if len(r) == 2 {
				break
			}
		}
	}
	for len(r) < 2 {
		r = append(r, 'X')
	}
	return string(r)
}

// OverlandSetupURL is the Overland app's setup link for a device.
func OverlandSetupURL(endpoint, token, deviceID string) string {
	q := url.Values{"url": {endpoint}, "token": {token}, "device_id": {deviceID}}
	return "overland://setup?" + q.Encode()
}

// --- Overland

type olFeature struct {
	Geometry struct {
		Coordinates []float64 `json:"coordinates"`
	} `json:"geometry"`
	Properties struct {
		Type      string   `json:"type"`
		Timestamp string   `json:"timestamp"`
		Altitude  *float64 `json:"altitude"`
		Speed     *float64 `json:"speed"`
		Course    *float64 `json:"course"`
		HAcc      *float64 `json:"horizontal_accuracy"`
		Motion    []string `json:"motion"`
		Battery   *float64 `json:"battery_level"`
		Mode      string   `json:"mode"`
	} `json:"properties"`
}

// Overland is what one Overland batch carries.
type Overland struct {
	Points    []Point
	Skipped   int    // trip summaries and features without a usable point
	Malformed string // the first problem, "" when none
}

// ParseOverland reads an Overland batch. It fails only when the body is not the
// batch object; bad features are skipped and reported in Malformed.
func ParseOverland(body []byte) (Overland, error) {
	var out Overland
	var b struct {
		Locations []json.RawMessage `json:"locations"`
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(body, &b); err != nil {
		return out, Error("the body is not an Overland batch: " + err.Error())
	}
	for _, raw := range b.Locations {
		var f olFeature
		if err := json.Unmarshal(raw, &f); err != nil {
			out.Skipped++
			out.note("a location is not a GeoJSON Feature")
			continue
		}
		if f.Properties.Type == "trip" {
			out.Skipped++
			continue
		}
		c := f.Geometry.Coordinates
		t, err := time.Parse(time.RFC3339, f.Properties.Timestamp)
		if len(c) < 2 || err != nil || !ValidLatLon(c[1], c[0]) {
			out.Skipped++
			out.note("a location without valid coordinates and timestamp")
			continue
		}
		p := NewPoint(t.UnixMilli(), c[1], c[0])
		pr := f.Properties
		p.Alt = ptr(pr.Altitude)
		if pr.Speed != nil && *pr.Speed >= 0 {
			p.Speed = *pr.Speed
		}
		if pr.Course != nil && *pr.Course >= 0 {
			p.Course = *pr.Course
		}
		if pr.HAcc != nil && *pr.HAcc >= 0 {
			p.Acc = *pr.HAcc
		}
		if pr.Battery != nil && *pr.Battery >= 0 && *pr.Battery <= 1 {
			p.Battery = *pr.Battery
		}
		p.Motion = motionHint(pr.Motion)
		p.Source = SourceOverland
		out.Points = append(out.Points, p)
	}
	return out, nil
}

func (o *Overland) note(s string) {
	if o.Malformed == "" {
		o.Malformed = s
	}
}
