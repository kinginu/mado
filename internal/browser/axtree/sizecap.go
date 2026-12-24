package axtree

import (
	"regexp"
	"strconv"
	"strings"
)

// The interactive snapshot's size cap with structure (DESIGN §36.27): over the cap,
// each container shows its first K children and a "(+N more, use scope=…)" line.

// keptItem: headings, frames and search boxes are shown whatever the cap.
func keptItem(it *item) bool { return it.role == "heading" || it.role == "searchbox" || it.frameHdr }

// groupRoles are the containers whose children the cap counts.
var groupRoles = map[string]bool{
	"list": true, "listitem": true, "table": true, "grid": true, "treegrid": true, "rowgroup": true, "row": true,
	"menu": true, "menubar": true, "tablist": true, "tree": true, "listbox": true, "radiogroup": true,
	"toolbar": true, "feed": true, "group": true, "article": true,
	"navigation": true, "banner": true, "contentinfo": true, "main": true, "complementary": true, "region": true,
	"search": true, "form": true, "dialog": true, "alertdialog": true,
}

// keptRoles are containers that are never cut away themselves (their children are
// capped); the dialogs' children are never capped.
var (
	keptRoles = map[string]bool{"navigation": true, "banner": true, "contentinfo": true, "main": true,
		"complementary": true, "region": true, "search": true, "form": true, "dialog": true, "alertdialog": true, "iframe": true}
	uncappedRoles = map[string]bool{"dialog": true, "alertdialog": true}
)

// capLadder are the per-container child counts tried, largest first.
var capLadder = []int{50, 25, 12, 6, 3, 2, 1}

// cutHeadingRunes caps a heading's name inside a cut part.
const cutHeadingRunes = 60

// within returns chain with g appended, never sharing chain's array.
func within(chain []*group, g *group) []*group {
	out := make([]*group, len(chain), len(chain)+1)
	copy(out, chain)
	return append(out, g)
}

// renderCapped renders the interactive items with the largest K of capLadder that
// fits max; false when none fits.
func renderCapped(c *collected, max int) (string, bool) {
	sel := newSelectors(c, max)
	for _, k := range capLadder {
		if out, trunc := capRender(c.items, k, max, sel); !trunc {
			return out, true
		}
	}
	return "", false
}

// minHidden: a container is cut only when at least this many of its children go;
// a marker for one or two elements costs about what they do.
const minHidden = 3

