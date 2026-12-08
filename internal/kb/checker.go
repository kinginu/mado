package kb

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"golang.org/x/net/html"

	"github.com/kinginu/mado/internal/prompts"
)

// Seam owned by the pages-backend track (DESIGN §33.12): the vocabulary checker. The
// rules are in pages_check.go, parsing and serialisation in pages_parse.go.

// PageChecker validates page HTML against the vocabulary and a page type, and splices
// section patches into a page.
type PageChecker interface {
	// Check validates html as a page of type typ ("" = the article's data-type) and
	// returns the parsed page. Vocabulary errors are a *CheckError; warnings are in
	// Parsed.Warnings and do not stop a save.
	Check(ctx context.Context, typ, html string) (*Parsed, error)
	// Splice applies patches to html in order and returns the new html, unchecked.
	// It fails with an Error when a named section or anchor does not exist.
	Splice(ctx context.Context, html string, patches []SectionPatch) (string, error)
}

// Parsed is a checked page: its header and the section index in document order.
type Parsed struct {
	Type     string          `json:"type"`
	Title    string          `json:"title"`
	Item     string          `json:"item,omitempty"` // the article's data-item
	Lead     string          `json:"lead,omitempty"` // the first 要点, as plain text
	Sections []ParsedSection `json:"sections"`
	Refs     []Ref           `json:"refs,omitempty"`
	Warnings []Problem       `json:"warnings,omitempty"`
	// HTML is the canonical serialisation of the checked page (what should be stored).
	HTML string `json:"-"`
}

// ParsedSection is one section. HTML is its outer HTML including nested sections;
// Hash covers only its own content (nested sections excluded), so that editing a
// part does not change its parent's version; Text is its own light text for search.
type ParsedSection struct {
	ID      string   `json:"id"`
	Parent  string   `json:"parent,omitempty"`
	Depth   int      `json:"depth"`
	Role    string   `json:"role"`
	Items   []string `json:"items,omitempty"`
	Heading string   `json:"heading"`
	HTML    string   `json:"html"`
	Hash    string   `json:"hash"`
	Text    string   `json:"text"`
}

// Problem is one checker finding. Line and Col are 1-based in the checked html; Code
// is stable (DESIGN §33.16 lists them).
type Problem struct {
	Line     int    `json:"line"`
	Col      int    `json:"col,omitempty"`
	Severity string `json:"severity"` // error | warning
	Code     string `json:"code,omitempty"`
	Section  string `json:"section,omitempty"`
	Message  string `json:"message"`
}

// CheckError is a rejected page. Problems holds the errors and the warnings.
type CheckError struct{ Problems []Problem }

func (e *CheckError) Error() string {
	var b strings.Builder
	b.WriteString("the page does not follow the vocabulary:")
	for _, p := range e.Problems {
		if p.Severity == "warning" {
			continue
		}
		fmt.Fprintf(&b, "\nline %d: %s", p.Line, p.Message)
	}
	return b.String()
}

// KnownTargets is what link and embed targets exist, for the checker. A nil map is not
// checked. Page is the id of the page being checked (its own sections resolve
// page:ID#section links); Pages maps page ids to their section and figure ids.
type KnownTargets struct {
	Page        string
	Items       map[string]bool
	Pages       map[string]map[string]bool
	Attachments map[string]bool
	// AttachmentTypes maps attachment names to their stored MIME type (images are
	// checked against it); nil leaves the type unchecked.
	AttachmentTypes map[string]string
	Records         map[string]bool
}

type knownKey struct{}

// WithKnown returns a context whose checks resolve targets against k.
func WithKnown(ctx context.Context, k *KnownTargets) context.Context {
	return context.WithValue(ctx, knownKey{}, k)
}

func knownFrom(ctx context.Context) *KnownTargets {
	k, _ := ctx.Value(knownKey{}).(*KnownTargets)
	return k
}

// Checker is the vocabulary checker (the default PageChecker).
type Checker struct{}

// defaultChecker is what a Store without a Checker uses.
var defaultChecker PageChecker = Checker{}

func sortProblems(ps []Problem) {
	sort.SliceStable(ps, func(i, j int) bool {
		if ps[i].Line != ps[j].Line {
			return ps[i].Line < ps[j].Line
		}
		return ps[i].Col < ps[j].Col
	})
}

