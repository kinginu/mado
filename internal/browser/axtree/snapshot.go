package axtree

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// SnapOptions are the snapshot's options.
type SnapOptions struct {
	Interactive bool   // only elements that take input, headings and frames
	Scope       string // a ref ("e12") or a CSS selector of the main frame; "" = all
	MaxChars    int    // cap in characters (default 20000)
	// Ceiling, when above MaxChars, is the cap of a tree that is not condensed: a full
	// tree, or an interactive one even the size cap cannot fit into MaxChars.
	Ceiling int
}

// Snap is one snapshot.
type Snap struct {
	Text      string
	Refs      int
	Truncated bool
	State     State
}

// TruncatedMarker ends a snapshot that hit the cap.
const TruncatedMarker = "[truncated: the page has more; look at a part with scope (a ref or a CSS selector), or at the inputs only]"

// --- the DOM and AX data of one frame session

type domNode struct {
	Backend  int64
	NodeID   int64
	Type     int
	Tag      string // lowercase local name; "#text" for text
	Value    string // text nodes
	Attrs    map[string]string
	Parent   int64
	Children []int64
	FrameOf  string // iframe/frame owner: the frame id it holds
}

type domJSON struct {
	NodeID          int64     `json:"nodeId"`
	BackendNodeID   int64     `json:"backendNodeId"`
	NodeType        int       `json:"nodeType"`
	LocalName       string    `json:"localName"`
	NodeName        string    `json:"nodeName"`
	NodeValue       string    `json:"nodeValue"`
	Attributes      []string  `json:"attributes"`
	Children        []domJSON `json:"children"`
	ShadowRoots     []domJSON `json:"shadowRoots"`
	ContentDocument *domJSON  `json:"contentDocument"`
	FrameID         string    `json:"frameId"`
	ShadowRootType  string    `json:"shadowRootType"`
}

type domTree struct {
	nodes  map[int64]*domNode
	owners map[string]int64 // frame id -> owner element backend id
	rootID int64            // the document's nodeId (for querySelector)
}

func (p *Page) getDOM(ctx context.Context, sid string) (*domTree, error) {
	var r struct {
		Root domJSON `json:"root"`
	}
	if err := p.call(ctx, sid, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true}, &r); err != nil {
		return nil, err
	}
	t := &domTree{nodes: map[int64]*domNode{}, owners: map[string]int64{}, rootID: r.Root.NodeID}
	var walk func(n *domJSON, parent int64)
	walk = func(n *domJSON, parent int64) {
		d := &domNode{Backend: n.BackendNodeID, NodeID: n.NodeID, Type: n.NodeType, Tag: strings.ToLower(n.LocalName), Value: n.NodeValue, Parent: parent}
		if n.NodeType == 3 {
			d.Tag = "#text"
		}
		if len(n.Attributes) > 0 {
			d.Attrs = map[string]string{}
			for i := 0; i+1 < len(n.Attributes); i += 2 {
				d.Attrs[strings.ToLower(n.Attributes[i])] = n.Attributes[i+1]
			}
		}
		if n.FrameID != "" && (d.Tag == "iframe" || d.Tag == "frame") {
			d.FrameOf = n.FrameID
			t.owners[n.FrameID] = n.BackendNodeID
		}
		t.nodes[d.Backend] = d
		var kids []domJSON
		for _, s := range n.ShadowRoots {
			if s.ShadowRootType != "user-agent" { // the browser's own controls, not the page's
				kids = append(kids, s)
			}
		}
		kids = append(kids, n.Children...)
		if n.ContentDocument != nil {
			kids = append(kids, *n.ContentDocument)
		}
		for i := range kids {
			d.Children = append(d.Children, kids[i].BackendNodeID)
			walk(&kids[i], d.Backend)
		}
	}
	walk(&r.Root, 0)
	return t, nil
}

// descendants returns the backend ids under (and including) b.
func (t *domTree) descendants(b int64) map[int64]bool {
	out := map[int64]bool{}
	var walk func(int64)
	walk = func(id int64) {
		if out[id] {
			return
		}
		out[id] = true
		if n := t.nodes[id]; n != nil {
			for _, c := range n.Children {
				walk(c)
			}
		}
	}
	walk(b)
	return out
}