// capRender renders items keeping at most k counted children per container.
func capRender(items []item, k, max int, sel *selectors) (string, bool) {
	type state struct {
		count int
		last  any
	}
	root := &group{role: "root"}
	// visit walks an item's containers outermost first: p is the container, x the
	// child of p the item lies in (a container or the item itself), counted whether
	// x counts against k.
	visit := func(it *item, fn func(p *group, x any, counted, leaf bool)) {
		kept := keptItem(it)
		parents := append([]*group{root}, it.chain...)
		for j, p := range parents {
			if j+1 < len(parents) {
				fn(p, parents[j+1], !keptRoles[parents[j+1].role], false)
			} else {
				fn(p, it, !kept, true)
			}
		}
	}
	step := func(states map[*group]*state, p *group, x any, counted bool) *state {
		st := states[p]
		if st == nil {
			st = &state{}
			states[p] = st
		}
		if st.last != x {
			st.last = x
			if counted {
				st.count++
			}
		}
		return st
	}
	// First pass: how many counted children each container has.
	totals := map[*group]*state{}
	for i := range items {
		if items[i].role == "break" || items[i].text {
			continue
		}
		visit(&items[i], func(p *group, x any, counted, _ bool) { step(totals, p, x, counted) })
	}
	capped := func(p *group) bool {
		return totals[p].count-k >= minHidden && !uncappedRoles[p.role] && !sel.exempt(p)
	}
	states := map[*group]*state{}
	var b strings.Builder
	trunc := false
	emit := func(depth int, s string) bool {
		line := strings.Repeat("  ", depth) + "- " + s + "\n"
		if b.Len()+len(line) > max {
			trunc = true
			return false
		}
		b.WriteString(line)
		return true
	}
	var pend *group
	var pendItems []item
	var pendLCA []int64
	pendDepth := 0
	flush := func() bool {
		if pend == nil {
			return true
		}
		if len(pendItems) < minHidden {
			// A run split short (outside any container): its elements cost what a
			// marker would.
			cut := pendItems
			pend, pendItems = nil, nil
			for _, x := range cut {
				if !emit(pendDepth, x.line) {
					return false
				}
			}
			return true
		}
		line := "(+" + strconv.Itoa(len(pendItems)) + " more"
		if s := sel.of(pend, pendItems); s != "" {
			line += ", use scope=" + strconv.Quote(s)
		} else if pend.role == "iframe" || len(pendItems) > 0 && !sel.inMain(pendItems[0]) {
			line += " in this frame"
		}
		pend, pendItems = nil, nil
		return emit(pendDepth, line+")")
	}
	for i := range items {
		it := &items[i]
		if it.role == "break" || it.text {
			continue
		}
		kept := keptItem(it)
		// hiddenBy: the outermost container that cuts the item; a kept item (a heading,
		// a frame) is shown anyway, inside the cut run when it falls in one.
		var hiddenBy *group
		visit(it, func(p *group, x any, counted, leaf bool) {
			st := step(states, p, x, counted)
			over := counted && st.count > k || leaf && kept && st.count >= k
			if hiddenBy == nil && over && capped(p) {
				hiddenBy = p
			}
		})
		if hiddenBy != nil && !kept {
			// Outside any container, a run is split where its common ancestor would grow
			// to the whole page or to more than one snapshot holds.
			split := false
			if pend == hiddenBy && hiddenBy == root {
				var ok bool
				if pendLCA, ok = sel.join(pendLCA, *it); !ok {
					split = true
				}
			}
			if pend != hiddenBy || split {
				if !flush() {
					break
				}
				pend, pendDepth = hiddenBy, frameDepth(items, i)
				pendLCA, _ = sel.join(nil, *it)
			}
			pendItems = append(pendItems, *it)
			continue
		}
		if hiddenBy == nil || hiddenBy != pend {
			if !flush() {
				break
			}
		}
		line := it.line
		if hiddenBy != nil && it.role == "heading" {
			line = shortHeading(*it)
		}
		if !emit(frameDepth(items, i), line) {
			break
		}
	}
	if !trunc {
		flush()
	}
	out := b.String()
	if trunc {
		out += TruncatedMarker + "\n"
	}
	return out, trunc
}

// shortHeading is a heading's line with its name cut to cutHeadingRunes.
func shortHeading(it item) string {
	if len([]rune(it.name)) <= cutHeadingRunes {
		return it.line
	}
	line := "heading " + strconv.Quote(capRunes(RedactCards(it.name), cutHeadingRunes)+"…")
	if i := strings.LastIndex(it.line, " [level="); i >= 0 {
		line += it.line[i:]
	}
	return line
}

// selectors finds the CSS selectors of cut containers in the main frame.
type selectors struct {
	max   int           // the snapshot's cap
	under map[int64]int // bytes of the interactive lines under each element of the main frame
	dom   *domTree
	main  string
	scope int64
	ids   map[string]int
	memo  map[*group]string
	above map[int64]bool // the scope's root and its ancestors
}

func newSelectors(c *collected, max int) *selectors {
	s := &selectors{dom: c.dom, main: c.main, scope: c.scope, memo: map[*group]string{}, max: max, under: map[int64]int{}}
	if c.dom != nil {
		for _, it := range c.items {
			if it.frame == nil || it.frame.ID != c.main || it.backend == 0 {
				continue
			}
			for id := it.backend; id != 0; {
				n := c.dom.nodes[id]
				if n == nil {
					break
				}
				s.under[id] += len(it.line) + 3
				id = n.Parent
			}
		}
	}
	if c.dom != nil && c.scope != 0 {
		s.above = map[int64]bool{}
		for id := c.scope; id != 0; {
			s.above[id] = true
			n := c.dom.nodes[id]
			if n == nil {
				break
			}
			id = n.Parent
		}
	}
	return s
}

