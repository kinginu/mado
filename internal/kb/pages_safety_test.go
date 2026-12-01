package kb

import (
	"context"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

// The checker is the security boundary for stored HTML: whatever passes is inserted
// into the SPA's DOM. Hostile inputs must be rejected or neutralised, never passed.

// hostile is the corpus: script in every disguise, event handlers, javascript: and
// data: URLs, SVG and MathML tricks, malformed nesting, entity tricks.
var hostile = []string{
	`<script>alert(1)</script>`,
	`<SCRIPT>alert(1)</SCRIPT>`,
	`<scr<script>ipt>alert(1)</script>`,
	`<p><script>alert(1)</script></p>`,
	`<p>a<img src=x onerror=alert(1)></p>`,
	`<img src="x" onerror="alert(1)">`,
	`<p onmouseover="alert(1)">a</p>`,
	`<p ONCLICK=alert(1)>a</p>`,
	`<p/onclick=alert(1)>a</p>`,
	`<p	onclick=alert(1)>a</p>`,
	`<p><a href="javascript:alert(1)">x</a></p>`,
	`<p><a href=" javascript:alert(1)">x</a></p>`,
	`<p><a href="java&#x09;script:alert(1)">x</a></p>`,
	`<p><a href="&#106;avascript:alert(1)">x</a></p>`,
	`<p><a href="jav&#x61;script&colon;alert(1)">x</a></p>`,
	`<p><a href="data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==">x</a></p>`,
	`<p><a href="vbscript:msgbox(1)">x</a></p>`,
	`<p><a href="//evil.example/">x</a></p>`,
	`<p><a href="item:vm-tlb" onclick="alert(1)">x</a></p>`,
	`<p><a href="item:vm-tlb" target="_blank">x</a></p>`,
	`<p><a href="item:vm-tlb#x">x</a></p>`,
	`<p><a href="page:tlb#summary&quot; onclick=&quot;x">x</a></p>`,
	`<iframe src="https://evil.example"></iframe>`,
	`<iframe srcdoc="&lt;script&gt;alert(1)&lt;/script&gt;"></iframe>`,
	`<object data="x.swf"></object>`,
	`<embed src="x.swf">`,
	`<link rel="stylesheet" href="https://evil.example/x.css">`,
	`<style>body{background:url(javascript:alert(1))}</style>`,
	`<meta http-equiv="refresh" content="0;url=javascript:alert(1)">`,
	`<base href="https://evil.example/">`,
	`<form action="https://evil.example"><button>x</button></form>`,
	`<p style="background:url(javascript:alert(1))">x</p>`,
	`<p><span class="math" style="x">a</span></p>`,
	`<!--<script>alert(1)</script>-->`,
	`<!--><img src=x onerror=alert(1)>-->`,
	`<![CDATA[<script>alert(1)</script>]]>`,
	`<?xml version="1.0"?><p>x</p>`,
	`<!DOCTYPE html><p>x</p>`,
	`<noscript><p title="</noscript><img src=x onerror=alert(1)>"></noscript>`,
	`<textarea><img src=x onerror=alert(1)></textarea>`,
	`<title><img src=x onerror=alert(1)></title>`,
	`<xmp><img src=x onerror=alert(1)></xmp>`,
	`<plaintext><img src=x onerror=alert(1)>`,
	`<math><mtext><table><mglyph><style><img src=x onerror=alert(1)>`,
	`<math><mi><a href="javascript:alert(1)">x</a></mi></math>`,
	`<math href="javascript:alert(1)">x</math>`,
	`<figure><svg viewBox="0 0 1 1"><script>alert(1)</script></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><svg viewBox="0 0 1 1" onload="alert(1)"><rect/></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><svg viewBox="0 0 1 1"><a href="javascript:alert(1)"><rect/></a></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><svg viewBox="0 0 1 1"><a xlink:href="javascript:alert(1)"><rect/></a></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><svg viewBox="0 0 1 1"><use href="https://evil.example/x.svg#a"/></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><svg viewBox="0 0 1 1"><image href="https://evil.example/x.png"/></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><svg viewBox="0 0 1 1"><foreignObject><img src=x onerror=alert(1)></foreignObject></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><svg viewBox="0 0 1 1"><animate attributeName="href" to="javascript:alert(1)"/></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><svg viewBox="0 0 1 1"><set attributeName="onmouseover" to="alert(1)"/></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><svg viewBox="0 0 1 1"><style>@import url(https://evil.example)</style></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><svg viewBox="0 0 1 1"><rect fill="url(https://evil.example/#a)"/></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><svg viewBox="0 0 1 1"><text x="0" y="0"><tspan><p>break out</p></tspan></text></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><svg viewBox="0 0 1 1"></p><style><img src=x onerror=alert(1)></style></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><svg viewBox="0 0 1 1"><desc><img src=x onerror=alert(1)></desc></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><template data-widget data-height="100"><svg><style></template><img src=x onerror=alert(1)></style></svg></template><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><template data-widget data-height="100"><math><style></template><img src=x onerror=alert(1)></style></math></template><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><template data-widget data-height="100"><iframe src="https://evil.example"></iframe></template><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><template data-widget data-height="100"><template><script>x</script></template></template><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><template data-widget data-height="100">x</template><img src=x onerror=alert(1)><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<template data-widget data-height="100"><script>alert(1)</script></template>`,
	`<figure><template data-widget data-height="100" onclick="x">x</template><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><template data-widget data-height="100"><p>x</template></p><img src=x onerror=alert(1)><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<table><tbody><tr><td>a</td></tr></tbody><img src=x onerror=alert(1)></table>`,
	`<table><tbody><tr><td>a</td></tr><script>alert(1)</script></tbody></table>`,
	`<table><tbody><tr>text<td>a</td></tr></tbody></table>`,
	`<p>a<p>b</p>`,
	`<p><a href="item:vm-tlb"><a href="javascript:alert(1)">x</a></a></p>`,
	`<p>a</section><img src=x onerror=alert(1)><section id="z" data-role="part"><h3>z</h3>`,
	`</article><img src=x onerror=alert(1)><article>`,
	`<p>a</p></section></article><script>alert(1)</script>`,
	`<select><option><img src=x onerror=alert(1)></option></select>`,
	`<p><svg><p><img src=x onerror=alert(1)></p></svg></p>`,
	`<div class="math"><img src=x onerror=alert(1)></div>`,
	`<p><span class="math"><script>alert(1)</script></span></p>`,
	`<pre><code><img src=x onerror=alert(1)></code></pre>`,
	`<figure><div data-record="42" onclick="x"></div><figcaption>c</figcaption></figure>`,
	`<p><cite data-kind="web" data-ref="javascript:alert(1)">x</cite></p>`,
	`<p>` + strings.Repeat(`<em>`, 200) + `x` + strings.Repeat(`</em>`, 200) + `</p>`,
	`<p title="` + strings.Repeat("A", 1<<16) + `">x</p>`,
	`<p><a href="item:vm-tlb` + strings.Repeat("a", 1<<16) + `">x</a></p>`,
	"<p>a\x00<script>alert(1)</script></p>",
	"<p>a\x0b</p>",
	`<p><a href="item:vm-tlb" href="javascript:alert(1)">x</a></p>`,
	`<p><a href="javascript:alert(1)" href="item:vm-tlb">x</a></p>`,
	`<section id="x" data-role="part" onclick="alert(1)"><h3>x</h3></section>`,
	`<section id="x" data-role="part"><h3 onclick="alert(1)">x</h3></section>`,
	`<article data-type="concept"><header><h1>x</h1></header></article>`,
	`<custom-element onclick="x">a</custom-element>`,
	`<p is="x-foo">a</p>`,
	`<p><svg viewBox="0 0 1 1"><rect/></svg></p>`,
	`<image src="x" onerror="alert(1)">`,
	`<isindex action="javascript:alert(1)">`,
	`<keygen autofocus onfocus="alert(1)">`,
	`<details open ontoggle="alert(1)">`,
	`<video><source onerror="alert(1)"></video>`,
}

// hostileExt attacks the vocabulary's extensions: use, defs, clip paths, stroke values,
// transforms, images and code languages.
var hostileExt = []string{
	svgF(`<use href="javascript:alert(1)"/>`),
	svgF(`<use href="data:image/svg+xml;base64,PHN2Zz48L3N2Zz4=#a"/>`),
	svgF(`<use href="//evil.example/x.svg#a"/>`),
	svgF(`<use href="x.svg#a"/>`),
	svgF(`<use href="/api/kb/pages/x/attachments/a.svg#a"/>`),
	svgF(`<use href=" #a"/><defs><path id="a" d="M0 0"/></defs>`),
	svgF(`<defs><path id="a" d="M0 0"/></defs><use href="#a" xlink:href="https://evil.example/x.svg#a"/>`),
	svgF(`<defs><path id="a" d="M0 0"/></defs><use xlink:href="#a"/>`),
	svgF(`<defs><path id="a" d="M0 0"/></defs><use href="#a" onload="alert(1)"/>`),
	svgF(`<defs><path id="a" d="M0 0"/></defs><use href="#a" style="fill:url(https://evil.example/#x)"/>`),
	svgF(`<defs><path id="a" d="M0 0"/></defs><use href="#a" href="https://evil.example/#a"/>`),
	svgF(`<defs><use id="u" href="#u"/></defs><use href="#u"/>`),
	svgF(`<defs><g id="a"><use href="#b"/></g><g id="b"><use href="#a"/></g></defs><use href="#a"/>`),
	svgF(`<defs><path id="d0" d="M0 0"/><g id="d1">` + strings.Repeat(`<use href="#d0"/>`, 40) + `</g><g id="d2">` + strings.Repeat(`<use href="#d1"/>`, 40) +
		`</g><g id="d3">` + strings.Repeat(`<use href="#d2"/>`, 40) + `</g></defs>` + strings.Repeat(`<use href="#d3"/>`, 40)),
	svgF(`<defs><path id="p" d="M0 0"/></defs>` + strings.Repeat(`<use href="#p"/>`, 9000)),
	svgF(`<defs><script>alert(1)</script></defs>`),
	svgF(`<defs><style>*{fill:url(https://evil.example/)}</style></defs>`),
	svgF(`<defs><foreignObject id="f"><img src=x onerror=alert(1)></foreignObject></defs><use href="#f"/>`),
	svgF(`<defs><symbol id="s"><path d="M0 0"/></symbol></defs><use href="#s"/>`),
	svgF(`<defs><a id="l" href="javascript:alert(1)"><path d="M0 0"/></a></defs><use href="#l"/>`),
	svgF(`<g clip-path="url(https://evil.example/#c)"><rect/></g>`),
	svgF(`<g clip-path="url(javascript:alert(1))"><rect/></g>`),
	svgF(`<defs><clipPath id="c"><rect clip-path="url(#c)"/></clipPath></defs><g clip-path="url(#c)"><rect/></g>`),
	svgF(`<path d="M0 0" stroke-dasharray="` + strings.Repeat("1 ", 10000) + `"/>`),
	svgF(`<path d="M0 0" stroke-dasharray="1e308 1"/>`),
	svgF(`<path d="M0 0" stroke-dasharray="0.0000001"/>`),
	svgF(`<path d="M0 0" stroke-width="1px;background:url(javascript:alert(1))"/>`),
	svgF(`<path d="M0 0" stroke-width="var(--x)"/>`),
	svgF(`<path d="M0 0" stroke-linecap="round&quot; onload=&quot;alert(1)"/>`),
	svgF(`<path d="M0 0" fill="url(https://evil.example/#a)"/>`),
	svgF(`<path d="M0 0" stroke="javascript:alert(1)"/>`),
	svgF(`<g transform="translate(1) expression(alert(1))"><rect/></g>`),
	svgF(`<g transform="url(javascript:alert(1))"><rect/></g>`),
	svgF(`<g transform="translate(1);background:url(x)"><rect/></g>`),
	svgF(`<g transform="translate(1)&#10;&lt;script&gt;alert(1)&lt;/script&gt;"><rect/></g>`),
	svgF(`<g transform="scale(1e99)"><rect/></g>`),
	svgF(`<g transform="` + strings.Repeat("rotate(1)", 200) + `"><rect/></g>`),
	`<figure><img src="attachment:slides.pdf" alt="a" onerror="alert(1)"><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><img src="https://evil.example/a.png" alt="a"><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><img src="http://evil.example/a.png" alt="a"><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><img src="//evil.example/a.png" alt="a"><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><img src="data:image/png;base64,iVBORw0KGgo=" alt="a"><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><img src="javascript:alert(1)" alt="a"><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><img src="blob:https://x/1" alt="a"><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><img src="attachment:slides.pdf" alt="a"><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><img src="attachment:../../etc/passwd" alt="a"><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><img src="attachment&colon;slides.pdf" alt="a"><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><img src="attachment:nope.png" alt="a" srcset="https://evil.example/a.png 2x"><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><img src="attachment:nope.png" alt="a" usemap="#m"><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><img src="attachment:nope.png" alt="a" style="background:url(https://evil.example/)"><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<figure><img src="attachment:nope.png" alt="a"></img><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<p><img src="attachment:slides.pdf" alt="a"></p>`,
	`<figure><svg viewBox="0 0 1 1"><img src="attachment:slides.pdf" alt="a"></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`,
	`<pre><code data-lang="x&quot; onmouseover=&quot;alert(1)">x</code></pre>`,
	`<pre><code data-lang="go pg-hidden">x</code></pre>`,
	`<pre><code data-lang="&lt;script&gt;">x</code></pre>`,
	`<pre><code data-lang="c" class="language-c">x</code></pre>`,
	`<pre><code data-lang="javascript:alert(1)">x</code></pre>`,
}

func svgF(inner string) string {
	return `<figure><svg viewBox="0 0 1 1">` + inner + `</svg><figcaption>c</figcaption><p data-desc>d</p></figure>`
}

// neutralised: accepted, but the dangerous part is gone (the tokenizer keeps the first
// of repeated attributes, as browsers do).
var neutralised = map[string]bool{
	`<p><a href="item:vm-tlb" href="javascript:alert(1)">x</a></p>`:                             true,
	svgF(`<defs><path id="a" d="M0 0"/></defs><use href="#a" href="https://evil.example/#a"/>`): true,
}

func TestHostileCorpus(t *testing.T) {
	ctx := WithKnown(context.Background(), testKnown())
	for _, h := range append(append([]string{}, hostile...), hostileExt...) {
		for _, src := range []string{withBody(h), h} {
			p, err := Checker{}.Check(ctx, "", src)
			if err == nil {
				if !neutralised[h] || src == h {
					t.Errorf("accepted: %.120s", h)
				}
				assertSafe(t, p.HTML)
				if strings.Contains(p.HTML, "javascript") {
					t.Errorf("javascript survived: %.120s", h)
				}
				continue
			}
			if _, ok := err.(*CheckError); !ok {
				t.Errorf("%.80s: %v", h, err)
			}
		}
	}
}

// assertSafe checks a page the checker accepted the way a browser will see it.
func assertSafe(t testing.TB, src string) {
	t.Helper()
	nodes, err := html.ParseFragment(strings.NewReader(src), bodyContext())
	if err != nil {
		t.Fatalf("accepted page does not parse: %v", err)
	}
	var walk func(n *html.Node, inTemplate, foreign bool)
	walk = func(n *html.Node, inTemplate, foreign bool) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			switch c.Type {
			case html.CommentNode:
				if !inTemplate {
					t.Errorf("comment outside a widget: %q", c.Data)
				}
			case html.ElementNode:
				f := foreign || c.Namespace != ""
				if inTemplate {
					if c.Namespace == "" && widgetLoads[c.Data] || f && foreignRaw[c.Data] {
						t.Errorf("widget with <%s>", c.Data)
					}
					walk(c, true, f)
					continue
				}
				var rules map[string]attrRule
				switch c.Namespace {
				case "":
					if _, ok := htmlChildren[c.Data]; !ok {
						t.Errorf("element <%s> passed", c.Data)
					}
					rules = htmlAttrs[c.Data]
				case "svg":
					if _, ok := svgChildren[c.Data]; !ok {
						t.Errorf("svg element <%s> passed", c.Data)
					}
					rules = svgAttrs[c.Data]
				default:
					t.Errorf("%s element <%s> passed", c.Namespace, c.Data)
				}
				for _, a := range c.Attr {
					if _, ok := rules[a.Key]; !ok || a.Namespace != "" {
						t.Errorf("attribute %s on <%s> passed", a.Key, c.Data)
					}
					if strings.HasPrefix(strings.ToLower(a.Key), "on") || a.Key == "style" {
						t.Errorf("attribute %s passed", a.Key)
					}
				}
				if c.Data == "img" && c.Namespace == "" && !imgSrcRe.MatchString(attr(c, "src")) {
					t.Errorf("img src %q passed", attr(c, "src"))
				}
				if c.Data == "use" && c.Namespace == "svg" && !useHrefRe.MatchString(attr(c, "href")) {
					t.Errorf("use href %q passed", attr(c, "href"))
				}
				if v := attr(c, "clip-path"); v != "" && !clipRefRe.MatchString(v) {
					t.Errorf("clip-path %q passed", v)
				}
				if v := attr(c, "data-lang"); v != "" && !codeLangRe.MatchString(v) {
					t.Errorf("data-lang %q passed", v)
				}
				if c.Data == "a" && c.Namespace == "" {
					href := attr(c, "href")
					if !itemLinkRe.MatchString(href) && !pageLinkRe.MatchString(href) && !anchorRe.MatchString(href) && !attachRe.MatchString(href) {
						t.Errorf("href %q passed", href)
					}
				}
				walk(c, c.Data == "template" && c.Namespace == "", f)
			}
		}
	}
	for _, n := range nodes {
		walk(&html.Node{Type: html.DocumentNode, FirstChild: n, LastChild: n}, false, false)
	}
}

