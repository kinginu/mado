package records

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// A record of a type with an "end" appears on every local date it runs into.
func TestDayIncludesSpans(t *testing.T) {
	s := newStore(t)
	ui := Editor{Kind: EditorUser}
	add := func(typ, ts, data, tz string) *Record {
		t.Helper()
		r, err := s.Add("u", tz, NewRecord{Type: typ, Data: json.RawMessage(data), When: When{TS: json.RawMessage(`"` + ts + `"`)}, SourceKind: SourceUI}, ui)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	tk := "Asia/Tokyo"
	night := add("stay", "2026-11-21 20:00", `{"lat":35.6,"lon":139.7,"end":"2026-11-22T07:30:00+09:00","duration":41400}`, tk)
	midnight := add("stay", "2026-11-21 18:00", `{"lat":35.6,"lon":139.7,"end":"2026-11-22T00:00:00+09:00","duration":21600}`, tk)
	long := add("stay", "2026-11-19 10:00", `{"lat":35.6,"lon":139.7,"end":"2026-11-23T10:00:00+09:00","duration":345600}`, tk)
	trip := add("trip", "2026-11-22 08:00", `{"mode":"walking","end":"2026-11-22T08:20:00+09:00","duration":1200}`, tk)
	w := add("weight", "2026-11-21 23:00", `{"kg":70}`, tk)
	// Older than the lookback: not found even though it runs into the date.
	add("stay", "2026-10-01 10:00", `{"lat":1,"lon":1,"end":"2026-11-25T10:00:00+09:00","duration":1}`, tk)
	// In UTC the stay ends at 2026-11-22 00:30 UTC, after that date's UTC midnight.
	utc := add("stay", "2026-11-21 22:00", `{"lat":1,"lon":1,"end":"2026-11-22T00:30:00Z","duration":9000}`, "UTC")

	ids := func(date string) []int64 {
		t.Helper()
		rs, _, _, err := s.Day("u", date)
		if err != nil {
			t.Fatal(err)
		}
		var out []int64
		for _, r := range rs {
			out = append(out, r.ID)
		}
		return out
	}
	eq := func(name string, got []int64, want ...*Record) {
		t.Helper()
		if len(got) != len(want) {
			t.Errorf("%s: got %v, want %d records", name, got, len(want))
			return
		}
		for i := range want {
			if got[i] != want[i].ID {
				t.Errorf("%s: got %v at %d, want %d", name, got, i, want[i].ID)
			}
		}
	}
	// By time: the spanning records first, no duplicates, the midnight-ending stay left out.
	eq("22nd", ids("2026-11-22"), long, night, utc, trip)
	eq("21st", ids("2026-11-21"), long, midnight, night, w, utc)
	eq("23rd", ids("2026-11-23"), long)
	eq("24th", ids("2026-11-24"))
	// A deleted record does not run into later days.
	if _, err := s.Delete("u", long.ID, ui); err != nil {
		t.Fatal(err)
	}
	eq("23rd after delete", ids("2026-11-23"))
	// Another user's records stay out.
	if rs, _, _, _ := s.Day("v", "2026-11-22"); len(rs) != 0 {
		t.Errorf("other user: %d", len(rs))
	}
	if sp, _ := s.SpanTypes("u"); len(sp) != 2 {
		t.Errorf("span types %v", sp)
	}
}

func spanStore(t *testing.T) (*Store, func(typ, ts, data, tz string) *Record) {
	s := newStore(t)
	return s, func(typ, ts, data, tz string) *Record {
		t.Helper()
		r, err := s.Add("u", tz, NewRecord{Type: typ, Data: json.RawMessage(data), When: When{TS: json.RawMessage(`"` + ts + `"`)}, SourceKind: SourceUI},
			Editor{Kind: EditorUser})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
}

// A sum of a span type's duration is spread over the local days the span overlaps.
func TestAggregateSpreadsSpans(t *testing.T) {
	s, add := spanStore(t)
	tk := "Asia/Tokyo"
	// 20:00 to 12:00 the day after: 4 h on the 21st, 12 h on the 22nd.
	add("stay", "2026-11-21 20:00", `{"lat":1,"lon":1,"end":"2026-11-22T12:00:00+09:00","duration":57600}`, tk)
	add("stay", "2026-11-22 13:00", `{"lat":1,"lon":1,"end":"2026-11-22T14:00:00+09:00","duration":3600}`, tk)
	// Three days in UTC: 2 h, 24 h, 1 h; and one that ends at midnight stays on its day.
	add("stay", "2026-11-23 22:00", `{"lat":1,"lon":1,"end":"2026-11-25T01:00:00Z","duration":97200}`, "UTC")
	add("stay", "2026-11-26 23:00", `{"lat":1,"lon":1,"end":"2026-11-27T00:00:00Z","duration":3600}`, "UTC")
	add("trip", "2026-11-21 23:30", `{"mode":"walking","distance_m":1000,"end":"2026-11-22T00:30:00+09:00","duration":3600}`, tk)
	agg := func(q AggQuery) string {
		t.Helper()
		res, err := s.Aggregate("u", q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, g := range res.Groups {
			out = append(out, fmt.Sprintf("%s=%g/%d", g.Period, g.Value, g.N))
		}
		return strings.Join(out, " ")
	}
	day := AggQuery{Type: "stay", Fn: "sum", Field: "duration", Group: "day"}
	if got := agg(day); got != "2026-11-21=14400/1 2026-11-22=46800/2 2026-11-23=7200/1 2026-11-24=86400/1 2026-11-25=3600/1 2026-11-26=3600/1" {
		t.Errorf("per day %s", got)
	}
	// A range starts inside a span that began before it, and cuts the span's tail.
	day.From, day.To = "2026-11-22", "2026-11-24"
	if got := agg(day); got != "2026-11-22=46800/2 2026-11-23=7200/1 2026-11-24=86400/1" {
		t.Errorf("range %s", got)
	}
	day.From, day.To, day.Group = "", "", "none"
	if got := agg(day); got != "all=162000/7" {
		t.Errorf("total %s", got)
	}
	// Other functions and fields keep one value per record on its start date.
	if got := agg(AggQuery{Type: "stay", Fn: "max", Field: "duration", Group: "day"}); !strings.HasPrefix(got, "2026-11-21=57600/1 2026-11-22=3600/1 ") {
		t.Errorf("max %s", got)
	}
	if got := agg(AggQuery{Type: "trip", Fn: "sum", Field: "distance_m", Group: "day"}); got != "2026-11-21=1000/1" {
		t.Errorf("distance %s", got)
	}
	if got := agg(AggQuery{Type: "trip", Fn: "sum", Field: "duration", Group: "day"}); got != "2026-11-21=1800/1 2026-11-22=1800/1" {
		t.Errorf("trip duration %s", got)
	}
	if got := agg(AggQuery{Type: "stay", Fn: "count", Group: "day"}); got != "2026-11-21=1/1 2026-11-22=1/1 2026-11-23=1/1 2026-11-26=1/1" {
		t.Errorf("count %s", got)
	}
}

// prev and next count the days a span record runs into.
func TestNeighboursCountSpans(t *testing.T) {
	s, add := spanStore(t)
	tk := "Asia/Tokyo"
	add("weight", "2026-11-10 08:00", `{"kg":70}`, tk)
	add("stay", "2026-11-12 20:00", `{"lat":1,"lon":1,"end":"2026-11-15T09:00:00+09:00","duration":219600}`, tk)
	add("stay", "2026-11-17 20:00", `{"lat":1,"lon":1,"end":"2026-11-18T00:00:00+09:00","duration":14400}`, tk)
	add("weight", "2026-11-20 08:00", `{"kg":70}`, tk)
	cases := []struct{ date, prev, next string }{
		{"2026-11-11", "2026-11-10", "2026-11-12"},
		{"2026-11-12", "2026-11-10", "2026-11-13"},
		{"2026-11-13", "2026-11-12", "2026-11-14"},
		{"2026-11-15", "2026-11-14", "2026-11-17"},
		{"2026-11-16", "2026-11-15", "2026-11-17"},
		{"2026-11-19", "2026-11-17", "2026-11-20"}, // ending at midnight: not on the 18th
		{"2026-11-21", "2026-11-20", ""},
	}
	for _, c := range cases {
		_, p, n, err := s.Day("u", c.date)
		if err != nil || p != c.prev || n != c.next {
			t.Errorf("%s: prev %q next %q (%v), want %q %q", c.date, p, n, err, c.prev, c.next)
		}
	}
	// Restricted to the location types, weights do not count.
	if p, n, _ := s.Neighbours("u", "2026-11-16", []string{"stay", "trip"}); p != "2026-11-15" || n != "2026-11-17" {
		t.Errorf("stays only: %q %q", p, n)
	}
	if p, n, _ := s.Neighbours("u", "2026-11-19", []string{"stay", "trip"}); p != "2026-11-17" || n != "" {
		t.Errorf("stays only after: %q %q", p, n)
	}
}

func TestFormatDuration(t *testing.T) {
	for secs, want := range map[int64]string{0: "0s", 50: "50s", 60: "1m", 90: "1m30s", 599: "9m59s", 600: "10m", 2710: "45m",
		3599: "1h", 3600: "1h", 11727: "3h15m", 11700: "3h15m", 86369: "23h59m", 86370: "1d", 57600: "16h", 187200: "2d4h", -90: "-1m30s"} {
		if got := FormatDuration(secs); got != want {
			t.Errorf("%d: %s, want %s", secs, got, want)
		}
	}
	// The summary rounds; the data keeps the seconds.
	s, add := spanStore(t)
	r := add("stay", "2026-11-22 08:00", `{"lat":1,"lon":1,"end":"2026-11-22T11:15:27Z","duration":11727}`, "UTC")
	st, err := s.Type("u", "stay")
	if err != nil {
		t.Fatal(err)
	}
	if sum := st.RenderSummary(r.Data); sum != "3h15m" || !strings.Contains(string(r.Data), "11727") {
		t.Errorf("summary %q data %s", sum, r.Data)
	}
}
