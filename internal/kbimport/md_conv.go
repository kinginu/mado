package kbimport

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// mdConv converts one note's Markdown into vocabulary HTML.
type mdConv struct {
	page *Page
	rep  *Report
	file string
	line int

	citeSec  string   // id of the section that holds typed references
	cites    []*Block // its list items
	citeKeys map[string]int
	fnDefs   map[string]*mdBlock
	fnOrder  []string
	tags     map[string]int
	embed    func(name string) (rel string, data []byte, ok bool)

	inStrong, inEm, inLink bool
	citeInline             bool // inside a references list item: the first cite stays in place
	liCites                int
}

var (
	ghIssueRe  = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/(issues|pull)/(\d+)/?(?:[#?].*)?$`)
	arxivURLRe = regexp.MustCompile(`^https?://(?:www\.)?arxiv\.org/(?:abs|pdf)/(\d{4}\.\d{4,5}(?:v\d+)?)(?:\.pdf)?/?$`)
	doiURLRe   = regexp.MustCompile(`^https?://(?:dx\.)?doi\.org/(10\.\d{4,9}/\S+)$`)
	tagRe      = regexp.MustCompile(`^#([\p{L}\p{N}_/-]*[\p{L}_/-][\p{L}\p{N}_/-]*)`)
	urlRe      = regexp.MustCompile(`^https?://[^\s<>"]+`)
	blockIDRe  = regexp.MustCompile(`\s\^([A-Za-z0-9-]+)\s*$`)
	inlineTag  = regexp.MustCompile(`^</?[A-Za-z][A-Za-z0-9-]*(\s[^<>]*)?/?>`)
)

// ShortURL is what stays in the text for a bare URL: the typed reference, else the
// host and the first path segment.
func ShortURL(u string) string {
	if kind, ref, ok := ClassifyURL(u); ok && kind != "web" {
		return ref
	}
	pu, err := url.Parse(u)
	if err != nil || pu.Host == "" {
		return u
	}
	out := pu.Host
	if seg := strings.Split(strings.Trim(pu.Path, "/"), "/"); seg[0] != "" {
		out += "/" + seg[0]
		if len(seg) > 1 {
			out += "/…"
		}
	}
	return out
}

// ClassifyURL maps an external URL to a typed reference: GitHub issues and pull
// requests, arXiv and DOI papers, other https pages as web. ok is false for URLs the
// vocabulary cannot cite (plain http and other schemes).
func ClassifyURL(u string) (kind, ref string, ok bool) {
	if m := ghIssueRe.FindStringSubmatch(u); m != nil {
		kind = "issue"
		if m[3] == "pull" {
			kind = "pr"
		}
		return kind, m[1] + "/" + m[2] + "#" + m[4], true
	}
	if m := arxivURLRe.FindStringSubmatch(u); m != nil {
		return "paper", "arxiv:" + m[1], true
	}
	if m := doiURLRe.FindStringSubmatch(u); m != nil {
		return "paper", "doi:" + m[1], true
	}
	pu, err := url.Parse(u)
	if err != nil || pu.Scheme != "https" || pu.Host == "" || pu.User != nil || strings.ContainsAny(u, " \t\n\"'<>\\") {
		return "", "", false
	}
	return "web", u, true
}

func (c *mdConv) note(kind, detail string) { c.rep.Note(c.file, c.line, kind, detail) }

// cite records an external reference and returns what stays in the text.
func (c *mdConv) cite(u, textHTML string) string {
	kind, ref, ok := ClassifyURL(u)
	title := strings.TrimSpace(PlainText(textHTML))
	if title == "" || title == ShortURL(u) {
		title = u
	}
	if !ok {
		c.note("url-not-citable", u)
		if c.inLink {
			return textHTML
		}
		if c.citeInline {
			return Esc(title) + "（" + Esc(u) + "）"
		}
		li := Esc(title) + "（" + Esc(u) + "）"
		if title == u {
			li = Esc(u)
		}
		return c.addCiteLI(u, li, textHTML)
	}
	el := `<cite data-kind="` + kind + `" data-ref="` + EscAttr(ref) + `">` + Esc(title) + `</cite>`
	if c.citeInline && c.liCites == 0 {
		c.liCites++
		return el
	}
	if c.inLink {
		return textHTML
	}
	return c.addCiteLI(kind+" "+ref, el, textHTML)
}

func (c *mdConv) addCiteLI(key, li, textHTML string) string {
	n, ok := c.citeKeys[key]
	if !ok {
		c.cites = append(c.cites, &Block{Kind: "li", HTML: "<li>" + li + "</li>", Src: key, File: c.file, Line: c.line})
		n = len(c.cites)
		c.citeKeys[key] = n
	}
	return textHTML + c.marker(fmt.Sprintf("[%d]", n))
}

func (c *mdConv) marker(text string) string {
	if c.inLink {
		return Esc(text)
	}
	return `<a href="#` + c.citeSec + `">` + Esc(text) + `</a>`
}

// inline converts one paragraph's inline Markdown.
func (c *mdConv) inline(s string) string {
	var b strings.Builder
	i := 0
	for i < len(s) {
		rest := s[i:]
		ch := s[i]
		switch {
		case ch == '\\' && i+1 < len(s) && s[i+1] < 128 && unicode.IsPunct(rune(s[i+1])) || ch == '\\' && i+1 < len(s) && s[i+1] == '$':
			b.WriteString(Esc(s[i+1 : i+2]))
			i += 2
		case ch == '\\' && i+1 < len(s) && s[i+1] == '\n':
			b.WriteString(" ")
			i += 2
		case ch == '`':
			n := len(rest) - len(strings.TrimLeft(rest, "`"))
			fence := rest[:n]
			if k := strings.Index(rest[n:], fence); k >= 0 {
				code := rest[n : n+k]
				if strings.HasPrefix(code, " ") && strings.HasSuffix(code, " ") && strings.TrimSpace(code) != "" {
					code = code[1 : len(code)-1]
				}
				b.WriteString("<code>" + Esc(strings.ReplaceAll(code, "\n", " ")) + "</code>")
				i += n + k + n
			} else {
				b.WriteString(Esc(fence))
				i += n
			}
		case ch == '$':
			if tex, n, ok := mathSpan(rest); ok {
				b.WriteString(c.math(tex))
				i += n
			} else {
				b.WriteString("$")
				i++
			}
		case strings.HasPrefix(rest, "![["):
			if k := strings.Index(rest, "]]"); k > 0 {
				b.WriteString(c.embedLink(rest[3:k], false))
				i += k + 2
			} else {
				b.WriteString(Esc("![["))
				i += 3
			}
		case strings.HasPrefix(rest, "[["):
			if k := strings.Index(rest, "]]"); k > 0 {
				b.WriteString(c.wikilink(rest[2:k]))
				i += k + 2
			} else {
				b.WriteString("[[")
				i += 2
			}
		case strings.HasPrefix(rest, "!["):
			if alt, dest, n, ok := mdLink(rest[1:]); ok {
				b.WriteString(c.image(alt, dest))
				i += 1 + n
			} else {
				b.WriteString("!")
				i++
			}
		case strings.HasPrefix(rest, "[^"):
			if k := strings.Index(rest, "]"); k > 2 && !strings.ContainsAny(rest[2:k], " \t\n") {
				id := rest[2:k]
				if _, ok := c.fnDefs[id]; ok {
					if !contains(c.fnOrder, id) {
						c.fnOrder = append(c.fnOrder, id)
					}
					b.WriteString(c.marker("[注" + id + "]"))
				} else {
					b.WriteString(Esc(rest[:k+1]))
					c.note("footnote-missing", id)
				}
				i += k + 1
			} else {
				b.WriteString("[")
				i++
			}
		case ch == '[':
			if text, dest, n, ok := mdLink(rest); ok {
				b.WriteString(c.link(text, dest))
				i += n
			} else {
				b.WriteString("[")
				i++
			}
		case ch == '<':
			if k := strings.IndexByte(rest, '>'); k > 0 && urlRe.MatchString(rest[1:k]) && !strings.ContainsAny(rest[1:k], " \t\n") {
				u := rest[1:k]
				b.WriteString(c.cite(u, Esc(ShortURL(u))))
				i += k + 1
			} else if m := inlineTag.FindString(rest); m != "" {
				if strings.HasPrefix(strings.ToLower(m), "<br") {
					b.WriteString(" ")
				} else {
					b.WriteString("<code>" + Esc(m) + "</code>")
				}
				c.note("raw-html", m)
				i += len(m)
			} else {
				b.WriteString("&lt;")
				i++
			}
		case strings.HasPrefix(rest, "**") || strings.HasPrefix(rest, "__"):
			if inner, n, ok := delimited(rest, rest[:2], ch == '_'); ok {
				b.WriteString(c.wrap("strong", inner))
				i += n
			} else {
				b.WriteString(Esc(rest[:2]))
				i += 2
			}
		case strings.HasPrefix(rest, "~~"):
			if inner, n, ok := delimited(rest, "~~", false); ok {
				b.WriteString("~~" + c.inline(inner) + "~~")
				c.note("strikethrough", "kept as ~~text~~ (the vocabulary has no strike element)")
				i += n
			} else {
				b.WriteString("~~")
				i += 2
			}
		case strings.HasPrefix(rest, "=="):
			if inner, n, ok := delimited(rest, "==", false); ok {
				b.WriteString(c.wrap("strong", inner))
				c.note("highlight", "==text== as strong")
				i += n
			} else {
				b.WriteString("==")
				i += 2
			}
		case ch == '*' || ch == '_' && (i == 0 || !isWordByte(s, i-1)):
			if inner, n, ok := delimited(rest, rest[:1], ch == '_'); ok {
				b.WriteString(c.wrap("em", inner))
				i += n
			} else {
				b.WriteString(rest[:1])
				i++
			}
		case ch == 'h' && urlRe.MatchString(rest) && (i == 0 || !isASCIIAlnum(s[i-1])):
			u := urlRe.FindString(rest)
			u = strings.TrimRight(u, ".,;:!?)」』）")
			b.WriteString(c.cite(u, Esc(ShortURL(u))))
			i += len(u)
		case ch == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\n' || s[i-1] == '\t'):
			if m := tagRe.FindStringSubmatch(rest); m != nil {
				c.tags[m[1]]++
				b.WriteString(Esc(m[0]))
				i += len(m[0])
			} else {
				b.WriteString("#")
				i++
			}
		case ch == '\n':
			b.WriteString("\n")
			i++
		default:
			r, n := utf8.DecodeRuneInString(rest)
			b.WriteString(Esc(string(r)))
			i += n
		}
	}
	return b.String()
}

func isWordByte(s string, i int) bool {
	r, _ := utf8.DecodeLastRuneInString(s[:i+1])
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func isASCIIAlnum(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func (c *mdConv) wrap(tag, inner string) string {
	flag := &c.inStrong
	if tag == "em" {
		flag = &c.inEm
	}
	if *flag {
		return c.inline(inner)
	}
	*flag = true
	out := "<" + tag + ">" + c.inline(inner) + "</" + tag + ">"
	*flag = false
	return out
}

// delimited finds the closing delimiter of an emphasis run starting at s.
func delimited(s, d string, word bool) (inner string, n int, ok bool) {
	body := s[len(d):]
	if body == "" || body[0] == ' ' || body[0] == '\n' {
		return "", 0, false
	}
	from := 0
	for {
		k := strings.Index(body[from:], d)
		if k < 0 {
			return "", 0, false
		}
		k += from
		// skip a code span in between
		if bt := strings.IndexByte(body[from:k], '`'); bt >= 0 {
			bt += from
			if end := strings.IndexByte(body[bt+1:], '`'); end >= 0 && bt+1+end >= k {
				from = bt + 1 + end + 1
				continue
			}
		}
		if k == 0 || body[k-1] == ' ' {
			from = k + 1
			continue
		}
		if len(d) == 1 && k+1 < len(body) && body[k+1] == d[0] { // ** inside *…*
			from = k + 2
			continue
		}
		if word && k+len(d) < len(body) && isWordByte(body, k+len(d)) {
			from = k + 1
			continue
		}
		return body[:k], len(d) + k + len(d), true
	}
}

// mathSpan finds $…$ or $$…$$ at the start of s (Obsidian rules: no space inside the
// delimiters, the closing $ not followed by a digit).
func mathSpan(s string) (tex string, n int, ok bool) {
	if strings.HasPrefix(s, "$$") {
		if k := strings.Index(s[2:], "$$"); k > 0 {
			return s[2 : 2+k], k + 4, true
		}
		return "", 0, false
	}
	if len(s) < 3 || s[1] == ' ' || s[1] == '$' {
		return "", 0, false
	}
	for k := 1; k < len(s); k++ {
		switch s[k] {
		case '\\':
			k++
		case '\n':
			if k+1 < len(s) && s[k+1] == '\n' {
				return "", 0, false
			}
		case '$':
			if s[k-1] == ' ' || k+1 < len(s) && s[k+1] >= '0' && s[k+1] <= '9' {
				continue
			}
			return s[1:k], k + 1, true
		}
	}
	return "", 0, false
}

// TexBalanced mirrors the checker: braces nest and close, escaped braces aside.
func TexBalanced(t string) bool {
	depth := 0
	for i := 0; i < len(t); i++ {
		switch t[i] {
		case '\\':
			i++
		case '{':
			depth++
		case '}':
			depth--
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

func (c *mdConv) math(tex string) string {
	tex = strings.TrimSpace(tex)
	if tex == "" {
		return ""
	}
	if !TexBalanced(tex) {
		c.note("math-braces", "unbalanced braces kept as code: "+tex)
		return "<code>" + Esc("$"+tex+"$") + "</code>"
	}
	return MathInline(strings.ReplaceAll(tex, "\n", " "))
}

// mdLink parses [text](dest "title") at the start of s.
func mdLink(s string) (text, dest string, n int, ok bool) {
	if !strings.HasPrefix(s, "[") {
		return "", "", 0, false
	}
	depth := 0
	k := 0
	for k = 0; k < len(s); k++ {
		if s[k] == '\\' {
			k++
			continue
		}
		if s[k] == '[' {
			depth++
		} else if s[k] == ']' {
			depth--
			if depth == 0 {
				break
			}
		}
	}
	if k >= len(s)-1 || s[k+1] != '(' {
		return "", "", 0, false
	}
	text = s[1:k]
	rest := s[k+2:]
	var d string
	var m int
	if strings.HasPrefix(rest, "<") {
		e := strings.IndexByte(rest, '>')
		if e < 0 {
			return "", "", 0, false
		}
		d = rest[1:e]
		m = e + 1
	} else {
		depth := 0
		for m = 0; m < len(rest); m++ {
			if rest[m] == '(' {
				depth++
			} else if rest[m] == ')' {
				if depth == 0 {
					break
				}
				depth--
			} else if rest[m] == ' ' || rest[m] == '\n' {
				break
			}
		}
		d = rest[:m]
	}
	e := strings.IndexByte(rest[m:], ')')
	if e < 0 {
		return "", "", 0, false
	}
	return text, d, k + 2 + m + e + 1, true
}

// link converts [text](dest): external URLs become references, local notes page links.
func (c *mdConv) link(text, dest string) string {
	if c.inLink {
		return c.inline(text)
	}
	c.inLink = true
	t := c.inline(text)
	c.inLink = false
	switch {
	case strings.HasPrefix(dest, "http://") || strings.HasPrefix(dest, "https://"):
		return c.cite(dest, t)
	case strings.HasPrefix(dest, "#"):
		return c.page.AddLink(&Link{Anchor: unescapeURL(dest[1:]), Text: t, File: c.file, Line: c.line})
	case strings.Contains(dest, ":"):
		c.note("link-scheme", dest)
		return t
	}
	target, anchor, _ := strings.Cut(unescapeURL(dest), "#")
	if isAttachmentName(target) {
		return c.embedLink(target, true)
	}
	return c.page.AddLink(&Link{Target: strings.TrimSuffix(target, ".md"), Anchor: anchor, Text: t, File: c.file, Line: c.line})
}

func unescapeURL(s string) string {
	if u, err := url.PathUnescape(s); err == nil {
		return u
	}
	return s
}

func (c *mdConv) image(alt, dest string) string {
	if strings.HasPrefix(dest, "http://") || strings.HasPrefix(dest, "https://") {
		c.note("remote-image", dest)
		t := alt
		if t == "" {
			t = "画像"
		}
		return c.cite(dest, Esc(t))
	}
	return c.embedLink(unescapeURL(dest), true)
}

func (c *mdConv) wikilink(inner string) string {
	target, alias, hasAlias := strings.Cut(inner, "|")
	target = strings.TrimSpace(target)
	name, anchor, _ := strings.Cut(target, "#")
	text := alias
	if !hasAlias {
		text = name
		if anchor != "" {
			if name == "" {
				text = strings.TrimPrefix(anchor, "^")
			} else {
				text = name + " › " + strings.TrimPrefix(anchor, "^")
			}
		}
	}
	if c.inLink {
		return Esc(text)
	}
	return c.page.AddLink(&Link{Target: strings.TrimSuffix(name, ".md"), Anchor: anchor, Text: Esc(text), File: c.file, Line: c.line})
}

var attachExt = map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".pdf": "application/pdf"}

func isAttachmentName(n string) bool {
	_, ok := attachExt[strings.ToLower(path.Ext(n))]
	return ok
}

// CleanAttachmentName mirrors the hub: / \ : # ? become dashes.
func CleanAttachmentName(n string) string {
	n = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/\:#?`, r) || r < 0x20 {
			return '-'
		}
		return r
	}, path.Base(strings.ReplaceAll(n, `\`, "/")))
	return strings.TrimSpace(n)
}

// attach finds a vault file and adds it to the page's attachments once.
func (c *mdConv) attach(file string) (string, bool) {
	rel, data, ok := c.embed(file)
	if !ok {
		return "", false
	}
	an := CleanAttachmentName(path.Base(rel))
	for _, a := range c.page.Attach {
		if a.Name == an {
			return an, true
		}
	}
	c.page.Attach = append(c.page.Attach, &Attachment{Name: an, Mime: attachExt[strings.ToLower(path.Ext(an))], Data: data})
	return an, true
}

var (
	wikiImageRe = regexp.MustCompile(`(?i)^!\[\[([^\]|#]+\.(?:png|jpe?g|gif|webp))(?:\|([^\]]*))?\]\]$`)
	mdImageRe   = regexp.MustCompile(`(?i)^!\[([^\]]*)\]\(\s*<?([^)<>"]+?\.(?:png|jpe?g|gif|webp))>?(?:\s+"[^"]*")?\s*\)$`)
	italicRe    = regexp.MustCompile(`^(?:\*([^*\s][^*]*)\*|_([^_\s][^_]*)_)$`)
	imgSizeRe   = regexp.MustCompile(`^\d+(x\d+)?$`)
)

// italicLine is the text of a line written wholly in italics ("" otherwise).
func italicLine(s string) string {
	if m := italicRe.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
		return strings.TrimSpace(m[1] + m[2])
	}
	return ""
}

// imageFigure turns a paragraph that is one local image (![[x.png]] or ![alt](x.png))
// into an image figure. The caption is an italic line right after it (in the same
// paragraph or the next one, which is then consumed), else the file name; the
// description is generated and the page reported as needing one.
func (c *mdConv) imageFigure(b, next *mdBlock) (fig *Block, consumed, ok bool) {
	if b.kind != "para" {
		return nil, false, false
	}
	lines := strings.Split(strings.TrimSpace(b.text), "\n")
	if len(lines) > 2 {
		return nil, false, false
	}
	first := strings.TrimSpace(lines[0])
	var file, alt string
	if m := wikiImageRe.FindStringSubmatch(first); m != nil {
		file, alt = strings.TrimSpace(m[1]), strings.TrimSpace(m[2])
		if imgSizeRe.MatchString(alt) {
			alt = "" // ![[x.png|300]] is a width
		}
	} else if m := mdImageRe.FindStringSubmatch(first); m != nil && !strings.Contains(m[2], "://") {
		alt, file = strings.TrimSpace(m[1]), unescapeURL(strings.TrimSpace(m[2]))
	} else {
		return nil, false, false
	}
	caption := ""
	if len(lines) == 2 {
		if caption = italicLine(lines[1]); caption == "" {
			return nil, false, false
		}
	} else if next != nil && next.kind == "para" && !strings.Contains(strings.TrimSpace(next.text), "\n") {
		if caption = italicLine(next.text); caption != "" {
			consumed = true
		}
	}
	c.line = b.line
	an, found := c.attach(file)
	if !found {
		return nil, false, false
	}
	base := strings.TrimSuffix(path.Base(file), path.Ext(file))
	if alt == "" {
		alt = base
	}
	capHTML := Esc(path.Base(file))
	if caption != "" {
		capHTML = c.inline(caption)
	}
	id := c.page.UniqueID(clipID(fixStart("fig-"+Slug(base)), 48))
	c.page.NeedDesc = append(c.page.NeedDesc, id)
	c.note("image-description", an+": the description is generated (画像: alt); write one")
	h := `<figure id="` + id + `">` + ImageTag(an, alt, nil, 0) + `<figcaption>` + capHTML + `</figcaption><p data-desc>` +
		Esc("画像: "+alt) + `</p></figure>`
	src := b.src
	if consumed {
		src += "\n\n" + next.src
	}
	return &Block{Kind: "figure", HTML: h, Src: src, File: c.file, Line: b.line}, consumed, true
}

// embedLink handles ![[x]] and local images: files become attachments, notes links.
func (c *mdConv) embedLink(inner string, plainFile bool) string {
	name, _, _ := strings.Cut(inner, "|")
	name = strings.TrimSpace(name)
	file, frag, _ := strings.Cut(name, "#")
	if isAttachmentName(file) {
		label := path.Base(file)
		an, ok := c.attach(file)
		if !ok {
			c.rep.unresolved(c.file, c.line, file)
			return Esc(label) + "［未解決］"
		}
		href := "attachment:" + an
		if strings.HasPrefix(frag, "page=") {
			href += "#" + frag
		}
		kind := "［画像］"
		if strings.EqualFold(path.Ext(an), ".pdf") {
			kind = "［PDF］"
		}
		if !plainFile {
			c.note("embed-file", an+" as an attachment link (only an image on its own line becomes a figure)")
		}
		if c.inLink {
			return Esc(label)
		}
		return kind + `<a href="` + EscAttr(href) + `">` + Esc(label) + `</a>`
	}
	if strings.EqualFold(path.Ext(file), ".svg") || path.Ext(file) != "" && !strings.EqualFold(path.Ext(file), ".md") {
		c.note("embed-unsupported", name)
		return Esc(name)
	}
	c.note("embed-note", name+" as a link")
	if c.inLink {
		return Esc(name)
	}
	return "［埋め込み］" + c.page.AddLink(&Link{Target: strings.TrimSuffix(file, ".md"), Anchor: frag, Text: Esc(strings.TrimSuffix(name, ".md")), File: c.file, Line: c.line})
}

// --- blocks

// blocks converts non-heading blocks; anchorSec receives block ids (^id).
func (c *mdConv) blocks(bs []*mdBlock, anchorSec string) []*Block {
	var out []*Block
	for i := 0; i < len(bs); i++ {
		var next *mdBlock
		if i+1 < len(bs) {
			next = bs[i+1]
		}
		if fig, consumed, ok := c.imageFigure(bs[i], next); ok {
			out = append(out, fig)
			if consumed {
				i++
			}
			continue
		}
		out = append(out, c.block(bs[i], anchorSec)...)
	}
	return out
}

func (c *mdConv) mk(kind, h string, b *mdBlock) *Block {
	return &Block{Kind: kind, HTML: h, Src: b.src, File: c.file, Line: b.line}
}

func (c *mdConv) block(b *mdBlock, anchorSec string) []*Block {
	c.line = b.line
	switch b.kind {
	case "para":
		text := b.text
		if t := strings.TrimSpace(text); strings.HasPrefix(t, "^") && blockIDRe.MatchString(" "+t) {
			c.page.Anchor(t, anchorSec) // a block id on its own line names the block before it
			return nil
		}
		if m := blockIDRe.FindStringSubmatch(text); m != nil {
			c.page.Anchor("^"+m[1], anchorSec)
			text = text[:len(text)-len(m[0])]
		}
		return []*Block{c.mk("p", P(c.inline(text)), b)}
	case "heading":
		c.note("heading-flattened", "level "+fmt.Sprint(b.level)+" heading as a bold paragraph")
		c.page.Anchor(b.text, anchorSec)
		return []*Block{c.mk("p", P("<strong>"+c.inline(b.text)+"</strong>"), b)}
	case "list":
		var hoisted []*Block
		h := c.list(b, &hoisted)
		return append([]*Block{c.mk("list", h, b)}, hoisted...)
	case "code":
		lang := strings.ToLower(b.lang)
		dl := CodeLang(lang)
		switch lang {
		case "dataview", "dataviewjs", "query", "tasks", "mermaid", "excalidraw", "chart", "kanban":
			c.note("plugin-block", lang+" kept as code")
		default:
			if lang != "" && dl == "" {
				c.note("code-language", lang+" is not a language name data-lang accepts")
			}
		}
		return []*Block{c.mk("pre", PreLang(b.code, dl), b)}
	case "math":
		if !TexBalanced(b.code) || strings.TrimSpace(b.code) == "" {
			c.note("math-braces", "display math with unbalanced braces kept as code")
			return []*Block{c.mk("pre", Pre("$$"+b.code+"$$"), b)}
		}
		return []*Block{c.mk("math", MathBlock(b.code), b)}
	case "quote":
		return c.quote(b, anchorSec)
	case "table":
		return []*Block{c.mk("table", c.table(b), b)}
	case "hr":
		c.note("hr-dropped", "")
		return nil
	case "html":
		c.note("raw-html", "HTML block escaped as code")
		return []*Block{c.mk("pre", Pre(b.code), b)}
	case "comment":
		c.note("comment-dropped", "")
		return nil
	case "fndef":
		return nil // collected before
	}
	return nil
}

func (c *mdConv) list(b *mdBlock, hoisted *[]*Block) string {
	tag := "ul"
	if b.ordered {
		tag = "ol"
		if b.start != 1 {
			c.note("list-start", fmt.Sprintf("numbering starts at %d (the vocabulary's ol has no start)", b.start))
		}
	}
	var s strings.Builder
	s.WriteString("<" + tag + ">")
	for _, it := range b.items {
		c.line = it.line
		s.WriteString("<li>")
		switch it.task {
		case " ":
			s.WriteString("☐ ")
		case "x":
			s.WriteString("☑ ")
		}
		paras := 0
		for _, k := range it.blocks {
			switch k.kind {
			case "para":
				text := k.text
				if m := blockIDRe.FindStringSubmatch(text); m != nil {
					text = text[:len(text)-len(m[0])]
				}
				if paras > 0 {
					s.WriteString(" ")
				}
				s.WriteString(c.inline(text))
				paras++
			case "list":
				s.WriteString(c.list(k, hoisted))
			case "math":
				if TexBalanced(k.code) && strings.TrimSpace(k.code) != "" {
					s.WriteString(MathBlock(k.code))
				} else {
					s.WriteString(Esc("$$" + k.code + "$$"))
				}
			default:
				c.note("list-block-hoisted", k.kind+" inside a list item moved after the list")
				*hoisted = append(*hoisted, c.block(k, "")...)
			}
		}
		s.WriteString("</li>")
	}
	s.WriteString("</" + tag + ">")
	return s.String()
}

var calloutKinds = map[string]string{
	"note": "note", "info": "note", "abstract": "note", "summary": "note", "tldr": "note", "todo": "note", "quote": "note",
	"cite": "note", "example": "note", "question": "note", "help": "note", "faq": "note",
	"tip": "tip", "hint": "tip", "important": "tip", "success": "tip", "check": "tip", "done": "tip",
	"warning": "caution", "caution": "caution", "attention": "caution", "danger": "caution", "error": "caution",
	"bug": "caution", "failure": "caution", "fail": "caution", "missing": "caution",
}

func (c *mdConv) quote(b *mdBlock, anchorSec string) []*Block {
	kind := "note"
	var inner strings.Builder
	if b.callout != "" {
		k, ok := calloutKinds[b.callout]
		if !ok {
			c.note("callout-kind", b.callout+" as note")
			k = "note"
		}
		kind = k
		if b.ctitle != "" {
			inner.WriteString(P("<strong>" + c.inline(b.ctitle) + "</strong>"))
		}
	} else {
		c.note("blockquote", "as a note callout")
	}
	var hoisted []*Block
	for _, k := range b.kids {
		c.line = k.line
		switch k.kind {
		case "para":
			inner.WriteString(P(c.inline(k.text)))
		case "list":
			inner.WriteString(c.list(k, &hoisted))
		case "quote":
			for _, kk := range k.kids {
				if kk.kind == "para" {
					inner.WriteString(P(c.inline(kk.text)))
				}
			}
			c.note("nested-quote", "flattened")
		case "heading":
			inner.WriteString(P("<strong>" + c.inline(k.text) + "</strong>"))
		default:
			c.note("callout-block-hoisted", k.kind+" inside a callout moved after it")
			hoisted = append(hoisted, c.block(k, anchorSec)...)
		}
	}
	if inner.Len() == 0 {
		inner.WriteString(P(Esc("（空の" + map[bool]string{true: "コールアウト", false: "引用"}[b.callout != ""] + "）")))
	}
	return append([]*Block{c.mk("aside", `<aside data-kind="`+kind+`">`+inner.String()+`</aside>`, b)}, hoisted...)
}

func (c *mdConv) table(b *mdBlock) string {
	conv := func(rows [][]string) [][]string {
		out := make([][]string, len(rows))
		for i, r := range rows {
			out[i] = make([]string, len(r))
			for j, cell := range r {
				out[i][j] = c.inline(cell)
			}
		}
		return out
	}
	head := conv([][]string{b.head})
	body := conv(b.rows)
	if Ragged(head, body) {
		c.note("table-ragged", "rows padded to the widest row")
		// cut cells beyond the header width only when the header is wider
	}
	emptyHead := true
	for _, h := range b.head {
		if strings.TrimSpace(h) != "" {
			emptyHead = false
		}
	}
	if emptyHead {
		c.note("table-empty-header", "header row dropped")
		head = nil
	}
	return Table("", head, body)
}

// footnoteItems renders the referenced footnotes as list items of the references section.
func (c *mdConv) footnoteItems() {
	for k := 0; k < len(c.fnOrder); k++ {
		id := c.fnOrder[k]
		d := c.fnDefs[id]
		c.line = d.line
		text := c.inline(strings.ReplaceAll(strings.TrimSpace(d.text), "\n\n", " "))
		c.cites = append(c.cites, &Block{Kind: "li", HTML: "<li>注" + Esc(id) + ": " + text + "</li>", Src: d.src, File: c.file, Line: d.line})
	}
}