func FuzzChecker(f *testing.F) {
	for _, src := range fixturePagesF(f) {
		f.Add(src)
	}
	f.Add(withBody("<p>本文．</p>"))
	for _, h := range hostile[:40] {
		f.Add(withBody(h))
	}
	for _, h := range hostileExt {
		if len(h) < 4096 {
			f.Add(withBody(h))
		}
	}
	f.Add(withBody(`<figure><svg viewBox="0 0 9 9"><defs><path id="g0-1" d="M0 0L1 1"/><clipPath id="c"><rect width="5" height="5"/></clipPath></defs>` +
		`<g clip-path="url(#c)" transform="matrix(1 0 0 1 2 3)"><use href="#g0-1" x="1" class="txt"/><path d="M0 0L5 5" class="line" stroke-width="0.4" stroke-dasharray="3 2"/></g></svg>` +
		`<figcaption>c</figcaption><p data-desc>d</p></figure><figure><img src="attachment:a.png" alt="a" width="10"><figcaption>c</figcaption><p data-desc>d</p></figure>` +
		`<pre><code data-lang="go">x</code></pre>`))
	for _, pt := range PageTypes() {
		f.Add(pt.SkeletonHTML("題", ""))
	}
	f.Fuzz(func(t *testing.T, src string) {
		p, err := Checker{}.Check(context.Background(), "", src)
		if err != nil {
			if _, ok := err.(*CheckError); !ok {
				t.Fatalf("non-check error %v", err)
			}
			return
		}
		assertSafe(t, p.HTML)
		p2, err := Checker{}.Check(context.Background(), "", p.HTML)
		if err != nil {
			t.Fatalf("canonical form rejected: %v\n%q", err, p.HTML)
		}
		if p2.HTML != p.HTML || len(p2.Sections) != len(p.Sections) {
			t.Fatalf("canonical form not stable")
		}
		for i := range p.Sections {
			if p.Sections[i].Hash != p2.Sections[i].Hash {
				t.Fatalf("hash churn in %s", p.Sections[i].ID)
			}
		}
		if _, err := DefaultReader.Page(context.Background(), &Page{ID: "f", HTML: p.HTML}, ReaderOptions{}); err != nil {
			t.Fatalf("reader: %v", err)
		}
	})
}

