package kb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

// Section patches and in-place text corrections on canonical page HTML.

// fragmentSection parses a patch's HTML strictly: one section element, explicit tags,
// the same tree a browser builds. Problems are reported relative to the patch.
func fragmentSection(src string, n int) (*html.Node, error) {
	d := parseDoc(src)
	if d.fatal {
		for i := range d.probs {
			d.probs[i].Message = fmt.Sprintf("patch %d: %s", n, d.probs[i].Message)
		}
		return nil, &CheckError{Problems: d.probs}
	}
	var sec *html.Node
	for _, x := range d.nodes {
		switch {
		case isEl(x, "section") && sec == nil:
			sec = x
		case x.Type == html.TextNode && !nonBlank(x.Data):
		default:
			return nil, errorf("patch %d: the html must be exactly one section element", n)
		}
	}
	if sec == nil {
		return nil, errorf("patch %d: the html must be exactly one section element", n)
	}
	sec.Parent.RemoveChild(sec)
	return sec, nil
}

// Splice applies patches in order (see PageChecker) and returns canonical HTML. A
// replace keeps the section's id; unpatched sections keep their bytes when the input
// is canonical.
func (Checker) Splice(_ context.Context, src string, patches []SectionPatch) (string, error) {
	nodes, art, err := parseLenient(src)
	if err != nil {
		return "", err
	}
	for i, pt := range patches {
		if pt.Op != PatchReplace && pt.Op != PatchDelete && pt.Op != PatchInsert {
			return "", errorf("patch op %q: expected replace, insert or delete", pt.Op)
		}
		var neu *html.Node
		if pt.Op != PatchDelete {
			if neu, err = fragmentSection(pt.HTML, i+1); err != nil {
				return "", err
			}
		}
		switch pt.Op {
		case PatchReplace, PatchDelete:
			old := findSection(art, pt.ID)
			if old == nil {
				return "", notFoundf("no section %s", pt.ID)
			}
			if neu != nil {
				if id := attr(neu, "id"); id != pt.ID {
					return "", errorf("patch %d: a replace keeps the section id %s (got %q); delete and insert to rename", i+1, pt.ID, id)
				}
				old.Parent.InsertBefore(neu, old)
			}
			old.Parent.RemoveChild(old)
		case PatchInsert:
			if pt.After != "" && pt.Parent != "" {
				return "", errorf("patch %d: insert names after or parent, not both", i+1)
			}
			if pt.After != "" {
				after := findSection(art, pt.After)
				if after == nil {
					return "", notFoundf("no section %s", pt.After)
				}
				after.Parent.InsertBefore(neu, after.NextSibling)
				after.Parent.InsertBefore(&html.Node{Type: html.TextNode, Data: "\n\n"}, neu)
				break
			}
			parent := art
			if pt.Parent != "" {
				if parent = findSection(art, pt.Parent); parent == nil {
					return "", notFoundf("no section %s", pt.Parent)
				}
			}
			var first *html.Node
			for c := parent.FirstChild; c != nil; c = c.NextSibling {
				if isEl(c, "section") {
					first = c
					break
				}
			}
			if first == nil {
				parent.AppendChild(neu)
				parent.AppendChild(&html.Node{Type: html.TextNode, Data: "\n"})
			} else {
				parent.InsertBefore(neu, first)
				parent.InsertBefore(&html.Node{Type: html.TextNode, Data: "\n\n"}, first)
			}
		default:
			return "", errorf("patch op %q: expected replace, insert or delete", pt.Op)
		}
	}
	return canonicalOf(nodes), nil
}

// sectionHash hashes a section's own content: its start tag and its children except
// nested sections and the whitespace between blocks, so adding, removing or editing a
// nested section leaves its parent's version alone.
func sectionHash(s *html.Node) string {
	h := sha256.New()
	start := &html.Node{Type: html.ElementNode, Data: s.Data, Attr: s.Attr}
	h.Write([]byte(outerHTML(start)))
	for c := s.FirstChild; c != nil; c = c.NextSibling {
		if isEl(c, "section") || c.Type == html.TextNode && !nonBlank(c.Data) {
			continue
		}
		h.Write([]byte{0})
		h.Write([]byte(outerHTML(c)))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// textPattern matches old with any whitespace between its characters, so text copied
// from the rendered page finds source text broken across lines.
func textPattern(old string) (*regexp.Regexp, error) {
	var parts []string
	for _, r := range old {
		if unicode.IsSpace(r) {
			continue
		}
		parts = append(parts, regexp.QuoteMeta(string(r)))
	}
	if len(parts) == 0 {
		return nil, errorf("the old text is empty")
	}
	return regexp.Compile(strings.Join(parts, `\s*`))
}

// ReplaceText corrects text in place: old must occur exactly once in the section's own
// text (nested sections and widgets excluded) and inside one text node, so no markup
// changes. It returns the section's new outer HTML, for a replace patch.
func ReplaceText(src, sectionID, old, neu string) (string, error) {
	if strings.ContainsFunc(neu, func(r rune) bool { return r < 0x20 && r != '\n' && r != '\t' || r == 0x7f }) {
		return "", errorf("the new text has control characters")
	}
	if len(old) > 4000 || len(neu) > 4000 {
		return "", errorf("a text correction is at most 4000 bytes; edit the section instead")
	}
	re, err := textPattern(old)
	if err != nil {
		return "", err
	}
	_, art, err := parseLenient(src)
	if err != nil {
		return "", err
	}
	sec := findSection(art, sectionID)
	if sec == nil {
		return "", notFoundf("no section %s", sectionID)
	}
	var texts []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			switch {
			case c.Type == html.TextNode:
				texts = append(texts, c)
			case isEl(c, "section"), isEl(c, "template"):
			case c.Type == html.ElementNode:
				walk(c)
			}
		}
	}
	walk(sec)
	var hit *html.Node
	var loc []int
	count := 0
	var all strings.Builder
	for _, t := range texts {
		all.WriteString(t.Data)
		ms := re.FindAllStringIndex(t.Data, -1)
		count += len(ms)
		if len(ms) > 0 && hit == nil {
			hit, loc = t, ms[0]
		}
	}
	switch {
	case count > 1:
		return "", errorf("the text occurs %d times in section %s; select a longer passage", count, sectionID)
	case count == 0 && re.MatchString(all.String()):
		return "", errorf("the text spans markup (emphasis, a link or math) in section %s; edit the section instead", sectionID)
	case count == 0:
		return "", notFoundf("section %s does not contain that text", sectionID)
	}
	hit.Data = hit.Data[:loc[0]] + neu + hit.Data[loc[1]:]
	return outerHTML(sec), nil
}
