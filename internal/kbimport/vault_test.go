package kbimport

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/kb/kbtest"
)

// memFiles records attachments without a hub (the bytes are dropped).
type memFiles struct{ st *kb.Store }

func (m memFiles) PutAttachment(ctx context.Context, user, pageID string, a *Attachment) error {
	return m.st.AddAttachment(ctx, user, kb.Attachment{PageID: pageID, Name: a.Name, FileID: "f-" + Hash(pageID+a.Name, 8),
		Mime: a.Mime, Size: int64(len(a.Data)), SHA256: Hash(string(a.Data), 64)})
}

func openStore(t *testing.T) *kb.Store {
	st := kbtest.Open(t)
	st.Checker = kb.Checker{}
	return st
}

func testMapping(t *testing.T) *Mapping {
	data, err := os.ReadFile("testdata/mapping.toml")
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseMapping(string(data))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func importVault(t *testing.T, st *kb.Store, dir string, dry bool) *Report {
	t.Helper()
	rep := newReport("vault", "vault:test", dry)
	b, err := ConvertVault(os.DirFS(dir), VaultOptions{Source: "vault:test", Prefix: "メモ", Mapping: testMapping(t), TagItems: true}, rep)
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(context.Background(), Env{Store: st, Files: memFiles{st}, User: kbtest.User, DryRun: dry}, b, rep); err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestVaultImportsClean(t *testing.T) {
	st := openStore(t)
	rep := importVault(t, st, "testdata/vault", false)
	if os.Getenv("KBIMPORT_DUMP") != "" {
		t.Log(rep.Text())
		for _, p := range rep.Pages {
			if pg, err := st.Page(context.Background(), kbtest.User, p.ID); err == nil {
				t.Logf("=== %s %s\n%s", p.ID, p.Path, pg.HTML)
			}
		}
	}
	if n := rep.Counts[StatusCreated]; n != 20 {
		t.Errorf("created %d pages, want 20: %v", n, rep.Counts)
	}
	for _, p := range rep.Pages {
		if p.Status != StatusCreated {
			t.Errorf("%s: %s %s", p.Key, p.Status, p.Error)
		}
		if p.Fallbacks > 0 {
			t.Errorf("%s: %d fallbacks", p.Key, p.Fallbacks)
		}
	}
	for _, a := range rep.Approx {
		if a.Kind == "fallback-code" {
			t.Errorf("fallback: %+v", a)
		}
	}
	if len(rep.Unresolved) != 3 {
		t.Errorf("unresolved links: %+v", rep.Unresolved)
	}
	checkGolden(t, st, rep, "vault")
}

func pageHTML(t *testing.T, st *kb.Store, id string) string {
	t.Helper()
	p, err := st.Page(context.Background(), kbtest.User, id)
	if err != nil {
		t.Fatalf("page %s: %v", id, err)
	}
	return p.HTML
}

func TestVaultConstructs(t *testing.T) {
	st := openStore(t)
	rep := importVault(t, st, "testdata/vault", false)
	ctx := context.Background()
	byKey := map[string]PageReport{}
	for _, p := range rep.Pages {
		byKey[p.Key] = p
	}
	id := func(key string) string {
		p, ok := byKey[key]
		if !ok {
			t.Fatalf("no page for %s", key)
		}
		return p.ID
	}
	cases := []struct{ key, want string }{
		// second-pass links: alias, folder path, heading, block id, same-page heading
		{"README.md", `<a href="page:deltafs">DeltaFS port</a>`},
		{"README.md", `<a href="page:untitled-ideas">ideas</a>`},
		{"Notes/TLB.md", `<a href="page:` + id("Notes/キャッシュ一貫性.md") + `#s-b20d32">スヌープ</a>`},
		{"Notes/Embeds.md", `<a href="page:mesi-protocol#states">MESI protocol › state-table</a>`},
		{"Notes/Deep headings.md", `<a href="#level-three">the third level</a>`},
		{"Notes/Embeds.md", `Nonexistent note［未解決］`},
		// tasks, callouts, quotes
		{"Notes/MESI protocol.md", `<li>☐ Does MOESI`},
		{"Notes/MESI protocol.md", `<li>☑ Check whether`},
		{"Notes/Callouts.md", `<aside data-kind="tip"><p>Important maps to a tip.</p></aside>`},
		{"Notes/Callouts.md", `<aside data-kind="caution"><p><strong>Danger</strong></p>`},
		// references: kinds, the marker left in the text, footnotes
		{"Notes/GitHub links.md", `<cite data-kind="issue" data-ref="golang/go#12345">`},
		{"Notes/GitHub links.md", `<cite data-kind="pr" data-ref="golang/go#12400">the pull request</cite>`},
		{"Notes/GitHub links.md", `<cite data-kind="paper" data-ref="arxiv:2106.09685v2">`},
		{"Notes/GitHub links.md", `<cite data-kind="paper" data-ref="doi:10.48550/arXiv.2106.09685">LoRA</cite>`},
		{"Notes/GitHub links.md", `<cite data-kind="web" data-ref="https://github.com/golang/go/commit/abc123">`},
		{"Notes/GitHub links.md", `again<a href="#sources">[1]</a>`},
		{"Notes/キャッシュ一貫性.md", `<li>注bus: バスの調停とスヌープ応答の両方が直列化点になる．</li>`},
		{"Projects/DeltaFS 移植計画.md", `<li>設計を議論したチャット <cite data-kind="web" data-ref="https://chat.example.com/share/7f3c2a91">`},
		{"Projects/DeltaFS 移植計画.md", `<a href="attachment:paper.pdf">paper.pdf</a>`},
		// math, raw HTML, plugin blocks, tables
		{"Inbox/math-heavy.md", `<code>$\frac{a}{b$</code>`},
		{"Inbox/math-heavy.md", `<span class="math">a &lt; b</span>`},
		{"Inbox/math-heavy.md", `<div class="math">\sum_{i=1}^{n} i = \frac{n(n+1)}{2}</div>`},
		{"Notes/Setext and HTML.md", `<pre><code>&lt;details>`},
		{"Reading/読書メモ_計算機アーキテクチャ.md", `<pre><code data-lang="dataview">TABLE file.mtime AS "更新"`},
		// images on their own line are figures; a caption from an italic line, else the file name
		{"Notes/Embeds.md", `<figure id="fig-tlb"><img src="attachment:tlb.png" alt="tlb"><figcaption>TLB による変換の流れ</figcaption><p data-desc>画像: tlb</p></figure>`},
		{"Notes/Embeds.md", `<figure id="fig-tlb-2"><img src="attachment:tlb.png" alt="変換のブロック図"><figcaption>同じ図をもう一度</figcaption><p data-desc>画像: 変換のブロック図</p></figure>`},
		{"Notes/Embeds.md", `<figure id="fig-tlb-3"><img src="attachment:tlb.png" alt="tlb"><figcaption>tlb.png</figcaption>`},
		{"Notes/Embeds.md", `文中の画像 ［画像］<a href="attachment:tlb.png">tlb.png</a> はリンクのまま．`},
		{"Notes/Embeds.md", `<pre><code data-lang="c++">int main() { return 0; }</code></pre>`},
		{"Notes/TLB.md", `<img src="attachment:tlb.png" alt="tlb">`},
		{"Notes/Tables.md", `<td>only one</td><td></td><td></td><td></td>`},
		{"Notes/Tables.md", `<td><code>a | b</code></td>`},
		// project skeleton
		{"Projects/DeltaFS 移植計画.md", `<section id="goal" data-role="goal">`},
		{"Projects/DeltaFS 移植計画.md", `<section id="milestones" data-role="milestones">`},
		{"Projects/DeltaFS 移植計画.md", `<dt>状態</dt><dd>検証中</dd>`},
		{"Projects/小さな計画.md", `<section id="risks" data-role="risks">`},
	}
	for _, c := range cases {
		if h := pageHTML(t, st, id(c.key)); !strings.Contains(h, c.want) {
			t.Errorf("%s: missing %s", c.key, c.want)
		}
	}
	for key, label := range map[string]string{"Daily/2026-11-30.md": "never", "Reading/Attention Is All You Need.md": "ask", "README.md": "normal"} {
		if p, _ := st.Page(ctx, kbtest.User, id(key)); p.Label != label {
			t.Errorf("%s: label %s, want %s", key, p.Label, label)
		}
	}
	if as, _ := st.Attachments(ctx, kbtest.User, "deltafs"); len(as) != 1 || as[0].Name != "paper.pdf" {
		t.Errorf("attachments %+v", as)
	}
	if _, err := st.Item(ctx, kbtest.User, "tag-cache"); err != nil {
		t.Errorf("tag item: %v", err)
	}
	// versions carry the import author and the source file
	vs, _ := st.Versions(ctx, kbtest.User, "deltafs")
	if len(vs) != 1 || vs[0].AuthorKind != kb.ActorImport || vs[0].Model != "" || vs[0].Summary != "import: Projects/DeltaFS 移植計画.md" {
		t.Errorf("versions %+v", vs)
	}
	// imported sections are unread for the person
	if un, _ := st.UnreadSections(ctx, kbtest.User, "deltafs"); len(un) == 0 {
		t.Errorf("imported sections should be unread")
	}
}

func TestDryRunStoresNothing(t *testing.T) {
	st := openStore(t)
	rep := importVault(t, st, "testdata/vault", true)
	if rep.Counts[StatusPlanned] != 20 {
		t.Errorf("counts %v", rep.Counts)
	}
	if ps, _ := st.Pages(context.Background(), kbtest.User, ""); len(ps) != 0 {
		t.Errorf("a dry run stored %d pages", len(ps))
	}
}

// copyDir copies a test vault so a test can edit it.
func copyDir(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestReimportIdempotentAndConflicts(t *testing.T) {
	st := openStore(t)
	dir := copyDir(t, "testdata/vault")
	ctx := context.Background()
	importVault(t, st, dir, false)
	// unchanged sources: nothing written
	rep := importVault(t, st, dir, false)
	if rep.Counts[StatusUnchanged] != 20 {
		t.Fatalf("second import: %v", rep.Counts)
	}
	tlb := filepath.Join(dir, "Notes", "TLB.md")
	src, _ := os.ReadFile(tlb)
	// the person edits one section and deletes another after the import
	p, _ := st.Page(ctx, kbtest.User, "tlb")
	secs, _ := st.Sections(ctx, kbtest.User, "tlb")
	ver := map[string]int64{}
	for _, s := range secs {
		ver[s.ID] = s.Version
	}
	person := kb.Author{Kind: kb.ActorPerson}
	edited := "<section id=\"s-3457b0\" data-role=\"part\">\n  <h2>平均アクセス時間</h2>\n  <p>人が書き直した段落．</p>\n</section>"
	if _, err := st.PatchPage(ctx, kbtest.User, "tlb", []kb.SectionPatch{
		{Op: kb.PatchReplace, ID: "s-3457b0", Version: ver["s-3457b0"], HTML: edited},
		{Op: kb.PatchDelete, ID: "s-2a399d", Version: ver["s-2a399d"]},
	}, person, kb.SaveOptions{MarkRead: true}); err != nil {
		t.Fatal(err)
	}
	// the source changes everywhere
	changed := strings.ReplaceAll(string(src), "サイクル", "クロック")
	changed = strings.ReplaceAll(changed, "小さなキャッシュ", "小さく速いキャッシュ")
	if err := os.WriteFile(tlb, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	rep = importVault(t, st, dir, false)
	var pr PageReport
	for _, x := range rep.Pages {
		if x.ID == "tlb" {
			pr = x
		}
	}
	if pr.Status != StatusConflicted || len(pr.Conflicts) != 2 {
		t.Fatalf("re-import of the edited page: %+v", pr)
	}
	h := pageHTML(t, st, "tlb")
	if !strings.Contains(h, "人が書き直した段落．") || strings.Contains(h, "シュートダウン") {
		t.Errorf("the person's edit or deletion was overwritten:\n%s", h)
	}
	if !strings.Contains(h, "小さく速いキャッシュ") {
		t.Errorf("the unedited sections were not updated:\n%s", h)
	}
	vs, _ := st.Versions(ctx, kbtest.User, "tlb")
	if last := vs[0]; last.AuthorKind != kb.ActorImport || last.Version != p.Version+2 {
		t.Errorf("versions %+v", vs)
	}
	if rep.Counts[StatusUnchanged] != 19 {
		t.Errorf("counts %v", rep.Counts)
	}
}

func TestFallbackShrinksRefusedBlocks(t *testing.T) {
	st := openStore(t)
	rep := newReport("vault", "t", false)
	p := &Page{Key: "a.md", File: "a.md", ID: "fb", Path: "t/fb", Title: "Fallback", Type: "note", Label: kb.LabelNormal}
	p.Secs = []*Sec{
		{ID: "summary", Role: "summary", Heading: "概要", Blocks: []*Block{{Kind: "p", HTML: P("要約．")}}},
		{ID: "body", Role: "part", Heading: "本文", Blocks: []*Block{
			{Kind: "p", HTML: P("ok")},
			{Kind: "p", HTML: `<p>bad <img src="x"></p>`, Src: "bad <img src=x>", File: "a.md", Line: 3},
			{Kind: "table", HTML: `<table><tbody><tr><td colspan="2">x</td></tr></tbody></table>`, Src: "| x |", File: "a.md", Line: 5},
		}},
	}
	bad := &Page{Key: "b.md", File: "b.md", ID: "bad", Path: "t/bad", Title: "Bad", Type: "note", Label: kb.LabelNormal, Item: "no-such-item"}
	bad.Secs = []*Sec{{ID: "summary", Role: "summary", Heading: "概要", Blocks: []*Block{{Kind: "p", HTML: P("要約．")}}}}
	b := &Batch{Source: "t", Pages: []*Page{p, bad}, Resolve: func(*Page, *Link) (string, bool) { return "", false }}
	if err := Apply(context.Background(), Env{Store: st, User: kbtest.User}, b, rep); err != nil {
		t.Fatal(err)
	}
	if rep.Pages[0].Status != StatusCreated || rep.Pages[0].Fallbacks != 2 {
		t.Errorf("fallback page: %+v", rep.Pages[0])
	}
	h := pageHTML(t, st, "fb")
	if !strings.Contains(h, "<pre><code>bad &lt;img src=x></code></pre>") || !strings.Contains(h, "<pre><code>| x |</code></pre>") {
		t.Errorf("fallbacks:\n%s", h)
	}
	if rep.Pages[1].Status != StatusSkipped || !strings.Contains(rep.Pages[1].Error, "item") {
		t.Errorf("a page with an error outside blocks: %+v", rep.Pages[1])
	}
	if rep.ApproxByKind["fallback-code"] != 2 {
		t.Errorf("report %v", rep.ApproxByKind)
	}
}

func TestMappingTo(t *testing.T) {
	m, err := ParseMapping(`
[[rule]]
path = "Knowledge/hardware"
to = "Knowledge/Hardware"

[[rule]]
path = "Projects/Personal/映画.md"
to = "Inbox/映画"
label = "ask"

[[rule]]
path = "thoughts"
to = "Thoughts"
`)
	if err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{
		"Knowledge/hardware/tensix-dst.md": "Knowledge/Hardware/tensix-dst.md",
		"Projects/Personal/映画.md":          "Inbox/映画.md",
		"thoughts/a/b.md":                  "Thoughts/a/b.md",
		"Reading/x.md":                     "Reading/x.md",
	} {
		if got := m.rule(rel).target(rel); got != want {
			t.Errorf("%s: target %q, want %q", rel, got, want)
		}
	}
	fsys := fstest.MapFS{
		"Projects/Personal/映画.md":          {Data: []byte("# 映画\n\n見たい映画の一覧．\n")},
		"Knowledge/hardware/tensix-dst.md": {Data: []byte("# DST\n\nDST は結果を置くレジスタである．\n")},
	}
	rep := newReport("vault", "vault:test", true)
	b, err := ConvertVault(fsys, VaultOptions{Source: "vault:test", Mapping: m}, rep)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, p := range b.Pages {
		got[p.Key] = p.Path + " " + p.Label
	}
	if got["Projects/Personal/映画.md"] != "Inbox/映画 ask" || got["Knowledge/hardware/tensix-dst.md"] != "Knowledge/Hardware/tensix-dst normal" {
		t.Errorf("paths and labels: %v", got)
	}
}

func TestGlobNonASCII(t *testing.T) {
	for _, c := range []struct {
		pat, rel string
		want     bool
	}{
		{"Projects/Personal/映画.md", "Projects/Personal/映画.md", true},
		{"Projects/*/映画.md", "Projects/Personal/映画.md", true},
		{"読書/**", "読書/a/b.md", true},
		{"映画.md", "映像.md", false},
		{"Notes/*.md", "Notes/x/y.md", false},
	} {
		if got := Glob(c.pat, c.rel); got != c.want {
			t.Errorf("Glob(%q, %q) = %v", c.pat, c.rel, got)
		}
	}
}
