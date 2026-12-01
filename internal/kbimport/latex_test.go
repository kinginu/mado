package kbimport

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/kb/kbtest"
)

func importBook(t *testing.T, st *kb.Store, figures bool) *Report {
	t.Helper()
	rep := newReport("latex", "", false)
	opt := LatexOptions{Map: true, English: true, Figures: figures, Compiler: Compiler{Image: DefaultTeXImage, Scratch: t.TempDir(), Jobs: 2}}
	b, err := ConvertLatex(context.Background(), os.DirFS("testdata/book"), opt, rep)
	if err != nil {
		t.Fatal(err)
	}
	if b.Source != "latex:CS1000" {
		t.Fatalf("source %q", b.Source)
	}
	if err := Apply(context.Background(), Env{Store: st, Files: memFiles{st}, User: kbtest.User}, b, rep); err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestLatexBook(t *testing.T) {
	st := openStore(t)
	rep := importBook(t, st, false)
	ctx := context.Background()
	for _, p := range rep.Pages {
		if p.Status != StatusCreated || p.Fallbacks > 0 {
			t.Errorf("%s: %s %s (fallbacks %d)", p.ID, p.Status, p.Error, p.Fallbacks)
		}
	}
	if n := rep.Counts[StatusCreated]; n != 6 {
		t.Errorf("created %d pages, want 6 (3 Japanese, 3 English): %v", n, rep.Counts)
	}
	if len(rep.Unresolved) > 0 {
		t.Errorf("unresolved: %+v", rep.Unresolved)
	}
	checkGolden(t, st, rep, "book")
	cases := []struct{ page, want string }{
		// the overview: lesson info, 要点 from the keypoints, section links
		{"cs1000-c01", `<dt>講義動画</dt><dd>Lesson 1，動画 1–9</dd>`},
		{"cs1000-c01", `<li>局所性があるので，小さく速い記憶が大部分のアクセスに答えられる．</li>`},
		{"cs1000-c01", `<li><a href="page:cs1000-l01-locality">局所性</a></li>`},
		{"cs1000-c01", `<cite data-kind="book" data-ref="isbn:978-0128119051">`},
		// 概要 from the lesson keywords and the summary keypoint, a section's from its own
		// keypoint, else (no keypoint of its own) the first sentences as before
		{"cs1000-c01", `<h2>概要</h2>
  <p>この章では，キャッシュ，ブロック，AMAT を扱う．AMAT はヒット時間とミス率とミスペナルティで決まる．</p>`},
		{"cs1000-l01-locality", `<h2>概要</h2>
  <p>局所性があるので，小さく速い記憶が大部分のアクセスに答えられる．</p>`},
		{"cs1000-l01-amat", `<h2>概要</h2>
  <p>平均アクセス時間は次の式で表す（式）．</p>`},
		{"en-cs1000-c01", `<h2>概要</h2>
  <p>This chapter explains why caches are fast.</p>`},
		// definitions as nested parts carrying their terms, terms as items, margin notes
		{"cs1000-l01-locality", `<section id="def-temporal" data-role="part" data-item="temporal-locality">`},
		{"cs1000-l01-locality", `<section id="body" data-role="part" data-item="locality">`},
		{"cs1000-l01-locality", `<aside data-kind="note"><p>局所性は時間的と空間的の 2 種類に分けられる．</p></aside>`},
		{"cs1000-l01-locality", `<cite data-kind="paper" data-ref="doi:10.1145/363095.363141">`},
		{"cs1000-l01-locality", `<li>Lesson 1，動画 1–2；<a href="#sources">[1]</a>．</li>`},
		// math with the chapter's macros and siunitx, equation references
		{"cs1000-l01-amat", `<div class="math">{\mathrm{AMAT}} = t_h + {m_{1}} \times t_p</div>`},
		{"cs1000-l01-amat", `（<a href="#amat-def">式</a>）`},
		{"cs1000-l01-amat", `帯域は 25.6 GB/s とする`},
		{"cs1000-l01-amat", `<aside data-kind="tip"><p>ヒット時間は 1 ns 程度である．</p></aside>`},
		// examples, tables with spans split, description lists, listings, figures without a build
		{"cs1000-l01-amat", `<section id="ex-amat" data-role="example">`},
		{"cs1000-l01-amat", `<caption>ミスの 3 分類．</caption>`},
		{"cs1000-l01-amat", `<td>容量</td><td>キャッシュが小さい</td><td></td>`},
		{"cs1000-l01-amat", `<dl><dt>ヒット</dt><dd>要求したブロックがある．</dd><dt>ミス</dt><dd>`},
		{"cs1000-l01-amat", `<pre><code data-lang="c">for (int i = 0; i &lt; n; i++)`},
		{"cs1000-l01-amat", `<a href="page:cs1000-l01-locality">「局所性」</a> の考え方`},
		{"cs1000-l01-amat", `「ミス」の種類を<a href="#measure">表（ミスの 3 分類）</a>に示す`},
		{"cs1000-l01-amat", `（図は取り込まれていない）`},
		{"cs1000-l01-amat", `<cite data-kind="web" data-ref="https://example.org/memory">`},
		// the English edition under en/
		{"en-cs1000-l01-locality", `<h1>Locality</h1>`},
	}
	for _, c := range cases {
		if h := pageHTML(t, st, c.page); !strings.Contains(h, c.want) {
			t.Errorf("%s: missing %s", c.page, c.want)
		}
	}
	if p, _ := st.Page(ctx, kbtest.User, "en-cs1000-c01"); p == nil || !strings.HasPrefix(p.Path, "en/講義/CS1000/") {
		t.Errorf("English overview: %+v", p)
	}
	// items: terms from the glossary, sections and chapters with English labels
	for id, en := range map[string]string{"locality": "locality", "temporal-locality": "temporal locality", "cs1000-l01-locality": "Locality",
		"cs1000-c01": "Caches"} {
		it, err := st.Item(ctx, kbtest.User, id)
		if err != nil || it.En != en {
			t.Errorf("item %s: %+v %v", id, it, err)
		}
	}
	// the draft map from the outline, linked to the pages through data-item
	if len(rep.Maps) != 1 || rep.Maps[0].Error != "" {
		t.Fatalf("maps %+v", rep.Maps)
	}
	m, err := st.Map(ctx, kbtest.User, "cs1000-import")
	if err != nil || m.State != kb.MapDraft {
		t.Fatalf("map %+v %v", m, err)
	}
	ps, _ := st.Placements(ctx, kbtest.User, "cs1000-import")
	parents := map[string]string{}
	for _, p := range ps {
		parents[p.ItemID] = p.Parent
	}
	if parents["cs1000-c01"] != "cs1000" || parents["cs1000-l01-amat"] != "cs1000-c01" || parents["temporal-locality"] != "cs1000-l01-locality" {
		t.Errorf("placements %v", parents)
	}
	if links, _ := st.ItemLinks(ctx, kbtest.User, "temporal-locality"); len(links) == 0 || links[0].SectionID != "def-temporal" {
		t.Errorf("item links %+v", links)
	}
	// a second import changes nothing and leaves the map alone
	rep2 := importBook(t, st, false)
	if rep2.Counts[StatusUnchanged] != 6 || len(rep2.Maps) != 1 || rep2.Maps[0].Status != StatusUnchanged || rep2.Maps[0].Added != 0 {
		t.Errorf("re-import: %v %+v", rep2.Counts, rep2.Maps)
	}
}

// TestLatexFigures compiles the test book's figure when KBIMPORT_TEX=1.
func TestLatexFigures(t *testing.T) {
	if os.Getenv("KBIMPORT_TEX") == "" {
		t.Skip("set KBIMPORT_TEX=1 to compile with Docker")
	}
	if err := (Compiler{Image: DefaultTeXImage}).Available(context.Background()); err != nil {
		t.Skip(err)
	}
	st := openStore(t)
	rep := importBook(t, st, true)
	inline := 0
	for _, f := range rep.Figures {
		if f.Mode == "inline" {
			inline++
		}
	}
	if inline != 1 { // the English test chapter has no figure
		t.Fatalf("figures %+v", rep.Figures)
	}
	h := pageHTML(t, st, "cs1000-l01-amat")
	if !strings.Contains(h, `<figure id="fig-hierarchy"><svg viewBox=`) || !strings.Contains(h, `<p data-desc>記憶階層．上ほど速く小さい． この図 は記憶階層を示す．</p>`) {
		t.Errorf("figure:\n%s", h)
	}
}

func TestSIUnits(t *testing.T) {
	for _, c := range []struct{ v, u, want string }{
		{"25.6", `\giga\byte\per\second`, "25.6 GB/s"},
		{"1", `\nano\second`, "1 ns"},
		{"5", `\percent`, "5%"},
		{"3", `\kibi\byte`, "3 KiB"},
		{"1e6", `\hertz`, "1 × 10^6 Hz"},
		{"2", `\metre\squared`, "2 m²"},
	} {
		if got := siText(c.v, c.u, false); got != c.want {
			t.Errorf("siText(%s, %s) = %q, want %q", c.v, c.u, got, c.want)
		}
	}
}

func TestParseTeXStructure(t *testing.T) {
	ns := parseTeX("a % comment\nb\n\nc \\emph{d} $x^{2}$ \\[y\\] \\term[r]{語}[word] \\begin{itemize}\\item one\\end{itemize}")
	var kinds []tkind
	for _, n := range ns {
		kinds = append(kinds, n.kind)
	}
	want := []tkind{tText, tPar, tText, tCmd, tText, tMath, tText, tMath, tText, tCmd, tText, tEnv}
	if len(kinds) != len(want) {
		t.Fatalf("kinds %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("kinds %v, want %v", kinds, want)
		}
	}
	if ns[0].text != "a b" {
		t.Errorf("comment and newline: %q", ns[0].text)
	}
	if tm := ns[9]; tm.name != "term" || rawText(tm.args[0]) != "語" || rawText(tm.opts[1]) != "word" {
		t.Errorf("term %+v", tm)
	}
	if !ns[7].display || ns[7].text != "y" {
		t.Errorf("display math %+v", ns[7])
	}
}

func TestBibCitation(t *testing.T) {
	es := parseBib(`@inproceedings{k1, author = {A and B and C}, title = {{T}itle}, booktitle = {Proc}, year = 2020, url = {https://arxiv.org/abs/2001.00001}}
@misc{k2, title = "Docs", url = {https://example.org/x}}
@article{k3, author = {Solo, A.}, title = {No link}, journal = {J}, year = {1999}}`)
	if len(es) != 3 {
		t.Fatalf("entries %d", len(es))
	}
	got := []string{es[0].citation(), es[1].citation(), es[2].citation()}
	want := []string{`<cite data-kind="paper" data-ref="arxiv:2001.00001">A et al. (2020). Title. Proc</cite>`,
		`<cite data-kind="web" data-ref="https://example.org/x">Docs</cite>`, `Solo, A. (1999). No link. J`}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("citation %d = %s, want %s", i, got[i], want[i])
		}
	}
}