// Large inputs stay fast: a page near the size cap on one line, many sections, many
// links, a long widget.
func TestCheckerLargeInputs(t *testing.T) {
	ctx := WithKnown(context.Background(), testKnown())
	n := (MaxPageBytes - 2000) / len(`<p><a href="item:vm-pt">x</a>y</p>`)
	cases := map[string]string{
		"one line": strings.ReplaceAll(withBody(strings.Repeat(`<p><a href="item:vm-pt">x</a>y</p>`, n)), "\n", ""),
		"sections": withBody(strings.Repeat(`<section id="p" data-role="part"><h3>部分</h3><p>本文．</p></section>`, 8000)),
		"widget":   withBody(`<figure><template data-widget data-height="100">` + strings.Repeat(`<div><span>x</span></div>`, 30000) + `</template>` + fig),
		"text":     withBody(`<p>` + strings.Repeat("あ", MaxPageBytes/3-2000) + `</p>`),
	}
	for name, src := range cases {
		start := time.Now()
		_, _ = Checker{}.Check(ctx, "", src)
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%s: %v for %d bytes", name, d, len(src))
		} else {
			t.Logf("%s: %v for %d bytes", name, d, len(src))
		}
	}
}

func fixturePagesF(f *testing.F) []string {
	fx, err := Fixtures()
	if err != nil {
		f.Fatal(err)
	}
	var out []string
	for _, p := range fx.Pages {
		out = append(out, p.HTML)
	}
	return out
}

