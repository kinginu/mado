package axtree

import (
	"fmt"
	"strings"
	"testing"
)

// capPage builds a page model: a banner nav with a list of n links, a heading, and
// main with m buttons, in a DOM whose nav has the id "site-nav" and whose second list
// sits in an element without one.
func capPage(n, m int) *collected {
	dom := &domTree{nodes: map[int64]*domNode{}}
	add := func(id, parent int64, tag string, attrs map[string]string) {
		dom.nodes[id] = &domNode{Backend: id, Type: 1, Tag: tag, Attrs: attrs, Parent: parent}
		if p := dom.nodes[parent]; p != nil {
			p.Children = append(p.Children, id)
		}
	}
	add(1, 0, "html", nil)
	add(2, 1, "body", nil)
	add(3, 2, "nav", map[string]string{"id": "site-nav"})
	add(4, 3, "ul", nil)
	add(5, 2, "main", nil)
	add(6, 5, "div", map[string]string{"id": "dup"})
	add(7, 5, "div", map[string]string{"id": "dup"})
	add(8, 7, "ol", nil)
	main := &frameInfo{ID: "F"}
	nav := &group{role: "navigation", backend: 3, frame: "F"}
	list := &group{role: "list", backend: 4, frame: "F"}
	mainG := &group{role: "main", backend: 5, frame: "F"}
	ol := &group{role: "list", backend: 8, frame: "F"}
	c := &collected{main: "F", dom: dom, frames: map[string]*frameInfo{"F": main}}
	id := int64(100)
	for i := 0; i < n; i++ {
		li := &group{role: "listitem", backend: id, frame: "F"}
		add(id, 4, "li", nil)
		add(id+1, id, "a", nil)
		c.items = append(c.items, item{frame: main, role: "link", line: fmt.Sprintf(`link "Nav %d" [ref=e%d] -> /n/%d`, i, i, i), ref: true,
			backend: id + 1, chain: []*group{nav, list, li}})
		id += 2
	}
	c.items = append(c.items, item{frame: main, role: "heading", line: `heading "Results" [level=1]`, chain: []*group{mainG}})
	for i := 0; i < m; i++ {
		add(id, 8, "li", nil)
		c.items = append(c.items, item{frame: main, role: "button", line: fmt.Sprintf(`button "Item %d" [ref=b%d]`, i, i), ref: true,
			backend: id, chain: []*group{mainG, ol}})
		id++
	}
	return c
}

func TestSnapshotSizeCapActions(t *testing.T) {
	c := capPage(200, 120)
	plain, trunc := render(c.items, true, 1<<20)
	if trunc {
		t.Fatal("uncapped render truncated")
	}
	max := 1500
	out, ok := renderCapped(c, max)
	if !ok || len(out) > max {
		t.Fatalf("capped: ok %v, %d bytes\n%s", ok, len(out), out)
	}
	// The heading stays; the nav list keeps its first items and points at the list.
	for _, want := range []string{`- heading "Results" [level=1]`, `- link "Nav 0" [ref=e0]`,
		`more, use scope="#site-nav > ul:nth-child(1)")`, `- button "Item 0" [ref=b0]`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	// The ol is under a div whose id is not unique: the path goes up to body.
	if !strings.Contains(out, `use scope="body > main:nth-child(2) > div:nth-child(2) > ol:nth-child(1)"`) {
		t.Errorf("non-unique id used:\n%s", out)
	}
	// Every hidden item is counted by a marker.
	shown, hidden := strings.Count(out, "[ref="), 0
	for _, l := range strings.Split(out, "\n") {
		var n int
		if _, err := fmt.Sscanf(strings.TrimLeft(l, " "), "- (+%d more", &n); err == nil {
			hidden += n
		}
	}
	if shown+hidden != 320 {
		t.Errorf("shown %d + hidden %d != 320", shown, hidden)
	}
	// The largest K that fits: one step up the ladder does not fit.
	k := 0
	for _, x := range capLadder {
		if o, tr := capRender(c.items, x, max, newSelectors(c, max)); !tr {
			k = x
			if o != out {
				t.Fatal("renderCapped did not take the largest fitting K")
			}
			break
		}
	}
	if k == 0 || k == capLadder[0] {
		t.Fatalf("K %d", k)
	}
	if strings.Contains(out, "(+1 more") || strings.Contains(out, "(+2 more") {
		t.Errorf("a marker for fewer than %d elements:\n%s", minHidden, out)
	}
	// Deterministic, and a page that fits is not touched (snapshot() renders plainly).
	if again, _ := renderCapped(capPage(200, 120), max); again != out {
		t.Fatal("not deterministic")
	}
	if len(plain) <= max {
		t.Fatal("page too small for the test")
	}
	// Nothing fits even at the smallest K: the caller keeps the old cut.
	if _, ok := renderCapped(c, 120); ok {
		t.Fatal("a capped output over the cap")
	}
}

func TestSnapshotSizeCapKeepsSearchAndHeadingsActions(t *testing.T) {
	c := capPage(200, 0)
	// A search box and a long heading deep in the nav list, far past any K.
	nav := c.items[150].chain
	c.items[150] = item{frame: c.items[150].frame, role: "searchbox", line: `searchbox "Search" [ref=s1]`, ref: true, backend: c.items[150].backend, chain: nav}
	long := strings.Repeat("長い見出し", 30)
	c.items[160] = item{frame: c.items[160].frame, role: "heading", name: long, line: `heading "` + long + `" [level=2]`, chain: nav}
	out, ok := renderCapped(c, 1200)
	if !ok || !strings.Contains(out, `searchbox "Search" [ref=s1]`) {
		t.Fatalf("search box dropped:\n%s", out)
	}
	if !strings.Contains(out, `heading "`+string([]rune(long)[:cutHeadingRunes])+`…" [level=2]`) {
		t.Fatalf("heading not kept short:\n%s", out)
	}
}

func TestSnapshotSizeCapScopeActions(t *testing.T) {
	// Scoped at the nav list: that list is not capped again (the hard cut applies).
	c := capPage(200, 0)
	c.scope = 4
	out, _ := capRender(c.items, 3, 1<<20, newSelectors(c, 1<<20))
	if strings.Contains(out, "more, use scope=\"#site-nav > ul:nth-child(1)\"") {
		t.Fatalf("the scope's own list was capped:\n%s", out)
	}
	if !strings.Contains(out, `link "Nav 10"`) {
		t.Fatalf("scoped list lost its items:\n%s", out)
	}
}

func TestSnapshotSizeCapPathsActions(t *testing.T) {
	c := capPage(1, 1)
	s := newSelectors(c, 1<<20)
	if got := s.path(2); got != "" {
		t.Errorf("body: %q", got)
	}
	if got := s.path(3); got != "#site-nav" {
		t.Errorf("nav: %q", got)
	}
	// A child of a shadow root has no selector.
	c.dom.nodes[50] = &domNode{Backend: 50, Type: 11, Parent: 3}
	c.dom.nodes[51] = &domNode{Backend: 51, Type: 1, Tag: "ul", Parent: 50}
	c.dom.nodes[50].Children = []int64{51}
	if got := s.path(51); got != "" {
		t.Errorf("shadow: %q", got)
	}
	// Items in a child frame get no selector, and say so.
	f2 := &frameInfo{ID: "G"}
	g := &group{role: "list", backend: 9, frame: "G"}
	if got := s.of(g, []item{{frame: f2}}); got != "" {
		t.Errorf("frame: %q", got)
	}
}
