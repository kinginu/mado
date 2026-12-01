package kbimport

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// NormalizeSVG rewrites dvisvgm output into the vocabulary's SVG whitelist. Glyphs stay
// in <defs> and are drawn with same-figure <use href="#id"> (ids are scoped per figure);
// paint becomes the theme classes (fills by lightness: box, box-accent, txt; strokes:
// line, line-accent) while stroke widths, dash patterns, caps and joins are kept as
// numbers. Opacity, gradients, patterns, masks and metadata are dropped; dropped lists
// what was lost.
func NormalizeSVG(data []byte) (out string, dropped []string, err error) {
	root, err := parseXML(data)
	if err != nil {
		return "", nil, err
	}
	if root.name != "svg" {
		return "", nil, fmt.Errorf("not an svg document")
	}
	defs := map[string]*xnode{}
	var collect func(n *xnode)
	collect = func(n *xnode) {
		if id := n.attr("id"); id != "" {
			defs[id] = n
		}
		for _, k := range n.kids {
			collect(k)
		}
	}
	collect(root)
	nz := &normalizer{defs: defs, lost: map[string]bool{}, used: map[string]bool{}, miter: figureMiter(root)}
	vb := root.attr("viewBox")
	if !viewBoxOK(vb) {
		return "", nil, fmt.Errorf("svg without a usable viewBox")
	}
	var body strings.Builder
	for _, k := range root.kids {
		nz.node(&body, k, paint{fill: "#000", stroke: "none", miter: nz.miter}, 0)
	}
	var b strings.Builder
	b.WriteString(`<svg viewBox="` + vb + `" role="img">`)
	if nz.defs2.Len() > 0 {
		b.WriteString("<defs>" + nz.defs2.String() + "</defs>")
	}
	if nz.miter != "" && nz.miter != "4" {
		b.WriteString(`<g stroke-miterlimit="` + nz.miter + `">` + body.String() + `</g>`)
	} else {
		b.WriteString(body.String())
	}
	b.WriteString(`</svg>`)
	for k := range nz.lost {
		dropped = append(dropped, k)
	}
	return b.String(), dropped, nil
}

// figureMiter is the first stroke-miterlimit set in the figure (dvisvgm sets one for all).
func figureMiter(n *xnode) string {
	if v, ok := boundedNum(n.attr("stroke-miterlimit"), 1, 100); ok {
		return v
	}
	for _, k := range n.kids {
		if v := figureMiter(k); v != "" {
			return v
		}
	}
	return ""
}

// paint is what a shape inherits: colours and the stroke attributes kept as numbers.
type paint struct {
	fill, stroke                   string
	width, dash, offset, cap, join string
	miter                          string
}

type normalizer struct {
	defs  map[string]*xnode
	lost  map[string]bool
	used  map[string]bool // defs already written
	defs2 strings.Builder // the <defs> content written
	miter string          // the figure's miter limit, set once on a wrapping group
}

var (
	transformOK = regexp.MustCompile(`^(\s*(translate|scale|rotate|matrix|skewX|skewY)\(\s*[-+0-9.eE,\s]*\)\s*,?)+\s*$`)
	glyphIDRe   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)
)

// boundedNum formats an attribute number with two decimals if it lies in [lo, hi].
func boundedNum(v string, lo, hi float64) (string, bool) {
	f, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(v), "px"), 64)
	if err != nil || math.IsNaN(f) || f < lo || f > hi {
		return "", false
	}
	return num(f), true
}

// dashes normalises a dash array: none, or up to 16 numbers within the vocabulary's bounds.
func dashes(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" || v == "none" {
		return "none", true
	}
	parts := strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' })
	if len(parts) > 16 {
		return "", false
	}
	if len(parts)%2 == 1 {
		parts = append(parts, parts...) // the same pattern, written out as SVG repeats it
		if len(parts) > 16 {
			return "", false
		}
	}
	sum := 0.0
	out := make([]string, len(parts))
	for i, p := range parts {
		s, ok := boundedNum(p, 0, 1000)
		if !ok {
			return "", false
		}
		f, _ := strconv.ParseFloat(s, 64)
		sum += f
		out[i] = s
	}
	if sum < 0.1 {
		return "", false
	}
	return strings.Join(out, " "), true
}

