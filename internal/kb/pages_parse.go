package kb

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Parsing for the page checker. A page is parsed twice: by a strict tokenizer pass that
// requires explicit, properly nested tags and records line and column of every node,
// and by the HTML5 tree builder that browsers use. The two trees must agree node for
// node (template contents aside), so what the checker validates is exactly the DOM the
// SPA will build from the stored HTML.

// MaxPageBytes caps a page's HTML.
const MaxPageBytes = 1 << 20

// maxDepth caps element nesting, widgets included.
const maxDepth = 128

type pos struct{ line, col int }

type snode struct {
	tag      string
	attrs    []html.Attribute
	p        pos
	text     string
	isText   bool
	kids     []*snode
	parent   *snode
	selfEnd  bool // written as <x/>
	template bool
}

// doc is one parsed page.
type doc struct {
	src   string
	lines []int // byte offset of each line start
	nodes []*html.Node
	pos   map[*html.Node]pos
	probs []Problem
	fatal bool // no usable tree
	// the last position computed, for linear column counting
	lastLine, lastOff, lastCol int
}

func (d *doc) at(off int) pos {
	i := sort.Search(len(d.lines), func(i int) bool { return d.lines[i] > off }) - 1
	if i < 0 {
		i = 0
	}
	// columns count runes from the line start; continue from the last position on the
	// same line so a long single-line page stays linear
	from, col := d.lines[i], 1
	if d.lastLine == i && d.lastOff <= off && d.lastOff >= from {
		from, col = d.lastOff, d.lastCol
	}
	col += utf8.RuneCountInString(d.src[from:off])
	d.lastLine, d.lastOff, d.lastCol = i, off, col
	return pos{line: i + 1, col: col}
}

func (d *doc) errAt(p pos, code, format string, a ...any) {
	d.probs = append(d.probs, Problem{Line: p.line, Col: p.col, Severity: "error", Code: code, Message: fmt.Sprintf(format, a...)})
}

// posOf is a node's position, or its nearest mapped ancestor's.
func (d *doc) posOf(n *html.Node) pos {
	for x := n; x != nil; x = x.Parent {
		if p, ok := d.pos[x]; ok {
			return p
		}
	}
	return pos{1, 1}
}

// normalizeNewlines applies the HTML input stream preprocessing for line breaks.
func normalizeNewlines(s string) string {
	if !strings.Contains(s, "\r") {
		return s
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

var voidElements = map[string]bool{"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true, "img": true,
	"input": true, "keygen": true, "link": true, "meta": true, "param": true, "source": true, "track": true, "wbr": true}

// rawTextElements hold unescaped text in the HTML namespace.
var rawTextElements = map[string]bool{"script": true, "style": true, "xmp": true, "iframe": true, "noembed": true,
	"noframes": true, "noscript": true, "plaintext": true}

// parseDoc runs both parses and maps positions onto the HTML5 tree.
func parseDoc(src string) *doc {
	src = normalizeNewlines(src)
	d := &doc{src: src, lines: []int{0}, pos: map[*html.Node]pos{}, lastLine: -1}
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			d.lines = append(d.lines, i+1)
		}
	}
	if len(src) > MaxPageBytes {
		d.errAt(pos{1, 1}, "too-large", "the page is %d bytes; at most %d", len(src), MaxPageBytes)
		d.fatal = true
		return d
	}
	if !utf8.ValidString(src) {
		d.errAt(pos{1, 1}, "encoding", "the page is not valid UTF-8")
		d.fatal = true
		return d
	}
	for i, r := range src {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0xfffe || r == 0xffff {
			d.errAt(d.at(i), "control-char", "control character U+%04X", r)
			d.fatal = true
			return d
		}
	}
	root := d.strict()
	if d.fatal {
		return d
	}
	nodes, err := html.ParseFragment(strings.NewReader(src), bodyContext())
	if err != nil {
		d.errAt(pos{1, 1}, "parse", "%v", err)
		d.fatal = true
		return d
	}
	d.nodes = nodes
	holder := &html.Node{Type: html.DocumentNode}
	for _, n := range nodes {
		holder.AppendChild(n)
	}
	d.match(root, holder)
	return d
}

