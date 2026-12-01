package records

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ValidateData checks a record's data against the type and returns its normalized
// JSON: durations become seconds, times HH:MM[:SS], nulls are dropped.
func (t *Type) ValidateData(raw json.RawMessage) (json.RawMessage, error) {
	m, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	out, err := validateObject(t.Fields, m, t.Name)
	if err != nil {
		return nil, err
	}
	b, err := marshal(out)
	if err != nil {
		return nil, err
	}
	if len(b) > MaxDataBytes {
		return nil, errorf("%s: the data is larger than %d KiB", t.Name, MaxDataBytes>>10)
	}
	return b, nil
}

// MergeData applies a partial update: keys replace, null removes.
func MergeData(cur, patch json.RawMessage) (json.RawMessage, error) {
	c, err := decodeObject(cur)
	if err != nil {
		return nil, err
	}
	p, err := decodeObject(patch)
	if err != nil {
		return nil, err
	}
	for k, v := range p {
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
	}
	return marshal(c)
}

func decodeObject(raw json.RawMessage) (map[string]any, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return map[string]any{}, nil
	}
	if raw[0] == '"' { // some models send the object as a JSON string
		var s string
		if json.Unmarshal(raw, &s) == nil {
			raw = []byte(s)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, Error("data must be a JSON object")
	}
	m, ok := v.(map[string]any)
	if !ok || dec.More() {
		return nil, Error("data must be a JSON object")
	}
	return m, nil
}

func marshal(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(buf.Bytes()), nil
}

func keysOf(fs []Field) string {
	ks := make([]string, len(fs))
	for i, f := range fs {
		ks[i] = f.Key
	}
	return strings.Join(ks, ", ")
}

func validateObject(fs []Field, m map[string]any, path string) (map[string]any, error) {
	out := map[string]any{}
	for k := range m {
		if !slices.ContainsFunc(fs, func(f Field) bool { return f.Key == k }) {
			return nil, errorf("%s: unknown field %q; the fields are: %s", path, k, keysOf(fs))
		}
	}
	for i := range fs {
		f := &fs[i]
		at := path + "." + f.Key
		v, ok := m[f.Key]
		if !ok || v == nil {
			if f.Required {
				return nil, errorf("%s: required", at)
			}
			continue
		}
		nv, err := validateValue(f, f.Type, v, at)
		if err != nil {
			return nil, err
		}
		out[f.Key] = nv
	}
	return out, nil
}

func describe(v any) string {
	switch x := v.(type) {
	case string:
		s := x
		if utf8.RuneCountInString(s) > 40 {
			s = string([]rune(s)[:40]) + "…"
		}
		return "the string " + strconv.Quote(s)
	case json.Number:
		return "the number " + x.String()
	case bool:
		return "a boolean"
	case []any:
		return "a list"
	case map[string]any:
		return "an object"
	}
	return "null"
}

var (
	dateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	timeRe = regexp.MustCompile(`^(\d{1,2}):(\d{2})(?::(\d{2}))?$`)
)

// validateValue checks one value of type typ (f.Type, or f.Of for list elements).
func validateValue(f *Field, typ string, v any, at string) (any, error) {
	switch typ {
	case TText:
		s, ok := v.(string)
		if !ok {
			return nil, errorf("%s: expected a string, got %s", at, describe(v))
		}
		if len(s) > maxTextBytes || !utf8.ValidString(s) {
			return nil, errorf("%s: at most %d bytes of text", at, maxTextBytes)
		}
		return s, nil
	case TBool:
		b, ok := v.(bool)
		if !ok {
			return nil, errorf("%s: expected true or false, got %s", at, describe(v))
		}
		return b, nil
	case TEnum:
		s, ok := v.(string)
		if !ok || !slices.Contains(f.Values, s) {
			return nil, errorf("%s: expected one of %s, got %s", at, strings.Join(f.Values, ", "), describe(v))
		}
		return s, nil
	case TDate:
		s, ok := v.(string)
		if !ok || !validDate(s) {
			return nil, errorf("%s: expected a date YYYY-MM-DD, got %s", at, describe(v))
		}
		return s, nil
	case TTime:
		s, ok := v.(string)
		var norm string
		if ok {
			norm, ok = normTime(s)
		}
		if !ok {
			return nil, errorf("%s: expected a time HH:MM or HH:MM:SS, got %s", at, describe(v))
		}
		return norm, nil
	case TNumber, TInteger:
		n, ok := v.(json.Number)
		if !ok {
			return nil, errorf("%s: expected a number, got %s", at, describe(v))
		}
		x, err := n.Float64()
		if err != nil || math.IsInf(x, 0) || math.IsNaN(x) {
			return nil, errorf("%s: expected a finite number, got %s", at, describe(v))
		}
		if typ == TInteger && (x != math.Trunc(x) || math.Abs(x) > 1<<53) {
			return nil, errorf("%s: expected a whole number, got %s", at, describe(v))
		}
		if err := checkRange(f, x, at, ""); err != nil {
			return nil, err
		}
		if typ == TInteger {
			return int64(x), nil
		}
		return x, nil
	case TDuration:
		secs, ok := parseDuration(v)
		if !ok {
			return nil, errorf("%s: expected a duration (seconds as a number, or 1h30m, 45m, 90s or H:MM:SS), got %s", at, describe(v))
		}
		if err := checkRange(f, float64(secs), at, " seconds"); err != nil {
			return nil, err
		}
		return secs, nil
	case TObject:
		m, ok := v.(map[string]any)
		if !ok {
			return nil, errorf("%s: expected an object, got %s", at, describe(v))
		}
		return validateObject(f.Fields, m, at)
	case TList:
		l, ok := v.([]any)
		if !ok {
			return nil, errorf("%s: expected a list, got %s", at, describe(v))
		}
		if len(l) > maxListItems {
			return nil, errorf("%s: at most %d elements", at, maxListItems)
		}
		out := make([]any, 0, len(l))
		for i, e := range l {
			eat := fmt.Sprintf("%s[%d]", at, i)
			if e == nil {
				return nil, errorf("%s: null is not a list element", eat)
			}
			var nv any
			var err error
			if f.Of != "" {
				nv, err = validateValue(f, f.Of, e, eat)
			} else {
				m, ok := e.(map[string]any)
				if !ok {
					return nil, errorf("%s: expected an object with %s, got %s", eat, keysOf(f.Fields), describe(e))
				}
				nv, err = validateObject(f.Fields, m, eat)
			}
			if err != nil {
				return nil, err
			}
			out = append(out, nv)
		}
		return out, nil
	}
	return nil, errorf("%s: unknown field type %q", at, typ)
}

