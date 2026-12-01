package kb

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// The vocabulary extensions: stroke attributes, transforms, defs/use/clipPath, images
// and code languages, each rule positive and negative with its position.

func imgKnown() *KnownTargets {
	k := testKnown()
	k.Attachments = map[string]bool{"slides.pdf": true, "diagram.png": true, "photo.jpg": true, "vector.svg": true, "anim.gif": true}
	k.AttachmentTypes = map[string]string{"slides.pdf": "application/pdf", "diagram.png": "image/png", "photo.jpg": "image/jpeg",
		"vector.svg": "image/svg+xml", "anim.gif": "image/gif"}
	return k
}

func svgFig(inner string) string {
	return `<figure><svg viewBox="0 0 10 10">` + inner + `</svg>` + fig
}

func repeat(s string, n int) string { return strings.Repeat(s, n) }

func TestCheckerExtensions(t *testing.T) {
	// a bomb: d3 draws 1 + 10 × (1 + 10 × (1 + 10 × 1)) elements; 100 uses of it are 111 100
	bomb := `<defs><path id="d0" d="M0 0L1 1"/><g id="d1">` + repeat(`<use href="#d0"/>`, 10) + `</g><g id="d2">` +
		repeat(`<use href="#d1"/>`, 10) + `</g><g id="d3">` + repeat(`<use href="#d2"/>`, 10) + `</g></defs>` + repeat(`<use href="#d3"/>`, 100)
	chain := `<defs><path id="c0" d="M0 0"/><g id="c1"><use href="#c0"/></g><g id="c2"><use href="#c1"/></g><g id="c3"><use href="#c2"/></g><g id="c4"><use href="#c3"/></g></defs><use href="#c4"/>`
	cases := []struct {
		body string
		code string
		at   string
	}{
		// stroke attributes
		{svgFig(`<path d="M0 0L1 1" class="line" stroke-width="0.4" stroke-dasharray="3 2" stroke-dashoffset="-1.5" stroke-linecap="round" stroke-linejoin="bevel" stroke-miterlimit="4"/>`), "", ""},
		{svgFig(`<g stroke-width="0.4px" stroke-dasharray="3,2, 1"><line x1="0" y1="0" x2="1" y2="1" class="line"/></g>`), "", ""},
		{svgFig(`<rect stroke-dasharray="none" width="1" height="1"/>`), "", ""},
		{svgFig(`<path d="M0 0" stroke-width="-1"/>`), "svg-stroke", "<path"},
		{svgFig(`<path d="M0 0" stroke-width="1e3"/>`), "svg-stroke", "<path"},
		{svgFig(`<path d="M0 0" stroke-width="101"/>`), "svg-stroke", "<path"},
		{svgFig(`<path d="M0 0" stroke-width="1;fill:red"/>`), "svg-stroke", "<path"},
		{svgFig(`<path d="M0 0" stroke-width="calc(1px)"/>`), "svg-stroke", "<path"},
		{svgFig(`<path d="M0 0" stroke-dasharray="` + strings.TrimSpace(repeat("1 ", 17)) + `"/>`), "svg-stroke", "<path"},
		{svgFig(`<path d="M0 0" stroke-dasharray="1 x"/>`), "svg-stroke", "<path"},
		{svgFig(`<path d="M0 0" stroke-dasharray="0 0"/>`), "svg-stroke", "<path"},
		{svgFig(`<path d="M0 0" stroke-dasharray="5000"/>`), "svg-stroke", "<path"},
		{svgFig(`<path d="M0 0" stroke-dasharray="-1 2"/>`), "svg-stroke", "<path"},
		{svgFig(`<path d="M0 0" stroke-dashoffset="99999"/>`), "svg-stroke", "<path"},
		{svgFig(`<path d="M0 0" stroke-miterlimit="0.5"/>`), "svg-stroke", "<path"},
		{svgFig(`<path d="M0 0" stroke-linecap="url(#x)"/>`), "attribute-value", "<path"},
		{svgFig(`<path d="M0 0" stroke-linejoin="arcs"/>`), "attribute-value", "<path"},
		{svgFig(`<path d="M0 0" fill="red"/>`), "unknown-attribute", "<path"},
		{svgFig(`<path d="M0 0" stroke="#ffffff"/>`), "unknown-attribute", "<path"},
		{svgFig(`<text x="0" y="1" stroke-width="1">a</text>`), "unknown-attribute", "<text"},
		// transforms
		{svgFig(`<path d="M0 0" transform="matrix(1 0 0 1 2.5 -3)"/>`), "", ""},
		{svgFig(`<g transform="translate(1) rotate(45 1 1), scale(.5) skewX(-10) skewY(1e-2)"><rect width="1" height="1"/></g>`), "", ""},
		{svgFig(`<text x="0" y="1" transform="rotate(-90)">a</text>`), "", ""},
		{svgFig(`<g transform="translate(1,2) url(x)"><rect/></g>`), "svg-transform", "<g"},
		{svgFig(`<g transform="expression(alert(1))"><rect/></g>`), "svg-transform", "<g"},
		{svgFig(`<g transform="translate()"><rect/></g>`), "svg-transform", "<g"},
		{svgFig(`<g transform="matrix(1 2 3)"><rect/></g>`), "svg-transform", "<g"},
		{svgFig(`<g transform="rotate(1e99)"><rect/></g>`), "svg-transform", "<g"},
		{svgFig(`<g transform="translate(1,,2)"><rect/></g>`), "svg-transform", "<g"},
		{svgFig(`<g transform="translate(1),"><rect/></g>`), "svg-transform", "<g"},
		{svgFig(`<g transform="javascript:alert(1)"><rect/></g>`), "svg-transform", "<g"},
		{svgFig(`<g transform="` + repeat("scale(1)", 17) + `"><rect/></g>`), "svg-transform", "<g"},
		{svgFig(`<g transform="translate(0x10)"><rect/></g>`), "svg-transform", "<g"},
		// defs and use
		{svgFig(`<defs><path id="g1" d="M0 0L1 1"/><g id="g2"><use href="#g1" x="1"/></g></defs><use href="#g1" x="2" y="3" class="txt"/><use href="#g2" transform="scale(2)"/>`), "", ""},
		{svgFig(`<use href="https://evil.example/x.svg#a"/>`), "use-href", "<use"},
		{svgFig(`<use href="x.svg#a"/>`), "use-href", "<use"},
		{svgFig(`<use href="data:image/svg+xml,%3Csvg%3E"/>`), "use-href", "<use"},
		{svgFig(`<use href="//evil.example/#a"/>`), "use-href", "<use"},
		{svgFig(`<use href=""/>`), "use-href", "<use"},
		{svgFig(`<use/>`), "use-href", "<use"},
		{svgFig(`<defs><path id="g1" d="M0 0"/></defs><use xlink:href="#g1"/>`), "use-href", "<use"},
		{svgFig(`<defs><path id="g1" d="M0 0"/></defs><use href="#nope"/>`), "use-target", "<use"},
		{svgFig(`<defs><clipPath id="k"><rect/></clipPath></defs><use href="#k"/>`), "use-target", "<use"},
		{svgFig(`<defs><use id="u" href="#u"/></defs>`), "use-cycle", "<use"},
		{svgFig(`<defs><g id="a"><use href="#a"/></g></defs><use href="#a"/>`), "use-cycle", `<use href="#a"/></g>`},
		{svgFig(`<defs><g id="a"><use href="#b"/></g><g id="b"><use href="#a"/></g></defs><use href="#a"/>`), "use-cycle", `<use href="#b"/>`},
		{svgFig(chain), "use-depth", `<use href="#c4"/>`},
		{svgFig(bomb), "use-count", "<svg"},
		{svgFig(`<defs><path id="p" d="M0 0"/></defs>` + repeat(`<use href="#p"/>`, maxUsesFigure+1)), "use-count", "<svg"},
		{svgFig(`<defs><path d="M0 0"/></defs>`), "svg-defs", "<path"},
		{svgFig(`<g><defs><path id="p" d="M0 0"/></defs></g>`), "misplaced-element", "<defs"},
		{svgFig(`<defs><path id="p" d="M0 0"/><path id="p" d="M1 1"/></defs>`), "svg-id-duplicate", `<path id="p" d="M1`},
		{svgFig(`<rect id="r" width="1" height="1"/>`), "svg-id-misplaced", "<rect"},
		{svgFig(`<defs><g id="g"><path id="inner" d="M0 0"/></g></defs>`), "svg-id-misplaced", `<path id="inner"`},
		{svgFig(`<defs><path id="1a" d="M0 0"/></defs>`), "svg-id", "<path"},
		{svgFig(`<defs><path id="a&quot;b" d="M0 0"/></defs>`), "svg-id", "<path"},
		{svgFig(`<symbol id="s"><path d="M0 0"/></symbol>`), "svg-element", "<symbol"},
		{svgFig(`<defs><path id="p" d="M0 0"/></defs><image href="#p"/>`), "svg-element", "<image"},
		// clip paths
		{svgFig(`<defs><clipPath id="c1" clipPathUnits="userSpaceOnUse"><rect x="0" y="0" width="5" height="5"/></clipPath></defs><g clip-path="url(#c1)"><rect width="9" height="9"/></g>`), "", ""},
		{svgFig(`<g clip-path="url(https://evil.example/#a)"><rect/></g>`), "clip-ref", "<g"},
		{svgFig(`<g clip-path="url(#nope)"><rect/></g>`), "clip-ref", "<g"},
		{svgFig(`<defs><path id="p" d="M0 0"/></defs><g clip-path="url(#p)"><rect/></g>`), "clip-ref", "<g"},
		{svgFig(`<defs><clipPath id="c"><rect clip-path="url(#c)"/></clipPath></defs>`), "clip-ref", "<rect"},
		{svgFig(`<clipPath id="c"><rect/></clipPath>`), "misplaced-element", "<clipPath"},
		{svgFig(`<defs><clipPath id="c"><text>a</text></clipPath></defs>`), "misplaced-element", "<text"},
		// images
		{`<figure><img src="attachment:diagram.png" alt="ブロック図" width="640" height="480">` + fig, "", ""},
		{`<figure><img src="attachment:anim.gif" alt="a">` + fig, "", ""},
		{`<p><img src="attachment:diagram.png" alt="a"></p>`, "img-misplaced", "<img"},
		{`<figure><img src="https://evil.example/a.png" alt="a">` + fig, "img-src", "<img"},
		{`<figure><img src="data:image/png;base64,iVBORw0KGgo=" alt="a">` + fig, "img-src", "<img"},
		{`<figure><img src="javascript:alert(1)" alt="a">` + fig, "img-src", "<img"},
		{`<figure><img src="attachment:diagram.png#page=1" alt="a">` + fig, "img-src", "<img"},
		{`<figure><img src="/api/kb/pages/x/attachments/diagram.png" alt="a">` + fig, "img-src", "<img"},
		{`<figure><img alt="a">` + fig, "img-src", "<img"},
		{`<figure><img src="attachment:diagram.png">` + fig, "img-alt", "<img"},
		{`<figure><img src="attachment:diagram.png" alt=" ">` + fig, "img-alt", "<img"},
		{`<figure><img src="attachment:diagram.png" alt="a" onerror="alert(1)">` + fig, "event-attribute", "<img"},
		{`<figure><img src="attachment:diagram.png" alt="a" srcset="https://evil.example/a.png 2x">` + fig, "unknown-attribute", "<img"},
		{`<figure><img src="attachment:diagram.png" alt="a" width="100%">` + fig, "img-size", "<img"},
		{`<figure><img src="attachment:nope.png" alt="a">` + fig, "img-attachment-unknown", "<img"},
		{`<figure><img src="attachment:slides.pdf" alt="a">` + fig, "img-type", "<img"},
		{`<figure><img src="attachment:vector.svg" alt="a">` + fig, "img-type", "<img"},
		{`<figure><img src="attachment:diagram.png" alt="a"><figcaption>c</figcaption></figure>`, "figure-desc", ""},
		{`<figure><img src="attachment:diagram.png" alt="a"><svg viewBox="0 0 1 1"><rect/></svg>` + fig, "figure-media", ""},
		// code languages
		{`<pre><code data-lang="c++">x</code></pre><pre><code data-lang="C#">y</code></pre><pre><code data-lang="objective-c">z</code></pre>`, "", ""},
		{`<pre><code data-lang="c&quot; onload=&quot;x">x</code></pre>`, "code-lang", "<code"},
		{`<pre><code data-lang="a b">x</code></pre>`, "code-lang", "<code"},
		{`<pre><code data-lang="">x</code></pre>`, "code-lang", "<code"},
		{`<pre><code data-lang="` + repeat("a", 25) + `">x</code></pre>`, "code-lang", "<code"},
		{`<pre><code data-lang="pg-lang x">x</code></pre>`, "code-lang", "<code"},
		{`<p><code data-lang="go">x</code></p>`, "code-lang", "<code"},
	}
	for _, tc := range cases {
		_, probs := check(t, imgKnown(), "concept", withBody(tc.body))
		if tc.code == "" {
			for _, p := range probs {
				t.Errorf("%.120s: unexpected %s %s", tc.body, p.Code, p.Message)
			}
			continue
		}
		col := 1
		if tc.at != "" {
			i := strings.Index(tc.body, tc.at)
			if i < 0 {
				t.Fatalf("no %q in %s", tc.at, tc.body)
			}
			col = utf8.RuneCountInString(tc.body[:i]) + 1
		}
		found := false
		for _, p := range probs {
			if p.Code == tc.code {
				found = true
				if p.Line != baseLine || p.Col != col || p.Severity != "error" {
					t.Errorf("%.120s: %s at %d:%d (%s), want %d:%d", tc.body, tc.code, p.Line, p.Col, p.Severity, baseLine, col)
				}
				break
			}
		}
		if !found {
			t.Errorf("%.120s: want %s, got %+v", tc.body, tc.code, probs)
		}
	}
}