// Check validates a page (see PageChecker). The returned Parsed.HTML is canonical.
func (Checker) Check(ctx context.Context, typ, src string) (*Parsed, error) {
	d := parseDoc(src)
	if d.fatal {
		sortProblems(d.probs)
		return nil, &CheckError{Problems: d.probs}
	}
	c := &pageCheck{d: d, known: knownFrom(ctx), ids: map[string]pos{}}
	p := c.run(typ)
	probs := append(d.probs, c.probs...)
	sortProblems(probs)
	var errs []Problem
	for _, x := range probs {
		if x.Severity == "error" {
			errs = append(errs, x)
		}
	}
	if len(errs) > 0 {
		return nil, &CheckError{Problems: probs}
	}
	// the canonical form must read back as the same tree
	canon := canonicalOf(d.nodes)
	again, err := Canonical(canon)
	if err != nil || again != canon {
		return nil, &CheckError{Problems: []Problem{{Line: 1, Severity: "error", Code: "unstable",
			Message: "the page does not serialise stably; simplify the markup"}}}
	}
	p.HTML = canon
	p.Warnings = probs
	return p, nil
}

// run applies the structural rules and builds the section index.
func (c *pageCheck) run(typ string) *Parsed {
	var art *html.Node
	arts := 0
	for _, n := range c.d.nodes {
		switch {
		case n.Type == html.TextNode && nonBlank(n.Data):
			c.err(n, "text-outside-article", "text outside <article>")
		case n.Type == html.ElementNode && isEl(n, "article"):
			arts++
			if art == nil {
				art = n
			}
		case n.Type == html.ElementNode:
			c.err(n, "article", "the page must be exactly one <article> (found <%s>)", elementName(n))
		}
	}
	if arts != 1 {
		c.probs = append(c.probs, Problem{Line: 1, Col: 1, Severity: "error", Code: "article", Message: "the page must be exactly one <article>"})
		if art == nil {
			return nil
		}
	}
	p := &Parsed{Sections: []ParsedSection{}}
	// the type
	p.Type = attr(art, "data-type")
	switch {
	case p.Type == "":
		c.err(art, "type-missing", "<article> needs data-type (%s)", strings.Join(pageTypes.order, ", "))
	case typ != "" && typ != p.Type:
		c.err(art, "type-mismatch", "data-type %s is not this page's type %s", p.Type, typ)
	}
	if p.Type == "" {
		p.Type = typ
	}
	if t, ok := LookupPageType(p.Type); ok {
		c.typ = t
	} else if p.Type != "" {
		c.err(art, "type-unknown", "data-type %q: expected one of %s", p.Type, strings.Join(pageTypes.order, ", "))
	}
	c.typName = p.Type
	// elements, attributes, content model
	c.element(art, &html.Node{Type: html.DocumentNode})
	c.walk(art, 0)
	// the item
	p.Item = attr(art, "data-item")
	if hasAttr(art, "data-item") {
		if !slugRe.MatchString(p.Item) {
			c.err(art, "item-id", "data-item %q: one item id ([a-z0-9][a-z0-9-]*)", p.Item)
		} else if c.known != nil && c.known.Items != nil && !c.known.Items[p.Item] {
			c.err(art, "item-unknown", "data-item %q is not an item", p.Item)
		}
	}
	c.header(art, p)
	c.sections(art, p)
	c.order(art)
	c.checkLinks()
	c.checkImages()
	return p
}

func (c *pageCheck) header(art *html.Node, p *Parsed) {
	e := elems(art)
	if len(e) == 0 || !isEl(e[0], "header") {
		c.err(art, "header", "<article> must start with <header>")
		return
	}
	for _, h := range e[1:] {
		if isEl(h, "header") {
			c.err(h, "header", "only one <header>")
		}
	}
	h := e[0]
	p.Refs = append(p.Refs, headerPropRefs(h)...) // indexed for folder listings and page lists
	c.refs(h, "", p)                              // record links in the properties
	he := elems(h)
	if len(he) == 0 || !isEl(he[0], "h1") {
		c.err(h, "header-h1", "<header> starts with <h1>")
	} else {
		p.Title = collapse(norm(rawText(he[0])))
		if p.Title == "" {
			c.err(he[0], "heading-empty", "the title is empty")
		}
	}
	dls := 0
	for _, x := range he {
		if isEl(x, "h1") && x != he[0] {
			c.err(x, "header-h1", "one <h1>")
		}
		if !isEl(x, "dl") {
			continue
		}
		if dls++; dls > 1 {
			c.err(x, "header-dl", "at most one <dl> of properties")
		}
		seen := map[string]bool{}
		for _, dt := range elems(x) {
			if !isEl(dt, "dt") {
				continue
			}
			k := collapse(rawText(dt))
			if c.typ != nil && !containsStr(c.typ.Properties, k) {
				c.err(dt, "property-unknown", "unknown property %q (allowed: %s)", k, strings.Join(c.typ.Properties, ", "))
			}
			if seen[k] {
				c.err(dt, "property-repeated", "property %q is repeated", k)
			}
			seen[k] = true
		}
	}
}

