package kb

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// Seam owned by the pages-backend track (DESIGN §33.12): the reader view, the light
// text that models read (DESIGN §33.3, docs/page-vocabulary.md).

// ReaderOptions tune one rendering.
type ReaderOptions struct {
	// Record renders the record embed with this reference as compact rows (a Markdown
	// table); nil leaves a placeholder. The caller applies its own access rules.
	Record func(ctx context.Context, id string) (string, error)
	// Pages renders a data-pages embed the same way; nil leaves a placeholder.
	Pages func(ctx context.Context, ref string) (string, error)
	// MaxBytes caps the output; 0 = no cap. A capped text ends with a marker line
	// "[続き cursor=N]"; pass N as Cursor for the next part.
	MaxBytes int
	// Cursor is the byte offset in the full text where this part starts.
	Cursor int
	// Versions, when set, adds each section's version to its marker (v=N).
	Versions map[string]int64
	// Append adds text after the page (the generated 関連 block); Page only.
	Append func(ctx context.Context, p *Page) (string, error)
	// Tags adds a basis tag after a section's marker (DESIGN §39.7); the key "" is the
	// page's, after its title.
	Tags map[string]string
}

// ReaderView turns page HTML into the reader view: sections as "## heading {#id}",
// TeX kept, figures and widgets replaced by caption and description, record embeds by
// their data.
type ReaderView interface {
	Page(ctx context.Context, p *Page, opt ReaderOptions) (string, error)
	Section(ctx context.Context, p *Page, sectionID string, opt ReaderOptions) (string, error)
}

type readerView struct{}

// DefaultReader is the reader view the hub uses.
var DefaultReader ReaderView = readerView{}

func (readerView) Page(ctx context.Context, p *Page, opt ReaderOptions) (string, error) {
	_, art, err := parseLenient(p.HTML)
	if err != nil {
		return "", err
	}
	r := &reader{ctx: ctx, opt: opt}
	title, props := "", []string{}
	if h := firstElem(art, "header"); h != nil {
		for _, x := range elems(h) {
			switch {
			case isEl(x, "h1"):
				title = strings.TrimSpace(r.inline(x))
			case isEl(x, "dl"):
				k := ""
				for _, y := range elems(x) {
					if isEl(y, "dt") {
						k = collapse(rawText(y))
					} else if isEl(y, "dd") {
						props = append(props, k+": "+strings.TrimSpace(r.inline(y)))
					}
				}
			}
		}
	}
	if title == "" {
		title = p.Title
	}
	head := fmt.Sprintf("# %s {#%s}", title, p.ID)
	if tag := opt.Tags[""]; tag != "" {
		head += " " + tag
	}
	r.line(head)
	typ := attr(art, "data-type")
	if t, ok := LookupPageType(typ); ok {
		typ = t.Title
	}
	meta := []string{"種類: " + typ}
	if it := attr(art, "data-item"); it != "" {
		meta = append(meta, "項目: item:"+it)
	}
	r.line(strings.Join(append(meta, props...), " | "))
	for _, s := range elems(art) {
		if isEl(s, "section") {
			r.line("")
			r.section(s, 2)
		}
	}
	text := strings.Join(r.out, "\n") + "\n"
	if opt.Append != nil {
		more, err := opt.Append(ctx, p)
		if err != nil {
			return "", err
		}
		if more != "" {
			text += "\n" + strings.TrimRight(more, "\n") + "\n"
		}
	}
	part, _ := Paginate(text, opt.Cursor, opt.MaxBytes)
	return part, nil
}

func (readerView) Section(ctx context.Context, p *Page, sectionID string, opt ReaderOptions) (string, error) {
	_, art, err := parseLenient(p.HTML)
	if err != nil {
		return "", err
	}
	s := findSection(art, sectionID)
	if s == nil {
		return "", notFoundf("page %s has no section %s", p.ID, sectionID)
	}
	depth := 0
	for x := s.Parent; x != nil; x = x.Parent {
		if isEl(x, "section") {
			depth++
		}
	}
	r := &reader{ctx: ctx, opt: opt}
	r.section(s, 2+depth)
	part, _ := Paginate(strings.Join(r.out, "\n")+"\n", opt.Cursor, opt.MaxBytes)
	return part, nil
}

