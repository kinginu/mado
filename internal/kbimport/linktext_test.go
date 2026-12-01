package kbimport

import (
	"strings"
	"testing"
)

// A cross-reference titled by a caption that holds its own links shows their text, not
// the caption's link placeholders.
func TestCrefTextResolvesCaptionLinks(t *testing.T) {
	tp := &Page{}
	ph := tp.AddLink(&Link{Target: "ex:loop", Text: "例"})
	ref := &Link{Target: "tab:bht"}
	from := &Page{Links: []*Link{ref}}
	b := &texBook{pages: []*Page{tp, from}, labels: map[string]*labelTarget{
		"tab:bht": {page: tp, kind: "tab", text: "表（" + ph + " の BNE）"},
	}}
	b.fillLinkTexts()
	if ref.Text != "表（例 の BNE）" || strings.ContainsAny(ref.Text, string([]rune{phOpen, phClose})) {
		t.Errorf("text %q", ref.Text)
	}
}