// Two figures may use the same glyph ids: ids are scoped to their figure.
func TestSharedGlyphIDs(t *testing.T) {
	one := `<figure id="fig-a"><svg viewBox="0 0 10 10"><defs><path id="g0-1" d="M0 0L1 0L1 1Z"/></defs><use href="#g0-1" x="1" class="txt"/></svg><figcaption>a</figcaption><p data-desc>a</p></figure>`
	two := strings.ReplaceAll(strings.ReplaceAll(one, "fig-a", "fig-b"), `x="1"`, `x="2.50"`)
	p, probs := check(t, imgKnown(), "concept", withBody(one+"\n"+two))
	if p == nil {
		t.Fatalf("%+v", probs)
	}
	// numbers and attribute order are kept as written, so the canonical form is the source
	if !strings.Contains(p.HTML, one) || !strings.Contains(p.HTML, `<use href="#g0-1" x="2.50" class="txt"/>`) {
		t.Errorf("canonical form changed the figures:\n%s", p.HTML)
	}
	// one use referring to the other figure's defs is refused
	cross := strings.Replace(two, `<defs><path id="g0-1" d="M0 0L1 0L1 1Z"/></defs>`, "", 1)
	if _, probs := check(t, imgKnown(), "concept", withBody(one+"\n"+cross)); !hasCode(probs, "use-target") {
		t.Errorf("a use into another figure passed: %+v", probs)
	}
}