func bodyContext() *html.Node {
	return &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}
}

// sectionOfS is the id of the innermost section around a strict node.
func sectionOfS(n *snode) string {
	for x := n; x != nil; x = x.parent {
		if x.tag == "section" {
			for _, a := range x.attrs {
				if a.Key == "id" {
					return a.Val
				}
			}
			return ""
		}
	}
	return ""
}

func (d *doc) errIn(n *snode, p pos, code, format string, a ...any) {
	d.errAt(p, code, format, a...)
	d.probs[len(d.probs)-1].Section = sectionOfS(n)
}

// textPos is where a text token's first visible character is.
func (d *doc) textPos(start int, text string) pos {
	if i := strings.IndexFunc(text, func(r rune) bool { return !isSpace(r) }); i > 0 && start+i <= len(d.src) {
		if strings.HasPrefix(d.src[start:], text[:i]) {
			return d.at(start + i)
		}
	}
	return d.at(start)
}

// strict builds the explicit tree. Outside widget templates, comments, doctypes and
// mismatched or implied tags are errors; inside them the tree is built quietly (for
// positions only) the way the HTML5 builder would.
func (d *doc) strict() *snode {
	z := html.NewTokenizer(strings.NewReader(d.src))
	root := &snode{tag: "#root"}
	stack := []*snode{root}
	off := 0
	tpls := 0 // open templates on the stack
	foreign := func() bool {
		for i := len(stack) - 1; i > 0; i-- {
			switch stack[i].tag {
			case "svg", "math":
				return true
			case "foreignobject", "desc", "title":
				return false
			}
		}
		return false
	}
	pop := func(to int) {
		for len(stack) > to {
			if stack[len(stack)-1].template {
				tpls--
			}
			stack = stack[:len(stack)-1]
		}
	}
	for {
		tt := z.Next()
		start := off
		off += len(z.Raw())
		if tt == html.ErrorToken {
			if !errors.Is(z.Err(), io.EOF) {
				d.errAt(d.at(start), "parse", "%v", z.Err())
				d.fatal = true
			}
			break
		}
		p := d.at(start)
		tok := z.Token()
		name := strings.ToLower(tok.Data)
		top := stack[len(stack)-1]
		quiet := tpls > 0
		switch tt {
		case html.TextToken:
			if n := len(top.kids); n > 0 && top.kids[n-1].isText {
				top.kids[n-1].text += tok.Data
			} else {
				top.kids = append(top.kids, &snode{isText: true, text: tok.Data, p: d.textPos(start, tok.Data), parent: top})
			}
		case html.CommentToken:
			if !quiet {
				d.errIn(top, p, "comment", "comments (and <!…>, <?…> constructs) are not part of the vocabulary")
			}
		case html.DoctypeToken:
			if !quiet {
				d.errIn(top, p, "doctype", "a page is a fragment: no doctype")
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			n := &snode{tag: name, attrs: tok.Attr, p: p, parent: top, selfEnd: tt == html.SelfClosingTagToken}
			top.kids = append(top.kids, n)
			inForeign := foreign() || name == "svg" || name == "math"
			if inForeign && (rawTextElements[name] || name == "title" || name == "textarea") {
				// browsers read these as markup inside SVG and MathML; the HTML5 tree
				// below does not, so a disagreement surfaces in match
				z.NextIsNotRawText()
			}
			switch {
			case voidElements[name] && !inForeign:
			case tt == html.SelfClosingTagToken && inForeign:
			case tt == html.SelfClosingTagToken && !quiet:
				d.errIn(n, p, "self-closing", "<%s/> does not close the element in HTML; write <%s></%s>", name, name, name)
				d.fatal = true
				return root
			default:
				stack = append(stack, n)
				if name == "template" {
					n.template = true
					tpls++
				}
			}
			if len(stack) > maxDepth {
				d.errIn(n, p, "too-deep", "elements nest more than %d levels", maxDepth)
				d.fatal = true
				return root
			}
		case html.EndTagToken:
			if voidElements[name] && !foreign() {
				if !quiet {
					d.errIn(top, p, "stray-end-tag", "end tag </%s> of a void element", name)
					d.fatal = true
				}
				break
			}
			if len(stack) > 1 && top.tag == name {
				pop(len(stack) - 1)
				break
			}
			found := -1
			for i := len(stack) - 1; i > 0; i-- {
				if stack[i].tag == name {
					found = i
					break
				}
				if quiet && stack[i].template {
					break // an end tag inside a template does not close what is outside it
				}
			}
			switch {
			case quiet && found > 0:
				pop(found)
			case quiet:
			case found < 0:
				d.errIn(top, p, "stray-end-tag", "end tag </%s> without a matching start tag", name)
				d.fatal = true
			default:
				d.errIn(top, p, "end-tag-mismatch", "end tag </%s> does not match <%s> opened on line %d", name, top.tag, top.p.line)
				d.fatal = true
				pop(found)
			}
		}
	}
	if len(stack) > 1 {
		top := stack[len(stack)-1]
		for _, x := range stack[1:] {
			if x.template {
				top = x
				break
			}
		}
		d.errIn(top, top.p, "unclosed", "<%s> is never closed", top.tag)
		d.fatal = true
	}
	return root
}

// h5kids lists a node's element and text children (comments dropped).
func h5kids(n *html.Node) []*html.Node {
	var out []*html.Node
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode || c.Type == html.TextNode {
			out = append(out, c)
		}
	}
	return out
}