// Paginate cuts text at cursor into a part of at most max bytes (0 = the rest), at a
// paragraph or line boundary when it can. A cut part ends with "[続き cursor=N]"; next
// is N, or 0 when the text is complete.
func Paginate(text string, cursor, max int) (part string, next int) {
	if cursor < 0 || cursor > len(text) {
		cursor = len(text)
	}
	for cursor > 0 && cursor < len(text) && !utf8.RuneStart(text[cursor]) {
		cursor--
	}
	rest := text[cursor:]
	if max <= 0 || len(rest) <= max {
		return rest, 0
	}
	cut := strings.LastIndex(rest[:max], "\n\n")
	if cut < max/2 {
		cut = strings.LastIndex(rest[:max], "\n")
	}
	if cut <= 0 {
		cut = max
		for cut > 0 && !utf8.RuneStart(rest[cut]) {
			cut--
		}
	} else {
		cut++ // keep the newline in this part
	}
	if cut <= 0 {
		_, n := utf8.DecodeRuneInString(rest)
		cut = n
	}
	next = cursor + cut
	return rest[:cut] + "[続き cursor=" + strconv.Itoa(next) + "]\n", next
}

type reader struct {
	ctx   context.Context
	opt   ReaderOptions
	out   []string
	plain bool // plain text: no Markdown marks (search text, the lead)
}

func (r *reader) line(s string) { r.out = append(r.out, s) }

// skipRoleMark: roles left out of the marker because the heading says it.
var skipRoleMark = setOf("summary", "checkpoints", "sources")

func (r *reader) section(s *html.Node, level int) {
	e := elems(s)
	id, role := attr(s, "id"), attr(s, "data-role")
	marks := []string{"#" + id}
	if !skipRoleMark[role] && role != id {
		marks = append(marks, "role="+role)
	}
	if it := strings.Fields(attr(s, "data-item")); len(it) > 0 {
		marks = append(marks, "item="+strings.Join(it, ","))
	}
	if v, ok := r.opt.Versions[id]; ok {
		marks = append(marks, "v="+strconv.FormatInt(v, 10))
	}
	heading := ""
	body := e
	if len(e) > 0 && (isEl(e[0], "h2") || isEl(e[0], "h3")) {
		heading = strings.TrimSpace(r.inline(e[0]))
		body = e[1:]
	}
	line := fmt.Sprintf("%s %s {%s}", strings.Repeat("#", level), heading, strings.Join(marks, " "))
	if tag := r.opt.Tags[id]; tag != "" {
		line += " " + tag
	}
	r.line(line)
	for _, c := range body {
		if isEl(c, "section") {
			r.line("")
			r.section(c, level+1)
			continue
		}
		r.line("")
		if role == "checkpoints" && isEl(c, "ul") {
			r.out = append(r.out, r.list(c, 0, true)...)
			continue
		}
		r.out = append(r.out, r.block(c, 0)...)
	}
}

// inline renders inline content.
func (r *reader) inline(n *html.Node) string {
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		r.inlineNode(&b, c)
	}
	return b.String()
}

func (r *reader) inlineNode(b *strings.Builder, c *html.Node) {
	if c.Type == html.TextNode {
		b.WriteString(norm(c.Data))
		return
	}
	if c.Type != html.ElementNode || isEl(c, "template") {
		return
	}
	t := r.inline(c)
	switch {
	case r.plain && isEl(c, "span") && attr(c, "class") == "math":
		b.WriteString(collapse(rawText(c)))
	case r.plain:
		b.WriteString(t)
	case isEl(c, "strong"):
		b.WriteString("**" + strings.TrimSpace(t) + "**")
	case isEl(c, "em"):
		b.WriteString("*" + strings.TrimSpace(t) + "*")
	case isEl(c, "code"):
		b.WriteString("`" + rawText(c) + "`")
	case isEl(c, "a"):
		href := attr(c, "href")
		if m := attachRe.FindStringSubmatch(href); m != nil {
			b.WriteString("[添付: " + strings.TrimPrefix(href, "attachment:") + "] " + strings.TrimSpace(t))
		} else {
			b.WriteString("[" + strings.TrimSpace(t) + "](" + href + ")")
		}
	case isEl(c, "span") && attr(c, "class") == "math":
		b.WriteString("$" + collapse(rawText(c)) + "$")
	case isEl(c, "cite"):
		b.WriteString("[" + attr(c, "data-kind") + ": " + attr(c, "data-ref") + "] " + strings.TrimSpace(t))
	default:
		b.WriteString(t)
	}
}