// field describes an element for the secret rules; label is its accessible name.
func (t *domTree) field(b int64, label string) Field {
	n := t.nodes[b]
	if n == nil {
		return Field{Label: label}
	}
	return Field{Tag: n.Tag, Type: n.Attrs["type"], Autocomplete: n.Attrs["autocomplete"], Name: n.Attrs["name"], ID: n.Attrs["id"], Label: label}
}

type axValue struct {
	Value json.RawMessage `json:"value"`
}

type axNode struct {
	NodeID     string   `json:"nodeId"`
	Ignored    bool     `json:"ignored"`
	Role       *axValue `json:"role"`
	Name       *axValue `json:"name"`
	Value      *axValue `json:"value"`
	Properties []struct {
		Name  string  `json:"name"`
		Value axValue `json:"value"`
	} `json:"properties"`
	ChildIDs []string `json:"childIds"`
	Backend  int64    `json:"backendDOMNodeId"`
}

func (v *axValue) str() string {
	if v == nil || len(v.Value) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(v.Value, &s) == nil {
		return s
	}
	return strings.Trim(string(v.Value), `"`)
}

// role is the ARIA role, or Chromium's internal role in lower case ("date").
func (n *axNode) role() string {
	r := n.Role.str()
	switch r {
	case "StaticText", "InlineTextBox", "LabelText", "RootWebArea", "Iframe", "IframePresentational", "MenuListPopup":
		return r
	}
	return strings.ToLower(r)
}
func (n *axNode) name() string  { return strings.TrimSpace(n.Name.str()) }
func (n *axNode) value() string { return n.Value.str() }

func (n *axNode) prop(name string) string {
	for _, p := range n.Properties {
		if p.Name == name {
			return p.Value.str()
		}
	}
	return ""
}

type axTree struct {
	nodes map[string]*axNode
	root  string
}

func (p *Page) getAX(ctx context.Context, sid, frameID string) (*axTree, error) {
	params := map[string]any{}
	if frameID != "" {
		params["frameId"] = frameID
	}
	var r struct {
		Nodes []*axNode `json:"nodes"`
	}
	if err := p.call(ctx, sid, "Accessibility.getFullAXTree", params, &r); err != nil {
		return nil, err
	}
	t := &axTree{nodes: map[string]*axNode{}}
	for i, n := range r.Nodes {
		t.nodes[n.NodeID] = n
		if i == 0 {
			t.root = n.NodeID
		}
	}
	return t, nil
}

// --- collecting the page

// item is one element the snapshot names.
type item struct {
	key      nodeKey
	frame    *frameInfo
	role     string
	name     string
	line     string // the rendered line without indentation and ref
	depth    int
	ref      bool // gets a ref
	backend  int64
	text     bool // a text line (merged with neighbours)
	frameHdr bool
	chain    []*group // the containers around it, outermost first (for the size cap)
}

// group is a container an item sits in: a list, a row, a landmark, a frame.
type group struct {
	role    string
	backend int64
	frame   string // the frame id whose DOM holds it
}

type collected struct {
	items  []item
	frames map[string]*frameInfo
	main   string
	state  State
	dom    *domTree // the main frame's DOM (selectors for the size cap)
	scope  int64    // the scope's root element, 0 without a scope
}

var interactiveRoles = map[string]bool{
	"button": true, "link": true, "textbox": true, "searchbox": true, "combobox": true, "listbox": true,
	"checkbox": true, "radio": true, "switch": true, "slider": true, "spinbutton": true, "menuitem": true,
	"menuitemcheckbox": true, "menuitemradio": true, "tab": true, "treeitem": true, "option": true,
	"togglebutton": true, "popupbutton": true, "date": true, "datetime": true, "inputtime": true,
	"colorwell": true,
}

// Roles drawn as a container line in full mode; every other role without a name is
// transparent (its children move up).
var containerRoles = map[string]bool{
	"list": true, "listitem": true, "table": true, "row": true, "form": true, "dialog": true, "alertdialog": true,
	"alert": true, "navigation": true, "main": true, "region": true, "banner": true, "contentinfo": true,
	"complementary": true, "article": true, "tablist": true, "menu": true, "menubar": true, "tree": true, "grid": true,
	"group": true, "status": true, "cell": true, "gridcell": true, "columnheader": true, "rowheader": true,
}

