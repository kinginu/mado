package records

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// A summary template is literal text with {path} and {#path} placeholders and [...]
// optional groups (DESIGN §29.2).

type tmplPart struct {
	lit   string
	path  string // "" for a literal
	count bool   // {#path}
}

type tmplSeg struct {
	parts    []tmplPart
	optional bool
}

// parseSummary splits the template and checks every placeholder against the fields.
func (t *Type) parseSummary() ([]tmplSeg, error) {
	var segs []tmplSeg
	cur := tmplSeg{}
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			cur.parts = append(cur.parts, tmplPart{lit: lit.String()})
			lit.Reset()
		}
	}
	rs := []rune(t.Summary)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch c {
		case '\\':
			if i+1 >= len(rs) || !strings.ContainsRune(`\{}[]`, rs[i+1]) {
				return nil, Error(`summary: \ escapes only \ { } [ ]`)
			}
			i++
			lit.WriteRune(rs[i])
		case '[':
			if cur.optional {
				return nil, Error("summary: [ ] groups cannot nest")
			}
			flush()
			if len(cur.parts) > 0 {
				segs = append(segs, cur)
			}
			cur = tmplSeg{optional: true}
		case ']':
			if !cur.optional {
				return nil, Error("summary: ] without [")
			}
			flush()
			segs = append(segs, cur)
			cur = tmplSeg{}
		case '{':
			end := -1
			for j := i + 1; j < len(rs); j++ {
				if rs[j] == '}' {
					end = j
					break
				}
			}
			if end < 0 {
				return nil, Error("summary: { without }")
			}
			flush()
			p := tmplPart{path: string(rs[i+1 : end])}
			if strings.HasPrefix(p.path, "#") {
				p.count, p.path = true, p.path[1:]
			}
			if err := t.checkPlaceholder(p); err != nil {
				return nil, err
			}
			cur.parts = append(cur.parts, p)
			i = end
		case '}':
			return nil, Error("summary: } without {")
		default:
			lit.WriteRune(c)
		}
	}
	if cur.optional {
		return nil, Error("summary: [ without ]")
	}
	flush()
	if len(cur.parts) > 0 {
		segs = append(segs, cur)
	}
	return segs, nil
}

// resolvePath finds the field a dotted path names, through objects and lists of
// objects; inList reports that a list was crossed on the way.
func resolvePath(fs []Field, path string) (f *Field, inList bool, ok bool) {
	segs := strings.Split(path, ".")
	for i, s := range segs {
		f = nil
		for j := range fs {
			if fs[j].Key == s {
				f = &fs[j]
				break
			}
		}
		if f == nil {
			return nil, false, false
		}
		if i == len(segs)-1 {
			return f, inList, true
		}
		switch {
		case f.Type == TObject:
		case f.Type == TList && len(f.Fields) > 0:
			inList = true
		default:
			return nil, false, false
		}
		fs = f.Fields
	}
	return nil, false, false
}

func (t *Type) checkPlaceholder(p tmplPart) error {
	f, _, ok := resolvePath(t.Fields, p.path)
	if !ok {
		return errorf("summary: {%s} does not name a field", p.path)
	}
	if p.count {
		if f.Type != TList {
			return errorf("summary: {#%s} needs a list", p.path)
		}
		return nil
	}
	if f.Type == TObject || (f.Type == TList && f.Of == "") {
		return errorf("summary: {%s} is an object or a list of objects; name a field inside it or count it with {#%s}", p.path, p.path)
	}
	return nil
}

// collect returns the values at a path, flattening the lists crossed on the way.
func collect(v any, segs []string) []any {
	if len(segs) == 0 {
		if l, ok := v.([]any); ok {
			return l
		}
		return []any{v}
	}
	switch x := v.(type) {
	case map[string]any:
		c, ok := x[segs[0]]
		if !ok || c == nil {
			return nil
		}
		return collect(c, segs[1:])
	case []any:
		var out []any
		for _, e := range x {
			out = append(out, collect(e, segs)...)
		}
		return out
	}
	return nil
}

func lookupRaw(data map[string]any, path string) (any, bool) {
	var v any = data
	for _, s := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = m[s]; !ok || v == nil {
			return nil, false
		}
	}
	return v, true
}

func formatScalar(f *Field, typ string, v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bool:
		if x {
			return "yes"
		}
		return "no"
	case float64:
		if typ == TDuration {
			return FormatDuration(int64(math.Round(x)))
		}
		if typ == TInteger {
			return strconv.FormatInt(int64(x), 10)
		}
		return fmtNum(x)
	}
	return ""
}

// RenderSummary is the one-line summary of a record's data.
func (t *Type) RenderSummary(data json.RawMessage) string {
	segs, err := t.parseSummary()
	if err != nil {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return ""
	}
	var b strings.Builder
	for _, sg := range segs {
		var s strings.Builder
		empty := false
		for _, p := range sg.parts {
			if p.path == "" {
				s.WriteString(p.lit)
				continue
			}
			v := renderPlaceholder(t, m, p)
			if v == "" {
				empty = true
			}
			s.WriteString(v)
		}
		if sg.optional && empty {
			continue
		}
		b.WriteString(s.String())
	}
	out := strings.TrimPrefix(strings.TrimSpace(b.String()), "· ")
	if utf8.RuneCountInString(out) > maxSummary {
		out = string([]rune(out)[:maxSummary-1]) + "…"
	}
	return out
}

func renderPlaceholder(t *Type, m map[string]any, p tmplPart) string {
	f, _, ok := resolvePath(t.Fields, p.path)
	if !ok {
		return ""
	}
	vals := collect(m, strings.Split(p.path, "."))
	if p.count {
		if v, ok := lookupRaw(m, p.path); ok {
			if l, ok := v.([]any); ok {
				return strconv.Itoa(len(l))
			}
		}
		if len(vals) == 0 {
			return ""
		}
		return strconv.Itoa(len(vals))
	}
	typ := f.Type
	if typ == TList {
		typ = f.Of
	}
	var parts []string
	for _, v := range vals {
		if s := formatScalar(f, typ, v); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, ", ")
}

// numericValues are the numbers at a path of a record's data, for aggregates.
func numericValues(data json.RawMessage, path string) []float64 {
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return nil
	}
	var out []float64
	for _, v := range collect(m, strings.Split(path, ".")) {
		if x, ok := v.(float64); ok && !math.IsNaN(x) {
			out = append(out, x)
		}
	}
	return out
}
