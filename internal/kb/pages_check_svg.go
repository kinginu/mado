package kb

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// The vocabulary's extensions for figures and code (docs/page-vocabulary.md): numeric
// stroke attributes, transforms, same-figure defs/use/clipPath, raster images from the
// page's attachments and a language on code blocks. Every value is parsed by its grammar.

const svgElementList = "svg, defs, g, use, clipPath, rect, line, path, circle, text, tspan"

// Bounds on use: nesting, and the elements a figure and a page instantiate.
const (
	maxUseDepth      = 4
	maxUsesFigure    = 8000
	maxInstFigure    = 60000
	maxUsesPage      = 30000
	maxInstPage      = 250000
	maxTransformFns  = 16
	maxDashes        = 16
	maxStrokeWidth   = 100
	maxDash          = 1000
	maxDashOffset    = 10000
	maxMiterLimit    = 100
	maxTransformArg  = 1e7
	maxImagePixels   = 9999
	maxAltBytes      = 1000
	maxTransformSize = 512
)

// RasterTypes are the attachment types an <img> may show.
var RasterTypes = []string{"image/png", "image/jpeg", "image/webp", "image/gif", "image/avif"}

var (
	unsignedRe = regexp.MustCompile(`^(\d{1,7}(\.\d{1,8})?|\.\d{1,8})$`)
	tfNumRe    = regexp.MustCompile(`^[-+]?(\d{1,8}(\.\d{0,8})?|\.\d{1,8})([eE][-+]?\d{1,2})?$`)
	tfSepRe    = regexp.MustCompile(`[ \t\n]*,[ \t\n]*|[ \t\n]+`)
	tfFnRe     = regexp.MustCompile(`^(matrix|translate|scale|rotate|skewX|skewY)\(([^()]*)\)`)
	svgIDRe    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)
	useHrefRe  = regexp.MustCompile(`^#([A-Za-z][A-Za-z0-9_-]{0,63})$`)
	clipRefRe  = regexp.MustCompile(`^url\(#([A-Za-z][A-Za-z0-9_-]{0,63})\)$`)
	imgSrcRe   = regexp.MustCompile(`^attachment:([^/\\:#?\x00-\x1f]{1,200})$`)
	pixelsRe   = regexp.MustCompile(`^[1-9]\d{0,3}$`)
	codeLangRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+#-]{0,23}$`)
)

var (
	transformAttr = attrRule{check: checkTransform, code: "svg-transform"}
	svgIDAttr     = attrRule{check: checkRe(svgIDRe, "an id ([A-Za-z][A-Za-z0-9_-]*, at most 64)"), code: "svg-id"}
	clipAttr      = attrRule{check: checkRe(clipRefRe, "url(#id) of a <clipPath> in the same figure"), code: "clip-ref"}
	strokeAttrs   = map[string]attrRule{
		"stroke-width":      {check: checkBounded(0, maxStrokeWidth, true), code: "svg-stroke"},
		"stroke-dasharray":  {check: checkDashArray, code: "svg-stroke"},
		"stroke-dashoffset": {check: checkBounded(-maxDashOffset, maxDashOffset, false), code: "svg-stroke"},
		"stroke-linecap":    {values: setOf("butt", "round", "square")},
		"stroke-linejoin":   {values: setOf("miter", "round", "bevel")},
		"stroke-miterlimit": {check: checkBounded(1, maxMiterLimit, false), code: "svg-stroke"},
	}
)