var transparentRoles = map[string]bool{
	"generic": true, "none": true, "presentation": true, "LabelText": true, "paragraph": true, "section": true,
	"RootWebArea": true, "webarea": true, "InlineTextBox": true, "linebreak": true, "pre": true, "div": true,
	"abbr": true, "emphasis": true, "strong": true, "code": true, "mark": true, "time": true, "canvas": true,
	"blockquote": true, "figure": true, "Iframe": true, "IframePresentational": true, "MenuListPopup": true,
	"ruby": true, "superscript": true, "subscript": true, "deletion": true, "insertion": true, "term": true,
	"definition": true, "descriptionlist": true, "descriptionlistterm": true, "descriptionlistdetail": true,
	"listmarker": true, "caption": true, "legend": true,
}

// collect walks every frame's AX tree in document order.
func (p *Page) collect(ctx context.Context, opt SnapOptions) (*collected, error) {
	st, err := p.state(ctx)
	if err != nil {
		return nil, err
	}
	frames, main, err := p.frames(ctx)
	if err != nil {
		return nil, err
	}
	doms := map[string]*domTree{} // by session
	axs := map[string]*axTree{}   // by frame
	ownerFrame := map[nodeKey]string{}
	for _, f := range frames {
		if _, ok := doms[f.Session]; !ok {
			d, err := p.getDOM(ctx, f.Session)
			if err != nil {
				if f.ID == main {
					return nil, err
				}
				continue
			}
			doms[f.Session] = d
		}
	}
	// The frame each iframe element holds, keyed by the session whose DOM has it.
	for sid, d := range doms {
		for fid, b := range d.owners {
			ownerFrame[nodeKey{frame: sid, backend: b}] = fid
		}
	}
	scope := map[int64]bool(nil)
	scopeRoot := int64(0)
	if opt.Scope != "" {
		if scope, scopeRoot, err = p.scopeSet(ctx, opt.Scope, doms[frames[main].Session]); err != nil {
			return nil, err
		}
	}
	c := &collected{frames: frames, main: main, state: st, dom: doms[frames[main].Session], scope: scopeRoot}
	secrets := p.secretSet()
	var walkFrame func(f *frameInfo, depth int, chain []*group)
	var walk func(t *axTree, id string, f *frameInfo, dom *domTree, depth int, inScope bool, chain []*group)
	walkFrame = func(f *frameInfo, depth int, chain []*group) {
		frameParam := f.ID
		if f.OOPIF && f.Parent == "?" {
			frameParam = ""
		}
		t, ok := axs[f.ID]
		if !ok {
			var err error
			if t, err = p.getAX(ctx, f.Session, frameParam); err != nil {
				return
			}
			axs[f.ID] = t
		}
		walk(t, t.root, f, doms[f.Session], depth, scope == nil, chain)
	}
	walk = func(t *axTree, id string, f *frameInfo, dom *domTree, depth int, inScope bool, chain []*group) {
		n := t.nodes[id]
		if n == nil {
			return
		}
		if !inScope && scope != nil && f.ID == main && scope[n.Backend] {
			inScope = true
		}
		role := n.role()
		if role == "Iframe" || role == "IframePresentational" {
			child := ownerFrame[nodeKey{frame: f.Session, backend: n.Backend}]
			if cf := frames[child]; cf != nil && inScope {
				c.items = append(c.items, item{frame: f, role: "iframe", name: n.name(), line: frameLine(n.name(), cf, frames[main]), depth: depth, frameHdr: true, chain: chain})
				walkFrame(cf, depth+1, within(chain, &group{role: "iframe", frame: cf.ID}))
			}
			return
		}
		if n.Ignored || role == "InlineTextBox" {
			for _, k := range n.ChildIDs {
				walk(t, k, f, dom, depth, inScope, chain)
			}
			return
		}
		name := n.name()
		switch {
		case isInteractive(n, role, name):
			if inScope {
				it := item{key: nodeKey{frame: f.ID, backend: n.Backend}, frame: f, role: role, name: name, depth: depth, ref: n.Backend != 0, backend: n.Backend, chain: chain}
				it.line = elementLine(n, role, name, dom, st.Host, secrets[it.key])
				c.items = append(c.items, it)
			}
			if role == "listbox" || role == "radiogroup" || role == "menu" || role == "tablist" || role == "tree" {
				inner := within(chain, &group{role: role, backend: n.Backend, frame: f.ID})
				for _, k := range n.ChildIDs {
					walk(t, k, f, dom, depth+1, inScope, inner)
				}
			}
			return
		case role == "heading":
			if inScope {
				lvl := n.prop("level")
				line := "heading " + strconv.Quote(capRunes(RedactCards(name), 150))
				if lvl != "" {
					line += " [level=" + lvl + "]"
				}
				c.items = append(c.items, item{frame: f, role: role, name: name, line: line, depth: depth, chain: chain})
			}
			return
		case role == "StaticText":
			if raw := n.Name.str(); inScope && !opt.Interactive && name != "" {
				c.items = append(c.items, item{frame: f, role: role, line: RedactCards(raw), depth: depth, text: true})
			}
			return
		case (role == "img" || role == "image") && name != "":
			if inScope && !opt.Interactive {
				c.items = append(c.items, item{frame: f, role: role, line: "img " + strconv.Quote(capRunes(RedactCards(name), 100)), depth: depth})
			}
			return
		}
		d := depth
		if !opt.Interactive && inScope && (containerRoles[role] || (!transparentRoles[role] && name != "")) {
			line := role
			if name != "" {
				line += " " + strconv.Quote(capRunes(RedactCards(name), 100))
			}
			c.items = append(c.items, item{frame: f, role: role, line: line, depth: depth})
			d = depth + 1
		} else if !opt.Interactive && inScope && len(c.items) > 0 && c.items[len(c.items)-1].text {
			// A block boundary: text of the next block starts a new line.
			c.items = append(c.items, item{role: "break", depth: depth})
		}
		if groupRoles[role] && n.Backend != 0 {
			chain = within(chain, &group{role: role, backend: n.Backend, frame: f.ID})
		}
		// A label wrapping a control repeats the control's name: drop its text.
		labelled := false
		if role == "LabelText" {
			for _, k := range n.ChildIDs {
				if kn := t.nodes[k]; kn != nil && !kn.Ignored && isInteractive(kn, kn.role(), kn.name()) {
					labelled = true
				}
			}
		}
		for _, k := range n.ChildIDs {
			if kn := t.nodes[k]; labelled && kn != nil && kn.role() == "StaticText" {
				continue
			}
			walk(t, k, f, dom, d, inScope, chain)
		}
	}
	walkFrame(frames[main], 0, nil)
	return c, nil
}

