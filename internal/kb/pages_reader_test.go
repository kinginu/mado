package kb

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The reader view against the mock-ups' AI views (pages_testdata/*.reader.txt: the
// mock-up output without the generated 関連 block, which needs the maps).

func mockRecords(t *testing.T) func(context.Context, string) (string, error) {
	t.Helper()
	b, err := os.ReadFile("pages_testdata/records.json")
	if err != nil {
		t.Fatal(err)
	}
	var recs map[string]struct {
		Columns []string `json:"columns"`
		Rows    [][]any  `json:"rows"`
	}
	if err := json.Unmarshal(b, &recs); err != nil {
		t.Fatal(err)
	}
	return func(_ context.Context, id string) (string, error) {
		r, ok := recs[id]
		if !ok {
			return "", fmt.Errorf("no record %s", id)
		}
		rows := [][]string{r.Columns}
		for _, row := range r.Rows {
			var cells []string
			for _, v := range row {
				cells = append(cells, fmt.Sprint(v))
			}
			rows = append(rows, cells)
		}
		return mdTable(rows, ""), nil
	}
}

func readerPage(t *testing.T, id string) *Page {
	t.Helper()
	return &Page{ID: id, Title: id, HTML: fixturePages(t)[id]}
}

func TestReaderGolden(t *testing.T) {
	ctx := context.Background()
	for id := range fixturePages(t) {
		want, err := os.ReadFile("pages_testdata/" + id + ".reader.txt")
		if err != nil {
			t.Fatal(err)
		}
		got, err := DefaultReader.Page(ctx, readerPage(t, id), ReaderOptions{Record: mockRecords(t)})
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("%s: reader view differs from the mock-up\n%s", id, firstDiff(string(want), got))
		}
		// deterministic
		again, _ := DefaultReader.Page(ctx, readerPage(t, id), ReaderOptions{Record: mockRecords(t)})
		if again != got {
			t.Errorf("%s: not deterministic", id)
		}
	}
}

func firstDiff(a, b string) string {
	la, lb := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := 0; i < len(la) || i < len(lb); i++ {
		var x, y string
		if i < len(la) {
			x = la[i]
		}
		if i < len(lb) {
			y = lb[i]
		}
		if x != y {
			return fmt.Sprintf("line %d:\nwant %q\ngot  %q", i+1, x, y)
		}
	}
	return ""
}

var headLine = regexp.MustCompile(`^(#+) .*\{#([a-z][a-z0-9-]*)[ }]`)

// sectionSlice is the part of a page view that belongs to one section (the mock-up's ai_section).
func sectionSlice(view, id string) string {
	lines := strings.Split(view, "\n")
	for i, l := range lines {
		m := headLine.FindStringSubmatch(l)
		if m == nil || m[2] != id {
			continue
		}
		lvl, j := len(m[1]), i+1
		for j < len(lines) {
			if mm := headLine.FindStringSubmatch(lines[j]); mm != nil && len(mm[1]) <= lvl {
				break
			}
			j++
		}
		return strings.TrimRight(strings.Join(lines[i:j], "\n"), "\n") + "\n"
	}
	return ""
}

func TestReaderSections(t *testing.T) {
	ctx := context.Background()
	for id := range fixturePages(t) {
		p := readerPage(t, id)
		opt := ReaderOptions{Record: mockRecords(t)}
		view, _ := DefaultReader.Page(ctx, p, opt)
		secs, _ := IndexSections(p.HTML)
		for _, s := range secs {
			got, err := DefaultReader.Section(ctx, p, s.ID, opt)
			if err != nil {
				t.Fatal(err)
			}
			if want := sectionSlice(view, s.ID); got != want {
				t.Errorf("%s#%s:\n%s", id, s.ID, firstDiff(want, got))
			}
		}
	}
	if _, err := DefaultReader.Section(ctx, readerPage(t, "tlb"), "nope", ReaderOptions{}); err == nil {
		t.Error("unknown section")
	}
}

