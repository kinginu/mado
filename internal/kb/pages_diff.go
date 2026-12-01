package kb

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// Per-section differences between two versions of a page.

// IndexedSection is a section of a stored version, parsed without vocabulary checks.
type IndexedSection struct {
	ID      string `json:"id"`
	Parent  string `json:"parent,omitempty"`
	Ord     int    `json:"ord"`
	Role    string `json:"role"`
	Heading string `json:"heading"`
	Hash    string `json:"-"`
	HTML    string `json:"html"`
	Text    string `json:"text"`
}

// IndexSections lists a page's sections in document order (any stored version).
func IndexSections(src string) ([]IndexedSection, error) {
	_, art, err := parseLenient(src)
	if err != nil {
		return nil, err
	}
	var out []IndexedSection
	var walk func(n *html.Node, parent string)
	walk = func(n *html.Node, parent string) {
		for _, s := range elems(n) {
			if !isEl(s, "section") {
				continue
			}
			is := IndexedSection{ID: attr(s, "id"), Parent: parent, Ord: len(out), Role: attr(s, "data-role"),
				Hash: sectionHash(s), HTML: outerHTML(s), Text: plainText(s)}
			if e := elems(s); len(e) > 0 && (isEl(e[0], "h2") || isEl(e[0], "h3")) {
				is.Heading = collapse(norm(rawText(e[0])))
			}
			out = append(out, is)
			walk(s, is.ID)
		}
	}
	walk(art, "")
	return out, nil
}

// DiffOp is one run of a text diff: "=" kept, "-" removed, "+" added.
type DiffOp struct {
	Op   string `json:"op"`
	Text string `json:"text"`
}

// SectionDiff is one section that differs between two versions.
type SectionDiff struct {
	ID         string   `json:"id"`
	Status     string   `json:"status"` // changed | added | removed | moved
	Heading    string   `json:"heading"`
	OldHeading string   `json:"old_heading,omitempty"`
	Role       string   `json:"role"`
	OldHTML    string   `json:"old_html,omitempty"`
	NewHTML    string   `json:"new_html,omitempty"`
	OldText    string   `json:"old_text,omitempty"`
	NewText    string   `json:"new_text,omitempty"`
	Diff       []DiffOp `json:"diff,omitempty"`
}

// DiffSections compares two versions' HTML section by section: changed own content,
// added, removed, and moved (same content, another parent). Unchanged sections are left out.
func DiffSections(oldHTML, newHTML string) ([]SectionDiff, error) {
	a, err := IndexSections(oldHTML)
	if err != nil {
		return nil, err
	}
	b, err := IndexSections(newHTML)
	if err != nil {
		return nil, err
	}
	old := map[string]IndexedSection{}
	for _, s := range a {
		old[s.ID] = s
	}
	seen := map[string]bool{}
	out := []SectionDiff{}
	for _, s := range b {
		seen[s.ID] = true
		o, ok := old[s.ID]
		switch {
		case !ok:
			out = append(out, SectionDiff{ID: s.ID, Status: "added", Heading: s.Heading, Role: s.Role, NewHTML: s.HTML, NewText: s.Text,
				Diff: []DiffOp{{Op: "+", Text: s.Text}}})
		case o.Hash != s.Hash || o.Heading != s.Heading:
			out = append(out, SectionDiff{ID: s.ID, Status: "changed", Heading: s.Heading, OldHeading: o.Heading, Role: s.Role,
				OldHTML: o.HTML, NewHTML: s.HTML, OldText: o.Text, NewText: s.Text, Diff: TextDiff(o.Text, s.Text)})
		case o.Parent != s.Parent:
			out = append(out, SectionDiff{ID: s.ID, Status: "moved", Heading: s.Heading, Role: s.Role})
		}
	}
	for _, s := range a {
		if !seen[s.ID] {
			out = append(out, SectionDiff{ID: s.ID, Status: "removed", Heading: s.Heading, Role: s.Role, OldHTML: s.HTML, OldText: s.Text,
				Diff: []DiffOp{{Op: "-", Text: s.Text}}})
		}
	}
	return out, nil
}