func isInteractive(n *axNode, role, name string) bool {
	if interactiveRoles[role] {
		return true
	}
	return n.prop("focusable") == "true" && name != "" && (role == "generic" || role == "img" || role == "listitem" || role == "cell" || role == "row")
}

func frameLine(name string, f, main *frameInfo) string {
	host, _ := HostPath(f.URL)
	line := "iframe"
	if name != "" {
		line += " " + strconv.Quote(capRunes(name, 80))
	}
	attrs := []string{"frame=" + host}
	if main != nil && f.Origin != main.Origin {
		attrs = append(attrs, "cross-origin")
	}
	return line + " [" + strings.Join(attrs, ", ") + "]"
}

// elementLine renders an interactive element: role, name, states, value, link target.
func elementLine(n *axNode, role, name string, dom *domTree, pageHost string, filled bool) string {
	var attrs []string
	kind := SecretNone
	var dn *domNode
	if dom != nil {
		dn = dom.nodes[n.Backend]
		kind = SecretKind(dom.field(n.Backend, name))
	}
	if filled && kind == SecretNone {
		kind = SecretPassword // filled by the broker: secret whatever its type is now
	}
	for _, s := range []string{"disabled", "required", "readonly"} {
		if n.prop(s) == "true" {
			attrs = append(attrs, s)
		}
	}
	if v := n.prop("checked"); v == "true" || v == "mixed" {
		attrs = append(attrs, map[string]string{"true": "checked", "mixed": "mixed"}[v])
	}
	if v := n.prop("expanded"); v != "" && (role == "combobox" || role == "button" || role == "popupbutton" || role == "treeitem" || role == "menuitem") {
		attrs = append(attrs, "expanded="+v)
	}
	if n.prop("selected") == "true" && role != "option" {
		attrs = append(attrs, "selected")
	}
	if n.prop("invalid") == "true" {
		attrs = append(attrs, "invalid")
	}
	if kind != SecretNone {
		attrs = append(attrs, "secret="+kind)
	}
	if dn != nil && dn.Tag == "input" {
		if t := strings.ToLower(dn.Attrs["type"]); t != "" && t != "text" && t != "submit" && t != "button" && t != "checkbox" && t != "radio" {
			attrs = append(attrs, "type="+capRunes(t, 20))
		}
	}
	line := role + " " + strconv.Quote(capRunes(RedactCards(name), 120))
	if len(attrs) > 0 {
		line += " {" + strings.Join(attrs, ", ") + "}"
	}
	if role == "option" && n.prop("selected") == "true" {
		line += " (selected)"
	}
	if v := n.value(); v != "" && !ValueHidden(kind) && role != "link" && !LooksLikeCard(v) && v != name {
		line += " value=" + strconv.Quote(capRunes(v, 100))
	} else if v != "" && LooksLikeCard(v) {
		line += " value=[hidden]"
	}
	if role == "link" {
		if u := n.prop("url"); u != "" {
			h, path := HostPath(u)
			switch {
			case h == "" && path == "":
			case h != pageHost:
				line += " -> " + capRunes(h+path, 80)
			default:
				line += " -> " + capRunes(path, 60)
			}
		}
	}
	if dn != nil && dn.Tag == "select" {
		var opts []string
		for _, o := range optionTexts(dom, dn) {
			opts = append(opts, strconv.Quote(capRunes(o, 40)))
			if len(opts) == 20 {
				opts = append(opts, "…")
				break
			}
		}
		if len(opts) > 0 {
			line += " options=[" + strings.Join(opts, " ") + "]"
		}
	}
	return line
}