// Page-wide bounds on use: many modest figures add up.
func TestUsePageBound(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 5; i++ {
		fmt.Fprintf(&b, `<figure id="f%d"><svg viewBox="0 0 1 1"><defs><path id="p" d="M0 0"/></defs>%s</svg>%s`, i, repeat(`<use href="#p"/>`, 6500), fig)
	}
	_, probs := check(t, imgKnown(), "concept", withBody(b.String()))
	n := 0
	for _, p := range probs {
		if p.Code == "use-count" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("use-count reported %d times: %+v", n, probs)
	}
}

func TestImageRefsAndTargets(t *testing.T) {
	src := withBody(`<figure id="fig-photo"><img src="attachment:photo.jpg" alt="写真"><figcaption>c</figcaption><p data-desc>d</p></figure>`)
	tg := CollectTargets(src)
	if len(tg.Attachments) != 1 || tg.Attachments[0] != "photo.jpg" {
		t.Errorf("targets %+v", tg)
	}
	p, probs := check(t, imgKnown(), "concept", src)
	if p == nil {
		t.Fatalf("%+v", probs)
	}
	found := false
	for _, r := range p.Refs {
		if r.Kind == "attachment" && r.Ref == "photo.jpg" && r.SectionID == "definition" {
			found = true
		}
	}
	if !found {
		t.Errorf("refs %+v", p.Refs)
	}
	// without types the existence is still checked
	k := imgKnown()
	k.AttachmentTypes = nil
	if _, probs := check(t, k, "concept", withBody(`<figure><img src="attachment:slides.pdf" alt="a">`+fig)); len(probs) != 0 {
		t.Errorf("%+v", probs)
	}
}

