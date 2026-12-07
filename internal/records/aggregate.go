package records

import (
	"math"
	"slices"
	"strings"
	"time"
)

// Aggregate groupings.
var aggGroups = []string{"day", "week", "month", "none"}

// AggQuery is an aggregate over one type's numeric field (DESIGN §29.4).
type AggQuery struct {
	Type     string `json:"type"`
	Fn       string `json:"fn"`
	Field    string `json:"field,omitempty"`
	Group    string `json:"group,omitempty"`
	From, To string
}

// AggGroup is one period of an aggregate.
type AggGroup struct {
	Period string  `json:"period"`
	From   string  `json:"from"`
	To     string  `json:"to"`
	N      int     `json:"n"`
	Value  float64 `json:"value"`
}

// AggResult is an aggregate's answer.
type AggResult struct {
	Type   string     `json:"type"`
	Fn     string     `json:"fn"`
	Field  string     `json:"field,omitempty"`
	Group  string     `json:"group"`
	From   string     `json:"from,omitempty"`
	To     string     `json:"to,omitempty"`
	Groups []AggGroup `json:"groups"`
}

// maxAggRecords bounds the records one aggregate reads.
const maxAggRecords = 100000

// Aggregate computes count, sum, avg, min, max or last of a field per period.
func (s *Store) Aggregate(user string, a AggQuery) (*AggResult, error) {
	if a.Type == "" {
		return nil, Error("aggregate: type is required")
	}
	t, err := s.Type(user, a.Type)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(aggFns, a.Fn) {
		return nil, errorf("aggregate: fn is one of %s", strings.Join(aggFns, ", "))
	}
	if a.Group == "" {
		a.Group = "none"
	}
	if !slices.Contains(aggGroups, a.Group) {
		return nil, errorf("aggregate: group is one of %s", strings.Join(aggGroups, ", "))
	}
	if a.Fn != "count" || a.Field != "" {
		if a.Field == "" {
			return nil, errorf("aggregate: %s needs a field", a.Fn)
		}
		f, _, ok := resolvePath(t.Fields, a.Field)
		if !ok || !isNumeric(f.Type) && !(f.Type == TList && isNumeric(f.Of)) {
			return nil, errorf("aggregate: field %q is not a number, integer or duration field of %s", a.Field, t.Name)
		}
	}
	// A sum of a span type's top-level duration goes to every local day the span overlaps.
	spread := false
	if a.Fn == "sum" && IsSpanType(t) {
		f, inList, _ := resolvePath(t.Fields, a.Field)
		spread = !inList && !strings.Contains(a.Field, ".") && f.Type == TDuration
	}
	qFrom := a.From
	if spread && qFrom != "" {
		if d, err := time.Parse("2006-01-02", qFrom); err == nil {
			qFrom = d.AddDate(0, 0, -SpanLookback).Format("2006-01-02")
		}
	}
	recs, more, err := s.Find(user, Query{Types: []string{t.Name}, From: qFrom, To: a.To, Asc: true, Limit: maxAggRecords})
	if err != nil {
		return nil, err
	}
	if more {
		return nil, errorf("aggregate: more than %d records; narrow from and to", maxAggRecords)
	}
	type acc struct {
		g      AggGroup
		sum    float64
		lastTS int64
	}
	var order []string
	by := map[string]*acc{}
	add := func(r *Record, date string, vals []float64) {
		period, from, to := periodOf(date, a.Group)
		c := by[period]
		if c == nil {
			c = &acc{g: AggGroup{Period: period, From: from, To: to}}
			if a.Group == "none" {
				c.g.From, c.g.To = date, date
			}
			by[period] = c
			order = append(order, period)
		}
		if a.Group == "none" {
			c.g.From, c.g.To = min(c.g.From, date), max(c.g.To, date)
		}
		if a.Fn == "count" {
			if a.Field == "" || len(vals) > 0 {
				c.g.N++
			}
			return
		}
		for _, v := range vals {
			switch {
			case c.g.N == 0:
				c.g.Value = v
			case a.Fn == "min":
				c.g.Value = math.Min(c.g.Value, v)
			case a.Fn == "max":
				c.g.Value = math.Max(c.g.Value, v)
			case a.Fn == "last" && r.TS >= c.lastTS:
				c.g.Value = v
			}
			c.sum += v
			c.g.N++
			c.lastTS = r.TS
		}
	}
	for _, r := range recs {
		var vals []float64
		if a.Field != "" {
			vals = numericValues(r.Data, a.Field)
		}
		if !spread {
			add(r, r.Date, vals)
			continue
		}
		for _, p := range r.DayParts(vals) {
			if (a.From == "" || p.Date >= a.From) && (a.To == "" || p.Date <= a.To) {
				add(r, p.Date, []float64{p.Value})
			}
		}
	}
	res := &AggResult{Type: t.Name, Fn: a.Fn, Field: a.Field, Group: a.Group, From: a.From, To: a.To, Groups: []AggGroup{}}
	slices.Sort(order)
	for _, p := range order {
		c := by[p]
		switch a.Fn {
		case "count":
			c.g.Value = float64(c.g.N)
		case "sum":
			c.g.Value = c.sum
		case "avg":
			if c.g.N > 0 {
				c.g.Value = c.sum / float64(c.g.N)
			}
		}
		if c.g.N == 0 {
			continue
		}
		c.g.Value = math.Round(c.g.Value*1e6) / 1e6
		res.Groups = append(res.Groups, c.g)
	}
	return res, nil
}

// periodOf names the period a local date falls in, with its first and last date.
func periodOf(date, group string) (period, from, to string) {
	d, _ := time.Parse("2006-01-02", date)
	switch group {
	case "week":
		off := (int(d.Weekday()) + 6) % 7 // days since Monday
		mon := d.AddDate(0, 0, -off)
		return mon.Format("2006-01-02"), mon.Format("2006-01-02"), mon.AddDate(0, 0, 6).Format("2006-01-02")
	case "month":
		first := time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC)
		return first.Format("2006-01"), first.Format("2006-01-02"), first.AddDate(0, 1, -1).Format("2006-01-02")
	case "none":
		return "all", "", ""
	}
	return date, date, date
}

// DayPart is the share of a value that falls on one local date.
type DayPart struct {
	Date  string
	Value float64
}

// DayParts splits the sum of vals over the local dates (in the record's zone) its span,
// time to end, overlaps, in proportion to the time on each; without a span it is one part.
func (r *Record) DayParts(vals []float64) []DayPart {
	var v float64
	for _, x := range vals {
		v += x
	}
	if len(vals) == 0 {
		return nil
	}
	end := r.End()
	if end <= r.TS {
		return []DayPart{{r.Date, v}}
	}
	loc, err := LoadZone(r.TZ)
	if err != nil {
		loc = time.UTC
	}
	var out []DayPart
	t := time.UnixMilli(r.TS).In(loc)
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	for a := r.TS; a < end; {
		next := day.AddDate(0, 0, 1)
		b := min(next.UnixMilli(), end)
		out = append(out, DayPart{day.Format("2006-01-02"), v * float64(b-a) / float64(end-r.TS)})
		a, day = b, next
	}
	return out
}

// AggFns and AggGroups are the aggregate functions and groupings a query takes.
func AggFns() []string    { return slices.Clone(aggFns) }
func AggGroups() []string { return slices.Clone(aggGroups) }