func (r *reader) list(n *html.Node, depth int, numbered bool) []string {
	var lines []string
	i := 0
	for _, li := range elems(n) {
		if !isEl(li, "li") {
			continue
		}
		i++
		mark := "- "
		if numbered {
			mark = strconv.Itoa(i) + ". "
		}
		var head strings.Builder
		var rest []*html.Node
		for c := li.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode && !inlineSet[c.Data] && c.Data != "cite" {
				rest = append(rest, c)
				continue
			}
			r.inlineNode(&head, c)
		}
		lines = append(lines, strings.Repeat("  ", depth)+mark+strings.TrimSpace(head.String()))
		for _, c := range rest {
			if isEl(c, "ul") || isEl(c, "ol") {
				lines = append(lines, r.list(c, depth+1, isEl(c, "ol"))...)
				continue
			}
			for _, b := range r.block(c, depth+1) {
				lines = append(lines, strings.Repeat("  ", depth+1)+b)
			}
		}
	}
	return []string{strings.Join(lines, "\n")}
}

func mdTable(rows [][]string, caption string) string {
	esc := func(s string) string { return strings.ReplaceAll(s, "|", `\|`) }
	var lines []string
	if caption != "" {
		lines = append(lines, "表: "+caption)
	}
	if len(rows) > 0 {
		var cells []string
		for _, c := range rows[0] {
			cells = append(cells, esc(c))
		}
		lines = append(lines, "| "+strings.Join(cells, " | ")+" |")
		lines = append(lines, "|"+strings.Repeat("---|", len(rows[0])))
		for _, row := range rows[1:] {
			cells = cells[:0]
			for _, c := range row {
				cells = append(cells, esc(c))
			}
			lines = append(lines, "| "+strings.Join(cells, " | ")+" |")
		}
	}
	return strings.Join(lines, "\n")
}

var asideLabel = map[string]string{"caution": "注意", "tip": "ヒント", "note": "メモ"}

// block renders one block element as paragraphs.
func (r *reader) block(n *html.Node, depth int) []string {
	switch {
	case isEl(n, "p"):
		return []string{strings.TrimSpace(r.inline(n))}
	case isEl(n, "ul"), isEl(n, "ol"):
		return r.list(n, depth, isEl(n, "ol"))
	case isEl(n, "dl"):
		var lines []string
		term := ""
		for _, c := range elems(n) {
			if isEl(c, "dt") {
				term = strings.TrimSpace(r.inline(c))
				continue
			}
			def := r.ddText(c)
			if r.plain {
				lines = append(lines, term+": "+def)
			} else {
				lines = append(lines, "- **"+term+"**: "+def)
			}
		}
		return []string{strings.Join(lines, "\n")}
	case isEl(n, "div") && attr(n, "class") == "math":
		if r.plain {
			return []string{collapse(rawText(n))}
		}
		return []string{"$$ " + collapse(rawText(n)) + " $$"}
	case isEl(n, "pre"):
		code := strings.Trim(rawText(n), "\n")
		if r.plain {
			return []string{code}
		}
		lang := ""
		if c := firstElem(n, "code"); c != nil && codeLangRe.MatchString(attr(c, "data-lang")) {
			lang = attr(c, "data-lang")
		}
		fence := "```"
		for strings.Contains(code, fence) {
			fence += "`"
		}
		return []string{fence + lang + "\n" + code + "\n" + fence}
	case isEl(n, "aside"):
		var parts []string
		for _, c := range elems(n) {
			parts = append(parts, r.block(c, 0)...)
		}
		if r.plain {
			return []string{strings.Join(parts, " ")}
		}
		return []string{"> " + asideLabel[attr(n, "data-kind")] + ": " + strings.Join(parts, " ")}
	case isEl(n, "table"):
		caption := ""
		var rows [][]string
		for _, part := range elems(n) {
			if isEl(part, "caption") {
				caption = strings.TrimSpace(r.inline(part))
				continue
			}
			for _, tr := range elems(part) {
				var row []string
				for _, td := range elems(tr) {
					row = append(row, strings.TrimSpace(r.inline(td)))
				}
				rows = append(rows, row)
			}
		}
		return []string{mdTable(rows, caption)}
	case isEl(n, "figure"):
		return r.figure(n)
	}
	return []string{strings.TrimSpace(r.inline(n))}
}

