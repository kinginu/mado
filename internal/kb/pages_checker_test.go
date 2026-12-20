package kb

import (
	"context"
	"errors"
	"html"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"unicode/utf8"
)

type fstestMap map[string]string

func (m fstestMap) FS() fstest.MapFS {
	out := fstest.MapFS{}
	for k, v := range m {
		out[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return out
}

// The page checker: every rule positive and negative with positions, the broken
// example from the mock-ups, the fixture pages and the page types.

func fixturePages(t *testing.T) map[string]string {
	t.Helper()
	fx, err := Fixtures()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range fx.Pages {
		out[p.ID] = p.HTML
	}
	return out
}

// fixtureKnown resolves targets against the fixture items and pages.
func fixtureKnown(t *testing.T, page string) *KnownTargets {
	t.Helper()
	fx, err := Fixtures()
	if err != nil {
		t.Fatal(err)
	}
	k := &KnownTargets{Page: page, Items: map[string]bool{}, Pages: map[string]map[string]bool{}, Attachments: map[string]bool{},
		Records: map[string]bool{"cache-org-64k": true}}
	for _, it := range fx.Items {
		k.Items[it.ID] = true
	}
	for _, p := range fx.Pages {
		secs, err := IndexSections(p.HTML)
		if err != nil {
			t.Fatal(err)
		}
		ids := map[string]bool{}
		for _, s := range secs {
			ids[s.ID] = true
		}
		k.Pages[p.ID] = ids
	}
	return k
}

func check(t *testing.T, k *KnownTargets, typ, src string) (*Parsed, []Problem) {
	t.Helper()
	ctx := context.Background()
	if k != nil {
		ctx = WithKnown(ctx, k)
	}
	p, err := Checker{}.Check(ctx, typ, src)
	var ce *CheckError
	switch {
	case errors.As(err, &ce):
		return nil, ce.Problems
	case err != nil:
		t.Fatal(err)
	}
	return p, p.Warnings
}

func TestFixturePagesPass(t *testing.T) {
	for id, src := range fixturePages(t) {
		p, probs := check(t, fixtureKnown(t, id), "", src)
		if p == nil {
			t.Errorf("%s rejected: %+v", id, probs)
			continue
		}
		if len(probs) != 0 {
			t.Errorf("%s: warnings %+v", id, probs)
		}
		if p.Title == "" || p.Lead == "" || p.Item == "" || len(p.Sections) < 8 {
			t.Errorf("%s: parsed %q %q %q %d", id, p.Title, p.Lead, p.Item, len(p.Sections))
		}
		for _, s := range p.Sections {
			if s.Hash == "" || s.Heading == "" || !strings.HasPrefix(s.HTML, "<section") {
				t.Errorf("%s/%s: %+v", id, s.ID, s)
			}
		}
	}
}

func TestParsedIndex(t *testing.T) {
	p, _ := check(t, nil, "", fixturePages(t)["tlb"])
	byID := map[string]ParsedSection{}
	for _, s := range p.Sections {
		byID[s.ID] = s
	}
	tm := byID["tlb-miss"]
	if tm.Parent != "mechanism" || tm.Depth != 1 || tm.Role != "part" || !slices.Equal(tm.Items, []string{"vm-tlb-miss"}) || tm.Heading != "TLB ミス" {
		t.Errorf("tlb-miss %+v", tm)
	}
	if strings.Contains(byID["mechanism"].Text, "TLB ミスとページフォールト") || !strings.Contains(byID["mechanism"].Text, "第12章") {
		t.Errorf("mechanism own text includes nested sections or lacks its own: %q", byID["mechanism"].Text)
	}
	if !strings.Contains(byID["mechanism"].HTML, `id="tlb-miss"`) {
		t.Error("section HTML must include nested sections")
	}
	// prose broken across lines joins without a space in Japanese
	if !strings.Contains(byID["summary"].Text, "済ませ，ページテーブルウォーク") {
		t.Errorf("summary text %q", byID["summary"].Text)
	}
	if !strings.HasPrefix(p.Lead, "TLB は最近の変換（VPN から PFN とアクセス権）") || strings.Contains(p.Lead, "<") {
		t.Errorf("lead %q", p.Lead)
	}
	if p.Type != "concept" || p.Item != "vm-tlb" || p.Title != "TLB" {
		t.Errorf("header %q %q %q", p.Type, p.Item, p.Title)
	}
}

// broken example: the mock-up's 19 deliberate errors, with their codes and lines.
func TestBrokenExample(t *testing.T) {
	src, err := os.ReadFile("pages_testdata/broken-example.html")
	if err != nil {
		t.Fatal(err)
	}
	k := fixtureKnown(t, "broken")
	_, probs := check(t, k, "", string(src))
	type want struct {
		line int
		code string
	}
	wants := []want{
		{1, "item-unknown"}, {1, "section-missing"}, {4, "property-unknown"}, {7, "heading-text"},
		{8, "style-attribute"}, {12, "link-free-url"}, {12, "link-item-unknown"}, {13, "link-section-unknown"}, {14, "figure-desc"},
		{18, "unknown-element"}, {20, "section-id"}, {20, "heading-missing"}, {25, "checkpoints-count"},
		{23, "skeleton-order"}, {24, "heading-text"}, {25, "point-statement"}, {26, "point-statement"}, {28, "duplicate-id"},
		{28, "role-unknown"}, {30, "figure-desc"}, {31, "widget-height"},
	}
	for _, w := range wants {
		found := false
		for _, p := range probs {
			if p.Line == w.line && p.Code == w.code {
				found = true
			}
		}
		if !found {
			t.Errorf("missing %s on line %d", w.code, w.line)
		}
	}
	for _, p := range probs {
		if p.Code == "" || p.Line == 0 || p.Col == 0 || p.Message == "" {
			t.Errorf("incomplete problem %+v", p)
		}
	}
	if t.Failed() {
		for _, p := range probs {
			t.Logf("%d:%d %s %s %s", p.Line, p.Col, p.Severity, p.Code, p.Message)
		}
	}
}

const basePage = `<article data-type="concept" data-item="vm-tlb">
<header>
  <h1>TLB</h1>
  <dl><dt>章</dt><dd>13</dd></dl>
</header>
<section id="summary" data-role="summary">
  <h2>概要</h2>
  <p>TLB は変換を保持するキャッシュである．</p>
</section>
<section id="checkpoints" data-role="checkpoints">
  <h2>要点</h2>
  <ul><li>一つ目の要点である．</li><li>二つ目の要点である．</li><li>三つ目の要点である．</li></ul>
</section>
<section id="definition" data-role="definition">
  <h2>定義</h2>
@@
</section>
<section id="sources" data-role="sources">
  <h2>出典</h2>
  <ul><li>講義ノート</li></ul>
</section>
</article>
`

const baseLine = 16 // the @@ line

func withBody(s string) string { return strings.Replace(basePage, "@@", s, 1) }

func testKnown() *KnownTargets {
	return &KnownTargets{Page: "tlb", Items: map[string]bool{"vm-tlb": true, "vm-pt": true}, Attachments: map[string]bool{"slides.pdf": true},
		AttachmentTypes: map[string]string{"slides.pdf": "application/pdf"},
		Pages:           map[string]map[string]bool{"other": {"x": true}}, Records: map[string]bool{"42": true}}
}

func TestBasePagePasses(t *testing.T) {
	p, probs := check(t, testKnown(), "concept", withBody("<p>本文．</p>"))
	if p == nil || len(probs) != 0 {
		t.Fatalf("%+v", probs)
	}
}

const fig = `<figcaption>c</figcaption><p data-desc>d</p></figure>`

// each case puts body on the base page's definition line; col is where the problem is.
func TestCheckerRules(t *testing.T) {
	cases := []struct {
		body string
		code string
		at   string // the problem is where this text starts ("" = column 1)
		warn bool
	}{
		{`<p style="color:red">a</p>`, "style-attribute", "", false},
		{`<p onclick="x()">a</p>`, "event-attribute", "", false},
		{`<p ONMOUSEOVER="x()">a</p>`, "event-attribute", "", false},
		{`<p class="big">a</p>`, "unknown-attribute", "", false},
		{`<p id="a" id="b">a</p>`, "unknown-attribute", "", false},
		{`<p><span class="math x">a</span></p>`, "class-value", "<span", false},
		{`<font>a</font>`, "unknown-element", "", false},
		{`<p><b>a</b></p>`, "unknown-element", "<b>", false},
		{`<ul><p>a</p></ul>`, "misplaced-element", "<p>", false},
		{`<p><strong><strong>a</strong></strong></p>`, "misplaced-element", "<strong>a", false},
		{`<p>a<ul><li>b</li></ul></p>`, "parse-mismatch", "<ul>", false},
		{`<table><tr><td>a</td></tr></table>`, "parse-mismatch", "<tr>", false},
		{`<p>a</div>`, "stray-end-tag", "</div>", false},
		{`<p><em>a</p></em>`, "end-tag-mismatch", "</p>", false},
		{`<p/>`, "self-closing", "", false},
		{`<!-- note -->`, "comment", "", false},
		{`<math><mi>x</mi></math>`, "unknown-element", "", false},
		{`<table><tbody><tr><th>a</th></tr></tbody></table>`, "th-scope", "<th>", false},
		{`<table><tbody><tr><td colspan="2">a</td></tr></tbody></table>`, "table-span", "<td", false},
		{`<table><tbody><tr><td>a</td><td>b</td></tr><tr><td>c</td></tr></tbody></table>`, "table-cells", "<tr><td>c", false},
		{`<table><caption>c</caption></table>`, "table-shape", "", false},
		{`<p><a href="https://x.org">a</a></p>`, "link-free-url", "<a", false},
		{`<p><a href="javascript:alert(1)">a</a></p>`, "link-unsafe", "<a", false},
		{`<p><a href="JaVaScRiPt&colon;alert(1)">a</a></p>`, "link-unsafe", "<a", false},
		{`<p><a href="data:text/html,x">a</a></p>`, "link-unsafe", "<a", false},
		{`<p><a href="item:nope">a</a></p>`, "link-item-unknown", "<a", false},
		{`<p><a href="item:Bad">a</a></p>`, "link-malformed", "<a", false},
		{`<p><a href="#nowhere">a</a></p>`, "link-section-unknown", "<a", false},
		{`<p><a href="page:other#y">a</a></p>`, "link-section-unknown", "<a", false},
		{`<p><a href="page:missing">a</a></p>`, "link-page-unknown", "<a", false},
		{`<p><a href="page:tlb#nowhere">a</a></p>`, "link-section-unknown", "<a", false},
		{`<p><a href="attachment:other.pdf">a</a></p>`, "link-attachment-unknown", "<a", false},
		{`<p><a>a</a></p>`, "link-malformed", "<a", false},
		{`<p><a href="record:5">a</a></p>`, "", "", false},
		{`<p><a href="record:0">a</a></p>`, "link-malformed", "<a", false},
		{`<p><a href="record:x">a</a></p>`, "link-malformed", "<a", false},
		{`<figure><svg viewBox="0 0 1 1"><rect x="0"/></svg><figcaption>c</figcaption></figure>`, "figure-desc", "", false},
		{`<figure><svg viewBox="0 0 1 1"><rect/></svg><p data-desc>d</p></figure>`, "figure-caption", "", false},
		{`<figure><figcaption>c</figcaption><p data-desc>d</p></figure>`, "figure-media", "", false},
		{`<figure><figcaption>c</figcaption><svg viewBox="0 0 1 1"><rect/></svg><p data-desc>d</p></figure>`, "figure-order", "<svg", false},
		{`<figure><svg viewBox="0 0 1 1"><rect/></svg><figcaption>c</figcaption><p>x</p></figure>`, "figure-extra", "<p>", false},
		{`<figure><svg><rect/></svg>` + fig, "svg-viewbox", "<svg", false},
		{`<figure><svg viewBox="0 0 1 1"><foreignObject></foreignObject></svg>` + fig, "svg-element", "<foreignObject", false},
		{`<figure><svg viewBox="0 0 1 1"><script>alert(1)</script></svg>` + fig, "svg-element", "<script", false},
		{`<figure><svg viewBox="0 0 1 1"><a href="x"><rect/></a></svg>` + fig, "svg-element", "<a", false},
		{`<figure><svg viewBox="0 0 1 1"><rect class="red"/></svg>` + fig, "class-value", "<rect", false},
		{`<figure><svg viewBox="0 0 1 1"><rect x="1;evil"/></svg>` + fig, "attribute-value", "<rect", false},
		{`<figure><svg viewBox="0 0 1 1"><path d="M0 0 url(x)"/></svg>` + fig, "attribute-value", "<path", false},
		{`<figure><svg viewBox="0 0 1 1"><rect style="fill:red"/></svg>` + fig, "style-attribute", "<rect", false},
		{`<figure><svg viewBox="0 0 1 1"><rect onload="x()"/></svg>` + fig, "event-attribute", "<rect", false},
		{`<figure><svg viewBox="0 0 1 1"><g transform="translate(1,2)"><rect/></g></svg>` + fig, "", "", false},
		{`<figure><template data-widget>x</template>` + fig, "widget-height", "<template", false},
		{`<figure><template data-height="100">x</template>` + fig, "widget-attr", "<template", false},
		{`<figure><template data-widget data-height="100"> </template>` + fig, "widget-empty", "<template", false},
		{`<figure><template data-widget data-height="100"><iframe src="https://x"></iframe></template>` + fig, "widget-load", "<iframe", false},
		{`<figure><template data-widget data-height="100"><link rel="stylesheet" href="https://x"></template>` + fig, "widget-load", "<link", false},
		{`<figure><template data-widget data-height="100"><script src="https://x"></script></template>` + fig, "widget-load", "<script", false},
		{`<figure><template data-widget data-height="100"><form action="https://x"></form></template>` + fig, "widget-load", "<form", false},
		{`<figure><template data-widget data-height="100"><div><p>a<form></form></div></template>` + fig, "widget-load", "<div>", false}, // the builder moves the form: the nearest matched element,
		{`<figure><template data-widget data-height="100"><svg><style>p{}</style></svg></template>` + fig, "widget-foreign-raw", "<style", false},
		{`<figure><template data-widget data-height="100"><script>let a = "<b>";</script><p>x</p></template>` + fig, "", "", false},
		{`<figure><template data-widget data-height="100"><table><tr><td>x</td></tr></table><br></template>` + fig, "", "", false},
		{`<template data-widget data-height="100">x</template>`, "widget-misplaced", "", false},
		{`<figure><div data-record="99"></div><figcaption>c</figcaption></figure>`, "record-unknown", "<div", true},
		{`<figure><div data-record="42"></div><figcaption>c</figcaption></figure>`, "", "", false},
		{`<figure><div data-record="42">x</div><figcaption>c</figcaption></figure>`, "record-content", "<div", false},
		{`<figure><div data-record="a b"></div><figcaption>c</figcaption></figure>`, "attribute-value", "<div", false},
		{`<div data-record="42"></div>`, "record-misplaced", "", false},
		{`<p><span class="math">\frac{1}{2</span></p>`, "tex-braces", "<span", false},
		{`<p><span class="math">\{ a \}</span></p>`, "", "", false},
		{`<p><span class="math">}{</span></p>`, "tex-braces", "<span", false},
		{`<p><span class="math"> </span></p>`, "math-empty", "<span", false},
		{`<p><span>a</span></p>`, "math-class", "<span", false},
		{`<div class="math">E = mc^2</div>`, "", "", false},
		{`<pre>x</pre>`, "pre-code", "", false},
		{`<pre><code>x</code></pre>`, "", "", false},
		{`<aside><p>a</p></aside>`, "aside-kind", "", false},
		{`<aside data-kind="warning"><p>a</p></aside>`, "attribute-value", "", false},
		{`<dl><dd>a</dd></dl>`, "dl-shape", "", false},
		{`<dl><dt>項目</dt></dl>`, "dl-shape", "<dt>", false},
		{`<p data-desc>a</p>`, "desc-misplaced", "", false},
		{`<h3>見出し</h3>`, "heading-misplaced", "", false},
		{`<p>a</p>x`, "text-not-allowed", "x", false},
		{`<p><cite data-kind="web" data-ref="https://x.org">a</cite></p>`, "misplaced-element", "<cite", false},
		{`<p><a href="item:vm-pt">ページテーブル</a>と<a href="page:other#x">他</a>，<a href="attachment:slides.pdf#page=3">スライド</a></p>`, "", "", false},
		{`<section id="Bad" data-role="part"><h3>部分</h3><p>a</p></section>`, "section-id", "", false},
		{`<section data-role="part"><h3>部分</h3><p>a</p></section>`, "section-id", "", false},
		{`<section id="p1" data-role="sidebar"><h3>部分</h3><p>a</p></section>`, "role-unknown", "", false},
		{`<section id="p1"><h3>部分</h3><p>a</p></section>`, "role-missing", "", false},
		{`<section id="p1" data-role="checkpoints"><h3>要点</h3><p>a</p></section>`, "nest-role", "", false},
		{`<section id="p1" data-role="part"><h3>部分</h3><section id="p2" data-role="part"><h3>小</h3><p>a</p></section></section>`, "nest-depth", `<section id="p2"`, false},
		{`<section id="p1" data-role="part"><h2>部分</h2><p>a</p></section>`, "heading-missing", "", false},
		{`<section id="p1" data-role="example"><h3>具体</h3><p>a</p></section>`, "heading-text", "<h3>", false},
		{`<section id="p1" data-role="part"><h3></h3><p>a</p></section>`, "heading-empty", "<h3>", false},
		{`<section id="definition" data-role="part"><h3>部分</h3><p>a</p></section>`, "duplicate-id", "", false},
		{`<figure id="summary"><svg viewBox="0 0 1 1"><rect/></svg>` + fig, "duplicate-id", "", false},
		{`<section id="p1" data-role="part" data-item="nope"><h3>部分</h3><p>a</p></section>`, "item-unknown", "", false},
		{`<section id="p1" data-role="part" data-item="vm-pt"><h3>部分</h3><p>a</p></section>`, "", "", false},
		// a part's heading is the author's: no length or ending rule
		{`<section id="p1" data-role="part"><h3>とても長い見出しをここに書いてしまった例を選ぶ</h3><p>a</p></section>`, "", "", false},
		{`<p>a</p><p>` + strings.Repeat("x", 100) + `</p>`, "", "", false},
	}
	line := baseLine
	for _, tc := range cases {
		_, probs := check(t, testKnown(), "concept", withBody(tc.body))
		if tc.code == "" {
			for _, p := range probs {
				t.Errorf("%s: unexpected %s %s", tc.body, p.Code, p.Message)
			}
			continue
		}
		col := 1
		if tc.at != "" {
			col = utf8.RuneCountInString(tc.body[:strings.Index(tc.body, tc.at)]) + 1
		}
		found := false
		for _, p := range probs {
			if p.Code == tc.code {
				found = true
				if p.Line != line || p.Col != col {
					t.Errorf("%s: %s at %d:%d, want %d:%d", tc.body, tc.code, p.Line, p.Col, line, col)
				}
				if (p.Severity == "warning") != tc.warn {
					t.Errorf("%s: %s severity %s", tc.body, tc.code, p.Severity)
				}
				if p.Section == "" && tc.code != "section-id" {
					t.Errorf("%s: %s without its section", tc.body, tc.code)
				}
				break
			}
		}
		if !found {
			t.Errorf("%s: want %s, got %+v", tc.body, tc.code, probs)
		}
	}
}

func replacePart(src, old, neu string) string {
	if !strings.Contains(src, old) {
		panic("no " + old)
	}
	return strings.Replace(src, old, neu, 1)
}

// page-level rules: header, type, skeleton and the leading sections.
func TestCheckerPageRules(t *testing.T) {
	base := withBody("<p>本文．</p>")
	cases := []struct {
		name, src, typ, code string
		line                 int
		warn                 bool
	}{
		{"type missing", replacePart(base, ` data-type="concept"`, ""), "", "type-missing", 1, false},
		{"type unknown", replacePart(base, `"concept"`, `"essay"`), "", "type-unknown", 1, false},
		{"type mismatch", base, "procedure", "type-mismatch", 1, false},
		{"item unknown", replacePart(base, `"vm-tlb"`, `"nope"`), "", "item-unknown", 1, false},
		{"item malformed", replacePart(base, `"vm-tlb"`, `"a b"`), "", "item-id", 1, false},
		{"no header", replacePart(base, "<header>\n  <h1>TLB</h1>\n  <dl><dt>章</dt><dd>13</dd></dl>\n</header>", ""), "", "header", 1, false},
		{"no h1", replacePart(base, "<h1>TLB</h1>", ""), "", "header-h1", 2, false},
		{"property", replacePart(base, "<dt>章</dt>", "<dt>著者</dt>"), "", "property-unknown", 4, false},
		{"property repeated", replacePart(base, "<dd>13</dd>", "<dd>13</dd><dt>章</dt><dd>14</dd>"), "", "property-repeated", 4, false},
		{"text outside", base + "tail", "", "text-outside-article", 23, false},
		{"two articles", base + "<article></article>", "", "article", 1, false},
		{"summary shape", replacePart(base, "<p>TLB は変換を保持するキャッシュである．</p>", "<p>a．</p><p>b．</p>"), "", "summary-shape", 6, false},
		{"summary sentences", replacePart(base, "キャッシュである．", "キャッシュである．速い．小さい．"), "", "summary-sentences", 8, true},
		{"checkpoints count", replacePart(base, "<li>三つ目の要点である．</li>", ""), "", "checkpoints-count", 12, true},
		{"checkpoints shape", replacePart(base, "<ul><li>一つ目", "<p>前置き</p><ul><li>一つ目"), "", "checkpoints-shape", 10, false},
		{"point topic", replacePart(base, "一つ目の要点である．", "TLB とページフォールトの違い．"), "", "point-statement", 12, true},
		{"point count", replacePart(base, "一つ目の要点である．", "TLB が小さくて済む 3 つの理由がある．"), "", "point-statement", 12, true},
		{"point noun", replacePart(base, "一つ目の要点である．", "TLB の構成"), "", "point-statement", 12, true},
		{"empty section", replacePart(base, "<p>本文．</p>", ""), "", "empty-section", 14, true},
		{"missing required", replacePart(base, `<section id="sources" data-role="sources">
  <h2>出典</h2>
  <ul><li>講義ノート</li></ul>
</section>`, ""), "", "section-missing", 1, false},
		{"order", replacePart(replacePart(base, `<section id="checkpoints"`, `<section id="ckp"`), `<section id="definition" data-role="definition">
  <h2>定義</h2>
<p>本文．</p>
</section>`, `<section id="checkpoints2" data-role="pitfalls"><h2>注意点</h2><p>x</p></section>
<section id="definition" data-role="definition">
  <h2>定義</h2>
<p>本文．</p>
</section>`), "", "skeleton-order", 15, false},
		{"repeated", replacePart(base, `<section id="sources"`, `<section id="why" data-role="why"><h2>背景</h2><p>a</p></section>
<section id="why2" data-role="why"><h2>背景</h2><p>b</p></section>
<section id="sources"`), "", "section-repeated", 1, false},
		{"role of another type", replacePart(base, `<section id="sources"`, `<section id="goal" data-role="goal"><h2>目的</h2><p>a</p></section>
<section id="sources"`), "", "role-type", 18, false},
		{"project role in concept", replacePart(base, `<section id="sources"`, `<section id="risks" data-role="risks"><h2>リスク</h2><p>a</p></section>
<section id="sources"`), "", "role-type", 18, false},
		{"part before checkpoints", replacePart(base, `<section id="checkpoints"`, `<section id="early" data-role="part"><h2>前置き</h2><p>a</p></section>
<section id="checkpoints"`), "", "part-position", 10, false},
		{"cite ok", replacePart(base, "<li>講義ノート</li>", `<li>論文 <cite data-kind="paper" data-ref="arxiv:1706.03762">Attention</cite></li>`), "", "", 0, false},
		{"cite ref", replacePart(base, "<li>講義ノート</li>", `<li><cite data-kind="web" data-ref="http://x.org">x</cite></li>`), "", "cite-ref", 20, false},
		{"cite kind", replacePart(base, "<li>講義ノート</li>", `<li><cite data-kind="blog" data-ref="https://x.org">x</cite></li>`), "", "cite-kind", 20, false},
		{"cite two", replacePart(base, "<li>講義ノート</li>", `<li><cite data-kind="pr" data-ref="a/b#1">x</cite><cite data-kind="issue" data-ref="a/b#2">y</cite></li>`), "", "cite-repeated", 20, false},
		{"cite in definition", replacePart(base, "<p>本文．</p>", `<ul><li><cite data-kind="pr" data-ref="a/b#1">x</cite></li></ul>`), "", "cite-misplaced", 16, false},
		{"sources shape", replacePart(base, "<ul><li>講義ノート</li></ul>", "<p>講義ノート</p>"), "", "sources-shape", 18, false},
	}
	for _, tc := range cases {
		_, probs := check(t, testKnown(), tc.typ, tc.src)
		if tc.code == "" {
			for _, p := range probs {
				t.Errorf("%s: unexpected %+v", tc.name, p)
			}
			continue
		}
		found := false
		for _, p := range probs {
			if p.Code == tc.code {
				found = true
				if p.Line != tc.line {
					t.Errorf("%s: line %d, want %d", tc.name, p.Line, tc.line)
				}
				if (p.Severity == "warning") != tc.warn {
					t.Errorf("%s: severity %s", tc.name, p.Severity)
				}
				break
			}
		}
		if !found {
			t.Errorf("%s: want %s, got %+v", tc.name, tc.code, probs)
		}
	}
}

func TestCheckerLimits(t *testing.T) {
	_, probs := check(t, nil, "", strings.Repeat("a", MaxPageBytes+1))
	if len(probs) != 1 || probs[0].Code != "too-large" {
		t.Errorf("too large: %+v", probs)
	}
	_, probs = check(t, nil, "", withBody("<p>a\x00b</p>"))
	if len(probs) != 1 || probs[0].Code != "control-char" || probs[0].Line != baseLine || probs[0].Col != 5 {
		t.Errorf("control: %+v", probs)
	}
	_, probs = check(t, nil, "", withBody(strings.Repeat("<ul><li>", 100)+strings.Repeat("</li></ul>", 100)))
	if len(probs) == 0 || probs[0].Code != "too-deep" {
		t.Errorf("deep: %+v", probs)
	}
	_, probs = check(t, nil, "", withBody(`<p><a href="item:vm-tlb`+strings.Repeat("x", maxAttrBytes)+`">a</a></p>`))
	if !hasCode(probs, "attribute-too-long") {
		t.Errorf("long attribute: %+v", probs)
	}
	_, probs = check(t, nil, "", string([]byte{0xff, 0xfe}))
	if len(probs) != 1 || probs[0].Code != "encoding" {
		t.Errorf("encoding: %+v", probs)
	}
}

func hasCode(ps []Problem, code string) bool {
	return slices.ContainsFunc(ps, func(p Problem) bool { return p.Code == code })
}

func TestPageTypes(t *testing.T) {
	names := []string{}
	for _, pt := range PageTypes() {
		names = append(names, pt.Name)
	}
	if !slices.Equal(names, []string{"comparison", "concept", "meeting", "note", "procedure", "project"}) {
		t.Fatalf("types %v", names)
	}
	for _, pt := range PageTypes() {
		sk := pt.SkeletonHTML("新しいページ", "")
		p, probs := check(t, nil, "", sk)
		if p == nil {
			t.Errorf("%s skeleton rejected: %+v", pt.Name, probs)
			continue
		}
		for _, w := range probs {
			if w.Code != "empty-section" {
				t.Errorf("%s skeleton: %+v", pt.Name, w)
			}
		}
		if p.HTML != sk {
			t.Errorf("%s skeleton is not canonical:\n%s\n%s", pt.Name, sk, p.HTML)
		}
		// every required section is required
		for _, e := range pt.Skeleton {
			if !e.Required {
				continue
			}
			cut := replacePart(sk, "\n<section id=\""+e.Role+"\" data-role=\""+e.Role+"\">\n  <h2>"+e.Heading+"</h2>\n</section>\n", "")
			if _, probs := check(t, nil, "", cut); !hasCode(probs, "section-missing") {
				t.Errorf("%s without %s: %+v", pt.Name, e.Role, probs)
			}
		}
		for r, h := range pt.Roles {
			if r != RolePart && h != RoleHeading(r) {
				t.Errorf("%s role %s heading %q", pt.Name, r, h)
			}
		}
	}
	proj, _ := LookupPageType("project")
	if proj.Roles["design"] != "設計案" || proj.Roles["risks"] != "リスク" || proj.Roles["milestones"] != "マイルストーン" {
		t.Errorf("project roles %v", proj.Roles)
	}
}

func TestProjectAndNotePages(t *testing.T) {
	project := `<article data-type="project">
<header>
  <h1>知識ベース</h1>
  <dl><dt>状態</dt><dd>進行中</dd><dt>期間</dt><dd>2026-12</dd></dl>
</header>
<section id="summary" data-role="summary"><h2>概要</h2><p>ページと地図で知識を管理する．</p></section>
<section id="checkpoints" data-role="checkpoints"><h2>要点</h2><ul><li>ページは HTML で書く．</li><li>地図は項目を置く．</li><li>既読は節ごとに付く．</li></ul></section>
<section id="goal" data-role="goal"><h2>目的</h2><p>読んだことを残す．</p></section>
<section id="scope" data-role="scope"><h2>範囲</h2><p>個人用．</p></section>
<section id="requirements" data-role="requirements"><h2>要件</h2><ul><li>オフラインで読める．</li></ul></section>
<section id="design" data-role="design"><h2>設計案</h2><p>二案．</p>
  <section id="design-a" data-role="part"><h3>案 A</h3><p>HTML．</p></section>
  <section id="design-b" data-role="part"><h3>案 B</h3><p>Markdown．</p></section>
</section>
<section id="risks" data-role="risks"><h2>リスク</h2><p>移行．</p></section>
<section id="milestones" data-role="milestones"><h2>マイルストーン</h2><ol><li>K0</li></ol></section>
<section id="progress" data-role="progress"><h2>進捗</h2><p>K0 済み．</p></section>
<section id="references" data-role="references"><h2>参照</h2><ul><li><cite data-kind="pr" data-ref="kinginu/mado#1">M26</cite></li><li><cite data-kind="session" data-ref="session:s-1">設計の議論</cite></li></ul></section>
</article>
`
	p, probs := check(t, nil, "project", project)
	if p == nil || len(probs) != 0 {
		t.Fatalf("project: %+v", probs)
	}
	if len(p.Refs) != 4 || p.Refs[0] != (Ref{Kind: RefProperty, Ref: "状態", Title: "進行中"}) || p.Refs[2].Kind != "pr" || p.Refs[3].Ref != "session:s-1" {
		t.Errorf("refs %+v", p.Refs)
	}
	// project roles out of order and the concept's properties
	bad := replacePart(project, "<dt>状態</dt>", "<dt>章</dt>")
	bad = replacePart(bad, `<section id="risks" data-role="risks"><h2>リスク</h2><p>移行．</p></section>`, "")
	bad = replacePart(bad, `<section id="goal"`, `<section id="risks" data-role="risks"><h2>リスク</h2><p>移行．</p></section>
<section id="goal"`)
	_, probs = check(t, nil, "project", bad)
	if !hasCode(probs, "property-unknown") || !hasCode(probs, "skeleton-order") {
		t.Errorf("project bad: %+v", probs)
	}
	note := `<article data-type="note">
<header><h1>取り込んだメモ</h1><dl><dt>日付</dt><dd>2026-11-30</dd></dl></header>
<section id="summary" data-role="summary"><h2>概要</h2><p>講義のメモ．</p></section>
<section id="first" data-role="part"><h2>最初の話</h2><p>a．</p>
  <section id="detail" data-role="part"><h3>細部</h3><p>b．</p></section>
</section>
<section id="second" data-role="part"><h2>次の話</h2><p>c．</p></section>
<section id="sources" data-role="sources"><h2>出典</h2><ul><li>ノート</li></ul></section>
</article>
`
	if p, probs := check(t, nil, "note", note); p == nil || len(probs) != 0 {
		t.Errorf("note: %+v", probs)
	}
	early := replacePart(note, `<section id="summary" data-role="summary"><h2>概要</h2><p>講義のメモ．</p></section>
<section id="first"`, `<section id="first"`)
	early = replacePart(early, `<section id="second"`, `<section id="summary" data-role="summary"><h2>概要</h2><p>講義のメモ．</p></section>
<section id="second"`)
	if _, probs := check(t, nil, "note", early); !hasCode(probs, "part-position") {
		t.Errorf("note part first: %+v", probs)
	}
}

func TestPageTypeFilesValidate(t *testing.T) {
	// a type file that redefines a vocabulary heading is refused
	fsys := fstestMap{
		"pagetypes/roles.toml": "[roles]\nsummary = \"概要\"\n",
		"pagetypes/bad.toml":   "name = \"bad\"\ntitle = \"x\"\nproperties = []\n[roles]\nsummary = \"要約\"\n[[skeleton]]\nrole = \"summary\"\n",
	}
	if _, err := loadPageTypes(fsys.FS()); err == nil || !strings.Contains(err.Error(), "already has the heading") {
		t.Errorf("redefined heading: %v", err)
	}
	fsys["pagetypes/bad.toml"] = "name = \"bad\"\ntitle = \"x\"\n[[skeleton]]\nrole = \"nothing\"\n"
	if _, err := loadPageTypes(fsys.FS()); err == nil {
		t.Error("unknown role accepted")
	}
	fsys["pagetypes/bad.toml"] = "name = \"bad\"\ntitle = \"x\"\nextra = 1\n[[skeleton]]\nrole = \"summary\"\n"
	if _, err := loadPageTypes(fsys.FS()); err == nil {
		t.Error("unknown key accepted")
	}
	fsys["pagetypes/bad.toml"] = "name = \"bad\"\ntitle = \"x\"\n[roles]\nblank = \" \"\n[[skeleton]]\nrole = \"blank\"\n"
	if _, err := loadPageTypes(fsys.FS()); err == nil {
		t.Error("a role without a heading was accepted")
	}
	fsys["pagetypes/bad.toml"] = "name = \"bad\"\ntitle = \"x\"\n[[skeleton]]\nrole = \"summary\"\nrequired = true\n"
	set, err := loadPageTypes(fsys.FS())
	if err != nil || set.types["bad"].Skeleton[0].Heading != "概要" {
		t.Errorf("valid file: %v", err)
	}
}

func TestCanonical(t *testing.T) {
	for id, src := range fixturePages(t) {
		p, _ := check(t, nil, "", src)
		c1 := p.HTML
		p2, probs := check(t, nil, "", c1)
		if p2 == nil || p2.HTML != c1 {
			t.Errorf("%s: re-check changes the canonical form (%+v)", id, probs)
		}
		if c, err := Canonical(c1); err != nil || c != c1 {
			t.Errorf("%s: Canonical is not idempotent", id)
		}
		for i := range p.Sections {
			if p.Sections[i].Hash != p2.Sections[i].Hash {
				t.Errorf("%s/%s: hash churns", id, p.Sections[i].ID)
			}
		}
		// the fixtures are written canonically already: the source survives byte for byte
		if strings.TrimRight(src, "\n")+"\n" != c1 {
			t.Errorf("%s: canonical form differs from the source", id)
		}
		// CRLF line ends become LF; positions still count lines
		crlf := strings.ReplaceAll(src, "\n", "\r\n")
		if p3, _ := check(t, nil, "", crlf); p3 == nil || p3.HTML != c1 {
			t.Errorf("%s: CRLF source", id)
		}
	}
	// entity spellings and attribute quoting normalise once, then stay
	odd := withBody(`<p>a &amp; b &lt; c &gt; d &#x41; &quot;q&quot; 'x'</p><p><a href='item:vm-pt'>p</a></p>`)
	p, probs := check(t, testKnown(), "", odd)
	if p == nil {
		t.Fatalf("%+v", probs)
	}
	if !strings.Contains(p.HTML, `<p>a &amp; b &lt; c > d A "q" 'x'</p><p><a href="item:vm-pt">p</a></p>`) {
		t.Errorf("canonical %s", p.HTML)
	}
	if c, _ := Canonical(p.HTML); c != p.HTML {
		t.Error("not stable")
	}
}

func TestSplice(t *testing.T) {
	ctx := context.Background()
	src := fixturePages(t)["tlb"]
	before, _ := IndexSections(src)
	neu := `<section id="why" data-role="why">
  <h2>背景</h2>
  <p>書き換えた背景．</p>
</section>`
	out, err := Checker{}.Splice(ctx, src, []SectionPatch{
		{Op: PatchReplace, ID: "why", Version: 1, HTML: neu},
		{Op: PatchInsert, After: "lookup", HTML: `<section id="tlb-hit" data-role="part"><h3>TLB ヒット</h3><p>速い．</p></section>`},
		{Op: PatchInsert, Parent: "example", HTML: `<section id="ex-first" data-role="part"><h3>最初の例</h3><p>例．</p></section>`},
		{Op: PatchDelete, ID: "walk", Version: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	after, _ := IndexSections(out)
	got := map[string]IndexedSection{}
	var order []string
	for _, s := range after {
		got[s.ID] = s
		order = append(order, s.ID)
	}
	for _, s := range before {
		switch s.ID {
		case "why":
			if got["why"].HTML != neu || got["why"].Hash == s.Hash {
				t.Errorf("why not replaced: %s", got["why"].HTML)
			}
		case "walk":
			if _, ok := got["walk"]; ok {
				t.Error("walk not deleted")
			}
		case "mechanism", "example":
			// the parent's own content is unchanged: same hash
			if got[s.ID].Hash != s.Hash {
				t.Errorf("%s own hash changed", s.ID)
			}
		default:
			if got[s.ID].HTML != s.HTML {
				t.Errorf("%s bytes changed:\n%s\n%s", s.ID, s.HTML, got[s.ID].HTML)
			}
		}
	}
	if i := slices.Index(order, "tlb-hit"); i < 0 || order[i-1] != "lookup" || got["tlb-hit"].Parent != "mechanism" {
		t.Errorf("insert after: %v", order)
	}
	if i := slices.Index(order, "ex-first"); i < 0 || order[i-1] != "example" || got["ex-first"].Parent != "example" {
		t.Errorf("insert into: %v", order)
	}
	if _, probs := check(t, nil, "", out); hasCode(probs, "parse-mismatch") || len(probs) > 0 {
		t.Errorf("spliced page: %+v", probs)
	}
	if c, _ := Canonical(out); c != out {
		t.Error("splice output is not canonical")
	}
	bad := []struct {
		name string
		p    SectionPatch
		want string
	}{
		{"unknown", SectionPatch{Op: PatchReplace, ID: "nope", HTML: neu}, "no section"},
		{"rename", SectionPatch{Op: PatchReplace, ID: "summary", HTML: neu}, "keeps the section id"},
		{"two sections", SectionPatch{Op: PatchInsert, After: "why", HTML: neu + neu}, "exactly one section"},
		{"extra", SectionPatch{Op: PatchInsert, After: "why", HTML: neu + `<img src=x onerror=alert(1)>`}, "exactly one section"},
		{"not a section", SectionPatch{Op: PatchInsert, After: "why", HTML: `<p>x</p>`}, "exactly one section"},
		{"malformed", SectionPatch{Op: PatchInsert, After: "why", HTML: `<section id="x" data-role="part"><h3>x</h3><p>a</section>`}, "patch 1"},
		{"escape", SectionPatch{Op: PatchInsert, After: "why", HTML: `</section></article><script>x</script><section id="x" data-role="part"><h3>x</h3></section>`}, "patch 1"},
		{"anchor", SectionPatch{Op: PatchInsert, After: "nope", HTML: neu}, "no section"},
		{"op", SectionPatch{Op: "move", ID: "why"}, "patch op"},
	}
	for _, b := range bad {
		if _, err := (Checker{}).Splice(ctx, src, []SectionPatch{b.p}); err == nil || !strings.Contains(err.Error(), b.want) {
			t.Errorf("%s: %v", b.name, err)
		}
	}
}

func TestReplaceText(t *testing.T) {
	src := fixturePages(t)["tlb"]
	sec, err := ReplaceText(src, "summary", "小さく高速なキャッシュ", "小さくて速いキャッシュ")
	if err != nil || !strings.Contains(sec, "小さくて速いキャッシュ") || !strings.HasPrefix(sec, `<section id="summary"`) {
		t.Fatalf("%v %s", err, sec)
	}
	// text copied from the rendered page matches across the source line break
	sec, err = ReplaceText(src, "summary", "済ませ， ページテーブル", "済ませ，ページ表")
	if err != nil || !strings.Contains(sec, "済ませ，ページ表ウォーク") {
		t.Fatalf("across lines: %v %s", err, sec)
	}
	// the nested sections stay byte for byte
	sec, err = ReplaceText(src, "mechanism", "第12章", "第 12 章")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`<section id="lookup" data-role="part">`, "参照の流れ", "シュートダウン"} {
		if !strings.Contains(sec, s) {
			t.Errorf("nested section lost %s", s)
		}
	}
	cases := []struct{ sid, old, want string }{
		{"summary", "TLB", "occurs 3 times"},
		{"summary", "存在しない文", "does not contain"},
		{"tlb-miss", "ページテーブルウォークは", "spans markup"},
		{"mechanism", "TLB ミスとページフォールト", "does not contain"}, // in a nested section
		{"nope", "a", "no section"},
		{"summary", " ", "empty"},
	}
	for _, c := range cases {
		if _, err := ReplaceText(src, c.sid, c.old, "x"); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %q: %v", c.sid, c.old, err)
		}
	}
	if _, err := ReplaceText(src, "summary", "小さく高速な", "a\x00b"); err == nil {
		t.Error("control characters accepted")
	}
	// markup in the new text stays text
	sec, err = ReplaceText(src, "summary", "小さく高速な", "<b>小さい</b>")
	if err != nil || !strings.Contains(sec, "&lt;b>小さい&lt;/b>") {
		t.Errorf("%v %s", err, sec)
	}
}

func TestDiffSections(t *testing.T) {
	src := fixturePages(t)["tlb"]
	sec, _ := ReplaceText(src, "summary", "小さく高速なキャッシュ", "小さくて速いキャッシュ")
	out, err := Checker{}.Splice(context.Background(), src, []SectionPatch{
		{Op: PatchReplace, ID: "summary", HTML: sec},
		{Op: PatchDelete, ID: "walk"},
		{Op: PatchInsert, After: "lookup", HTML: `<section id="tlb-hit" data-role="part"><h3>TLB ヒット</h3><p>速い．</p></section>`},
	})
	if err != nil {
		t.Fatal(err)
	}
	d, err := DiffSections(src, out)
	if err != nil {
		t.Fatal(err)
	}
	status := map[string]string{}
	for _, s := range d {
		status[s.ID] = s.Status
	}
	if len(d) != 3 || status["summary"] != "changed" || status["walk"] != "removed" || status["tlb-hit"] != "added" {
		t.Fatalf("%+v", status)
	}
	var ops []string
	for _, op := range d[0].Diff {
		if op.Op != "=" {
			ops = append(ops, op.Op+op.Text)
		}
	}
	if strings.Join(ops, "") != "-高+て-な+い" {
		t.Errorf("text diff %v (%+v)", ops, d[0].Diff)
	}
	var rebuilt strings.Builder
	for _, op := range d[0].Diff {
		if op.Op != "-" {
			rebuilt.WriteString(op.Text)
		}
	}
	if rebuilt.String() != d[0].NewText {
		t.Error("diff does not rebuild the new text")
	}
}

func TestTextDiff(t *testing.T) {
	cases := [][2]string{{"", ""}, {"abc", ""}, {"", "abc"}, {"the quick brown fox", "the slow brown dog"},
		{"日本語の文章です", "日本語の短い文章でした"}, {strings.Repeat("あ", 3000), strings.Repeat("い", 3000)}}
	for _, c := range cases {
		ops := TextDiff(c[0], c[1])
		var a, b strings.Builder
		for _, op := range ops {
			if op.Op != "+" {
				a.WriteString(op.Text)
			}
			if op.Op != "-" {
				b.WriteString(op.Text)
			}
		}
		if a.String() != c[0] || b.String() != c[1] {
			t.Errorf("%q → %q: %+v", c[0][:min(len(c[0]), 20)], c[1][:min(len(c[1]), 20)], ops[:min(len(ops), 4)])
		}
	}
}

func TestPointHeuristic(t *testing.T) {
	for _, p := range []string{"TLB はデータキャッシュより小さくて済む．", "ミスなら再実行する．"} {
		if w := pointWarning(p); w != "" {
			t.Errorf("%s: %s", p, w)
		}
	}
	for _, p := range []string{"二つの方法を比べること．", "何が起こるか", "TLB の構成", "3 つの理由で小さい．", "三つの利点がある．"} {
		if pointWarning(p) == "" {
			t.Errorf("%s passes", p)
		}
	}
	if !utf8.ValidString(norm("a\n b")) || norm("漢\n  字") != "漢字" || norm("a\n  b") != "a b" || norm("，\nb") != "，b" {
		t.Errorf("norm")
	}
}

func TestCollectTargets(t *testing.T) {
	tg := CollectTargets(fixturePages(t)["tlb"], withBody(`<p><a href="page:other#x">o</a><a href="attachment:a.pdf">a</a></p><figure><div data-record="42"></div><figcaption>c</figcaption></figure>`))
	for _, it := range []string{"vm-tlb", "vm-tlb-miss", "vm-shootdown", "vm-asid", "c-fa", "vm-pt"} {
		if !slices.Contains(tg.Items, it) {
			t.Errorf("item %s missing: %v", it, tg.Items)
		}
	}
	if !slices.Equal(tg.Pages, []string{"other"}) || !slices.Equal(tg.Attachments, []string{"a.pdf"}) || !slices.Equal(tg.Records, []string{"42"}) {
		t.Errorf("%+v", tg)
	}
}

// A draw.io diagram is a figure medium whose text is one uncompressed mxGraphModel; the
// reader view gives the XML back byte for byte.
func TestDiagramFigure(t *testing.T) {
	const model = `<mxGraphModel dx="800"><root><mxCell id="0"/><mxCell id="1" parent="0"/>` +
		`<mxCell id="a" value="&lt;b&gt;TLB&lt;/b&gt; &amp;amp; cache" style="rounded=1;html=1;" vertex="1" parent="1">` +
		`<mxGeometry x="40" y="40" width="120" height="60" as="geometry"/></mxCell></root></mxGraphModel>`
	page := func(text string) string {
		return withBody(`<figure id="fig-a"><pre data-diagram="drawio"><code>` + html.EscapeString(text) + `</code></pre>` +
			`<figcaption>変換</figcaption><p data-desc>TLB を引く．</p></figure>`)
	}
	codes := func(src string) string {
		_, probs := check(t, testKnown(), "concept", src)
		var out []string
		for _, p := range probs {
			out = append(out, p.Code)
		}
		return strings.Join(out, ",")
	}
	if got := codes(page(model)); got != "" {
		t.Fatalf("a valid diagram is refused: %s", got)
	}
	for name, bad := range map[string]string{
		"mxfile wrapper": `<mxfile><diagram>` + model + `</diagram></mxfile>`,
		"compressed":     `7VjbcpswEP0aHtMBhG+PsZ2k7Uw6nXGmlz5lZFgDrUBUiNj06yuBxMXYTpM6mXT6YLE6Wq2kPWdXYKF5vLtlOI3e0wCI5drBzkILy3VnE1f8SqCoAA+NKyBkcVBBTgOs4l+gQFuheRxA1nHklBIep13Qp0kCPu9gmDG67bptKOmumuIQBsDKx2SIfo4DHlXodGQ3+FuIw0iv7NhqJMbaWQFZhAO6bUHoykJzRimvrHg3ByJzp/NSzbs+MlpvjEHC/2TC+j67/+D9ZOzTR+9uFdzgxZeHC3ecV3EeMMnVkdV2eaFzwGieBCDD2BaabaOYwyrFvhzdCtIFFvGYiJ4jTBUOGIfd0Z069fmFboDGwFkhXNQET5NQdOV1oRO9bRhwkMKiVvYbFiZKBUrDf/OC5DJKFhRkOA7yXYy2K9YY8phmPKAtXM2PBPwj5OVpd+6zcb7N7c18MRJ9S8D+aBEfbG59O6WdWzgzQcH7wLWwQTAkzSU/1okNQ+QnkOBw8KdDf6RYOsoZO8zGYmDK0hjlCaHmiUc4o0dKbhqmUJy54DlwEpo4DTjnsF9QUHDrWYE7s+gdS6qGeE4yDW5EKKB/PUDlsuCqpQeoe5AfLj4UYmZJNWATgSiozcHTxtbj1yjD8wCGNItYz/3uUNM8aVyx4xr1StwXlu8kUJ3zxBVmIgm0lhYFd5jg6akSGjkVIqmCrZwkDg6xw2KxaJ5XjbMEHIC/b1b0Nm4d1Ue0YqiPXN9S/FjX+2k61dLx7CKO/lAEItFq2tdSXeVdZh0ugqGGMcWIA7NDGtfV+hhWkpjidZ+0qmwetWrCiYrl5XCHJXJ2mxiCxOLb45N5yfYt4gt7StKzAHNeCLQ93TrmxxPQO3Vj5HRKeVSLRJwhH63WY2vLxDIlFZfqkVO3MqOJ53TinYg58Uy7JfHNu3A1LXzJtaZI9Gd9UtXW4Oaf14UixLs8bRr+cKa9rqYy2I1+DfxU8uw3t0Ptm9hbv/qhMhAIj1vVaTJvw+B5YMK2U+A7TPCcr1T4t1cyPfQF/a+Gmr78h6DjDTfXg+VpFBU8k3yHJnkYT+/ML1D8X1f2M12hv/nu8RG7mKSU1Ov9MGvqNH4FE57/QwfRt/A4`,
		"not xml":        `<mxGraphModel><root></mxGraphModel>`,
		"doctype":        `<!DOCTYPE x [<!ENTITY a "b">]>` + model,
		"two roots":      model + model,
		"empty":          ``,
	} {
		if got := codes(page(bad)); got != "diagram-xml" {
			t.Errorf("%s: problems %q, want diagram-xml", name, got)
		}
	}
	plain := withBody(`<pre data-diagram="drawio"><code>` + html.EscapeString(model) + `</code></pre>`)
	if got := codes(plain); got != "misplaced-element" {
		t.Errorf("outside a figure: problems %q, want misplaced-element", got)
	}
	parsed, probs := check(t, testKnown(), "concept", page(model))
	if parsed == nil {
		t.Fatalf("%+v", probs)
	}
	p := &Page{ID: "tlb", HTML: parsed.HTML}
	text, err := DefaultReader.Page(context.Background(), p, ReaderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if want := "[図(draw.io): 変換] {#fig-a} TLB を引く．\n```xml\n" + model + "\n```"; !strings.Contains(text, want) {
		t.Errorf("reader view lacks the diagram's XML:\n%s", text)
	}
}
