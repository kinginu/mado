// Package records is mado's life log (DESIGN §29): declarative record types, records
// validated against them, revisions, and the chat tools that write them.
package records

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

// Field types (DESIGN §29.2).
const (
	TNumber   = "number"
	TInteger  = "integer"
	TText     = "text"
	TBool     = "bool"
	TEnum     = "enum"
	TDate     = "date"
	TTime     = "time"
	TDuration = "duration"
	TList     = "list"
	TObject   = "object"
)

var fieldTypes = []string{TNumber, TInteger, TText, TBool, TEnum, TDate, TTime, TDuration, TList, TObject}

// Chart aggregations per day, and the aggregate functions of queries.
var aggFns = []string{"avg", "sum", "min", "max", "count", "last"}

// Limits of definitions and data.
const (
	maxFields     = 64
	maxDepth      = 3
	maxEnumValues = 100
	maxListItems  = 500
	maxTextBytes  = 20000
	MaxDataBytes  = 64 << 10
	maxSummary    = 200
)

// Error is a validation or lookup failure whose text is meant for the model and the
// user as is.
type Error string

func (e Error) Error() string { return string(e) }

func errorf(format string, a ...any) Error { return Error(fmt.Sprintf(format, a...)) }

// Field is one field of a type or of a nested object.
type Field struct {
	Key         string   `json:"key" toml:"key"`
	Label       string   `json:"label,omitempty" toml:"label"`
	Type        string   `json:"type" toml:"type"`
	Unit        string   `json:"unit,omitempty" toml:"unit"`
	Required    bool     `json:"required,omitempty" toml:"required"`
	Values      []string `json:"values,omitempty" toml:"values"`
	Min         *float64 `json:"min,omitempty" toml:"min"`
	Max         *float64 `json:"max,omitempty" toml:"max"`
	Of          string   `json:"of,omitempty" toml:"of"`
	Fields      []Field  `json:"fields,omitempty" toml:"fields"`
	Description string   `json:"description,omitempty" toml:"description"`
}

// Chart is a type's optional chart: numeric fields over time, aggregated per day.
type Chart struct {
	Fields []string `json:"fields" toml:"fields"`
	Agg    string   `json:"agg" toml:"agg"`
}

// Views say how the pages show a type.
type Views struct {
	Columns []string `json:"columns" toml:"columns"`
	Chart   *Chart   `json:"chart,omitempty" toml:"chart"`
}

// Type is a record type definition.
type Type struct {
	Name        string  `json:"name" toml:"name"`
	Title       string  `json:"title" toml:"title"`
	Icon        string  `json:"icon,omitempty" toml:"icon"`
	Description string  `json:"description,omitempty" toml:"description"`
	Fields      []Field `json:"fields" toml:"fields"`
	Views       Views   `json:"views" toml:"views"`
	Summary     string  `json:"summary" toml:"summary"`
	// ProjectScoped: every record of the type belongs to a project.
	ProjectScoped bool `json:"project_scoped,omitempty" toml:"project_scoped"`
	// ProjectOptional: a project-scoped type whose records may also stand without one
	// (work items from the inbox); defaults still take the project. Built-ins only.
	ProjectOptional bool `json:"project_optional,omitempty" toml:"project_optional"`
	// Managed: written by the hub and its own tools only (attempts); built-ins only.
	Managed bool `json:"managed,omitempty" toml:"managed"`
	Builtin bool `json:"-" toml:"-"`
}

