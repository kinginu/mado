package kb

import (
	"cmp"
	"context"
	"database/sql"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Header properties as data and live page lists (DESIGN §41.6): the header's dl is
// indexed in kb_refs (kind property, section "", ref the name, title the value) at every
// save, so a folder listing or a data-pages embed reads statuses without parsing pages.

// RefProperty is the kb_refs kind of a header property.
const RefProperty = "property"

// propValueMax caps an indexed property value; the page keeps the whole text.
const propValueMax = 200

// headerPropRefs reads the header's dt/dd pairs as property refs (empty values skipped).
func headerPropRefs(h *html.Node) []Ref {
	var out []Ref
	for _, dl := range elems(h) {
		if !isEl(dl, "dl") {
			continue
		}
		key := ""
		for _, x := range elems(dl) {
			switch {
			case isEl(x, "dt"):
				key = collapse(norm(rawText(x)))
			case isEl(x, "dd") && key != "":
				v := collapse(norm(rawText(x)))
				if r := []rune(v); len(r) > propValueMax {
					v = string(r[:propValueMax])
				}
				if v != "" {
					out = append(out, Ref{Kind: RefProperty, Ref: key, Title: v})
				}
				key = ""
			}
		}
	}
	return out
}

// HeaderProps reads a stored page's header properties (name → text).
func HeaderProps(src string) map[string]string {
	out := map[string]string{}
	_, art, err := parseLenient(src)
	if err != nil {
		return out
	}
	for _, h := range elems(art) {
		if isEl(h, "header") {
			for _, r := range headerPropRefs(h) {
				if _, ok := out[r.Ref]; !ok {
					out[r.Ref] = r.Title
				}
			}
			break
		}
	}
	return out
}

// PageProps maps the pages under prefix ("" = all) to their header properties.
func (s *Store) PageProps(ctx context.Context, user, prefix string) (map[string]map[string]string, error) {
	q := `SELECT r.page_id, r.ref, r.title FROM kb_refs r JOIN kb_pages p ON p.user_id=r.user_id AND p.id=r.page_id
		WHERE r.user_id=? AND r.kind=? AND r.section_id=''`
	args := []any{user, RefProperty}
	if prefix = strings.TrimSuffix(prefix, "/"); prefix != "" {
		q += ` AND (p.path=? OR p.path LIKE ? ESCAPE '\')`
		args = append(args, prefix, likeEscape(prefix)+"/%")
	}
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]string{}
	for rows.Next() {
		var id, k, v string
		if err := rows.Scan(&id, &k, &v); err != nil {
			return nil, err
		}
		if out[id] == nil {
			out[id] = map[string]string{}
		}
		out[id][k] = v
	}
	return out, rows.Err()
}

// BackfillPropertyRefs indexes the header properties of pages saved before they were
// indexed; it returns how many pages it filled. Pages already indexed are skipped.
func (s *Store) BackfillPropertyRefs(ctx context.Context) (int, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT p.user_id, p.id, p.html FROM kb_pages p WHERE p.html LIKE '%<dt%'
		AND NOT EXISTS (SELECT 1 FROM kb_refs r WHERE r.user_id=p.user_id AND r.page_id=p.id AND r.kind=?)`, RefProperty)
	if err != nil {
		return 0, err
	}
	type pg struct{ user, id, html string }
	var todo []pg
	for rows.Next() {
		var p pg
		if err := rows.Scan(&p.user, &p.id, &p.html); err != nil {
			rows.Close()
			return 0, err
		}
		todo = append(todo, p)
	}
	rows.Close()
	n := 0
	err = s.tx(ctx, func(tx *sql.Tx) error {
		for _, p := range todo {
			props := HeaderProps(p.html)
			for k, v := range props {
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO kb_refs(user_id, page_id, section_id, kind, ref, title) VALUES(?,?,'',?,?,?)`,
					p.user, p.id, RefProperty, k, v); err != nil {
					return err
				}
			}
			if len(props) > 0 {
				n++
			}
		}
		return nil
	})
	return n, err
}

// --- editing the header