func (z *normalizer) inherit(n *xnode, p paint) paint {
	set := func(k, v string) {
		v = strings.TrimSpace(v)
		switch k {
		case "fill":
			p.fill = v
		case "stroke":
			p.stroke = v
		case "stroke-width":
			if s, ok := boundedNum(v, 0, 100); ok {
				p.width = s
			} else {
				z.lost["stroke-width"] = true
			}
		case "stroke-dasharray":
			if s, ok := dashes(v); ok {
				p.dash = s
			} else {
				z.lost["stroke-dasharray"] = true
			}
		case "stroke-dashoffset":
			if s, ok := boundedNum(strings.TrimPrefix(v, "-"), 0, 10000); ok {
				if strings.HasPrefix(v, "-") && s != "0" {
					s = "-" + s
				}
				p.offset = s
			}
		case "stroke-linecap":
			if v == "butt" || v == "round" || v == "square" {
				p.cap = v
			}
		case "stroke-linejoin":
			if v == "miter" || v == "round" || v == "bevel" {
				p.join = v
			}
		case "stroke-miterlimit":
			if s, ok := boundedNum(v, 1, 100); ok {
				p.miter = s
			}
		}
	}
	for _, k := range []string{"fill", "stroke", "stroke-width", "stroke-dasharray", "stroke-dashoffset", "stroke-linecap", "stroke-linejoin", "stroke-miterlimit"} {
		if v := n.attr(k); v != "" {
			set(k, v)
		}
	}
	if st := n.attr("style"); st != "" {
		for _, decl := range strings.Split(st, ";") {
			if k, v, ok := strings.Cut(decl, ":"); ok {
				set(strings.TrimSpace(k), v)
			}
		}
	}
	for _, a := range []string{"opacity", "fill-opacity", "stroke-opacity"} {
		if v := n.attr(a); v != "" && v != "none" && v != "1" {
			z.lost[a] = true
		}
	}
	return p
}

// strokeAttrs are the stroke attributes of p that differ from SVG's defaults.
func (z *normalizer) strokeAttrs(p paint) string {
	var b strings.Builder
	if p.width != "" {
		b.WriteString(` stroke-width="` + p.width + `"`)
	}
	if p.dash != "" && p.dash != "none" {
		b.WriteString(` stroke-dasharray="` + p.dash + `"`)
		if p.offset != "" && p.offset != "0" {
			b.WriteString(` stroke-dashoffset="` + p.offset + `"`)
		}
	}
	if p.cap != "" && p.cap != "butt" {
		b.WriteString(` stroke-linecap="` + p.cap + `"`)
	}
	if p.join != "" && p.join != "miter" {
		b.WriteString(` stroke-linejoin="` + p.join + `"`)
	}
	if p.miter != "" && p.miter != z.miter {
		b.WriteString(` stroke-miterlimit="` + p.miter + `"`)
	}
	return b.String()
}

// fillClass and strokeClass map colours to the theme classes ("" = not painted).
func (z *normalizer) fillClass(p paint) string {
	if p.fill == "none" || p.fill == "" || p.fill == "transparent" {
		return ""
	}
	cls := "txt"
	if l, _ := lightness(p.fill); l > 0.85 {
		cls = "box"
	} else if l > 0.45 {
		cls = "box-accent"
	} else if l < 0 {
		z.lost["fill colour"] = true
	}
	return cls
}

func (z *normalizer) strokeClass(p paint) string {
	if p.stroke == "none" || p.stroke == "" || p.stroke == "transparent" {
		return ""
	}
	if l, grey := lightness(p.stroke); !grey && l >= 0 {
		return "line-accent"
	}
	return "line"
}