// shapeAttrs are the attributes common to shapes, groups and use, plus geometry.
func shapeAttrs(geo map[string]attrRule) map[string]attrRule {
	m := map[string]attrRule{"class": svgClass, "transform": transformAttr, "id": svgIDAttr, "clip-path": clipAttr}
	for k, v := range strokeAttrs {
		m[k] = v
	}
	for k, v := range geo {
		m[k] = v
	}
	return m
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// parseNumber reads a number: unsigned (optionally with px) or signed.
func parseNumber(v string, signed, px bool) (float64, bool) {
	if px {
		v = strings.TrimSuffix(v, "px")
	}
	neg := false
	if signed && strings.HasPrefix(v, "-") {
		neg, v = true, v[1:]
	}
	if !unsignedRe.MatchString(v) {
		return 0, false
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, false
	}
	if neg {
		f = -f
	}
	return f, true
}

func checkBounded(lo, hi float64, px bool) func(string) string {
	what := "a number from " + strconv.FormatFloat(lo, 'f', -1, 64) + " to " + strconv.FormatFloat(hi, 'f', -1, 64)
	if px {
		what += " (px optional)"
	}
	return func(v string) string {
		f, ok := parseNumber(v, lo < 0, px)
		if !ok || f < lo || f > hi {
			return what
		}
		return ""
	}
}

// checkDashArray: none, or 1 to 16 non-negative numbers that are not all near zero.
func checkDashArray(v string) string {
	const what = "none or 1 to 16 numbers from 0 to 1000 (commas or spaces) with a positive sum"
	if v == "none" {
		return ""
	}
	parts := strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' })
	if len(parts) == 0 || len(parts) > maxDashes || len(v) > 200 {
		return what
	}
	sum := 0.0
	for _, p := range parts {
		f, ok := parseNumber(p, false, false)
		if !ok || f > maxDash {
			return what
		}
		sum += f
	}
	if sum < 0.1 {
		return what
	}
	return ""
}

// transformArgs is how many arguments each transform function takes.
var transformArgs = map[string][]int{"matrix": {6}, "translate": {1, 2}, "scale": {1, 2}, "rotate": {1, 3}, "skewX": {1}, "skewY": {1}}

// checkTransform parses a transform list: up to 16 functions with bounded numbers.
func checkTransform(v string) string {
	const what = "a list of matrix(6), translate(1-2), scale(1-2), rotate(1 or 3), skewX(1), skewY(1) with plain numbers"
	if len(v) > maxTransformSize {
		return what
	}
	s := strings.Trim(v, " \t\n")
	if s == "" {
		return what
	}
	n := 0
	for s != "" {
		m := tfFnRe.FindStringSubmatch(s)
		if m == nil {
			return what
		}
		if n++; n > maxTransformFns {
			return what
		}
		args := tfSepRe.Split(strings.Trim(m[2], " \t\n"), -1)
		okN := false
		for _, k := range transformArgs[m[1]] {
			okN = okN || len(args) == k
		}
		if !okN {
			return what
		}
		for _, a := range args {
			if !tfNumRe.MatchString(a) {
				return what
			}
			f, err := strconv.ParseFloat(a, 64)
			if err != nil || f > maxTransformArg || f < -maxTransformArg {
				return what
			}
		}
		s = strings.TrimLeft(s[len(m[0]):], " \t\n")
		if strings.HasPrefix(s, ",") {
			s = strings.TrimLeft(s[1:], " \t\n")
			if s == "" {
				return what
			}
		}
	}
	return ""
}

func checkUseHref(v string) string {
	switch {
	case v == "":
		return "#id of an element in this figure's <defs> (empty href)"
	case !useHrefRe.MatchString(v):
		return "#id of an element in this figure's <defs> (no URLs, no other documents)"
	}
	return ""
}

func checkImgSrc(v string) string {
	if !imgSrcRe.MatchString(v) {
		return "attachment:NAME, an image attached to this page (no URLs)"
	}
	return ""
}

func checkPixels(v string) string {
	if !pixelsRe.MatchString(v) {
		return "a whole number of pixels from 1 to 9999"
	}
	return ""
}

// svgRefs checks one figure's ids, defs, use references and clip paths, and the bounds
// on what its use elements instantiate.
func (c *pageCheck) svgRefs(svg *html.Node) {
	ids := map[string]*html.Node{}
	var uses, clips []*html.Node
	inDefs := map[*html.Node]bool{}
	var walk func(n *html.Node, defs bool)
	walk = func(n *html.Node, defs bool) {
		for _, x := range elems(n) {
			if x.Namespace != "svg" {
				continue
			}
			if x.Data == "defs" {
				if !isSVG(n, "svg") {
					c.err(x, "svg-defs", "<defs> sits directly in the <svg>")
				}
				for _, d := range elems(x) {
					if !hasAttr(d, "id") {
						c.err(d, "svg-defs", "every child of <defs> needs an id (it is only drawn through use)")
					}
				}
			}
			if hasAttr(x, "id") {
				id := attr(x, "id")
				switch {
				case !svgIDRe.MatchString(id):
				case !isSVG(n, "defs"):
					c.err(x, "svg-id-misplaced", "only the children of <defs> carry an id (id %q)", id)
				case ids[id] != nil:
					c.err(x, "svg-id-duplicate", "id %q is repeated in this figure (first on line %d)", id, c.d.posOf(ids[id]).line)
				default:
					ids[id] = x
				}
			}
			if x.Data == "use" {
				uses = append(uses, x)
				inDefs[x] = defs
			}
			if hasAttr(x, "clip-path") {
				clips = append(clips, x)
			}
			walk(x, defs || x.Data == "defs")
		}
	}
	walk(svg, false)
	for _, x := range clips {
		m := clipRefRe.FindStringSubmatch(attr(x, "clip-path"))
		if m == nil {
			continue // reported by the attribute rule
		}
		if t := ids[m[1]]; t == nil || t.Data != "clipPath" {
			c.err(x, "clip-ref", "clip-path %q: no <clipPath id=%q> in this figure's <defs>", attr(x, "clip-path"), m[1])
		} else if within(x, t) {
			c.err(x, "clip-ref", "a clip path cannot clip its own content")
		}
	}
	// targets: a use names a child of defs that is not a clip path and does not hold it
	target := map[*html.Node]*html.Node{}
	for _, u := range uses {
		if !hasAttr(u, "href") {
			c.err(u, "use-href", "<use> needs href=\"#id\"")
			continue
		}
		m := useHrefRe.FindStringSubmatch(attr(u, "href"))
		if m == nil {
			continue // reported by the attribute rule
		}
		t := ids[m[1]]
		switch {
		case t == nil:
			c.err(u, "use-target", "use href %q: no element with this id in this figure's <defs>", attr(u, "href"))
		case t.Data == "clipPath":
			c.err(u, "use-target", "use href %q names a <clipPath>", attr(u, "href"))
		case within(u, t):
			c.err(u, "use-cycle", "use href %q names an element that contains the use itself", attr(u, "href"))
		default:
			target[u] = t
		}
	}
	// instantiated elements per defs entry, with cycle and depth detection
	const visiting = -1
	cost := map[*html.Node]int{}
	depth := map[*html.Node]int{}
	var costOf func(t *html.Node) (int, int, bool)
	costOf = func(t *html.Node) (int, int, bool) {
		switch cost[t] {
		case visiting:
			return 0, 0, false
		case 0:
		default:
			return cost[t], depth[t], true
		}
		cost[t] = visiting
		n, d, ok := 0, 0, true
		var count func(x *html.Node)
		count = func(x *html.Node) {
			n++
			if x.Data == "use" {
				if tt := target[x]; tt != nil {
					tn, td, tok := costOf(tt)
					if !tok {
						if ok {
							c.err(x, "use-cycle", "use href %q forms a cycle", attr(x, "href"))
						}
						ok = false
					}
					n += tn
					d = max(d, td+1)
				}
			}
			for _, k := range elems(x) {
				count(k)
			}
		}
		count(t)
		if n > maxInstFigure {
			n = maxInstFigure + 1
		}
		cost[t], depth[t] = n, d
		return n, d, ok
	}
	figUses, figInst := 0, 0
	for _, u := range uses {
		figUses++
		t := target[u]
		if t == nil {
			continue
		}
		n, d, ok := costOf(t)
		if !ok {
			continue
		}
		if d+1 > maxUseDepth {
			c.err(u, "use-depth", "use href %q nests use %d levels deep (at most %d)", attr(u, "href"), d+1, maxUseDepth)
			continue
		}
		if !inDefs[u] {
			figInst += n
		}
	}
	switch {
	case figUses > maxUsesFigure:
		c.err(svg, "use-count", "the figure has %d use elements (at most %d)", figUses, maxUsesFigure)
	case figInst > maxInstFigure:
		c.err(svg, "use-count", "the figure's use elements draw %d elements (at most %d)", figInst, maxInstFigure)
	}
	c.pageUses += figUses
	c.pageInst += figInst
	if c.pageUses > maxUsesPage && c.pageUses-figUses <= maxUsesPage {
		c.err(svg, "use-count", "the page has more than %d use elements", maxUsesPage)
	}
	if c.pageInst > maxInstPage && c.pageInst-figInst <= maxInstPage {
		c.err(svg, "use-count", "the page's use elements draw more than %d elements", maxInstPage)
	}
}

func isSVG(n *html.Node, tag string) bool {
	return n != nil && n.Type == html.ElementNode && n.Namespace == "svg" && n.Data == tag
}

// within reports whether n is t or inside it.
func within(n, t *html.Node) bool {
	for x := n; x != nil; x = x.Parent {
		if x == t {
			return true
		}
	}
	return false
}

// image checks an <img>: in a figure, with alt text; the attachment is checked later.
func (c *pageCheck) image(n, parent *html.Node) {
	if !isEl(parent, "figure") {
		c.err(n, "img-misplaced", "<img> is only the medium of a <figure>")
	}
	if !hasAttr(n, "src") {
		c.err(n, "img-src", "<img> needs src=\"attachment:NAME\"")
	}
	alt := attr(n, "alt")
	switch {
	case !nonBlank(alt):
		c.err(n, "img-alt", "<img> needs alt text that says what the image shows")
	case len(alt) > maxAltBytes:
		c.err(n, "img-alt", "alt text is longer than %d bytes; put the detail in the description", maxAltBytes)
	}
	c.imgs = append(c.imgs, n)
}

// checkImages resolves image sources against the page's attachments and their types.
func (c *pageCheck) checkImages() {
	k := c.known
	for _, n := range c.imgs {
		m := imgSrcRe.FindStringSubmatch(attr(n, "src"))
		if m == nil || k == nil || k.Attachments == nil {
			continue
		}
		name := m[1]
		if !k.Attachments[name] {
			c.err(n, "img-attachment-unknown", "image %q is not an attachment of this page (upload it first)", name)
			continue
		}
		if k.AttachmentTypes == nil {
			continue
		}
		if t := k.AttachmentTypes[name]; !isRaster(t) {
			c.err(n, "img-type", "attachment %q is %s; an image is PNG, JPEG, WebP, GIF or AVIF", name, orUnknown(t))
		}
	}
}

func isRaster(mime string) bool {
	mime = strings.TrimSpace(strings.ToLower(strings.SplitN(mime, ";", 2)[0]))
	for _, t := range RasterTypes {
		if mime == t {
			return true
		}
	}
	return false
}

func orUnknown(s string) string {
	if s == "" {
		return "of an unknown type"
	}
	return s
}