// HeaderEdit changes a page's header: the title, properties (nil or "" removes one; the
// value is the dd's inline HTML, so record:N links work) and the article's data-basis.
type HeaderEdit struct {
	Title *string
	Props map[string]*string
	Basis *string // "" removes
}

// SetHeader applies e to a page; properties follow order (the page type's list), any
// other kept property after them. The result is canonical and unchecked.
func SetHeader(src string, order []string, e HeaderEdit) (string, error) {
	nodes, art, err := parseLenient(src)
	if err != nil {
		return "", err
	}
	if e.Basis != nil {
		if *e.Basis != "" && !validBasis(*e.Basis) {
			return "", errorf("basis %q: settled, observed, hypothesis or \"\"", *e.Basis)
		}
		var as []html.Attribute
		for _, a := range art.Attr {
			if a.Key != "data-basis" {
				as = append(as, a)
			}
		}
		if *e.Basis != "" {
			as = append(as, html.Attribute{Key: "data-basis", Val: *e.Basis})
		}
		art.Attr = as
	}
	var header *html.Node
	if es := elems(art); len(es) > 0 && isEl(es[0], "header") {
		header = es[0]
	} else {
		header = &html.Node{Type: html.ElementNode, Data: "header", DataAtom: atom.Header}
		art.InsertBefore(header, art.FirstChild)
		art.InsertBefore(&html.Node{Type: html.TextNode, Data: "\n"}, header)
	}
	var h1 *html.Node
	type pair struct {
		key string
		dd  *html.Node
	}
	var pairs []pair
	for _, x := range elems(header) {
		switch {
		case isEl(x, "h1") && h1 == nil:
			h1 = x
		case isEl(x, "dl"):
			key := ""
			for _, y := range elems(x) {
				if isEl(y, "dt") {
					key = collapse(norm(rawText(y)))
				} else if isEl(y, "dd") && key != "" {
					pairs = append(pairs, pair{key, y})
					key = ""
				}
			}
		}
	}
	if h1 == nil {
		h1 = &html.Node{Type: html.ElementNode, Data: "h1", DataAtom: atom.H1}
	}
	if e.Title != nil {
		t := collapse(*e.Title)
		if t == "" || utf8.RuneCountInString(t) > 200 {
			return "", errorf("title: 1 to 200 characters")
		}
		for c := h1.FirstChild; c != nil; c = h1.FirstChild {
			h1.RemoveChild(c)
		}
		h1.AppendChild(&html.Node{Type: html.TextNode, Data: t})
	}
	for k, v := range e.Props {
		k = strings.TrimSpace(k)
		i := slices.IndexFunc(pairs, func(p pair) bool { return p.key == k })
		if v == nil || strings.TrimSpace(*v) == "" {
			if i >= 0 {
				pairs = slices.Delete(pairs, i, i+1)
			}
			continue
		}
		dd := &html.Node{Type: html.ElementNode, Data: "dd", DataAtom: atom.Dd}
		kids, err := html.ParseFragment(strings.NewReader(strings.TrimSpace(*v)), &html.Node{Type: html.ElementNode, Data: "dd", DataAtom: atom.Dd})
		if err != nil {
			return "", errorf("property %s: %v", k, err)
		}
		for _, c := range kids {
			dd.AppendChild(c)
		}
		if i >= 0 {
			pairs[i].dd = dd
		} else {
			pairs = append(pairs, pair{k, dd})
		}
	}
	rank := func(k string) int {
		if i := slices.Index(order, k); i >= 0 {
			return i
		}
		return len(order)
	}
	slices.SortStableFunc(pairs, func(a, b pair) int { return cmp.Compare(rank(a.key), rank(b.key)) })
	for c := header.FirstChild; c != nil; c = header.FirstChild {
		header.RemoveChild(c)
	}
	text := func(s string) *html.Node { return &html.Node{Type: html.TextNode, Data: s} }
	header.AppendChild(text("\n  "))
	header.AppendChild(h1)
	if len(pairs) > 0 {
		dl := &html.Node{Type: html.ElementNode, Data: "dl", DataAtom: atom.Dl}
		for _, p := range pairs {
			if p.dd.Parent != nil {
				p.dd.Parent.RemoveChild(p.dd)
			}
			dt := &html.Node{Type: html.ElementNode, Data: "dt", DataAtom: atom.Dt}
			dt.AppendChild(text(p.key))
			dl.AppendChild(text("\n    "))
			dl.AppendChild(dt)
			dl.AppendChild(p.dd)
		}
		dl.AppendChild(text("\n  "))
		header.AppendChild(text("\n  "))
		header.AppendChild(dl)
	}
	header.AppendChild(text("\n"))
	return canonicalOf(nodes), nil
}

