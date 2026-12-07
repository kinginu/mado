package kb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// IndexOnly is a PageChecker that parses and splices pages but checks nothing beyond
// the article and the section ids. Fixtures and tests use it; the hub uses the real
// checker (checker.go).
type IndexOnly struct{}

func parseFragment(src string) ([]*html.Node, *html.Node, error) {
	nodes, err := html.ParseFragment(strings.NewReader(src), &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body})
	if err != nil {
		return nil, nil, err
	}
	for _, n := range nodes {
		if n.Type == html.ElementNode && n.DataAtom == atom.Article {
			return nodes, n, nil
		}
	}
	return nil, nil, &CheckError{Problems: []Problem{{Line: 1, Severity: "error", Message: "no article element"}}}
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func render(n *html.Node) string {
	var b bytes.Buffer
	_ = html.Render(&b, n)
	return b.String()
}

// textOf is n's text without nested sections and widget templates, spaces collapsed.
func textOf(n *html.Node, skipSections bool) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			switch {
			case c.Type == html.TextNode:
				b.WriteString(c.Data)
				b.WriteByte(' ')
			case c.Type == html.ElementNode && (c.DataAtom == atom.Template || skipSections && c.DataAtom == atom.Section):
			case c.Type == html.ElementNode:
				walk(c)
			}
		}
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}

// ownHash hashes a section's rendering with its nested sections left out.
func ownHash(n *html.Node) string {
	h := sha256.New()
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode && c.DataAtom == atom.Section {
				continue
			}
			_ = html.Render(h, c)
		}
	}
	h.Write([]byte(render(&html.Node{Type: html.ElementNode, Data: n.Data, Attr: n.Attr})))
	walk(n)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func (IndexOnly) Check(_ context.Context, typ, src string) (*Parsed, error) {
	_, art, err := parseFragment(src)
	if err != nil {
		return nil, err
	}
	p := &Parsed{Type: attr(art, "data-type"), Item: attr(art, "data-item"), Sections: []ParsedSection{}}
	if typ != "" && p.Type != "" && typ != p.Type {
		return nil, &CheckError{Problems: []Problem{{Line: 1, Severity: "error", Message: "data-type " + p.Type + " is not " + typ}}}
	}
	if p.Type == "" {
		p.Type = typ
	}
	var problems []Problem
	var walk func(n *html.Node, parent string, depth int)
	walk = func(n *html.Node, parent string, depth int) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode {
				continue
			}
			switch c.DataAtom {
			case atom.Header:
				for h := c.FirstChild; h != nil; h = h.NextSibling {
					if h.DataAtom == atom.H1 && p.Title == "" {
						p.Title = textOf(h, false)
					}
				}
				collectRefs(c, "", p)
			case atom.Section:
				id := attr(c, "id")
				if !sectionIDRe.MatchString(id) {
					problems = append(problems, Problem{Line: 1, Severity: "error", Message: "section without a valid id"})
				}
				ps := ParsedSection{ID: id, Parent: parent, Depth: depth, Role: attr(c, "data-role"), Items: strings.Fields(attr(c, "data-item")),
					HTML: render(c), Hash: ownHash(c), Text: textOf(c, true)}
				for h := c.FirstChild; h != nil; h = h.NextSibling {
					if h.Type == html.ElementNode && (h.DataAtom == atom.H2 || h.DataAtom == atom.H3) {
						ps.Heading = textOf(h, false)
						break
					}
				}
				if ps.Role == "checkpoints" && p.Lead == "" {
					p.Lead = firstLi(c)
				}
				p.Sections = append(p.Sections, ps)
				collectRefs(c, id, p)
				walk(c, id, depth+1)
			}
		}
	}
	walk(art, "", 0)
	if len(problems) > 0 {
		return nil, &CheckError{Problems: problems}
	}
	return p, nil
}

