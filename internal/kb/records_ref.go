package kb

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// A record embed's reference (docs/page-vocabulary.md, "Records"): a record id, or
// type:NAME[@FROM..TO] with an optional query after "?" that makes it a live table.

// RecordFilter keeps the records whose top-level field equals (or, with Not, differs
// from) one of Values, compared as text.
type RecordFilter struct {
	Key    string
	Not    bool
	Values []string
}

// RecordRef is a parsed embed reference.
type RecordRef struct {
	ID       int64 // a single record; 0 for a type
	Type     string
	From, To string // local dates, inclusive; "" = open
	// Project is a project page id; "*" means every project. "" leaves the default:
	// the page's own project for a project-scoped type, else no filter.
	Project string
	Sort    string // a top-level field or "date"; "" = newest first
	Desc    bool
	Cols    []string
	Limit   int // 0 = the default
	Filters []RecordFilter
	Query   bool   // the reference has a query part
	View    string // "map" shows the rows as pins; "" (or view=table) a table
}

// MaxRecordRefRows caps a type embed's rows.
const MaxRecordRefRows = 500

var (
	recordIDRe    = regexp.MustCompile(`^[1-9][0-9]{0,17}$`)
	recordTypeRe  = regexp.MustCompile(`^type:([a-z][a-z0-9_]{1,39})(@(\d{4}-\d{2}-\d{2})\.\.(\d{4}-\d{2}-\d{2}))?$`)
	recordKeyRe   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	recordValueRe = regexp.MustCompile(`^[^\s&,=<>"']{1,100}$`)
)

// ParseRecordRef parses an embed reference; the error says what is wrong.
func ParseRecordRef(ref string) (RecordRef, error) {
	var r RecordRef
	if len(ref) > 600 {
		return r, fmt.Errorf("at most 600 characters")
	}
	if recordIDRe.MatchString(ref) {
		r.ID, _ = strconv.ParseInt(ref, 10, 64)
		return r, nil
	}
	head, query, hasQuery := strings.Cut(ref, "?")
	m := recordTypeRe.FindStringSubmatch(head)
	if m == nil {
		return r, fmt.Errorf("a record id or type:NAME[@YYYY-MM-DD..YYYY-MM-DD][?query]")
	}
	r.Type, r.From, r.To = m[1], m[3], m[4]
	if !hasQuery {
		return r, nil
	}
	r.Query = true
	seen := map[string]bool{}
	for _, p := range strings.Split(query, "&") {
		k, v, ok := strings.Cut(p, "=")
		not := strings.HasSuffix(k, "!")
		k = strings.TrimSuffix(k, "!")
		if !ok || v == "" || !recordKeyRe.MatchString(k) {
			return r, fmt.Errorf("query part %q: key=value", p)
		}
		if seen[k] {
			return r, fmt.Errorf("query key %q twice", k)
		}
		seen[k] = true
		special := k == "project" || k == "sort" || k == "cols" || k == "limit" || k == "view"
		if not && special {
			return r, fmt.Errorf("%s does not take !=", k)
		}
		switch k {
		case "project":
			if v != "*" && !slugRe.MatchString(v) {
				return r, fmt.Errorf("project: a project page id or *")
			}
			r.Project = v
		case "sort":
			r.Desc = strings.HasPrefix(v, "-")
			r.Sort = strings.TrimPrefix(v, "-")
			if !recordKeyRe.MatchString(r.Sort) {
				return r, fmt.Errorf("sort: a field key, - first for descending")
			}
		case "cols":
			for _, c := range strings.Split(v, ",") {
				if !recordKeyRe.MatchString(c) {
					return r, fmt.Errorf("cols: field keys separated by commas")
				}
				r.Cols = append(r.Cols, c)
			}
		case "limit":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > MaxRecordRefRows {
				return r, fmt.Errorf("limit: 1 to %d", MaxRecordRefRows)
			}
			r.Limit = n
		case "view":
			if v != "table" && v != "map" {
				return r, fmt.Errorf("view: table or map")
			}
			if v == "map" {
				r.View = v
			}
		default:
			f := RecordFilter{Key: k, Not: not}
			for _, x := range strings.Split(v, ",") {
				if !recordValueRe.MatchString(x) {
					return r, fmt.Errorf("%s: values separated by commas, without spaces, quotes or & = < >", k)
				}
				f.Values = append(f.Values, x)
			}
			r.Filters = append(r.Filters, f)
		}
	}
	return r, nil
}

// checkRecordRef is the checker's attribute rule for data-record; the older plain form
// stays valid (an unresolved one is the record-unknown warning).
func checkRecordRef(v string) string {
	if recordRefRe.MatchString(v) {
		return ""
	}
	if _, err := ParseRecordRef(v); err != nil {
		return "a record reference: " + err.Error()
	}
	return ""
}