func TestReaderExtensions(t *testing.T) {
	src := withBody(`<pre><code data-lang="c++">int a = 1;</code></pre>
<pre><code>plain</code></pre>
<pre><code data-lang="md">a
` + "```" + `
b</code></pre>
<figure id="fig-photo"><img src="attachment:photo.jpg" alt="教室の写真"><figcaption>講義室</figcaption><p data-desc>前方にスクリーンがある．</p></figure>`)
	p, probs := check(t, imgKnown(), "concept", src)
	if p == nil {
		t.Fatalf("%+v", probs)
	}
	txt, err := DefaultReader.Page(context.Background(), &Page{ID: "tlb", HTML: p.HTML}, ReaderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"```c++\nint a = 1;\n```", "```\nplain\n```", "````md\na\n```\nb\n````",
		"[画像: 講義室] {#fig-photo} 前方にスクリーンがある．\n（代替テキスト: 教室の写真／添付: photo.jpg）"} {
		if !strings.Contains(txt, want) {
			t.Errorf("reader view lacks %q:\n%s", want, txt)
		}
	}
	for _, s := range p.Sections {
		if s.ID == "definition" && !strings.Contains(s.Text, "講義室 前方にスクリーンがある． 教室の写真") {
			t.Errorf("search text %q", s.Text)
		}
	}
}