func optionTexts(dom *domTree, sel *domNode) []string {
	var out []string
	var walk func(id int64)
	walk = func(id int64) {
		n := dom.nodes[id]
		if n == nil {
			return
		}
		if n.Tag == "option" {
			out = append(out, strings.TrimSpace(textOf(dom, n)))
			return
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, c := range sel.Children {
		walk(c)
	}
	return out
}

func textOf(dom *domTree, n *domNode) string {
	if n.Tag == "#text" {
		return n.Value
	}
	var b strings.Builder
	for _, c := range n.Children {
		if cn := dom.nodes[c]; cn != nil {
			b.WriteString(textOf(dom, cn))
		}
	}
	return b.String()
}

func (p *Page) scopeSet(ctx context.Context, scope string, dom *domTree) (map[int64]bool, int64, error) {
	if dom == nil {
		return nil, 0, ErrBadScope
	}
	if e, ok := p.refs[scope]; ok {
		if s := dom.descendants(e.Backend); len(s) > 0 && dom.nodes[e.Backend] != nil {
			return s, e.Backend, nil
		}
		return nil, 0, ErrStaleRef
	}
	var q struct {
		NodeID int64 `json:"nodeId"`
	}
	if err := p.call(ctx, p.session, "DOM.querySelector", map[string]any{"nodeId": dom.rootID, "selector": scope}, &q); err != nil || q.NodeID == 0 {
		return nil, 0, ErrBadScope
	}
	var d struct {
		Node struct {
			BackendNodeID int64 `json:"backendNodeId"`
		} `json:"node"`
	}
	if err := p.call(ctx, p.session, "DOM.describeNode", map[string]any{"nodeId": q.NodeID}, &d); err != nil {
		return nil, 0, ErrBadScope
	}
	return dom.descendants(d.Node.BackendNodeID), d.Node.BackendNodeID, nil
}

// assign gives refs to the items, keeping an element's ref while its document lives.
func (p *Page) assign(c *collected) {
	// Drop refs whose frame changed document or disappeared.
	for r, e := range p.refs {
		f := c.frames[e.Frame]
		if f == nil || f.Loader != e.Loader {
			delete(p.refs, r)
			delete(p.byNode, nodeKey{frame: e.Frame, backend: e.Backend})
		}
	}
	for i := range c.items {
		it := &c.items[i]
		if !it.ref {
			continue
		}
		ref, ok := p.byNode[it.key]
		if !ok {
			p.nextRef++
			ref = "e" + strconv.Itoa(p.nextRef)
			p.byNode[it.key] = ref
		}
		p.refs[ref] = &refEntry{Ref: ref, Backend: it.backend, Frame: it.frame.ID, Session: it.frame.Session, Loader: it.frame.Loader,
			Role: it.role, Name: it.name, FrameURL: it.frame.URL}
		it.line = insertRef(it.line, ref)
	}
}

// insertRef puts "[ref=eN]" after the role and name.
func insertRef(line, ref string) string {
	// The quoted name ends at the first `" ` or `"` at end after the role.
	i := strings.IndexByte(line, '"')
	if i < 0 {
		return line + " [ref=" + ref + "]"
	}
	j := closingQuote(line, i)
	return line[:j+1] + " [ref=" + ref + "]" + line[j+1:]
}

func closingQuote(s string, open int) int {
	for i := open + 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return len(s) - 1
}

// render draws the items, merging adjacent text, capped at max characters.
func render(items []item, interactive bool, max int) (string, bool) {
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
	for i := 0; i < len(items); i++ {
		it := items[i]
		if it.role == "break" {
			continue
		}
		if it.text {
			var t strings.Builder
			t.WriteString(it.line)
			for i+1 < len(items) && items[i+1].text {
				i++
				t.WriteString(items[i].line)
			}
			s := strings.Join(strings.Fields(t.String()), " ")
			if s == "" {
				continue
			}
			if !emit(it.depth, "text: "+capRunes(s, 300)) {
				break
			}
			continue
		}
		depth := it.depth
		if interactive {
			depth = frameDepth(items, i)
		}
		if !emit(depth, it.line) {
			break
		}
	}
	out := b.String()
	if trunc {
		out += TruncatedMarker + "\n"
	}
	return out, trunc
}

// frameDepth is an item's indentation in interactive mode: one level per frame.
func frameDepth(items []item, i int) int {
	d := 0
	for j := i - 1; j >= 0; j-- {
		if items[j].frameHdr && items[j].depth < items[i].depth {
			d++
			return d + frameDepth(items, j)
		}
	}
	return d
}

// Snapshot takes a snapshot of the pinned tab.
func (p *Page) Snapshot(ctx context.Context, opt SnapOptions) (Snap, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snapshot(ctx, opt)
}

func (p *Page) snapshot(ctx context.Context, opt SnapOptions) (Snap, error) {
	if opt.MaxChars <= 0 {
		opt.MaxChars = 20000
	}
	c, err := p.collect(ctx, opt)
	if err != nil {
		return Snap{}, err
	}
	// A first snapshot of a document with almost nothing in it: a client-side
	// redirect or a late render; take it once more after a pause.
	if opt.Scope == "" && c.state.Loader != p.snapDoc && countRefs(c) <= sparseRefs {
		time.Sleep(reSettle)
		if c2, err := p.collect(ctx, opt); err == nil {
			c = c2
		}
	}
	p.snapDoc = c.state.Loader
	p.assign(c)
	if opt.Scope == "" {
		p.lastSet = map[nodeKey]bool{}
		for _, it := range c.items {
			if it.ref {
				p.lastSet[it.key] = true
			}
		}
	}
	text, trunc := render(c.items, opt.Interactive, max(opt.Ceiling, opt.MaxChars)-len(TruncatedMarker)-1)
	if opt.Interactive && (trunc || len(text) > opt.MaxChars-len(TruncatedMarker)-1) {
		if capped, ok := renderCapped(c, opt.MaxChars-len(TruncatedMarker)-1); ok {
			text, trunc = capped, false
		}
	}
	if opt.Scope == "" {
		text = withNotes(p.notes(ctx, c.state.FrameID), text)
	}
	text = p.scrubSecrets(ctx, c.frames, text)
	n := 0
	for _, it := range c.items {
		if it.ref {
			n++
		}
	}
	return Snap{Text: text, Refs: n, Truncated: trunc, State: c.state}, nil
}

func countRefs(c *collected) int {
	n := 0
	for _, it := range c.items {
		if it.ref {
			n++
		}
	}
	return n
}

// appeared scans the page's interactive elements and returns lines for those that
// were not in the last snapshot or scan (with refs), at most max.
func (p *Page) appeared(ctx context.Context, max int) ([]string, error) {
	c, err := p.collect(ctx, SnapOptions{Interactive: true})
	if err != nil {
		return nil, err
	}
	p.assign(c)
	prev := p.lastSet
	p.lastSet = map[nodeKey]bool{}
	var out []string
	for _, it := range c.items {
		if !it.ref {
			continue
		}
		p.lastSet[it.key] = true
		if prev != nil && !prev[it.key] && len(out) < max {
			out = append(out, "- "+it.line)
		}
	}
	if prev == nil || len(out) == 0 {
		return nil, nil
	}
	return strings.Split(p.scrubSecrets(ctx, c.frames, strings.Join(out, "\n")), "\n"), nil
}