// ddText renders a definition, block children joined by spaces.
func (r *reader) ddText(dd *html.Node) string {
	var parts []string
	var b strings.Builder
	for c := dd.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && !inlineSet[c.Data] {
			if s := strings.TrimSpace(b.String()); s != "" {
				parts = append(parts, s)
			}
			b.Reset()
			parts = append(parts, r.block(c, 0)...)
			continue
		}
		r.inlineNode(&b, c)
	}
	if s := strings.TrimSpace(b.String()); s != "" {
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

func (r *reader) figure(f *html.Node) []string {
	caption, desc := "", ""
	var media *html.Node
	for _, c := range elems(f) {
		switch {
		case isEl(c, "figcaption"):
			caption = strings.TrimSpace(r.inline(c))
		case isEl(c, "p"):
			desc = strings.TrimSpace(r.inline(c))
		case media == nil:
			media = c
		}
	}
	alt := ""
	if media != nil && isEl(media, "img") {
		alt = collapse(attr(media, "alt"))
	}
	if r.plain {
		return []string{strings.TrimSpace(caption + " " + desc + " " + alt)}
	}
	fid := ""
	if id := attr(f, "id"); id != "" {
		fid = " {#" + id + "}"
	}
	if media != nil && isEl(media, "div") && hasAttr(media, "data-pages") {
		ref := attr(media, "data-pages")
		out := "[ページ一覧: " + caption + "]" + fid + "（" + ref + "）"
		if r.opt.Pages != nil {
			if t, err := r.opt.Pages(r.ctx, ref); err != nil {
				out += "（読めない: " + err.Error() + "）"
			} else if t = strings.TrimRight(t, "\n"); t != "" {
				out += "\n" + t
			}
		}
		if desc != "" {
			out += "\n" + desc
		}
		return []string{out}
	}
	if media != nil && isEl(media, "div") {
		ref := attr(media, "data-record")
		head := "[データ: " + caption + "]" + fid
		var body string
		switch {
		case r.opt.Record == nil:
			head += "（記録 " + ref + "）"
		default:
			t, err := r.opt.Record(r.ctx, ref)
			if err != nil {
				head += "（記録 " + ref + " は読めない: " + err.Error() + "）"
			} else {
				head += "（記録 " + ref + " から生成）"
				body = strings.TrimRight(t, "\n")
			}
		}
		out := head
		if body != "" {
			out += "\n" + body
		}
		if desc != "" {
			out += "\n" + desc
		}
		return []string{out}
	}
	if media != nil && isEl(media, "pre") {
		code, fence := strings.Trim(rawText(media), "\n"), "```"
		for strings.Contains(code, fence) {
			fence += "`"
		}
		return []string{"[図(draw.io): " + caption + "]" + fid + " " + desc + "\n" + fence + "xml\n" + code + "\n" + fence}
	}
	kind := "図"
	if media != nil && isEl(media, "template") {
		kind = "対話図"
	}
	if media != nil && isEl(media, "img") {
		name := strings.TrimPrefix(attr(media, "src"), "attachment:")
		return []string{"[画像: " + caption + "]" + fid + " " + desc + "\n（代替テキスト: " + alt + "／添付: " + name + "）"}
	}
	return []string{"[" + kind + ": " + caption + "]" + fid + " " + desc}
}

// plainText is a section's (or a list item's) own text without marks: nested sections,
// the heading and widget contents left out. It feeds search and the lead.
func plainText(n *html.Node) string {
	r := &reader{ctx: context.Background(), plain: true}
	if isEl(n, "li") {
		var head strings.Builder
		var parts []string
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode && !inlineSet[c.Data] && c.Data != "cite" {
				parts = append(parts, r.block(c, 0)...)
				continue
			}
			r.inlineNode(&head, c)
		}
		return strings.TrimSpace(strings.Join(append([]string{strings.TrimSpace(head.String())}, parts...), " "))
	}
	var parts []string
	for i, c := range elems(n) {
		if isEl(c, "section") || i == 0 && (isEl(c, "h2") || isEl(c, "h3")) {
			continue
		}
		parts = append(parts, r.block(c, 0)...)
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}
