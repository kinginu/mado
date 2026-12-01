package records

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // zones work on hosts without zoneinfo
)

// When is the event time of a write as the model or the API gives it (DESIGN §29.3).
type When struct {
	TS   json.RawMessage `json:"ts,omitempty"`
	Date string          `json:"date,omitempty"`
	TZ   string          `json:"tz,omitempty"`
}

func (w When) hasTS() bool {
	t := bytes.TrimSpace(w.TS)
	return len(t) > 0 && string(t) != "null" && string(t) != `""`
}

// IsZero reports a When with nothing set.
func (w When) IsZero() bool { return !w.hasTS() && w.Date == "" && w.TZ == "" }

var zones sync.Map

// LoadZone loads an IANA zone by name; "", "Local" and unknown names are refused.
func LoadZone(name string) (*time.Location, error) {
	if v, ok := zones.Load(name); ok {
		return v.(*time.Location), nil
	}
	if name == "" || name == "Local" || strings.ContainsAny(name, " \\") || len(name) > 64 {
		return nil, errorf("time zone %q: an IANA zone name such as Asia/Tokyo or UTC", name)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, errorf("time zone %q: an IANA zone name such as Asia/Tokyo or UTC", name)
	}
	zones.Store(name, loc)
	return loc, nil
}

// LocalDate is the YYYY-MM-DD of an instant in a zone.
func LocalDate(t time.Time, loc *time.Location) string { return t.In(loc).Format("2006-01-02") }

var localLayouts = []string{"2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02T15:04:05"}

// parseTS reads Unix milliseconds, RFC 3339, or a local time in loc.
func parseTS(raw json.RawMessage, loc *time.Location) (time.Time, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] != '"' {
		var ms json.Number
		if err := json.Unmarshal(raw, &ms); err == nil {
			if n, err := ms.Int64(); err == nil && n > 0 && n < 1<<50 {
				return time.UnixMilli(n), nil
			}
		}
		return time.Time{}, Error("ts: Unix milliseconds, an RFC 3339 time or a local time YYYY-MM-DD HH:MM")
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return time.Time{}, Error("ts: Unix milliseconds, an RFC 3339 time or a local time YYYY-MM-DD HH:MM")
	}
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, l := range localLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return wallTime(t, loc), nil
		}
	}
	return time.Time{}, errorf("ts %q: an RFC 3339 time, Unix milliseconds or a local time YYYY-MM-DD HH:MM", s)
}

func parseDate(s string) (time.Time, error) {
	if !validDate(s) {
		return time.Time{}, errorf("date %q: YYYY-MM-DD", s)
	}
	t, _ := time.Parse("2006-01-02", s)
	return t, nil
}

// wallTime is the instant of the wall clock w (read in UTC) in loc. Of a repeated
// hour it takes the first; a time in a DST gap moves forward by the gap.
func wallTime(w time.Time, loc *time.Location) time.Time {
	var first time.Time
	for _, probe := range []time.Duration{-24 * time.Hour, 24 * time.Hour} {
		_, off := w.Add(probe).In(loc).Zone() // the offset before, then after, a transition
		t := w.Add(-time.Duration(off) * time.Second).In(loc)
		if sameWall(t, w) {
			return t
		}
		if first.IsZero() {
			first = t
		}
	}
	return first
}

func sameWall(t, w time.Time) bool {
	y, m, d := t.Date()
	wy, wm, wd := w.Date()
	return y == wy && m == wm && d == wd && t.Hour() == w.Hour() && t.Minute() == w.Minute() && t.Second() == w.Second()
}

func clock(d time.Time, h, m, s, ns int) time.Time {
	return time.Date(d.Year(), d.Month(), d.Day(), h, m, s, ns, time.UTC)
}

// resolveNew is the time of a new record: ts, else date (now when it is today, else
// 12:00 local), else now; tz, else the user's zone.
func resolveNew(w When, defTZ string, now time.Time) (time.Time, string, error) {
	tz := w.TZ
	if tz == "" {
		tz = defTZ
	}
	loc, err := LoadZone(tz)
	if err != nil {
		return time.Time{}, "", err
	}
	switch {
	case w.hasTS():
		t, err := parseTS(w.TS, loc)
		return t, tz, err
	case w.Date != "":
		d, err := parseDate(w.Date)
		if err != nil {
			return time.Time{}, "", err
		}
		if LocalDate(now, loc) == w.Date {
			return now, tz, nil
		}
		return wallTime(clock(d, 12, 0, 0, 0), loc), tz, nil
	}
	return now, tz, nil
}

// resolvePatch is the time of an updated record: ts replaces it, date alone keeps the
// local time of day, tz alone keeps the instant.
func resolvePatch(w When, cur time.Time, curTZ string) (time.Time, string, error) {
	tz := curTZ
	if w.TZ != "" {
		tz = w.TZ
	}
	loc, err := LoadZone(tz)
	if err != nil {
		return time.Time{}, "", err
	}
	switch {
	case w.hasTS():
		t, err := parseTS(w.TS, loc)
		return t, tz, err
	case w.Date != "":
		d, err := parseDate(w.Date)
		if err != nil {
			return time.Time{}, "", err
		}
		c := cur.In(loc)
		return wallTime(clock(d, c.Hour(), c.Minute(), c.Second(), c.Nanosecond()), loc), tz, nil
	}
	return cur, tz, nil
}