// FuzzSplice: any patch either fails or yields a page whose unpatched sections kept their bytes.
func FuzzSplice(f *testing.F) {
	f.Add("why", `<section id="why" data-role="why"><h2>背景</h2><p>x</p></section>`)
	f.Add("lookup", `<section id="lookup" data-role="part"><h3>a</h3><script>x</script></section>`)
	f.Add("summary", `<section id="summary" data-role="summary"><h2>概要</h2><p>a</section><img onerror=x>`)
	src := fixturePagesF(f)[0]
	before, _ := IndexSections(src)
	f.Fuzz(func(t *testing.T, id, frag string) {
		out, err := Checker{}.Splice(context.Background(), src, []SectionPatch{{Op: PatchReplace, ID: id, HTML: frag}})
		if err != nil {
			return
		}
		after, err := IndexSections(out)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, s := range after {
			got[s.ID] = s.HTML
		}
		for _, s := range before {
			if s.ID == id || s.Parent == id || strings.Contains(s.HTML, `id="`+id+`"`) {
				continue
			}
			if got[s.ID] != s.HTML {
				t.Fatalf("section %s changed by a patch of %s", s.ID, id)
			}
		}
		if p, err := (Checker{}).Check(context.Background(), "", out); err == nil {
			assertSafe(t, p.HTML)
		}
	})
}