// --- the data-pages embed

// PageListKeys are the columns and sort keys of a page list; the property ones name
// header properties of the page types.
var PageListKeys = []string{"title", "type", "status", "period", "date", "updated", "folder"}

// pageListProps maps the property keys to the header properties they read.
var pageListProps = map[string]string{"status": "状態", "period": "期間", "date": "日付"}

// PageListDefaultCols are the columns of an embed without cols.
var PageListDefaultCols = []string{"title", "type", "status", "updated"}

// MaxPageListRows caps a page list; the default is 200.
const (
	MaxPageListRows     = 500
	pageListDefaultRows = 200
)

// PagesRef is a parsed data-pages reference: FOLDER[?query].
type PagesRef struct {
	Folder    string // "." the page's own folder, "./x" below it, else a folder path
	Types     []string
	Sort      string
	Desc      bool
	Cols      []string
	Recursive bool
	Limit     int
}

// ParsePagesRef parses a data-pages reference; the error says what is wrong.
func ParsePagesRef(ref string) (PagesRef, error) {
	var r PagesRef
	if len(ref) > 600 {
		return r, errorf("at most 600 characters")
	}
	head, query, _ := strings.Cut(ref, "?")
	r.Folder = head
	switch {
	case head == "" || head == ".":
		r.Folder = "."
	case strings.HasPrefix(head, "./"):
		if err := CheckPath(head[2:]); err != nil {
			return r, errorf("folder: a path below the page's folder")
		}
	default:
		if err := CheckPath(head); err != nil {
			return r, errorf("folder: . (the page's own), ./SUB or a folder path")
		}
	}
	if query == "" {
		return r, nil
	}
	seen := map[string]bool{}
	for _, p := range strings.Split(query, "&") {
		k, v, ok := strings.Cut(p, "=")
		if !ok || v == "" || seen[k] {
			return r, errorf("query part %q: key=value, each key once", p)
		}
		seen[k] = true
		switch k {
		case "type":
			for _, t := range strings.Split(v, ",") {
				if _, ok := LookupPageType(t); !ok {
					return r, errorf("type: page types separated by commas (%s)", strings.Join(pageTypes.order, ", "))
				}
				r.Types = append(r.Types, t)
			}
		case "sort":
			r.Desc = strings.HasPrefix(v, "-")
			r.Sort = strings.TrimPrefix(v, "-")
			if !slices.Contains(PageListKeys, r.Sort) {
				return r, errorf("sort: one of %s, - first for descending", strings.Join(PageListKeys, ", "))
			}
		case "cols":
			for _, c := range strings.Split(v, ",") {
				if !slices.Contains(PageListKeys, c) {
					return r, errorf("cols: keys separated by commas (%s)", strings.Join(PageListKeys, ", "))
				}
				r.Cols = append(r.Cols, c)
			}
		case "recursive":
			if v != "0" && v != "1" {
				return r, errorf("recursive: 1 or 0")
			}
			r.Recursive = v == "1"
		case "limit":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > MaxPageListRows {
				return r, errorf("limit: 1 to %d", MaxPageListRows)
			}
			r.Limit = n
		default:
			return r, errorf("query key %q: type, sort, cols, recursive or limit", k)
		}
	}
	return r, nil
}

// checkPagesRef is the checker's attribute rule for data-pages.
func checkPagesRef(v string) string {
	if _, err := ParsePagesRef(v); err != nil {
		return "a page list reference: " + err.Error()
	}
	return ""
}

