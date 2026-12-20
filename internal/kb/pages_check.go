package kb

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"

	"golang.org/x/net/html"
)

// The vocabulary checks (docs/page-vocabulary.md) over the HTML5 tree. Everything is an
// allow-list: an element, attribute or value not named here is refused.

type set map[string]bool

func setOf(xs ...string) set {
	s := set{}
	for _, x := range xs {
		s[x] = true
	}
	return s
}

func (s set) plus(xs ...string) set {
	o := set{}
	for k := range s {
		o[k] = true
	}
	for _, x := range xs {
		o[x] = true
	}
	return o
}

func (s set) minus(xs ...string) set {
	o := s.plus()
	for _, x := range xs {
		delete(o, x)
	}
	return o
}

const textChild = "#text"

var (
	flowSet   = setOf("p", "ul", "ol", "dl", "table", "figure", "aside", "pre", "div")
	inlineSet = setOf(textChild, "strong", "em", "code", "a", "span")
	svgShapes = setOf("g", "rect", "line", "path", "circle", "text", "use")
)

// htmlChildren is the content model of the HTML elements; the key set is the element list.
var htmlChildren = map[string]set{
	"article":    setOf("header", "section"),
	"header":     setOf("h1", "dl"),
	"section":    flowSet.plus("h2", "h3", "section"),
	"h1":         inlineSet,
	"h2":         inlineSet,
	"h3":         inlineSet,
	"p":          inlineSet,
	"li":         inlineSet.plus("ul", "ol", "p", "div", "cite"),
	"dt":         inlineSet,
	"dd":         inlineSet.plus("p", "ul", "ol", "div"),
	"ul":         setOf("li"),
	"ol":         setOf("li"),
	"dl":         setOf("dt", "dd"),
	"strong":     inlineSet.minus("strong"),
	"em":         inlineSet.minus("em"),
	"a":          inlineSet.minus("a"),
	"code":       setOf(textChild),
	"span":       setOf(textChild),
	"div":        setOf(textChild),
	"pre":        setOf("code"),
	"table":      setOf("caption", "thead", "tbody"),
	"caption":    inlineSet,
	"thead":      setOf("tr"),
	"tbody":      setOf("tr"),
	"tr":         setOf("th", "td"),
	"th":         inlineSet,
	"td":         inlineSet,
	"figure":     setOf("svg", "img", "template", "div", "pre", "figcaption", "p"),
	"img":        {},
	"figcaption": inlineSet,
	"aside":      setOf("p", "ul", "ol"),
	"cite":       setOf(textChild, "em", "code", "span"),
	"template":   {},
}

var svgChildren = map[string]set{
	"svg":      svgShapes.plus("defs"),
	"g":        svgShapes,
	"defs":     svgShapes.plus("clipPath"),
	"clipPath": setOf("path", "rect", "circle"),
	"text":     setOf(textChild, "tspan"),
	"tspan":    setOf(textChild),
	"rect":     {},
	"line":     {},
	"path":     {},
	"circle":   {},
	"use":      {},
}

// SVGClasses are the theme classes of inline figures.
var SVGClasses = []string{"box", "box-accent", "line", "line-accent", "txt", "txt-small", "txt-strong", "txt-mono"}

type attrRule struct {
	values set                 // nil: any value that passes check
	check  func(string) string // "" = valid, else what is expected
	class  bool                // space-separated class list
	code   string              // the problem code of a failed check ("" = attribute-value)
}