func containsStr(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func (c *pageCheck) noteID(n *html.Node, id string) {
	if !sectionIDRe.MatchString(id) {
		c.err(n, "section-id", "id %q must match [a-z][a-z0-9-]*", id)
		return
	}
	if first, ok := c.ids[id]; ok {
		c.err(n, "duplicate-id", "duplicate id %q (first on line %d)", id, first.line)
		return
	}
	c.ids[id] = c.d.posOf(n)
}

// sections checks every section and builds the index in document order.
func (c *pageCheck) sections(art *html.Node, p *Parsed) {
	// ids first, so #links and duplicate reports see every id
	var visit func(n *html.Node)
	visit = func(n *html.Node) {
		for _, x := range elems(n) {
			if isEl(x, "template") {
				continue
			}
			if isEl(x, "section") {
				if !hasAttr(x, "id") {
					c.err(x, "section-id", "section without id")
				} else {
					c.noteID(x, attr(x, "id"))
				}
			} else if isEl(x, "figure") && hasAttr(x, "id") {
				c.noteID(x, attr(x, "id"))
			}
			visit(x)
		}
	}
	visit(art)
	for _, s := range elems(art) {
		if isEl(s, "section") {
			c.section(s, nil, 0, p)
		}
	}
}

func (c *pageCheck) section(s, parent *html.Node, depth int, p *Parsed) {
	id, role := attr(s, "id"), attr(s, "data-role")
	label := id
	if label == "" {
		label = "(no id)"
	}
	switch {
	case !hasAttr(s, "data-role"):
		c.err(s, "role-missing", "section %s needs data-role", label)
	case role != RolePart && RoleHeading(role) == "":
		c.err(s, "role-unknown", "section %s: data-role %q is not a role of the vocabulary", label, role)
	case c.typ != nil && depth == 0 && role != RolePart && !c.typ.hasRole(role):
		c.err(s, "role-type", "role %s does not belong to the page type %s (skeleton: %s)", role, c.typ.Name, strings.Join(c.typ.roleNames(), " > "))
	}
	if depth > 1 {
		c.err(s, "nest-depth", "sections nest at most one level")
	}
	if depth == 1 && c.typ != nil {
		pr := attr(parent, "data-role")
		if allowed := c.typ.nestAllowed(pr); !containsStr(allowed, role) {
			if len(allowed) == 0 {
				c.err(s, "nest-role", "a %s section has no nested sections", pr)
			} else {
				c.err(s, "nest-role", "nested section %s must have data-role %s", label, strings.Join(allowed, " or "))
			}
		}
	}
	e := elems(s)
	want := "h2"
	if depth > 0 {
		want = "h3"
	}
	heading := ""
	body := e
	if len(e) == 0 || !isEl(e[0], want) {
		c.err(s, "heading-missing", "section %s must start with <%s>", label, want)
		if len(e) > 0 && (isEl(e[0], "h1") || isEl(e[0], "h2") || isEl(e[0], "h3")) {
			body = e[1:]
		}
	} else {
		heading = collapse(norm(rawText(e[0])))
		body = e[1:]
		if fixed := RoleHeading(role); fixed != "" && heading != fixed {
			c.err(e[0], "heading-text", "the %s heading must read %q", role, fixed)
		}
		if heading == "" {
			c.err(e[0], "heading-empty", "section %s has an empty heading", label)
		}
	}
	for _, h := range body {
		if isEl(h, "h1") || isEl(h, "h2") || isEl(h, "h3") {
			c.err(h, "heading-misplaced", "a heading must be the first child of its own section")
		}
	}
	items := strings.Fields(attr(s, "data-item"))
	for _, it := range items {
		if !slugRe.MatchString(it) {
			c.err(s, "item-id", "section %s: data-item %q is not an item id", label, it)
		} else if c.known != nil && c.known.Items != nil && !c.known.Items[it] {
			c.err(s, "item-unknown", "section %s: data-item %q is not an item", label, it)
		}
	}
	var own, nested []*html.Node
	for _, x := range body {
		if isEl(x, "section") {
			nested = append(nested, x)
		} else {
			own = append(own, x)
		}
	}
	if len(own) == 0 && len(nested) == 0 && !nonBlank(textDirect(s)) {
		c.warn(s, "empty-section", "section %s is still empty", label)
	} else {
		c.roleRules(s, role, label, own, nested, p)
	}
	ps := ParsedSection{ID: id, Depth: depth, Role: role, Items: items, Heading: heading, HTML: outerHTML(s), Hash: sectionHash(s), Text: plainText(s)}
	if parent != nil {
		ps.Parent = attr(parent, "id")
	}
	p.Sections = append(p.Sections, ps)
	c.refs(s, id, p)
	for _, x := range nested {
		c.section(x, s, depth+1, p)
	}
}

func (c *pageCheck) roleRules(s *html.Node, role, label string, own, nested []*html.Node, p *Parsed) {
	switch role {
	case "summary":
		if len(own) != 1 || !isEl(own[0], "p") || len(nested) > 0 {
			c.err(s, "summary-shape", "概要 is exactly one <p>")
		} else if n := sentenceCount(rawText(own[0])); n > prompts.KBSummarySentencesMax {
			c.warn(own[0], "summary-sentences", "概要 is 1 to %d sentences (found %d)", prompts.KBSummarySentencesMax, n)
		}
	case "checkpoints":
		if len(own) != 1 || !isEl(own[0], "ul") || len(nested) > 0 {
			c.err(s, "checkpoints-shape", "要点 is one <ul>")
			return
		}
		lis := elems(own[0])
		if len(lis) < prompts.KBPointsMin || len(lis) > prompts.KBPointsMax {
			c.warn(own[0], "checkpoints-count", "要点 has %d to %d points (found %d)", prompts.KBPointsMin, prompts.KBPointsMax, len(lis))
		}
		for i, li := range lis {
			t := plainText(li)
			if i == 0 && p.Lead == "" {
				p.Lead = t
			}
			if w := pointWarning(rawText(li)); w != "" {
				short := []rune(collapse(norm(rawText(li))))
				if len(short) > 24 {
					short = short[:24]
				}
				c.warn(li, "point-statement", "要点 %q…: %s", string(short), w)
			}
		}
	}
	if c.typ == nil {
		return
	}
	if _, e := c.typ.entry(role); e != nil {
		if e.Cites && len(own) > 0 && (len(own) != 1 || !isEl(own[0], "ul")) {
			c.err(s, "sources-shape", "the %s section is one <ul> of references", e.Heading)
		}
		if e.MinParts > 0 && len(nested) < e.MinParts {
			c.warn(s, "parts-few", "section %s: expected at least %d part sections (%s)", label, e.MinParts, e.Hint)
		}
	}
}

// order enforces the skeleton: order, required and repeated roles, and parts after the leads.
func (c *pageCheck) order(art *html.Node) {
	if c.typ == nil {
		return
	}
	roles := c.typ.roleNames()
	pos := 0
	count := map[string]int{}
	var firstPart *html.Node
	for _, s := range elems(art) {
		if !isEl(s, "section") {
			continue
		}
		r := attr(s, "data-role")
		if r == RolePart {
			if firstPart == nil {
				firstPart = s
			}
			continue
		}
		i, e := c.typ.entry(r)
		if e == nil {
			continue // reported as role-type
		}
		if i < pos {
			c.err(s, "skeleton-order", "section %s (%s) is out of the skeleton order: %s", attr(s, "id"), r, strings.Join(roles, " > "))
		}
		if e.Lead && firstPart != nil {
			c.err(firstPart, "part-position", "part section %s comes before %s; parts follow the leading sections", orNoID(attr(firstPart, "id")), e.Heading)
		}
		pos = max(pos, i)
		count[r]++
	}
	for _, e := range c.typ.Skeleton {
		n := count[e.Role]
		if e.Required && n == 0 {
			c.err(art, "section-missing", "missing required section: %s (%s)", e.Role, e.Heading)
		}
		if !e.Repeat && n > 1 {
			c.err(art, "section-repeated", "section role %s appears %d times (at most once)", e.Role, n)
		}
	}
}

func (c *pageCheck) checkLinks() {
	k := c.known
	for _, n := range c.links {
		href := attr(n, "href")
		if !hasAttr(n, "href") {
			c.err(n, "link-malformed", "<a> needs href")
			continue
		}
		if m := itemLinkRe.FindStringSubmatch(href); m != nil {
			if k != nil && k.Items != nil && !k.Items[m[1]] {
				c.err(n, "link-item-unknown", "link to unknown item %q", m[1])
			}
			continue
		}
		if m := pageLinkRe.FindStringSubmatch(href); m != nil {
			pid, sid := m[1], m[3]
			if k != nil && pid == k.Page && k.Page != "" {
				if sid != "" {
					if _, ok := c.ids[sid]; !ok {
						c.err(n, "link-section-unknown", "link to unknown section %q of this page", sid)
					}
				}
				continue
			}
			if k != nil && k.Pages != nil {
				secs, ok := k.Pages[pid]
				switch {
				case !ok:
					c.err(n, "link-page-unknown", "link to unknown page %q", pid)
				case sid != "" && !secs[sid]:
					c.err(n, "link-section-unknown", "link to unknown section %q of page %s", sid, pid)
				}
			}
			continue
		}
		if recordRe.MatchString(href) {
			continue // a record of the user's (people in a meeting's header)
		}
		if m := anchorRe.FindStringSubmatch(href); m != nil {
			if _, ok := c.ids[m[1]]; !ok {
				c.err(n, "link-section-unknown", "link to unknown section \"#%s\"", m[1])
			}
			continue
		}
		if m := attachRe.FindStringSubmatch(href); m != nil {
			if k != nil && k.Attachments != nil && !k.Attachments[m[1]] {
				c.err(n, "link-attachment-unknown", "link to unknown attachment %q (upload it first)", m[1])
			}
			continue
		}
		scheme := ""
		if m := schemeRe.FindStringSubmatch(strings.TrimSpace(href)); m != nil {
			scheme = strings.ToLower(m[1])
		}
		switch scheme {
		case "http", "https", "mailto", "ftp":
			c.err(n, "link-free-url", "link %q: no free URLs; cite it in 出典 (<cite data-kind=\"web\">) or link item:ID, page:ID[#section], #section or attachment:NAME", href)
		case "", "item", "page", "attachment", "record":
			c.err(n, "link-malformed", "link %q: use item:ID, page:ID[#section], #section, attachment:NAME or record:N", href)
		default:
			c.err(n, "link-unsafe", "link %q: the scheme %s is not allowed", href, scheme)
		}
	}
}

// refs collects typed references, attachment and record links in a section's own content.
func (c *pageCheck) refs(s *html.Node, id string, p *Parsed) {
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		for _, n := range elems(x) {
			if isEl(n, "section") || isEl(n, "template") {
				continue
			}
			if isEl(n, "cite") && hasAttr(n, "data-kind") {
				p.Refs = append(p.Refs, Ref{SectionID: id, Kind: attr(n, "data-kind"), Ref: attr(n, "data-ref"), Title: collapse(norm(rawText(n)))})
			}
			if isEl(n, "a") {
				if m := attachRe.FindStringSubmatch(attr(n, "href")); m != nil {
					p.Refs = append(p.Refs, Ref{SectionID: id, Kind: "attachment", Ref: m[1], Title: collapse(norm(rawText(n)))})
				} else if m := recordRe.FindStringSubmatch(attr(n, "href")); m != nil {
					p.Refs = append(p.Refs, Ref{SectionID: id, Kind: "record", Ref: m[1], Title: collapse(norm(rawText(n)))})
				}
			}
			if isEl(n, "img") {
				if m := imgSrcRe.FindStringSubmatch(attr(n, "src")); m != nil {
					p.Refs = append(p.Refs, Ref{SectionID: id, Kind: "attachment", Ref: m[1], Title: collapse(attr(n, "alt"))})
				}
			}
			walk(n)
		}
	}
	walk(s)
}

func orNoID(id string) string {
	if id == "" {
		return "(no id)"
	}
	return id
}