func attrSet(as []html.Attribute) string {
	var ks []string
	for _, a := range as {
		k := strings.ToLower(a.Key)
		if a.Namespace != "" {
			k = a.Namespace + ":" + k
		}
		ks = append(ks, k+"="+a.Val)
	}
	sort.Strings(ks)
	return strings.Join(ks, "\x00")
}

func sameNode(a *snode, b *html.Node) bool {
	if a.isText {
		return b.Type == html.TextNode && a.text == b.Data
	}
	return b.Type == html.ElementNode && a.tag == strings.ToLower(b.Data) && attrSet(a.attrs) == attrSet(b.Attr)
}

// strictKids are a strict node's children as the tree builder sees them: one newline
// right after <pre>, <textarea> and <listing> is dropped.
func strictKids(s *snode) []*snode {
	sk := s.kids
	if len(sk) > 0 && sk[0].isText && (s.tag == "pre" || s.tag == "textarea" || s.tag == "listing") && strings.HasPrefix(sk[0].text, "\n") {
		c := *sk[0]
		c.text = c.text[1:]
		sk = append([]*snode{&c}, sk[1:]...)
		if c.text == "" {
			sk = sk[1:]
		}
	}
	return sk
}

// match walks the strict and the HTML5 trees together, recording positions, and
// reports the first place where a browser would build a different tree. Template
// contents are free HTML: matched as far as they agree, for positions only.
func (d *doc) match(s *snode, h *html.Node) bool {
	if h.Type == html.ElementNode {
		d.pos[h] = s.p
	}
	sk, hk := strictKids(s), h5kids(h)
	for i := 0; i < len(sk) || i < len(hk); i++ {
		if i >= len(sk) || i >= len(hk) || !sameNode(sk[i], hk[i]) {
			if d.inTemplate(s) {
				return true
			}
			p, at, what := s.p, s, "the content of <"+s.tag+">"
			if i < len(sk) {
				p, at = sk[i].p, sk[i]
				what = "this <" + sk[i].tag + ">"
				if sk[i].isText {
					what = "this text"
				}
			}
			d.errIn(at, p, "parse-mismatch", "a browser would read %s differently (an implied, closed or moved element); close every element explicitly and follow the content model", what)
			d.fatal = true
			return false
		}
		if sk[i].isText {
			d.pos[hk[i]] = sk[i].p
			continue
		}
		if !d.match(sk[i], hk[i]) && !d.inTemplate(sk[i]) {
			return false
		}
	}
	return true
}