var (
	nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,39}$`)
	keyRe  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
)

// reservedNames are path segments of the API.
var reservedNames = []string{"proposals"}

func isScalar(t string) bool { return t != TList && t != TObject && slices.Contains(fieldTypes, t) }

func isNumeric(t string) bool { return t == TNumber || t == TInteger || t == TDuration }

// ParseType decodes a definition from JSON (an object, or a JSON string holding one,
// as some models send), strictly: unknown keys are refused.
func ParseType(raw []byte) (*Type, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, Error("the definition is not valid JSON")
		}
		raw = []byte(s)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var t Type
	if err := dec.Decode(&t); err != nil {
		return nil, errorf("the definition does not match the schema: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	if dec.More() {
		return nil, Error("the definition has data after the object")
	}
	return &t, nil
}

// ParseTypeTOML decodes a definition from TOML, strictly.
func ParseTypeTOML(b []byte) (*Type, error) {
	var t Type
	md, err := toml.Decode(string(b), &t)
	if err != nil {
		return nil, err
	}
	if und := md.Undecoded(); len(und) > 0 {
		return nil, fmt.Errorf("unknown keys %v", und)
	}
	return &t, nil
}

// Validate checks a definition and fills in the defaults (labels, columns, the chart
// aggregation and the summary).
func (t *Type) Validate() error {
	if !nameRe.MatchString(t.Name) {
		return errorf("name %q: 2 to 40 characters a-z, 0-9 and _, starting with a letter", t.Name)
	}
	if slices.Contains(reservedNames, t.Name) {
		return errorf("name %q is reserved", t.Name)
	}
	t.Title = strings.TrimSpace(t.Title)
	if t.Title == "" || utf8.RuneCountInString(t.Title) > 80 {
		return Error("title: 1 to 80 characters")
	}
	if utf8.RuneCountInString(t.Icon) > 8 {
		return Error("icon: at most 8 characters")
	}
	if utf8.RuneCountInString(t.Description) > 500 {
		return Error("description: at most 500 characters")
	}
	if len(t.Fields) == 0 {
		return Error("fields: at least one field")
	}
	if err := validateFields(t.Fields, "", 1); err != nil {
		return err
	}
	if len(t.Views.Columns) == 0 {
		for _, f := range t.Fields {
			t.Views.Columns = append(t.Views.Columns, f.Key)
		}
	}
	seen := map[string]bool{}
	for _, c := range t.Views.Columns {
		if t.field(c) == nil {
			return errorf("views.columns: %q is not a top-level field", c)
		}
		if seen[c] {
			return errorf("views.columns: %q twice", c)
		}
		seen[c] = true
	}
	if ch := t.Views.Chart; ch != nil {
		if len(ch.Fields) == 0 || len(ch.Fields) > 4 {
			return Error("views.chart.fields: 1 to 4 fields")
		}
		for _, k := range ch.Fields {
			if f := t.field(k); f == nil || !isNumeric(f.Type) {
				return errorf("views.chart.fields: %q is not a top-level number, integer or duration field", k)
			}
		}
		if ch.Agg == "" {
			ch.Agg = "avg"
		}
		if !slices.Contains(aggFns, ch.Agg) {
			return errorf("views.chart.agg: one of %s", strings.Join(aggFns, ", "))
		}
	}
	if strings.TrimSpace(t.Summary) == "" {
		t.Summary = t.defaultSummary()
	}
	if utf8.RuneCountInString(t.Summary) > maxSummary {
		return errorf("summary: at most %d characters", maxSummary)
	}
	if _, err := t.parseSummary(); err != nil {
		return err
	}
	return nil
}

func validateFields(fs []Field, path string, depth int) error {
	if depth > maxDepth {
		return errorf("%s: at most %d levels of nesting", strings.TrimSuffix(path, "."), maxDepth)
	}
	if len(fs) > maxFields {
		return errorf("%sfields: at most %d", path, maxFields)
	}
	seen := map[string]bool{}
	for i := range fs {
		f := &fs[i]
		at := fmt.Sprintf("%sfields[%d]", path, i)
		if !keyRe.MatchString(f.Key) {
			return errorf("%s: key %q: 1 to 40 characters a-z, 0-9 and _, starting with a letter", at, f.Key)
		}
		at = path + f.Key
		if seen[f.Key] {
			return errorf("%s: the key is used twice", at)
		}
		seen[f.Key] = true
		f.Label = strings.TrimSpace(f.Label)
		if f.Label == "" {
			f.Label = f.Key
		}
		if utf8.RuneCountInString(f.Label) > 80 || utf8.RuneCountInString(f.Description) > 300 {
			return errorf("%s: label at most 80, description at most 300 characters", at)
		}
		if !slices.Contains(fieldTypes, f.Type) {
			return errorf("%s: type %q: one of %s", at, f.Type, strings.Join(fieldTypes, ", "))
		}
		elem := f.Type // the type the unit, values and range apply to
		switch f.Type {
		case TList:
			switch {
			case f.Of != "" && len(f.Fields) > 0:
				return errorf("%s: a list has either of (a scalar type) or fields (objects), not both", at)
			case f.Of != "":
				if !isScalar(f.Of) {
					return errorf("%s: of %q: a scalar type (%s)", at, f.Of, "number, integer, text, bool, enum, date, time, duration")
				}
				elem = f.Of
			case len(f.Fields) > 0:
				if err := validateFields(f.Fields, at+".", depth+1); err != nil {
					return err
				}
				elem = TObject
			default:
				return errorf("%s: a list needs of (a scalar type) or fields (objects)", at)
			}
		case TObject:
			if f.Of != "" {
				return errorf("%s: of is for lists", at)
			}
			if len(f.Fields) == 0 {
				return errorf("%s: an object needs fields", at)
			}
			if err := validateFields(f.Fields, at+".", depth+1); err != nil {
				return err
			}
		default:
			if f.Of != "" || len(f.Fields) > 0 {
				return errorf("%s: of and fields are for lists and objects", at)
			}
		}
		if elem == TEnum {
			if len(f.Values) == 0 || len(f.Values) > maxEnumValues {
				return errorf("%s: an enum needs 1 to %d values", at, maxEnumValues)
			}
			vs := map[string]bool{}
			for _, v := range f.Values {
				if strings.TrimSpace(v) == "" || utf8.RuneCountInString(v) > 60 || vs[v] {
					return errorf("%s: enum values must be distinct, non-empty and at most 60 characters", at)
				}
				vs[v] = true
			}
		} else if len(f.Values) > 0 {
			return errorf("%s: values are for enums", at)
		}
		if f.Unit != "" && elem != TNumber && elem != TInteger {
			return errorf("%s: unit is for numbers and integers", at)
		}
		if utf8.RuneCountInString(f.Unit) > 16 {
			return errorf("%s: unit at most 16 characters", at)
		}
		if f.Min != nil || f.Max != nil {
			if !isNumeric(elem) {
				return errorf("%s: min and max are for numbers, integers and durations", at)
			}
			for _, p := range []*float64{f.Min, f.Max} {
				if p != nil && (math.IsNaN(*p) || math.IsInf(*p, 0)) {
					return errorf("%s: min and max must be finite", at)
				}
			}
			if f.Min != nil && f.Max != nil && *f.Min > *f.Max {
				return errorf("%s: min is greater than max", at)
			}
		}
	}
	return nil
}

func (t *Type) field(key string) *Field {
	for i := range t.Fields {
		if t.Fields[i].Key == key {
			return &t.Fields[i]
		}
	}
	return nil
}

// defaultSummary shows the first three top-level scalar fields.
func (t *Type) defaultSummary() string {
	var parts []string
	for _, f := range t.Fields {
		if !isScalar(f.Type) || len(parts) == 3 {
			continue
		}
		p := "{" + f.Key + "}"
		if f.Unit != "" {
			p += " " + escapeLit(f.Unit)
		}
		if len(parts) > 0 {
			p = " · " + p
		}
		parts = append(parts, "["+p+"]")
	}
	if len(parts) == 0 {
		return escapeLit(t.Title)
	}
	return strings.Join(parts, "")
}

func escapeLit(s string) string {
	return strings.NewReplacer(`\`, `\\`, `{`, `\{`, `}`, `\}`, `[`, `\[`, `]`, `\]`).Replace(s)
}

// CheckChange refuses a change of a type that has records unless every existing field
// keeps its key and type (enum values may only grow) and new fields are optional.
func CheckChange(old, new *Type) error {
	return checkFieldsChange(old.Fields, new.Fields, "")
}

func checkFieldsChange(old, new []Field, path string) error {
	byKey := map[string]*Field{}
	for i := range new {
		byKey[new[i].Key] = &new[i]
	}
	have := map[string]bool{}
	for _, o := range old {
		have[o.Key] = true
		at := path + o.Key
		n := byKey[o.Key]
		if n == nil {
			return errorf("the type has records: field %s cannot be removed", at)
		}
		if n.Type != o.Type || n.Of != o.Of {
			return errorf("the type has records: field %s cannot change its type", at)
		}
		for _, v := range o.Values {
			if !slices.Contains(n.Values, v) {
				return errorf("the type has records: field %s cannot drop the enum value %q", at, v)
			}
		}
		if err := checkFieldsChange(o.Fields, n.Fields, at+"."); err != nil {
			return err
		}
	}
	for _, n := range new {
		if !have[n.Key] && n.Required {
			return errorf("the type has records: the new field %s%s cannot be required", path, n.Key)
		}
	}
	return nil
}

// --- built-in types

//go:embed builtin/*.toml
var builtinFS embed.FS

var builtins = loadBuiltins()

func loadBuiltins() []*Type {
	names, err := fs.Glob(builtinFS, "builtin/*.toml")
	if err != nil {
		panic(err)
	}
	sort.Strings(names)
	var out []*Type
	for _, n := range names {
		b, _ := builtinFS.ReadFile(n)
		t, err := ParseTypeTOML(b)
		if err != nil {
			panic(fmt.Sprintf("records: %s: %v", n, err))
		}
		if err := t.Validate(); err != nil {
			panic(fmt.Sprintf("records: %s: %v", n, err))
		}
		if "builtin/"+t.Name+".toml" != n {
			panic(fmt.Sprintf("records: %s defines %q", n, t.Name))
		}
		t.Builtin = true
		out = append(out, t)
	}
	return out
}

// Builtins are the built-in types, by name. The slice is shared; do not modify it.
func Builtins() []*Type { return builtins }

// Builtin returns the built-in type of that name, or nil.
func Builtin(name string) *Type {
	for _, t := range builtins {
		if t.Name == name {
			return t
		}
	}
	return nil
}