func firstLi(n *html.Node) string {
	var found string
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		for c := x.FirstChild; c != nil && found == ""; c = c.NextSibling {
			if c.Type == html.ElementNode && c.DataAtom == atom.Li {
				found = textOf(c, true)
				return
			}
			if c.Type == html.ElementNode && c.DataAtom != atom.Section {
				walk(c)
			}
		}
	}
	walk(n)
	return found
}

// collectRefs finds cite[data-kind][data-ref], attachment and record links in a section's
// own content (the header's under section "").
func collectRefs(sec *html.Node, id string, p *Parsed) {
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode || c.DataAtom == atom.Section || c.DataAtom == atom.Template {
				continue
			}
			if c.DataAtom == atom.Cite && attr(c, "data-kind") != "" {
				p.Refs = append(p.Refs, Ref{SectionID: id, Kind: attr(c, "data-kind"), Ref: attr(c, "data-ref"), Title: textOf(c, false)})
			}
			if c.DataAtom == atom.A && strings.HasPrefix(attr(c, "href"), "attachment:") {
				p.Refs = append(p.Refs, Ref{SectionID: id, Kind: "attachment", Ref: strings.TrimPrefix(attr(c, "href"), "attachment:"), Title: textOf(c, false)})
			}
			if c.DataAtom == atom.A && recordRe.MatchString(attr(c, "href")) {
				p.Refs = append(p.Refs, Ref{SectionID: id, Kind: "record", Ref: strings.TrimPrefix(attr(c, "href"), "record:"), Title: textOf(c, false)})
			}
			walk(c)
		}
	}
	walk(sec)
}

func findSection(n *html.Node, id string) *html.Node {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode {
			continue
		}
		if c.DataAtom == atom.Section && attr(c, "id") == id {
			return c
		}
		if f := findSection(c, id); f != nil {
			return f
		}
	}
	return nil
}

func parseSection(src string) (*html.Node, error) {
	nodes, err := html.ParseFragment(strings.NewReader(src), &html.Node{Type: html.ElementNode, Data: "article", DataAtom: atom.Article})
	if err != nil {
		return nil, err
	}
	var sec *html.Node
	for _, n := range nodes {
		switch {
		case n.Type == html.ElementNode && n.DataAtom == atom.Section && sec == nil:
			sec = n
		case n.Type == html.TextNode && strings.TrimSpace(n.Data) == "":
		default:
			return nil, errorf("a patch's html must be exactly one section element")
		}
	}
	if sec == nil {
		return nil, errorf("a patch's html must be exactly one section element")
	}
	return sec, nil
}

func (IndexOnly) Splice(_ context.Context, src string, patches []SectionPatch) (string, error) {
	nodes, art, err := parseFragment(src)
	if err != nil {
		return "", err
	}
	for _, pt := range patches {
		var neu *html.Node
		if pt.Op != PatchDelete {
			if neu, err = parseSection(pt.HTML); err != nil {
				return "", err
			}
		}
		switch pt.Op {
		case PatchReplace, PatchDelete:
			old := findSection(art, pt.ID)
			if old == nil {
				return "", errorf("no section %s", pt.ID)
			}
			if neu != nil {
				old.Parent.InsertBefore(neu, old)
			}
			old.Parent.RemoveChild(old)
		case PatchInsert:
			if pt.After != "" {
				after := findSection(art, pt.After)
				if after == nil {
					return "", errorf("no section %s", pt.After)
				}
				after.Parent.InsertBefore(neu, after.NextSibling)
				break
			}
			parent := art
			if pt.Parent != "" {
				if parent = findSection(art, pt.Parent); parent == nil {
					return "", errorf("no section %s", pt.Parent)
				}
			}
			var first *html.Node
			for c := parent.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == html.ElementNode && c.DataAtom == atom.Section {
					first = c
					break
				}
			}
			parent.InsertBefore(neu, first)
		default:
			return "", errorf("patch op %q: expected replace, insert or delete", pt.Op)
		}
	}
	var b strings.Builder
	for _, n := range nodes {
		b.WriteString(render(n))
	}
	return b.String(), nil
}