func checkRange(f *Field, x float64, at, unit string) error {
	if f.Min != nil && x < *f.Min {
		return errorf("%s: %s is below the minimum %s%s", at, fmtNum(x), fmtNum(*f.Min), unit)
	}
	if f.Max != nil && x > *f.Max {
		return errorf("%s: %s is above the maximum %s%s", at, fmtNum(x), fmtNum(*f.Max), unit)
	}
	return nil
}

func validDate(s string) bool {
	if !dateRe.MatchString(s) {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

func normTime(s string) (string, bool) {
	m := timeRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", false
	}
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	if h > 23 || mi > 59 {
		return "", false
	}
	if m[3] == "" {
		return fmt.Sprintf("%02d:%02d", h, mi), true
	}
	sec, _ := strconv.Atoi(m[3])
	if sec > 59 {
		return "", false
	}
	return fmt.Sprintf("%02d:%02d:%02d", h, mi, sec), true
}

var clockRe = regexp.MustCompile(`^(\d+):(\d{2}):(\d{2})$`)

// parseDuration reads seconds (a whole non-negative number), a Go duration string or
// H:MM:SS (all three parts, so 1:30 is not ambiguous), and returns whole seconds.
func parseDuration(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		if err != nil || f < 0 || f != math.Trunc(f) || f > 1<<40 {
			return 0, false
		}
		return int64(f), true
	case string:
		s := strings.TrimSpace(x)
		if m := clockRe.FindStringSubmatch(s); m != nil {
			h, _ := strconv.ParseInt(m[1], 10, 64)
			mi, _ := strconv.ParseInt(m[2], 10, 64)
			sec, _ := strconv.ParseInt(m[3], 10, 64)
			if mi > 59 || sec > 59 || h > 1<<20 {
				return 0, false
			}
			return h*3600 + mi*60 + sec, true
		}
		d, err := time.ParseDuration(s)
		if err != nil || d < 0 || d%time.Second != 0 {
			return 0, false
		}
		return int64(d / time.Second), true
	}
	return 0, false
}

func fmtNum(x float64) string {
	return strconv.FormatFloat(math.Round(x*100)/100, 'f', -1, 64)
}

// FormatDuration is a duration for reading, rounded to what matters: "50s", "7m20s"
// below ten minutes, "45m" and "3h15m" to the minute, "2d4h" to the hour from a day.
func FormatDuration(secs int64) string {
	if secs < 0 {
		return "-" + FormatDuration(-secs)
	}
	if secs < 60 {
		return strconv.FormatInt(secs, 10) + "s"
	}
	if secs < 600 {
		if secs%60 == 0 {
			return fmt.Sprintf("%dm", secs/60)
		}
		return fmt.Sprintf("%dm%ds", secs/60, secs%60)
	}
	if mins := (secs + 30) / 60; mins < 24*60 {
		switch h, m := mins/60, mins%60; {
		case h == 0:
			return fmt.Sprintf("%dm", m)
		case m == 0:
			return fmt.Sprintf("%dh", h)
		default:
			return fmt.Sprintf("%dh%dm", h, m)
		}
	}
	hours := (secs + 1800) / 3600
	if hours%24 == 0 {
		return fmt.Sprintf("%dd", hours/24)
	}
	return fmt.Sprintf("%dd%dh", hours/24, hours%24)
}

// searchText is every string value of the data, for the full-text index.
func searchText(data json.RawMessage) string {
	var v any
	if json.Unmarshal(data, &v) != nil {
		return ""
	}
	var parts []string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			parts = append(parts, x)
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			ks := make([]string, 0, len(x))
			for k := range x {
				ks = append(ks, k)
			}
			slices.Sort(ks)
			for _, k := range ks {
				walk(x[k])
			}
		}
	}
	walk(v)
	return strings.Join(parts, "\n")
}