func TestReaderOptions(t *testing.T) {
	ctx := context.Background()
	p := readerPage(t, "address-fields")
	// without a record callback the embed is a placeholder
	plain, _ := DefaultReader.Page(ctx, p, ReaderOptions{})
	if !strings.Contains(plain, "{#org-table}（記録 cache-org-64k）") || strings.Contains(plain, "| 2 ウェイ |") {
		t.Error("placeholder")
	}
	failing := func(context.Context, string) (string, error) { return "", fmt.Errorf("非公開") }
	if v, _ := DefaultReader.Page(ctx, p, ReaderOptions{Record: failing}); !strings.Contains(v, "記録 cache-org-64k は読めない: 非公開") {
		t.Error("record error")
	}
	// versions in the markers, and the appended block
	v, _ := DefaultReader.Page(ctx, p, ReaderOptions{Versions: map[string]int64{"tag": 7, "summary": 2},
		Append: func(context.Context, *Page) (string, error) { return "## 関連 {#related}\n配置: なし\n", nil }})
	if !strings.Contains(v, "### タグ {#tag role=part item=c-tag v=7}") || !strings.Contains(v, "## 概要 {#summary v=2}") ||
		!strings.HasSuffix(v, "\n\n## 関連 {#related}\n配置: なし\n") {
		t.Errorf("options:\n%s", v[:300])
	}
	// pagination: parts reassemble the whole view
	full, _ := DefaultReader.Page(ctx, p, ReaderOptions{Record: mockRecords(t)})
	var rebuilt strings.Builder
	cursor, parts := 0, 0
	for {
		part, err := DefaultReader.Page(ctx, p, ReaderOptions{Record: mockRecords(t), MaxBytes: 1500, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		parts++
		m := regexp.MustCompile(`\[続き cursor=(\d+)\]\n$`).FindStringSubmatch(part)
		if m == nil {
			rebuilt.WriteString(part)
			break
		}
		body := strings.TrimSuffix(part, m[0])
		if len(body) > 1500 {
			t.Errorf("part of %d bytes", len(body))
		}
		rebuilt.WriteString(body)
		fmt.Sscan(m[1], &cursor)
		if parts > 50 {
			t.Fatal("no progress")
		}
	}
	if rebuilt.String() != full || parts < 5 {
		t.Errorf("pagination: %d parts, rebuilt %d of %d bytes", parts, rebuilt.Len(), len(full))
	}
	// a single line longer than the cap is cut at a rune boundary
	part, next := Paginate(strings.Repeat("あ", 100), 0, 10)
	if !strings.HasPrefix(part, "あああ[続き") || next != 9 {
		t.Errorf("rune cut %q %d", part, next)
	}
	if part, next := Paginate("abc", 99, 10); part != "" || next != 0 {
		t.Error("cursor past the end")
	}
}

func TestReaderVocabulary(t *testing.T) {
	src := withBody(`<p><strong>強</strong>と<em>弱</em>と<code>x &lt; y</code>と<a href="item:vm-pt">表</a>，<a href="attachment:slides.pdf#page=3">スライド</a>．</p>
<ol><li>一<ul><li>入れ子</li></ul></li><li>二<p>段落</p></li></ol>
<aside data-kind="tip"><p>ヒント本文</p></aside>
<aside data-kind="note"><p>メモ本文</p></aside>
<div class="math">\sum_i x_i</div>
<figure id="fig-a"><svg viewBox="0 0 1 1"><rect/></svg><figcaption>図の題</figcaption><p data-desc>図の説明</p></figure>
<table><caption>表の題</caption><thead><tr><th scope="col">a|b</th><th scope="col">c</th></tr></thead><tbody><tr><td>1</td><td><span class="math">x</span></td></tr></tbody></table>`)
	src = replacePart(src, "<li>講義ノート</li>", `<li>論文 <cite data-kind="paper" data-ref="arxiv:1706.03762">Attention</cite></li>`)
	p := &Page{ID: "v", HTML: src}
	got, err := DefaultReader.Page(context.Background(), p, ReaderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"# TLB {#v}\n種類: 概念 | 項目: item:vm-tlb | 章: 13\n",
		"**強**と*弱*と`x < y`と[表](item:vm-pt)，[添付: slides.pdf#page=3] スライド．",
		"1. 一\n  - 入れ子\n2. 二\n  段落",
		"> ヒント: ヒント本文", "> メモ: メモ本文", "$$ \\sum_i x_i $$",
		"[図: 図の題] {#fig-a} 図の説明",
		"表: 表の題\n| a\\|b | c |\n|---|---|\n| 1 | $x$ |",
		"- 論文 [paper: arxiv:1706.03762] Attention",
		"## 要点 {#checkpoints}\n\n1. 一つ目の要点である．\n2. 二つ目",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
}