// diffTokens splits text into words of letters and digits (Latin), single other
// characters (each kana and kanji), and whitespace runs.
func diffTokens(s string) []string {
	var out []string
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		j := i + n
		word := func(r rune) bool { return r < 0x2e80 && (unicode.IsLetter(r) || unicode.IsDigit(r)) }
		switch {
		case word(r):
			for j < len(s) {
				r2, n2 := utf8.DecodeRuneInString(s[j:])
				if !word(r2) {
					break
				}
				j += n2
			}
		case unicode.IsSpace(r):
			for j < len(s) {
				r2, n2 := utf8.DecodeRuneInString(s[j:])
				if !unicode.IsSpace(r2) {
					break
				}
				j += n2
			}
		}
		out = append(out, s[i:j])
		i = j
	}
	return out
}

// maxDiffEdits bounds the Myers search; beyond it the diff is one removal and one addition.
const maxDiffEdits = 1000

// TextDiff is a token diff (Myers) of two texts as runs.
func TextDiff(a, b string) []DiffOp {
	x, y := diffTokens(a), diffTokens(b)
	// common prefix and suffix
	pre := 0
	for pre < len(x) && pre < len(y) && x[pre] == y[pre] {
		pre++
	}
	suf := 0
	for suf < len(x)-pre && suf < len(y)-pre && x[len(x)-1-suf] == y[len(y)-1-suf] {
		suf++
	}
	var ops []DiffOp
	add := func(op, t string) {
		if t == "" {
			return
		}
		if n := len(ops); n > 0 && ops[n-1].Op == op {
			ops[n-1].Text += t
			return
		}
		ops = append(ops, DiffOp{Op: op, Text: t})
	}
	add("=", strings.Join(x[:pre], ""))
	mx, my := x[pre:len(x)-suf], y[pre:len(y)-suf]
	for _, e := range myers(mx, my) {
		add(e.Op, e.Text)
	}
	add("=", strings.Join(x[len(x)-suf:], ""))
	if ops == nil {
		ops = []DiffOp{}
	}
	return ops
}

func myers(a, b []string) []DiffOp {
	n, m := len(a), len(b)
	if n == 0 || m == 0 || n+m > 4*maxDiffEdits {
		return []DiffOp{{Op: "-", Text: strings.Join(a, "")}, {Op: "+", Text: strings.Join(b, "")}}
	}
	maxD := min(n+m, maxDiffEdits)
	off := maxD + 1
	v := make([]int, 2*maxD+3)
	var trace [][]int
	found := -1
	for d := 0; d <= maxD && found < 0; d++ {
		trace = append(trace, append([]int(nil), v[off-d-1:off+d+2]...)) // window k-1..k+1 for |k| <= d
		for k := -d; k <= d; k += 2 {
			var xx int
			if k == -d || k != d && v[off+k-1] < v[off+k+1] {
				xx = v[off+k+1]
			} else {
				xx = v[off+k-1] + 1
			}
			yy := xx - k
			for xx < n && yy < m && a[xx] == b[yy] {
				xx++
				yy++
			}
			v[off+k] = xx
			if xx >= n && yy >= m {
				found = d
				break
			}
		}
	}
	if found < 0 {
		return []DiffOp{{Op: "-", Text: strings.Join(a, "")}, {Op: "+", Text: strings.Join(b, "")}}
	}
	// backtrack
	var rev []DiffOp
	xx, yy := n, m
	for d := found; d > 0; d-- {
		pv := trace[d]
		k := xx - yy
		var pk int
		if k == -d || k != d && pv[k-1+d+1] < pv[k+1+d+1] {
			pk = k + 1
		} else {
			pk = k - 1
		}
		px := pv[pk+d+1]
		py := px - pk
		for xx > px && yy > py {
			xx--
			yy--
			rev = append(rev, DiffOp{Op: "=", Text: a[xx]})
		}
		if xx == px {
			yy--
			rev = append(rev, DiffOp{Op: "+", Text: b[yy]})
		} else {
			xx--
			rev = append(rev, DiffOp{Op: "-", Text: a[xx]})
		}
	}
	for xx > 0 && yy > 0 {
		xx--
		yy--
		rev = append(rev, DiffOp{Op: "=", Text: a[xx]})
	}
	out := make([]DiffOp, 0, len(rev))
	for i := len(rev) - 1; i >= 0; i-- {
		out = append(out, rev[i])
	}
	return out
}