func (z *normalizer) node(b *strings.Builder, n *xnode, p paint, depth int) {
	if depth > 60 {
		z.lost["deep nesting"] = true
		return
	}
	switch n.name {
	case "defs", "title", "desc", "metadata", "style", "clipPath", "mask", "pattern", "linearGradient", "radialGradient", "symbol":
		if n.name == "mask" || n.name == "pattern" || strings.HasSuffix(n.name, "Gradient") {
			z.lost[n.name] = true
		}
		return
	case "g", "svg":
		p = z.inherit(n, p)
		var inner strings.Builder
		for _, k := range n.kids {
			z.node(&inner, k, p, depth+1)
		}
		if inner.Len() == 0 {
			return
		}
		open, attrs := false, ""
		if t := n.attr("transform"); t != "" {
			if transformOK.MatchString(t) {
				attrs += ` transform="` + t + `"`
			} else {
				z.lost["transform"] = true
			}
		}
		if c := n.attr("clip-path"); c != "" {
			if id := z.clip(c); id != "" {
				attrs += ` clip-path="url(#` + id + `)"`
			} else {
				z.lost["clip-path"] = true
			}
		}
		if attrs != "" {
			open = true
			b.WriteString("<g" + attrs + ">")
		}
		b.WriteString(inner.String())
		if open {
			b.WriteString("</g>")
		}
	case "use":
		p = z.inherit(n, p)
		href := n.attr("href")
		ref := z.defs[strings.TrimPrefix(href, "#")]
		if ref == nil || !strings.HasPrefix(href, "#") {
			z.lost["use without a target"] = true
			return
		}
		tr := strings.TrimSpace(n.attr("transform"))
		if tr != "" && !transformOK.MatchString(tr) {
			z.lost["transform"] = true
			tr = ""
		}
		if id := z.glyph(ref); id != "" {
			z.useGlyph(b, n, id, p, tr)
			return
		}
		// anything but a plain path is drawn in place
		x, y := n.attr("x"), n.attr("y")
		if x != "" || y != "" {
			tr += fmt.Sprintf("translate(%s,%s)", orZero(x), orZero(y))
		}
		var inner strings.Builder
		if ref.name == "symbol" || ref.name == "g" {
			for _, k := range ref.kids {
				z.node(&inner, k, z.inherit(ref, p), depth+1)
			}
		} else {
			z.node(&inner, ref, p, depth+1)
		}
		if inner.Len() == 0 {
			return
		}
		if tr != "" && transformOK.MatchString(tr) {
			b.WriteString(`<g transform="` + tr + `">` + inner.String() + `</g>`)
		} else {
			b.WriteString(inner.String())
		}
	case "path":
		p = z.inherit(n, p)
		z.path(b, n.attr("d"), p, n.attr("transform"))
	case "rect", "line", "circle", "ellipse", "polyline", "polygon":
		p = z.inherit(n, p)
		if d := shapePath(n); d != "" {
			z.path(b, d, p, n.attr("transform"))
		}
	case "text", "image", "a", "foreignObject", "switch":
		z.lost[n.name] = true
	default:
		z.lost[n.name] = true
	}
}

// glyph writes a plain path definition to <defs> once and returns its id ("" when the
// target is not a plain path, which is then drawn in place).
func (z *normalizer) glyph(ref *xnode) string {
	id := ref.attr("id")
	if ref.name != "path" || !glyphIDRe.MatchString(id) || len(ref.kids) > 0 {
		return ""
	}
	for _, a := range ref.attrs {
		if a.Name.Local != "id" && a.Name.Local != "d" {
			return "" // a definition with its own paint or transform
		}
	}
	d := strings.TrimSpace(ref.attr("d"))
	if d == "" || !pathDataOK.MatchString(d) {
		return ""
	}
	if !z.used[id] {
		pd := shortPath(d)
		if len(pd) > 12<<10 {
			return ""
		}
		z.used[id] = true
		z.defs2.WriteString(`<path id="` + id + `" d="` + pd + `"/>`)
	}
	return id
}

// useGlyph draws a defined glyph: one use per paint class, at its rounded position.
func (z *normalizer) useGlyph(b *strings.Builder, n *xnode, id string, p paint, tr string) {
	pos := ""
	if x, ok := boundedNum(n.attr("x"), -1e7, 1e7); ok && x != "0" {
		pos += ` x="` + x + `"`
	}
	if y, ok := boundedNum(n.attr("y"), -1e7, 1e7); ok && y != "0" {
		pos += ` y="` + y + `"`
	}
	if tr != "" {
		pos += ` transform="` + tr + `"`
	}
	if cls := z.fillClass(p); cls != "" {
		b.WriteString(`<use href="#` + id + `"` + pos + ` class="` + cls + `"/>`)
	}
	if cls := z.strokeClass(p); cls != "" {
		b.WriteString(`<use href="#` + id + `"` + pos + ` class="` + cls + `"` + z.strokeAttrs(p) + `/>`)
	}
}

