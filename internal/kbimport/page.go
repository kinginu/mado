// Package kbimport converts existing material (an Obsidian vault, LaTeX lecture notes)
// into knowledge pages in the vocabulary of docs/page-vocabulary.md (DESIGN §33.20).
// The conversion is mechanical: faithful structure, provenance marked as imported,
// every page checked by the real checker before it is stored.
package kbimport

import (
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Page is one page to import: its identity, header and sections. Block HTML may hold
// link placeholders (see Link) that are resolved when the page is rendered.
type Page struct {
	Key   string // stable source key (vault-relative path, book/chapter/section)
	File  string // source file for the report
	ID    string
	Path  string
	Title string // plain text
	Type  string
	Label string
	Item  string // the article's data-item
	Props [][2]string
	Secs  []*Sec // top-level sections in document order (summary, checkpoints, parts, sources …)

	Attach   []*Attachment
	Links    []*Link
	Rewrite  bool     // 概要/要点 were generated and need a real rewrite
	NeedDesc []string // figures whose description was generated (an image figure from a vault)
	SrcHash  string

	anchors map[string]string // normalised heading or block id -> section id
	ids     map[string]bool
}

// Sec is one section. Raw, when set, is stored outer HTML kept as it is.
type Sec struct {
	ID, Role string
	Heading  string // inline HTML
	Items    []string
	Blocks   []*Block
	Kids     []*Sec
	Raw      string
	Line     int
}

// Block is one block element (or one li of a list-shaped section) with its source for
// the fallback.
type Block struct {
	Kind string // p, list, li, pre, table, aside, math, figure, dl, attach
	HTML string
	Src  string
	File string
	Line int
	Sub  *Sec // a nested section at this point of the parent (Kind "sec")
}

// subs are the nested sections: those placed among the blocks, then Kids.
func (s *Sec) subs() []*Sec {
	var out []*Sec
	for _, b := range s.Blocks {
		if b.Sub != nil {
			out = append(out, b.Sub)
		}
	}
	return append(out, s.Kids...)
}

// Attachment is a file stored with the page.
type Attachment struct {
	Name string
	Mime string
	Data []byte
}

// Link is a page link resolved after every page has its id: Target names a page in the
// import set (a wikilink name or a LaTeX label), Anchor a heading or block in it.
type Link struct {
	Target, Anchor string
	Text           string // inline HTML
	File           string
	Line           int
	href           string // resolved
	missing        bool
}

const (
	phOpen  = ''
	phClose = ''
)

// AddLink registers a pending link and returns its placeholder.
func (p *Page) AddLink(l *Link) string {
	p.Links = append(p.Links, l)
	return string(phOpen) + strconv.Itoa(len(p.Links)-1) + string(phClose)
}

// Esc escapes text for element content (only & and < are required; > too for safety).
func Esc(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// EscAttr escapes an attribute value.
func EscAttr(s string) string { return html.EscapeString(s) }

// NewSec makes a section with a unique id in the page.
func (p *Page) NewSec(id, role, heading string, line int) *Sec {
	return &Sec{ID: p.UniqueID(id), Role: role, Heading: heading, Line: line}
}

// UniqueID returns id, or id-2, id-3 … when taken in this page.
func (p *Page) UniqueID(id string) string {
	if p.ids == nil {
		p.ids = map[string]bool{}
	}
	base := id
	for i := 2; p.ids[id]; i++ {
		id = fmt.Sprintf("%s-%d", base, i)
	}
	p.ids[id] = true
	return id
}

// Anchor records that a heading or block reference points at a section.
func (p *Page) Anchor(key, sec string) {
	if p.anchors == nil {
		p.anchors = map[string]string{}
	}
	k := normKey(key)
	if _, ok := p.anchors[k]; !ok {
		p.anchors[k] = sec
	}
}

// SectionFor finds the section a heading or block reference names.
func (p *Page) SectionFor(key string) (string, bool) {
	s, ok := p.anchors[normKey(key)]
	return s, ok
}

func normKey(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// Find returns the section with id, searching nested sections.
func (p *Page) Find(id string) *Sec {
	var walk func([]*Sec) *Sec
	walk = func(ss []*Sec) *Sec {
		for _, s := range ss {
			if s.ID == id {
				return s
			}
			if f := walk(s.subs()); f != nil {
				return f
			}
		}
		return nil
	}
	return walk(p.Secs)
}

// SectionCount counts sections including nested ones.
func (p *Page) SectionCount() int {
	n := 0
	var walk func([]*Sec)
	walk = func(ss []*Sec) {
		for _, s := range ss {
			n++
			walk(s.subs())
		}
	}
	walk(p.Secs)
	return n
}

// span is the line range of one block in the rendered page.
type span struct {
	from, to int
	b        *Block
	sec      *Sec
}

// render writes the page; spans map lines back to blocks for the fallback.
func (p *Page) render() (string, []span) {
	var w lineWriter
	w.s("<article data-type=\"" + EscAttr(p.Type) + "\"")
	if p.Item != "" {
		w.s(" data-item=\"" + EscAttr(p.Item) + "\"")
	}
	w.s(">\n<header>\n  <h1>" + Esc(p.Title) + "</h1>\n")
	if len(p.Props) > 0 {
		w.s("  <dl>\n")
		for _, kv := range p.Props {
			w.s("    <dt>" + Esc(kv[0]) + "</dt><dd>" + Esc(kv[1]) + "</dd>\n")
		}
		w.s("  </dl>\n")
	}
	w.s("</header>\n")
	var spans []span
	var sec func(s *Sec, depth int)
	sec = func(s *Sec, depth int) {
		ind := strings.Repeat("  ", depth)
		w.s("\n")
		if s.Raw != "" {
			w.s(ind + s.Raw + "\n")
			return
		}
		h := "h2"
		if depth > 0 {
			h = "h3"
		}
		w.s(ind + "<section id=\"" + s.ID + "\" data-role=\"" + s.Role + "\"")
		if len(s.Items) > 0 {
			w.s(" data-item=\"" + EscAttr(strings.Join(s.Items, " ")) + "\"")
		}
		w.s(">\n" + ind + "  <" + h + ">" + p.resolve(s.Heading) + "</" + h + ">\n")
		list := s.Role == "checkpoints" || s.Role == "sources" || s.Role == "references"
		if list && len(s.Blocks) > 0 {
			w.s(ind + "  <ul>\n")
		}
		for _, b := range s.Blocks {
			if b.Sub != nil {
				sec(b.Sub, depth+1)
				continue
			}
			from := w.line
			pad := ind + "  "
			if list {
				pad += "  "
			}
			w.s(pad + p.resolve(b.HTML) + "\n")
			spans = append(spans, span{from: from, to: w.line - 1, b: b, sec: s})
		}
		if list && len(s.Blocks) > 0 {
			w.s(ind + "  </ul>\n")
		}
		for _, k := range s.Kids {
			sec(k, depth+1)
		}
		w.s(ind + "</section>\n")
	}
	for _, s := range p.Secs {
		sec(s, 0)
	}
	w.s("</article>\n")
	return w.b.String(), spans
}

// resolve replaces link placeholders by links or by their text with a marker.
func (p *Page) resolve(s string) string {
	if !strings.ContainsRune(s, phOpen) {
		return s
	}
	var b strings.Builder
	for {
		i := strings.IndexRune(s, phOpen)
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		j := strings.IndexRune(s[i:], phClose)
		if j < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		n, _ := strconv.Atoi(s[i+utf8.RuneLen(phOpen) : i+j])
		if n >= 0 && n < len(p.Links) {
			l := p.Links[n]
			if l.href != "" {
				b.WriteString(`<a href="` + EscAttr(l.href) + `">` + l.Text + `</a>`)
			} else {
				b.WriteString(l.Text + "［未解決］")
			}
		}
		s = s[i+j+utf8.RuneLen(phClose):]
	}
}

type lineWriter struct {
	b    strings.Builder
	line int // the current line, 1-based
}

func (w *lineWriter) s(t string) {
	if w.line == 0 {
		w.line = 1
	}
	w.b.WriteString(t)
	w.line += strings.Count(t, "\n")
}

// --- small HTML builders

// P wraps inline HTML in a paragraph.
func P(inline string) string { return "<p>" + inline + "</p>" }

// Pre is a code block without a language.
func Pre(code string) string { return PreLang(code, "") }

var codeLangRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+#-]{0,23}$`)

// CodeLang normalises a language name for data-lang ("" when it does not fit): lower
// case, listings' dialects ([x86masm]Assembler) as one word.
func CodeLang(lang string) string {
	l := strings.ToLower(strings.TrimSpace(strings.Trim(strings.TrimSpace(lang), "{}")))
	if m := regexp.MustCompile(`^\[([^\]]*)\]\s*(.*)$`).FindStringSubmatch(l); m != nil {
		switch {
		case m[2] == "assembler" && strings.HasSuffix(m[1], "masm"):
			l = strings.TrimSuffix(m[1], "masm") + "asm"
		case m[2] == "assembler":
			l = m[1] + "-asm"
		default:
			l = m[2]
		}
	}
	l = strings.ReplaceAll(l, " ", "-")
	if !codeLangRe.MatchString(l) {
		return ""
	}
	return l
}

// PreLang is a code block whose code carries data-lang (an already normalised name).
func PreLang(code, lang string) string {
	open := "<pre><code>"
	if lang != "" {
		open = `<pre><code data-lang="` + lang + `">`
	}
	return open + Esc(strings.TrimRight(code, "\n")) + "</code></pre>"
}

// MathInline and MathBlock keep TeX as text content.
func MathInline(tex string) string { return `<span class="math">` + Esc(tex) + `</span>` }
func MathBlock(tex string) string {
	return `<div class="math">` + Esc(strings.TrimSpace(tex)) + `</div>`
}

// Table renders a table; rows are normalised to the widest row (reported by the caller).
func Table(caption string, head [][]string, body [][]string) string {
	width := 0
	for _, r := range append(append([][]string{}, head...), body...) {
		width = max(width, len(r))
	}
	if width == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<table>")
	if caption != "" {
		b.WriteString("<caption>" + caption + "</caption>")
	}
	row := func(r []string, th bool) {
		b.WriteString("<tr>")
		for i := 0; i < width; i++ {
			c := ""
			if i < len(r) {
				c = r[i]
			}
			if th {
				b.WriteString(`<th scope="col">` + c + "</th>")
			} else {
				b.WriteString("<td>" + c + "</td>")
			}
		}
		b.WriteString("</tr>")
	}
	if len(head) > 0 {
		b.WriteString("<thead>")
		for _, r := range head {
			row(r, true)
		}
		b.WriteString("</thead>")
	}
	if len(body) > 0 {
		b.WriteString("<tbody>")
		for _, r := range body {
			row(r, false)
		}
		b.WriteString("</tbody>")
	} else if len(head) > 0 {
		// a header-only table still needs a body row so the reader sees the shape
		b.WriteString("<tbody>")
		row(nil, false)
		b.WriteString("</tbody>")
	}
	b.WriteString("</table>")
	return b.String()
}

// Ragged reports whether rows differ in length.
func Ragged(rows ...[][]string) bool {
	w := -1
	for _, rs := range rows {
		for _, r := range rs {
			if w >= 0 && len(r) != w {
				return true
			}
			w = len(r)
		}
	}
	return false
}