var (
	numRe       = regexp.MustCompile(`^[-+]?(\d+\.?\d*|\.\d+)([eE][-+]?\d+)?(px|%)?$`)
	pathRe      = regexp.MustCompile(`^[MmLlHhVvCcSsQqTtAaZz0-9eE.,+\-\s]*$`)
	viewBoxRe   = regexp.MustCompile(`^\s*[-+]?[\d.]+([eE][-+]?\d+)?([\s,]+[-+]?[\d.]+([eE][-+]?\d+)?){3}\s*$`)
	heightRe    = regexp.MustCompile(`^\d{2,4}$`)
	recordRefRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._:@-]{0,127}$`)
)

func checkNum(v string) string {
	if !numRe.MatchString(strings.TrimSpace(v)) {
		return "a number"
	}
	return ""
}

func checkRe(re *regexp.Regexp, what string) func(string) string {
	return func(v string) string {
		if !re.MatchString(v) {
			return what
		}
		return ""
	}
}

var svgClass = attrRule{values: setOf(SVGClasses...), class: true}
var numAttr = attrRule{check: checkNum}

var htmlAttrs = map[string]map[string]attrRule{
	"img":     {"src": {check: checkImgSrc, code: "img-src"}, "alt": {}, "width": {check: checkPixels, code: "img-size"}, "height": {check: checkPixels, code: "img-size"}},
	"code":    {"data-lang": {check: checkRe(codeLangRe, "a language name (letters, digits, + # -, at most 24)"), code: "code-lang"}},
	"article": {"data-type": {}, "data-item": {}, "data-basis": {check: checkBasis, code: "basis"}},
	"section": {"id": {}, "data-role": {}, "data-item": {}, "data-basis": {check: checkBasis, code: "basis"},
		"data-observed": {check: checkBasisDate, code: "basis"}, "data-commit": {check: checkBasisCommit, code: "basis"},
		"data-env": {check: checkBasisEnv, code: "basis"}, "data-depends": {check: checkBasisDepends, code: "basis"}},
	"figure": {"id": {}},
	"pre":    {"data-diagram": {values: setOf("drawio")}},
	"th":     {"scope": {values: setOf("col", "row")}},
	"a":      {"href": {}},
	"span":   {"class": {values: setOf("math"), class: true}},
	"div": {"class": {values: setOf("math"), class: true}, "data-record": {check: checkRecordRef},
		"data-pages": {check: checkPagesRef}},
	"p":        {"data-desc": {values: setOf("")}},
	"aside":    {"data-kind": {values: setOf("caution", "tip", "note")}},
	"template": {"data-widget": {values: setOf("")}, "data-height": {}},
	"cite":     {"data-kind": {}, "data-ref": {}},
}

var svgAttrs = map[string]map[string]attrRule{
	"svg":      {"viewBox": {check: checkRe(viewBoxRe, "four numbers")}, "role": {values: setOf("img")}, "aria-hidden": {values: setOf("true")}},
	"g":        shapeAttrs(nil),
	"rect":     shapeAttrs(map[string]attrRule{"x": numAttr, "y": numAttr, "width": numAttr, "height": numAttr, "rx": numAttr, "ry": numAttr}),
	"line":     shapeAttrs(map[string]attrRule{"x1": numAttr, "y1": numAttr, "x2": numAttr, "y2": numAttr}),
	"path":     shapeAttrs(map[string]attrRule{"d": {check: checkRe(pathRe, "path data")}}),
	"circle":   shapeAttrs(map[string]attrRule{"cx": numAttr, "cy": numAttr, "r": numAttr}),
	"use":      shapeAttrs(map[string]attrRule{"href": {check: checkUseHref, code: "use-href"}, "x": numAttr, "y": numAttr, "width": numAttr, "height": numAttr}),
	"text":     {"x": numAttr, "y": numAttr, "dx": numAttr, "dy": numAttr, "text-anchor": {values: setOf("start", "middle", "end")}, "class": svgClass, "transform": transformAttr, "id": svgIDAttr, "clip-path": clipAttr},
	"tspan":    {"x": numAttr, "y": numAttr, "dx": numAttr, "dy": numAttr, "class": svgClass},
	"defs":     {},
	"clipPath": {"id": svgIDAttr, "transform": transformAttr, "clipPathUnits": {values: setOf("userSpaceOnUse", "objectBoundingBox")}},
}

// maxAttrBytes caps attribute values outside widgets.
const maxAttrBytes = 16 << 10

// widgetLoads are elements that load or submit documents; a widget must not use them.
var widgetLoads = setOf("link", "iframe", "frame", "frameset", "object", "embed", "applet", "portal", "base", "meta", "form", "fencedframe")

// foreignRaw are elements that browsers parse differently inside SVG and MathML.
var foreignRaw = setOf("style", "script", "title", "textarea", "xmp", "iframe", "noembed", "noframes", "noscript", "plaintext", "template")

// CiteKinds are the typed reference kinds of 出典.
var CiteKinds = []string{"issue", "pr", "paper", "book", "web", "session"}

var (
	ghRefRe    = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#\d+$`)
	doiRe      = regexp.MustCompile(`^doi:10\.\d{4,9}/\S+$`)
	arxivRe    = regexp.MustCompile(`^arxiv:\d{4}\.\d{4,5}(v\d+)?$`)
	isbnRe     = regexp.MustCompile(`^isbn:[0-9][0-9-]{8,16}[0-9Xx]$`)
	sessionRe  = regexp.MustCompile(`^session:[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	itemLinkRe = regexp.MustCompile(`^item:([a-z0-9][a-z0-9-]{0,63})$`)
	pageLinkRe = regexp.MustCompile(`^page:([a-z0-9][a-z0-9-]{0,63})(#([a-z][a-z0-9-]*))?$`)
	anchorRe   = regexp.MustCompile(`^#([a-z][a-z0-9-]*)$`)
	recordRe   = regexp.MustCompile(`^record:([1-9][0-9]{0,17})$`)
	attachRe   = regexp.MustCompile(`^attachment:([^/\\:#?\x00-\x1f]{1,200})(#page=([1-9]\d{0,5}))?$`)
	schemeRe   = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]*):`)
)

// httpsURL accepts an absolute https URL without credentials or spaces.
func httpsURL(v string) bool {
	if strings.ContainsAny(v, " \t\n\"'<>\\") {
		return false
	}
	u, err := url.Parse(v)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

func citeRefProblem(kind, ref string) string {
	switch kind {
	case "issue", "pr":
		if ghRefRe.MatchString(ref) || httpsURL(ref) {
			return ""
		}
		return "owner/repo#N or an https:// URL"
	case "paper":
		if doiRe.MatchString(ref) || arxivRe.MatchString(ref) || httpsURL(ref) {
			return ""
		}
		return "doi:…, arxiv:NNNN.NNNNN or an https:// URL"
	case "book":
		if strings.HasPrefix(ref, "isbn:") && !isbnRe.MatchString(ref) {
			return "isbn: followed by the ISBN"
		}
		if ref == "" || len(ref) > 300 || schemeRe.MatchString(ref) && !strings.HasPrefix(ref, "isbn:") {
			return "the book (free text, at most 300 bytes) or isbn:…"
		}
		return ""
	case "web":
		if httpsURL(ref) {
			return ""
		}
		return "an https:// URL"
	case "session":
		if sessionRe.MatchString(ref) {
			return ""
		}
		return "session:ID"
	}
	return "a known kind"
}

// pageCheck is one run of the checker.
type pageCheck struct {
	d       *doc
	typ     *PageType
	typName string
	known   *KnownTargets
	probs   []Problem
	ids     map[string]pos // section and figure ids of this page
	links   []*html.Node
	imgs    []*html.Node
	secOf   map[*html.Node]string
	// use elements and their instantiated nodes over the whole page
	pageUses, pageInst int
}

func (c *pageCheck) add(n *html.Node, sev, code, format string, a ...any) {
	p := c.d.posOf(n)
	c.probs = append(c.probs, Problem{Line: p.line, Col: p.col, Severity: sev, Code: code, Section: c.sectionOf(n), Message: fmt.Sprintf(format, a...)})
}

func (c *pageCheck) err(n *html.Node, code, format string, a ...any) {
	c.add(n, "error", code, format, a...)
}

func (c *pageCheck) warn(n *html.Node, code, format string, a ...any) {
	c.add(n, "warning", code, format, a...)
}

func (c *pageCheck) sectionOf(n *html.Node) string {
	for x := n; x != nil; x = x.Parent {
		if x.Type == html.ElementNode && x.Data == "section" && x.Namespace == "" {
			return attr(x, "id")
		}
	}
	return ""
}

func elems(n *html.Node) []*html.Node {
	var out []*html.Node
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			out = append(out, c)
		}
	}
	return out
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key && a.Namespace == "" {
			return true
		}
	}
	return false
}

func isEl(n *html.Node, tag string) bool {
	return n != nil && n.Type == html.ElementNode && n.Data == tag && n.Namespace == ""
}

func nonBlank(s string) bool { return strings.TrimSpace(s) != "" }

// elementName is the name used in messages.
func elementName(n *html.Node) string {
	if n.Namespace != "" && n.Namespace != "svg" {
		return n.Namespace + " " + n.Data
	}
	return n.Data
}

// walk checks elements, attributes and the content model, depth first.
func (c *pageCheck) walk(n *html.Node, depth int) {
	for x := n.FirstChild; x != nil; x = x.NextSibling {
		switch x.Type {
		case html.CommentNode:
			c.err(x, "comment", "comments are not part of the vocabulary")
		case html.TextNode:
			if nonBlank(x.Data) && !c.textAllowed(n) {
				c.err(x, "text-not-allowed", "text directly inside <%s>", elementName(n))
			}
		case html.ElementNode:
			c.element(x, n)
			if x.Data == "template" && x.Namespace == "" {
				c.widgetContent(x)
				continue
			}
			c.walk(x, depth+1)
		}
	}
}

func (c *pageCheck) textAllowed(parent *html.Node) bool {
	if parent.Type != html.ElementNode {
		return false
	}
	if parent.Namespace == "svg" {
		return svgChildren[parent.Data][textChild]
	}
	if parent.Namespace != "" {
		return false
	}
	if _, known := htmlChildren[parent.Data]; !known {
		return true // the unknown element itself is reported
	}
	if parent.Data == "div" && (hasAttr(parent, "data-record") || hasAttr(parent, "data-pages")) {
		return false
	}
	return htmlChildren[parent.Data][textChild]
}

func (c *pageCheck) element(n, parent *html.Node) {
	name := n.Data
	var allowed set
	var rules map[string]attrRule
	switch n.Namespace {
	case "":
		_, ok := htmlChildren[name]
		if !ok {
			c.err(n, "unknown-element", "unknown element <%s>", name)
			return
		}
		rules = htmlAttrs[name]
		switch {
		case parent.Type != html.ElementNode:
			if name != "article" {
				c.err(n, "article", "the page must be exactly one <article>")
				return
			}
		case parent.Namespace == "":
			allowed = htmlChildren[parent.Data]
		default:
			allowed = svgChildren[parent.Data]
		}
	case "svg":
		if _, ok := svgChildren[name]; !ok {
			c.err(n, "svg-element", "<%s> is not in the SVG whitelist (%s)", name, svgElementList)
			return
		}
		rules = svgAttrs[name]
		switch {
		case name == "svg":
			allowed = htmlChildren[parent.Data]
			if parent.Namespace != "" {
				allowed = nil
			}
		case parent.Namespace == "svg":
			allowed = svgChildren[parent.Data]
		}
	default:
		c.err(n, "unknown-element", "<%s> is not accepted (MathML: write TeX in <span class=\"math\">)", elementName(n))
		return
	}
	if parent.Type == html.ElementNode && !allowed[name] {
		c.err(n, "misplaced-element", "<%s> is not allowed inside <%s>", name, elementName(parent))
	}
	seen := map[string]bool{}
	for _, a := range n.Attr {
		key := a.Key
		if a.Namespace != "" {
			key = a.Namespace + ":" + a.Key
		}
		if seen[key] {
			c.err(n, "duplicate-attribute", "attribute %s is repeated on <%s>", key, name)
			continue
		}
		seen[key] = true
		r, ok := rules[a.Key]
		if a.Namespace != "" {
			ok = false
			if a.Namespace == "xlink" && a.Key == "href" {
				c.err(n, "use-href", "xlink:href on <%s>: write href=\"#id\" (same figure only)", name)
				continue
			}
		}
		lower := strings.ToLower(key)
		switch {
		case !ok && lower == "style":
			c.err(n, "style-attribute", "no inline style (attribute style on <%s>)", name)
			continue
		case !ok && strings.HasPrefix(lower, "on"):
			c.err(n, "event-attribute", "no event handlers (attribute %s on <%s>)", key, name)
			continue
		case !ok && (lower == "colspan" || lower == "rowspan"):
			c.err(n, "table-span", "no merged cells (%s): split the table or use a <dl>", key)
			continue
		case !ok:
			c.err(n, "unknown-attribute", "attribute %s is not allowed on <%s>", key, name)
			continue
		}
		if len(a.Val) > maxAttrBytes {
			c.err(n, "attribute-too-long", "attribute %s on <%s> is longer than %d bytes", key, name, maxAttrBytes)
			continue
		}
		if r.values != nil {
			vals := []string{a.Val}
			if r.class {
				vals = strings.Fields(a.Val)
				if len(vals) == 0 {
					vals = []string{""}
				}
			}
			for _, v := range vals {
				if !r.values[v] {
					code := "attribute-value"
					if r.class {
						code = "class-value"
					}
					var ok []string
					for k := range r.values {
						ok = append(ok, k)
					}
					sort.Strings(ok)
					c.err(n, code, "%s=%q is not allowed on <%s> (allowed: %s)", key, v, name, strings.Join(ok, ", "))
				}
			}
		}
		if r.check != nil {
			if want := r.check(a.Val); want != "" {
				code := r.code
				if code == "" {
					code = "attribute-value"
				}
				c.err(n, code, "%s=%q on <%s>: expected %s", key, clip(a.Val, 80), name, want)
			}
		}
	}
	if n.Namespace == "svg" {
		if name == "svg" && !hasAttr(n, "viewBox") {
			c.err(n, "svg-viewbox", "<svg> needs a viewBox")
		}
		if name == "svg" {
			c.svgRefs(n)
		}
		return
	}
	switch name {
	case "span", "div":
		isMath := attr(n, "class") == "math"
		if name == "div" && hasAttr(n, "data-pages") {
			if isMath || hasAttr(n, "data-record") {
				c.err(n, "class-value", "a page list embed has no class or data-record")
			}
			if !isEl(parent, "figure") {
				c.err(n, "record-misplaced", "a page list embed must sit in a <figure>")
			}
			if nonBlank(rawText(n)) || len(elems(n)) > 0 {
				c.err(n, "record-content", "a page list embed is an empty <div>")
			}
			break
		}
		if name == "div" && hasAttr(n, "data-record") {
			if isMath {
				c.err(n, "class-value", "a record embed has no class")
			}
			if !isEl(parent, "figure") {
				c.err(n, "record-misplaced", "a record embed must sit in a <figure>")
			}
			c.recordRef(n)
			break
		}
		if !isMath {
			c.err(n, "math-class", "<%s> needs class=\"math\" (or data-record or data-pages on <div>)", name)
			break
		}
		tex := rawText(n)
		if !nonBlank(tex) {
			c.err(n, "math-empty", "empty math")
		} else if !texBalanced(tex) {
			c.err(n, "tex-braces", "unbalanced braces in TeX: %s", collapse(tex))
		}
	case "p":
		if hasAttr(n, "data-desc") && !isEl(parent, "figure") {
			c.err(n, "desc-misplaced", "data-desc paragraphs belong in a <figure>")
		}
	case "pre":
		e := elems(n)
		if len(e) != 1 || !isEl(e[0], "code") || nonBlank(textDirect(n)) {
			c.err(n, "pre-code", "<pre> holds exactly one <code>")
		}
		if hasAttr(n, "data-diagram") != isEl(parent, "figure") {
			c.err(n, "misplaced-element", "<pre data-diagram> is a figure's medium, and a <pre> in a <figure> needs data-diagram")
		} else if hasAttr(n, "data-diagram") {
			if why := diagramProblem(rawText(n)); why != "" {
				c.err(n, "diagram-xml", "a diagram is uncompressed draw.io XML with the root <mxGraphModel>: %s", why)
			}
		}
	case "code":
		if hasAttr(n, "data-lang") && !isEl(parent, "pre") {
			c.err(n, "code-lang", "data-lang belongs on the <code> of a <pre>")
		}
	case "img":
		c.image(n, parent)
	case "th":
		if !hasAttr(n, "scope") {
			c.err(n, "th-scope", "<th> needs scope=\"col\" or scope=\"row\"")
		}
	case "table":
		c.table(n)
	case "figure":
		c.figure(n)
	case "aside":
		if !hasAttr(n, "data-kind") {
			c.err(n, "aside-kind", "<aside> needs data-kind = caution, tip or note")
		}
	case "a":
		c.links = append(c.links, n)
	case "dl":
		e := elems(n)
		if len(e) > 0 && !isEl(e[0], "dt") {
			c.err(n, "dl-shape", "a <dl> starts with a <dt>")
		}
		for i, x := range e {
			if isEl(x, "dt") && (i+1 == len(e) || !isEl(e[i+1], "dd")) {
				c.err(x, "dl-shape", "every <dt> is followed by a <dd>")
			}
		}
	case "cite":
		c.cite(n, parent)
	case "template":
		c.widget(n, parent)
	case "h1":
		if !isEl(parent, "header") {
			c.err(n, "heading-misplaced", "<h1> belongs in the header")
		}
	}
}

func textDirect(n *html.Node) string {
	var b strings.Builder
	for x := n.FirstChild; x != nil; x = x.NextSibling {
		if x.Type == html.TextNode {
			b.WriteString(x.Data)
		}
	}
	return b.String()
}

// texBalanced: braces nest and close, escaped braces (\{ \}) aside.
func texBalanced(t string) bool {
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

func (c *pageCheck) recordRef(n *html.Node) {
	ref := attr(n, "data-record")
	if checkRecordRef(ref) != "" {
		return // reported by the attribute rule
	}
	if nonBlank(rawText(n)) || len(elems(n)) > 0 {
		c.err(n, "record-content", "a record embed is an empty <div>")
	}
	if c.known != nil && c.known.Records != nil && !c.known.Records[ref] {
		c.warn(n, "record-unknown", "no record %q (the embed will show nothing)", ref)
	}
}

func (c *pageCheck) table(n *html.Node) {
	var counts []int
	var at []*html.Node
	e := elems(n)
	for i, part := range e {
		if isEl(part, "caption") && i != 0 {
			c.err(part, "table-shape", "<caption> comes first in a <table>")
		}
		if !isEl(part, "thead") && !isEl(part, "tbody") {
			continue
		}
		for _, tr := range elems(part) {
			counts = append(counts, len(elems(tr)))
			at = append(at, tr)
		}
	}
	if len(counts) == 0 {
		c.err(n, "table-shape", "a table without rows")
		return
	}
	for i := range counts {
		if counts[i] != counts[0] {
			c.err(at[i], "table-cells", "table rows have different cell counts (%d, not %d); no spans in this vocabulary", counts[i], counts[0])
			return
		}
	}
}

func (c *pageCheck) figure(f *html.Node) {
	var media []*html.Node
	var caps, descs []*html.Node
	e := elems(f)
	for _, x := range e {
		switch {
		case x.Data == "svg" && x.Namespace == "svg", isEl(x, "img"), isEl(x, "template"), isEl(x, "pre"),
			isEl(x, "div") && (hasAttr(x, "data-record") || hasAttr(x, "data-pages")):
			media = append(media, x)
		case isEl(x, "figcaption"):
			caps = append(caps, x)
		case isEl(x, "p") && hasAttr(x, "data-desc"):
			descs = append(descs, x)
		case isEl(x, "p"):
			c.err(x, "figure-extra", "only <p data-desc> may follow the figure media")
		}
	}
	if len(media) != 1 {
		c.err(f, "figure-media", "a figure holds exactly one of: inline <svg>, image <img>, widget <template>, diagram <pre data-diagram>, record or page list <div>")
	}
	if len(caps) != 1 || !nonBlank(rawText(caps[0])) {
		c.err(f, "figure-caption", "figure without <figcaption>")
	}
	isRecord := len(media) == 1 && isEl(media[0], "div")
	if !isRecord && (len(descs) != 1 || !nonBlank(rawText(descs[0]))) {
		kind := "figure"
		if len(media) == 1 && isEl(media[0], "template") {
			kind = "widget"
		}
		c.err(f, "figure-desc", "%s without a text description (<p data-desc>)", kind)
	}
	if isRecord && len(descs) > 1 {
		c.err(f, "figure-desc", "at most one <p data-desc>")
	}
	// order: media, figcaption, description
	rank := func(x *html.Node) int {
		switch {
		case isEl(x, "figcaption"):
			return 1
		case isEl(x, "p"):
			return 2
		}
		return 0
	}
	for i := 1; i < len(e); i++ {
		if rank(e[i]) < rank(e[i-1]) {
			c.err(e[i], "figure-order", "a figure is the medium, then <figcaption>, then <p data-desc>")
			break
		}
	}
}

func (c *pageCheck) widget(t, parent *html.Node) {
	if !isEl(parent, "figure") {
		c.err(t, "widget-misplaced", "<template> is only for widgets in a <figure>")
	}
	if !hasAttr(t, "data-widget") {
		c.err(t, "widget-attr", "<template> is only for widgets (data-widget)")
	}
	if !heightRe.MatchString(attr(t, "data-height")) {
		c.err(t, "widget-height", "widget needs data-height (initial height in px, 2 to 4 digits)")
	}
}

// widgetContent checks a widget's free HTML for what the sandbox does not cover.
func (c *pageCheck) widgetContent(t *html.Node) {
	empty := true
	var walk func(n *html.Node, foreign bool)
	walk = func(n *html.Node, foreign bool) {
		for x := n.FirstChild; x != nil; x = x.NextSibling {
			switch x.Type {
			case html.TextNode:
				if nonBlank(x.Data) {
					empty = false
				}
			case html.ElementNode:
				empty = false
				f := foreign || x.Namespace != ""
				if x.Namespace == "" && widgetLoads[x.Data] {
					c.err(x, "widget-load", "a widget must not load or submit other documents (<%s>)", x.Data)
				}
				if x.Namespace == "" && x.Data == "script" && hasAttr(x, "src") {
					c.err(x, "widget-load", "a widget's scripts are inline (no src)")
				}
				if f && foreignRaw[x.Data] {
					c.err(x, "widget-foreign-raw", "<%s> inside SVG or MathML is read differently by browsers; move it out", x.Data)
				}
				if x.Namespace == "" && x.Data == "template" {
					c.err(x, "widget-template", "no nested <template> in a widget")
				}
				walk(x, f)
			}
		}
	}
	walk(t, false)
	if empty {
		c.err(t, "widget-empty", "empty widget")
	}
}

func (c *pageCheck) cite(n, parent *html.Node) {
	kind, ref := attr(n, "data-kind"), attr(n, "data-ref")
	if !slices.Contains(CiteKinds, kind) {
		c.err(n, "cite-kind", "data-kind %q: expected one of %s", kind, strings.Join(CiteKinds, ", "))
	} else if want := citeRefProblem(kind, ref); want != "" {
		c.err(n, "cite-ref", "data-ref %q of a %s reference: expected %s", ref, kind, want)
	}
	// only in a li directly in the ul of a section whose role takes references
	ok := false
	if isEl(parent, "li") && parent.Parent != nil && isEl(parent.Parent, "ul") && isEl(parent.Parent.Parent, "section") {
		if role := attr(parent.Parent.Parent, "data-role"); c.typ != nil {
			if _, e := c.typ.entry(role); e != nil && e.Cites {
				ok = true
			}
		} else if role == "sources" {
			ok = true
		}
	}
	if !ok {
		c.err(n, "cite-misplaced", "<cite> belongs in a list item of the 出典 section")
	}
	if isEl(parent, "li") {
		n2 := 0
		for _, x := range elems(parent) {
			if isEl(x, "cite") {
				n2++
			}
		}
		if n2 > 1 && firstElem(parent, "cite") == n {
			c.err(parent, "cite-repeated", "at most one <cite> per list item")
		}
	}
}

func firstElem(n *html.Node, tag string) *html.Node {
	for _, x := range elems(n) {
		if isEl(x, tag) {
			return x
		}
	}
	return nil
}

// diagramProblem says why text is not a draw.io diagram as pages store it ("" = it is):
// well-formed XML whose only root is mxGraphModel, without a DOCTYPE.
func diagramProblem(text string) string {
	d := xml.NewDecoder(strings.NewReader(text))
	d.Strict = true
	depth, roots := 0, 0
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return clip(err.Error(), 120)
		}
		switch t := tok.(type) {
		case xml.Directive:
			return "no DOCTYPE or other directive"
		case xml.StartElement:
			if depth == 0 {
				if roots++; roots > 1 || t.Name.Local != "mxGraphModel" {
					return "the root is <" + clip(t.Name.Local, 40) + ">"
				}
			}
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && nonBlank(string(t)) {
				return "text outside the root"
			}
		}
	}
	if roots == 0 {
		return "it is empty"
	}
	return ""
}