// FuzzSVGValues: an accepted value has only number, separator and function characters.
func FuzzSVGValues(f *testing.F) {
	for _, s := range []string{"translate(1,2)", "matrix(1 0 0 1 2.5 -3)", "rotate(45 1 1), scale(.5)", "3 2", "0.4px", "none", "1e3", "url(#a)", "#g0-1"} {
		f.Add(s)
	}
	safe := func(v, extra string) bool {
		return strings.Trim(v, "0123456789.,-+eE \t\n"+extra) == ""
	}
	f.Fuzz(func(t *testing.T, v string) {
		if checkTransform(v) == "" && !safe(v, "()matrixtanslecoskewXY") {
			t.Fatalf("transform %q", v)
		}
		if checkDashArray(v) == "" && !safe(v, "") && v != "none" {
			t.Fatalf("dasharray %q", v)
		}
		if checkBounded(0, maxStrokeWidth, true)(v) == "" && !safe(v, "px") {
			t.Fatalf("stroke-width %q", v)
		}
		if checkUseHref(v) == "" && !useHrefRe.MatchString(v) {
			t.Fatalf("href %q", v)
		}
		if codeLangRe.MatchString(v) && strings.ContainsAny(v, " \"'<>&=;:/") {
			t.Fatalf("lang %q", v)
		}
	})
}