func (d *doc) inTemplate(s *snode) bool {
	for x := s; x != nil; x = x.parent {
		if x.template {
			return true
		}
	}
	return false
}

// --- canonical serialisation

// serialize writes n deterministically: attributes in source order, text escaped
// minimally (& and <; " and & in attributes), so an author's text survives byte for byte.
func serialize(b *strings.Builder, n *html.Node) {
	switch n.Type {
	case html.TextNode:
		if p := n.Parent; p != nil && p.Type == html.ElementNode && p.Namespace == "" && rawTextElements[p.Data] {
			b.WriteString(n.Data)
			return
		}
		escapeTextTo(b, n.Data)
	case html.CommentNode:
		b.WriteString("<!--" + n.Data + "-->")
	case html.ElementNode:
		b.WriteByte('<')
		b.WriteString(n.Data)
		for _, a := range n.Attr {
			b.WriteByte(' ')
			if a.Namespace != "" {
				b.WriteString(a.Namespace + ":")
			}
			b.WriteString(a.Key)
			if a.Val == "" && (a.Key == "data-widget" || a.Key == "data-desc") {
				continue
			}
			b.WriteString(`="`)
			escapeAttrTo(b, a.Val)
			b.WriteByte('"')
		}
		if n.Namespace != "" && n.FirstChild == nil {
			b.WriteString("/>")
			return
		}
		b.WriteByte('>')
		if n.Namespace == "" && voidElements[n.Data] {
			return
		}
		if c := n.FirstChild; c != nil && c.Type == html.TextNode && strings.HasPrefix(c.Data, "\n") && n.Namespace == "" &&
			(n.Data == "pre" || n.Data == "textarea" || n.Data == "listing") {
			b.WriteByte('\n')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			serialize(b, c)
		}
		b.WriteString("</" + n.Data + ">")
	case html.DocumentNode:
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			serialize(b, c)
		}
	}
}

func escapeTextTo(b *strings.Builder, s string) {
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		default:
			b.WriteRune(r)
		}
	}
}

func escapeText(s string) string {
	var b strings.Builder
	escapeTextTo(&b, s)
	return b.String()
}

func escapeAttrTo(b *strings.Builder, s string) {
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '"':
			b.WriteString("&quot;")
		default:
			b.WriteRune(r)
		}
	}
}

func outerHTML(n *html.Node) string {
	var b strings.Builder
	serialize(&b, n)
	return b.String()
}

// article finds the single article among the top-level nodes.
func articleOf(nodes []*html.Node) *html.Node {
	for _, n := range nodes {
		if n.Type == html.ElementNode && n.DataAtom == atom.Article && n.Namespace == "" {
			return n
		}
	}
	return nil
}

// canonicalOf is the canonical form of a parsed page: the article and a final newline.
func canonicalOf(nodes []*html.Node) string {
	art := articleOf(nodes)
	if art == nil {
		return ""
	}
	return outerHTML(art) + "\n"
}

// parseLenient is the HTML5 parse alone (stored pages, old versions, splicing).
func parseLenient(src string) ([]*html.Node, *html.Node, error) {
	nodes, err := html.ParseFragment(strings.NewReader(normalizeNewlines(src)), bodyContext())
	if err != nil {
		return nil, nil, err
	}
	art := articleOf(nodes)
	if art == nil {
		return nil, nil, errorf("the page has no article element")
	}
	return nodes, art, nil
}

// Canonical returns the canonical serialisation of a page: what the store keeps. It
// does not check the vocabulary; a page that is canonical stays byte-identical.
func Canonical(src string) (string, error) {
	nodes, _, err := parseLenient(src)
	if err != nil {
		return "", err
	}
	return canonicalOf(nodes), nil
}