// FolderFor resolves the reference's folder for a page at pagePath.
func (r PagesRef) FolderFor(pagePath string) string {
	dir := path.Dir(pagePath)
	if dir == "." {
		dir = ""
	}
	switch {
	case r.Folder == ".":
		return dir
	case strings.HasPrefix(r.Folder, "./"):
		return strings.TrimPrefix(dir+"/"+r.Folder[2:], "/")
	}
	return r.Folder
}

// PageListRow is one page of a list.
type PageListRow struct {
	ID      string            `json:"id"`
	Title   string            `json:"title"`
	Type    string            `json:"type"`
	Path    string            `json:"path"`
	Label   string            `json:"label"`
	Updated int64             `json:"updated_at"`
	Props   map[string]string `json:"props,omitempty"`
}

// Cell is the row's text for a key; folder is relative to base.
func (r PageListRow) Cell(key, base string) string {
	switch key {
	case "title":
		return r.Title
	case "type":
		return r.Type
	case "updated":
		return time.UnixMilli(r.Updated).Format("2006-01-02")
	case "folder":
		dir := path.Dir(r.Path)
		if dir == "." {
			dir = ""
		}
		return strings.TrimPrefix(strings.TrimPrefix(dir, base), "/")
	}
	return r.Props[pageListProps[key]]
}

// PageList is a data-pages embed resolved: the rows after the caller's access filter.
type PageList struct {
	Ref    string        `json:"ref"`
	Folder string        `json:"folder"`
	Keys   []string      `json:"keys"`
	Rows   []PageListRow `json:"rows"`
	Total  int           `json:"total"`
	More   bool          `json:"more,omitempty"`
	Error  string        `json:"error,omitempty"`
	limit  int
}

// PageList resolves ref for the page self: every matching page but self, sorted, not
// yet capped (Cap does that after the caller's access filter).
func (s *Store) PageList(ctx context.Context, user string, self *Page, ref string) PageList {
	out := PageList{Ref: ref, Keys: []string{}, Rows: []PageListRow{}}
	r, err := ParsePagesRef(ref)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	out.Folder = r.FolderFor(self.Path)
	out.Keys = r.Cols
	if len(out.Keys) == 0 {
		out.Keys = PageListDefaultCols
	}
	out.limit = cmp.Or(r.Limit, pageListDefaultRows)
	pages, err := s.Pages(ctx, user, out.Folder)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	props, err := s.PageProps(ctx, user, out.Folder)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	for _, p := range pages {
		dir := path.Dir(p.Path)
		if dir == "." {
			dir = ""
		}
		under := out.Folder == "" || strings.HasPrefix(dir+"/", out.Folder+"/")
		if p.ID == self.ID || !under || !r.Recursive && dir != out.Folder || len(r.Types) > 0 && !slices.Contains(r.Types, p.Type) {
			continue
		}
		out.Rows = append(out.Rows, PageListRow{ID: p.ID, Title: p.Title, Type: p.Type, Path: p.Path, Label: p.Label, Updated: p.UpdatedAt, Props: props[p.ID]})
	}
	slices.SortStableFunc(out.Rows, func(a, b PageListRow) int { return ComparePaths(a.Path, b.Path) })
	if r.Sort != "" {
		slices.SortStableFunc(out.Rows, func(a, b PageListRow) int {
			if r.Sort == "updated" {
				if r.Desc {
					return cmp.Compare(b.Updated, a.Updated)
				}
				return cmp.Compare(a.Updated, b.Updated)
			}
			x, y := a.Cell(r.Sort, out.Folder), b.Cell(r.Sort, out.Folder)
			if (x == "") != (y == "") { // empty cells last either way
				return cmp.Compare(len(y), len(x))
			}
			if r.Desc {
				return compareNatural(y, x)
			}
			return compareNatural(x, y)
		})
	}
	return out
}

// Cap sets the total and keeps the first rows up to the reference's limit.
func (l *PageList) Cap() {
	l.Total = len(l.Rows)
	if n := cmp.Or(l.limit, pageListDefaultRows); len(l.Rows) > n {
		l.Rows, l.More = l.Rows[:n], true
	}
}