// clip writes a clip path of paths and basic shapes to <defs>; "" when it has anything else.
func (z *normalizer) clip(ref string) string {
	m := regexp.MustCompile(`^url\(#([^)]+)\)$`).FindStringSubmatch(strings.TrimSpace(ref))
	if m == nil || !glyphIDRe.MatchString(m[1]) {
		return ""
	}
	id := m[1]
	if z.used[id] {
		return id
	}
	cp := z.defs[id]
	if cp == nil || cp.name != "clipPath" || len(cp.kids) == 0 {
		return ""
	}
	var b strings.Builder
	for _, k := range cp.kids {
		d := k.attr("d")
		if k.name != "path" {
			d = shapePath(k)
		}
		if k.name != "path" && k.name != "rect" && k.name != "circle" && k.name != "ellipse" && k.name != "polygon" || d == "" ||
			!pathDataOK.MatchString(d) || k.attr("transform") != "" {
			return ""
		}
		b.WriteString(`<path d="` + shortPath(d) + `"/>`)
	}
	z.used[id] = true
	z.defs2.WriteString(`<clipPath id="` + id + `">` + b.String() + `</clipPath>`)
	return id
}

func (z *normalizer) path(b *strings.Builder, d string, p paint, transform string) {
	d = strings.TrimSpace(d)
	if d == "" || !pathDataOK.MatchString(d) {
		if d != "" {
			z.lost["path data"] = true
		}
		return
	}
	open, closeG := "", ""
	if transform != "" {
		if transformOK.MatchString(transform) {
			open, closeG = `<g transform="`+transform+`">`, `</g>`
		} else {
			z.lost["transform"] = true
		}
	}
	b.WriteString(open)
	parts := splitPath(shortPath(d))
	if cls := z.fillClass(p); cls != "" {
		for _, part := range parts {
			b.WriteString(`<path d="` + part + `" class="` + cls + `"/>`)
		}
	}
	if cls := z.strokeClass(p); cls != "" {
		sa := z.strokeAttrs(p)
		for _, part := range parts {
			b.WriteString(`<path d="` + part + `" class="` + cls + `"` + sa + `/>`)
		}
	}
	b.WriteString(closeG)
}

var vbRe = regexp.MustCompile(`^\s*[-+]?[\d.]+([eE][-+]?\d+)?([\s,]+[-+]?[\d.]+([eE][-+]?\d+)?){3}\s*$`)

func viewBoxOK(v string) bool { return vbRe.MatchString(v) }

type xnode struct {
	name  string
	attrs []xml.Attr
	kids  []*xnode
}

func (n *xnode) attr(k string) string {
	for _, a := range n.attrs {
		if a.Name.Local == k {
			return a.Value
		}
	}
	return ""
}

