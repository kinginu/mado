package kb

import (
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A visual check of the fixture layouts: KBMAPS_SVG=/tmp/mado-kbmaps go test -run
// TestLayoutSVG writes one SVG per arrangement at session 0 and after all growth,
// with lanes tinted by region, the row grid and a box per node.

func TestLayoutSVG(t *testing.T) {
	dir := os.Getenv("KBMAPS_SVG")
	if dir == "" {
		t.Skip("set KBMAPS_SVG to a directory to write the SVGs")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fx, _ := Fixtures()
	items := map[string]Item{}
	for _, it := range fx.Items {
		items[it.ID] = it
	}
	for _, arr := range []string{ArrangeHybrid, ArrangeBlocks} {
		gr, err := FixtureGrowth("ca", arr)
		if err != nil {
			t.Fatal(err)
		}
		last := gr.Steps[len(gr.Steps)-1]
		for _, v := range []struct {
			name string
			tree *MapTree
			l    *Layout
		}{{"s0", gr.Base, gr.Initial}, {"s5", last.Tree, last.After}} {
			svg := renderSVG(v.tree, v.l, gr.Params, items)
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("ca-%s-%s.svg", arr, v.name)), []byte(svg), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for _, kind := range []string{EditionConservative, EditionGrowOnly} {
			p := gr.Params
			m := *last.Tree.Map
			m.Layout = p.JSON()
			tree := *last.Tree
			tree.Map = &m
			ed, err := GridLayouter{}.EditionKind(t.Context(), &tree, last.After, arr, kind)
			if err != nil {
				t.Fatal(err)
			}
			svg := renderSVG(&tree, ed, p, items)
			os.WriteFile(filepath.Join(dir, fmt.Sprintf("ca-%s-edition-%s.svg", arr, kind)), []byte(svg), 0o644)
		}
	}
}

func renderSVG(t *MapTree, l *Layout, p GridParams, items map[string]Item) string {
	const unit, rowH = 7.0, 22.0
	tr := newLTree(t)
	g := decodeGeo(&p, tr, arrangementOf(t), l)
	laneW := float64(p.LaneWidth) * unit
	pitch := float64(p.LaneWidth+p.LaneGap) * unit
	x := func(col, ind int) float64 { return float64(col)*pitch + float64(ind*p.IndentStep)*unit }
	y := func(row int) float64 { return float64(row) * rowH }
	minC, maxC, minR, maxR := 0, 0, 0, 0
	for _, ps := range l.Positions {
		minC, maxC = min(minC, ps.Col), max(maxC, ps.Col)
		minR, maxR = min(minR, ps.Row), max(maxR, ps.Row)
	}
	for _, rg := range g.reg {
		for _, ln := range rg.lanes {
			minC, maxC = min(minC, ln.col), max(maxC, ln.col)
			minR, maxR = min(minR, ln.top), max(maxR, ln.bot)
		}
	}
	x0, y0 := x(minC, 0)-20, y(minR-2)
	w, h := x(maxC+1, 0)-x0+20, y(maxR+3)-y0
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%.0f" height="%.0f" viewBox="%.0f %.0f %.0f %.0f" font-family="Noto Sans CJK JP, sans-serif">`,
		w, h, x0, y0, w, h)
	fmt.Fprintf(&b, `<rect x="%.0f" y="%.0f" width="%.0f" height="%.0f" fill="white"/>`, x0, y0, w, h)
	for r := minR - 2; r <= maxR+2; r++ {
		fmt.Fprintf(&b, `<line x1="%.0f" x2="%.0f" y1="%.0f" y2="%.0f" stroke="#eee"/>`, x0, x0+w, y(r), y(r))
	}
	for c := minC; c <= maxC; c++ {
		fmt.Fprintf(&b, `<rect x="%.0f" y="%.0f" width="%.0f" height="%.0f" fill="none" stroke="#ddd" stroke-dasharray="2 4"/>`, x(c, 0), y0, laneW, h)
	}
	for _, r := range l.Regions {
		hue := t.Map.Hues[r.Region]
		for _, ln := range g.reg[r.Region].lanes {
			dash := ""
			if ln.piece {
				dash = ` stroke-dasharray="6 3"`
			}
			fmt.Fprintf(&b, `<rect x="%.0f" y="%.0f" width="%.0f" height="%.0f" fill="hsl(%d 60%% 92%%)" stroke="hsl(%d 50%% 60%%)"%s/>`,
				x(ln.col, 0)-4, y(ln.top), laneW+8, y(ln.bot)-y(ln.top), hue, hue, dash)
		}
		if r.Overflow {
			fmt.Fprintf(&b, `<rect x="%.0f" y="%.0f" width="%.0f" height="%.0f" fill="none" stroke="red" stroke-width="2"/>`,
				x(r.Col, 0)-6, y(r.Row)-2, float64(r.Cols)*pitch, y(r.Row+r.Rows)-y(r.Row)+4)
		}
	}
	for _, ps := range l.Positions {
		it := items[ps.ItemID]
		label := it.Ja
		if label == "" {
			label = ps.ItemID
		}
		d := tr.n[ps.ItemID].depth
		wpx := float64(p.width(ps.ItemID)) * unit
		fill := "#f6f6f6"
		if d <= 1 {
			fill = "#ccc"
		}
		fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" fill="%s" stroke="#888" stroke-width="0.5"/>`,
			x(ps.Col, ps.Indent), y(ps.Row)+2, wpx, rowH-4, fill)
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" font-size="13">%s</text>`, x(ps.Col, ps.Indent)+2, y(ps.Row)+16, html.EscapeString(label))
	}
	b.WriteString(`</svg>`)
	return b.String()
}

var _ = json.Marshal