func (s *selectors) inMain(it item) bool { return it.frame != nil && it.frame.ID == s.main }

// exempt: under a scope, the containers holding the scope are not capped (the model
// asked for exactly that part).
func (s *selectors) exempt(g *group) bool {
	if s.scope == 0 {
		return false
	}
	if g.role == "root" {
		return true
	}
	return g.frame == s.main && s.above[g.backend]
}

// of is the selector of the container g whose items were cut ("" when none works).
func (s *selectors) of(g *group, cut []item) string {
	if s.dom == nil {
		return ""
	}
	if g.role != "root" {
		if g.frame != s.main {
			return ""
		}
		if v, ok := s.memo[g]; ok {
			return v
		}
		v := s.path(g.backend)
		s.memo[g] = v
		return v
	}
	// Outside any container: the closest element holding every cut item.
	var lca []int64
	for _, it := range cut {
		if !s.inMain(it) {
			return ""
		}
		anc := s.ancestors(it.backend)
		if lca == nil {
			lca = anc
			continue
		}
		n := 0
		for n < len(lca) && n < len(anc) && lca[n] == anc[n] {
			n++
		}
		lca = lca[:n]
	}
	if len(lca) == 0 {
		return ""
	}
	return s.path(lca[len(lca)-1])
}

// join extends a run's common ancestor path with it; false when the run should end
// before it: the common ancestor would be body, html or nothing, or hold more than one
// snapshot. Items outside the main frame always join (they get no selector).
func (s *selectors) join(lca []int64, it item) ([]int64, bool) {
	if s.dom == nil || !s.inMain(it) {
		return lca, true
	}
	anc := s.ancestors(it.backend)
	if lca == nil {
		return anc, true
	}
	n := 0
	for n < len(lca) && n < len(anc) && lca[n] == anc[n] {
		n++
	}
	if n == 0 {
		return lca, false
	}
	top := lca[n-1]
	if t := s.dom.nodes[top]; t == nil || t.Tag == "body" || t.Tag == "html" || s.under[top] > s.max {
		return lca, false
	}
	return lca[:n], true
}

// ancestors lists b's ancestors from the document down to b.
func (s *selectors) ancestors(b int64) []int64 {
	var out []int64
	for id := b; id != 0; {
		n := s.dom.nodes[id]
		if n == nil {
			break
		}
		out = append(out, id)
		id = n.Parent
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

var (
	cssIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,39}$`)
	cssTag   = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// path is a selector for the element b that querySelector finds from the document:
// "#id > ul:nth-child(2)" from the nearest ancestor with a unique id, else from body.
// "" for body itself, an element in a shadow tree or a frame, or a path too long.
func (s *selectors) path(b int64) string {
	if s.ids == nil {
		s.ids = map[string]int{}
		for _, n := range s.dom.nodes {
			if v := n.Attrs["id"]; n.Type == 1 && v != "" {
				s.ids[v]++
			}
		}
	}
	var parts []string
	for id := b; ; {
		n := s.dom.nodes[id]
		if n == nil || n.Type != 1 || !cssTag.MatchString(n.Tag) {
			return ""
		}
		if v := n.Attrs["id"]; cssIdent.MatchString(v) && s.ids[v] == 1 {
			parts = append(parts, "#"+v)
			break
		}
		if n.Tag == "body" || n.Tag == "html" {
			if len(parts) == 0 {
				return "" // the whole page: no use as a scope
			}
			parts = append(parts, n.Tag)
			break
		}
		p := s.dom.nodes[n.Parent]
		if p == nil || p.Type != 1 {
			return "" // a shadow root or a frame's document
		}
		idx := 0
		for _, c := range p.Children {
			if cn := s.dom.nodes[c]; cn != nil && cn.Type == 1 {
				idx++
				if c == id {
					break
				}
			}
		}
		parts = append(parts, n.Tag+":nth-child("+strconv.Itoa(idx)+")")
		if len(parts) > 12 {
			return ""
		}
		id = n.Parent
	}
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}
	out := strings.Join(parts, " > ")
	if len(out) > 150 {
		return ""
	}
	return out
}