func parseXML(data []byte) (*xnode, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	d.Strict = false
	var stack []*xnode
	var root *xnode
	for {
		tok, err := d.Token()
		if err != nil {
			if root != nil {
				return root, nil
			}
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			n := &xnode{name: t.Name.Local, attrs: t.Attr}
			if len(stack) > 0 {
				p := stack[len(stack)-1]
				p.kids = append(p.kids, n)
			} else {
				root = n
			}
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
}

func orZero(s string) string {
	if s == "" {
		return "0"
	}
	return s
}

// shapePath turns basic shapes into path data.
func shapePath(n *xnode) string {
	f := func(k string) float64 {
		v, _ := strconv.ParseFloat(strings.TrimSuffix(n.attr(k), "px"), 64)
		return v
	}
	switch n.name {
	case "rect":
		x, y, w, h := f("x"), f("y"), f("width"), f("height")
		return fmt.Sprintf("M%s %sH%sV%sH%sZ", num(x), num(y), num(x+w), num(y+h), num(x))
	case "line":
		return fmt.Sprintf("M%s %sL%s %s", num(f("x1")), num(f("y1")), num(f("x2")), num(f("y2")))
	case "circle", "ellipse":
		cx, cy := f("cx"), f("cy")
		rx, ry := f("r"), f("r")
		if n.name == "ellipse" {
			rx, ry = f("rx"), f("ry")
		}
		return fmt.Sprintf("M%s %sA%s %s 0 1 0 %s %sA%s %s 0 1 0 %s %sZ", num(cx-rx), num(cy), num(rx), num(ry), num(cx+rx), num(cy),
			num(rx), num(ry), num(cx-rx), num(cy))
	case "polyline", "polygon":
		pts := strings.Fields(strings.ReplaceAll(n.attr("points"), ",", " "))
		if len(pts) < 4 {
			return ""
		}
		var b strings.Builder
		for i := 0; i+1 < len(pts); i += 2 {
			if i == 0 {
				b.WriteString("M")
			} else {
				b.WriteString("L")
			}
			b.WriteString(pts[i] + " " + pts[i+1])
		}
		if n.name == "polygon" {
			b.WriteString("Z")
		}
		return b.String()
	}
	return ""
}

func num(v float64) string {
	s := strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
	if s == "-0" {
		return "0"
	}
	return s
}

var numTokRe = regexp.MustCompile(`[-+]?(\d+\.?\d*|\.\d+)([eE][-+]?\d+)?`)
var pathDataOK = regexp.MustCompile(`^[MmLlHhVvCcSsQqTtAaZz0-9eE.,+\-\s]*$`)

// roundPath rounds the numbers of path data to two decimals, scaled by k.
func roundPath(d string, k float64) string {
	return numTokRe.ReplaceAllStringFunc(d, func(t string) string {
		v, err := strconv.ParseFloat(t, 64)
		if err != nil {
			return t
		}
		s := num(v * k)
		return " " + s
	})
}

func compactPath(d string) string {
	d = strings.Join(strings.Fields(d), " ")
	for _, c := range "MmLlHhVvCcSsQqTtAaZz" {
		d = strings.ReplaceAll(d, string(c)+" ", string(c))
		d = strings.ReplaceAll(d, " "+string(c), string(c))
	}
	return strings.ReplaceAll(d, " -", "-")
}

// lightness of a CSS colour in 0..1 (-1 when unknown), and whether it is grey.
func lightness(c string) (float64, bool) {
	c = strings.ToLower(strings.TrimSpace(c))
	switch c {
	case "black":
		return 0, true
	case "white":
		return 1, true
	case "gray", "grey":
		return 0.5, true
	}
	if strings.HasPrefix(c, "#") {
		h := c[1:]
		if len(h) == 3 {
			h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
		}
		if len(h) != 6 {
			return -1, false
		}
		v, err := strconv.ParseUint(h, 16, 32)
		if err != nil {
			return -1, false
		}
		r, g, bl := float64(v>>16&255)/255, float64(v>>8&255)/255, float64(v&255)/255
		mx, mn := math.Max(r, math.Max(g, bl)), math.Min(r, math.Min(g, bl))
		return 0.2126*r + 0.7152*g + 0.0722*bl, mx-mn < 0.08
	}
	if strings.HasPrefix(c, "rgb(") {
		var r, g, bl float64
		if _, err := fmt.Sscanf(c, "rgb(%f,%f,%f)", &r, &g, &bl); err == nil {
			return (0.2126*r + 0.7152*g + 0.0722*bl) / 255, math.Abs(r-g) < 20 && math.Abs(g-bl) < 20
		}
	}
	return -1, false
}

// splitPath cuts path data at moveto commands so no attribute passes 12 KiB.
func splitPath(d string) []string {
	const limit = 12 << 10
	if len(d) <= limit {
		return []string{d}
	}
	var out []string
	for len(d) > limit {
		cut := strings.LastIndexByte(d[:limit], 'M')
		if cut <= 0 {
			break // relative moves only: keep it whole, the checker will say so
		}
		out = append(out, d[:cut])
		d = d[cut:]
	}
	return append(out, d)
}

// figurePage wraps a figure in a minimal note so the real checker can judge it.
func figurePage(fig string) string {
	return "<article data-type=\"note\">\n<header>\n  <h1>図</h1>\n</header>\n\n<section id=\"summary\" data-role=\"summary\">\n  <h2>概要</h2>\n  <p>図の検査．</p>\n</section>\n\n<section id=\"body\" data-role=\"part\">\n  <h2>本文</h2>\n  " +
		fig + "\n</section>\n</article>\n"
}
