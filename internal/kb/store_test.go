package kb_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/kb/kbtest"
)

var ctx = context.Background()

const u = kbtest.User

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func items(t *testing.T, st *kb.Store, user string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, err := st.CreateItem(ctx, user, kb.Item{ID: id, Ja: id}); err != nil {
			t.Fatal(err)
		}
	}
}

func children(t *testing.T, st *kb.Store, mapID, parent string) []string {
	t.Helper()
	var out []string
	ps := must[[]kb.Placement](t)(st.Placements(ctx, u, mapID))
	for _, p := range ps {
		if p.Parent == parent {
			out = append(out, p.ItemID)
			if len(out)-1 != p.Ord {
				t.Fatalf("order of %s under %s is %d, want dense %d", p.ItemID, parent, p.Ord, len(out)-1)
			}
		}
	}
	return out
}

func TestPlacementTree(t *testing.T) {
	st := kbtest.Open(t)
	items(t, st, u, "root", "a", "b", "c", "d", "x", "y")
	must[*kb.Map](t)(st.CreateMap(ctx, u, kb.Map{ID: "m", TitleJa: "地図"}))
	ins := func(item, parent string, at int) {
		t.Helper()
		must[*kb.Placement](t)(st.InsertPlacement(ctx, u, "m", kb.PlacementSpec{ItemID: item, Parent: parent}, at))
	}
	ins("root", "", -1)
	if _, err := st.InsertPlacement(ctx, u, "m", kb.PlacementSpec{ItemID: "a"}, -1); err == nil {
		t.Fatal("a second root was accepted")
	}
	ins("a", "root", -1)
	ins("b", "root", -1)
	ins("c", "root", 1) // between a and b
	if got := children(t, st, "m", "root"); !slices.Equal(got, []string{"a", "c", "b"}) {
		t.Fatalf("children %v", got)
	}
	ins("x", "a", -1)
	ins("y", "x", 0)
	y := must[*kb.Placement](t)(st.Placement(ctx, u, "m", "y"))
	if y.Depth != 3 || y.Region != "a" || y.Block != "x" {
		t.Fatalf("derived %+v", y)
	}
	if it := must[*kb.Item](t)(st.Item(ctx, u, "y")); it.HomeMap != "m" {
		t.Fatalf("home map %q", it.HomeMap)
	}
	if _, err := st.InsertPlacement(ctx, u, "m", kb.PlacementSpec{ItemID: "y", Parent: "root"}, -1); !errors.Is(err, kb.ErrExists) {
		t.Fatalf("duplicate placement: %v", err)
	}
	// Move x (with y) under c; a's list closes, regions follow.
	ok(t, st.MovePlacement(ctx, u, "m", "x", "c", 0))
	if y := must[*kb.Placement](t)(st.Placement(ctx, u, "m", "y")); y.Region != "c" || y.Block != "x" {
		t.Fatalf("after move %+v", y)
	}
	if err := st.MovePlacement(ctx, u, "m", "c", "y", 0); err == nil {
		t.Fatal("a move into its own subtree was accepted")
	}
	// Move within the same parent.
	ok(t, st.MovePlacement(ctx, u, "m", "b", "root", 0))
	if got := children(t, st, "m", "root"); !slices.Equal(got, []string{"b", "a", "c"}) {
		t.Fatalf("children after same-parent move %v", got)
	}
	ok(t, st.ReorderChildren(ctx, u, "m", "root", []string{"a", "b", "c"}))
	if err := st.ReorderChildren(ctx, u, "m", "root", []string{"a", "b"}); err == nil {
		t.Fatal("a partial order was accepted")
	}
	ins("d", "root", 1)
	ok(t, st.AddLink(ctx, u, kb.Link{MapID: "m", From: "y", To: "d", Ja: "使う"}))
	if err := st.RemovePlacement(ctx, u, "m", "c", false); !errors.Is(err, kb.ErrInUse) {
		t.Fatalf("remove with children: %v", err)
	}
	ok(t, st.RemovePlacement(ctx, u, "m", "c", true))
	if got := children(t, st, "m", "root"); !slices.Equal(got, []string{"a", "d", "b"}) {
		t.Fatalf("children after removal %v", got)
	}
	if ls := must[[]kb.Link](t)(st.Links(ctx, u, "m")); len(ls) != 0 {
		t.Fatalf("links to removed placements remain: %v", ls)
	}
	if _, err := st.Placement(ctx, u, "m", "y"); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("descendant not removed: %v", err)
	}
	// Group kinds: axis only on tradeoff.
	if _, err := st.UpdatePlacement(ctx, u, "m", kb.PlacementSpec{ItemID: "a", Group: "plain", AxisJa: "x ⇄ y"}); err == nil {
		t.Fatal("axis on a plain group accepted")
	}
	p := must[*kb.Placement](t)(st.UpdatePlacement(ctx, u, "m", kb.PlacementSpec{ItemID: "a", Group: kb.GroupTradeoff, AxisJa: "速さ ⇄ 密度", Expect: 2}))
	if p.Group != kb.GroupTradeoff || p.Expect != 2 || p.Parent != "root" {
		t.Fatalf("update %+v", p)
	}
	if err := st.DeleteItem(ctx, u, "a"); !errors.Is(err, kb.ErrInUse) {
		t.Fatalf("delete placed item: %v", err)
	}
}

func TestLayoutAndEditions(t *testing.T) {
	st := kbtest.Open(t)
	items(t, st, u, "r", "a", "b")
	must[*kb.Map](t)(st.CreateMap(ctx, u, kb.Map{ID: "m", TitleEn: "M"}))
	for _, sp := range []kb.PlacementSpec{{ItemID: "r"}, {ItemID: "a", Parent: "r"}, {ItemID: "b", Parent: "r"}} {
		must[*kb.Placement](t)(st.InsertPlacement(ctx, u, "m", sp, -1))
	}
	ok(t, st.SetLayout(ctx, u, "m", &kb.Layout{Positions: []kb.Position{{ItemID: "r", Row: 0, Col: 5}, {ItemID: "a", Row: 2, Col: 3}},
		Regions: []kb.Region{{Region: "a", Side: "left", Rows: 4, Cols: 1, ReservedRows: 4}}}))
	l := must[*kb.Layout](t)(st.CurrentLayout(ctx, u, "m"))
	if len(l.Positions) != 2 || len(l.Regions) != 1 || l.Regions[0].Side != "left" {
		t.Fatalf("layout %+v", l)
	}
	ed := must[*kb.Edition](t)(st.ProposeEdition(ctx, u, "m", kb.ArrangeBlocks, &kb.Layout{Positions: []kb.Position{{ItemID: "b", Row: 9, Col: 1}}},
		kb.Metrics{Moved: 1}))
	if ed.Edition != 2 || ed.State != kb.EditionProposed {
		t.Fatalf("edition %+v", ed)
	}
	ok(t, st.DecideEdition(ctx, u, "m", 2, true))
	m := must[*kb.Map](t)(st.Map(ctx, u, "m"))
	if m.Edition != 2 || m.Arrangement != kb.ArrangeBlocks {
		t.Fatalf("map after adoption %+v", m)
	}
	if p := must[*kb.Placement](t)(st.Placement(ctx, u, "m", "b")); p.Row == nil || *p.Row != 9 {
		t.Fatalf("snapshot not applied %+v", p)
	}
	if err := st.DecideEdition(ctx, u, "m", 2, false); err == nil {
		t.Fatal("decided twice")
	}
}

const pageHTML = `<article data-type="concept" data-item="tlb">
<header><h1>TLB</h1></header>
<section id="summary" data-role="summary"><h2>概要</h2><p>小さなキャッシュ．</p></section>
<section id="checkpoints" data-role="checkpoints"><h2>要点</h2><ul><li>TLB は変換を保持する．</li><li>二つ目．</li></ul></section>
<section id="mechanism" data-role="mechanism"><h2>仕組み</h2><p>本文．</p>
<section id="miss" data-role="part" data-item="tlb-miss"><h3>ミス</h3><p>ウォークする．</p></section>
</section>
<section id="sources" data-role="sources"><h2>出典</h2><ul><li><cite data-kind="paper" data-ref="doi:10.1/x">論文</cite></li></ul></section>
</article>`

func replaceText(t *testing.T, st *kb.Store, page, sec, from, to string) string {
	t.Helper()
	s := must[*kb.Section](t)(st.GetSection(ctx, u, page, sec))
	if !strings.Contains(s.HTML, from) {
		t.Fatalf("section %s lacks %q: %s", sec, from, s.HTML)
	}
	return strings.Replace(s.HTML, from, to, 1)
}

func TestPagePatches(t *testing.T) {
	st := kbtest.Open(t)
	model := kb.Author{Kind: kb.ActorModel, Model: "claude", SessionID: "s1", Summary: "作成"}
	res := must[*kb.SaveResult](t)(st.CreatePage(ctx, u, kb.NewPage{ID: "tlb", Path: "講義/CS6290/TLB", HTML: pageHTML}, model))
	if res.Page.Version != 1 || res.Page.Title != "TLB" || res.Page.Type != "concept" || res.Page.Lead != "TLB は変換を保持する．" || len(res.Sections) != 5 {
		t.Fatalf("create %+v", res)
	}
	if _, err := st.CreatePage(ctx, u, kb.NewPage{ID: "tlb2", Path: "講義/CS6290/TLB", HTML: pageHTML}, model); !errors.Is(err, kb.ErrExists) {
		t.Fatalf("duplicate path: %v", err)
	}
	links := must[[]kb.ItemLink](t)(st.PageItemLinks(ctx, u, "tlb"))
	if len(links) != 2 || links[0] != (kb.ItemLink{ItemID: "tlb", PageID: "tlb"}) || links[1] != (kb.ItemLink{ItemID: "tlb-miss", PageID: "tlb", SectionID: "miss"}) {
		t.Fatalf("links %+v", links)
	}
	if refs := must[[]kb.Ref](t)(st.Refs(ctx, u, "tlb")); len(refs) != 1 || refs[0].Kind != "paper" || refs[0].SectionID != "sources" {
		t.Fatalf("refs %+v", refs)
	}

	// A change in the nested part bumps only the part, and re-derives the links.
	patch := kb.SectionPatch{Op: kb.PatchReplace, ID: "miss", Version: 1,
		HTML: strings.Replace(replaceText(t, st, "tlb", "miss", "ウォークする．", "ページテーブルをウォークする．"), `data-item="tlb-miss"`, `data-item="tlb-miss walk"`, 1)}
	res = must[*kb.SaveResult](t)(st.ApplyPatches(ctx, u, "tlb", []kb.SectionPatch{patch}, model))
	if res.Page.Version != 2 || !slices.Equal(res.Changed, []string{"miss"}) || res.Sections["miss"] != 2 || res.Sections["mechanism"] != 1 {
		t.Fatalf("patch %+v", res)
	}
	if links := must[[]kb.ItemLink](t)(st.PageItemLinks(ctx, u, "tlb")); len(links) != 3 {
		t.Fatalf("links not replaced %+v", links)
	}

	// Stale: the same patch again names version 1.
	var stale *kb.StaleError
	if _, err := st.ApplyPatches(ctx, u, "tlb", []kb.SectionPatch{patch}, model); !errors.As(err, &stale) || stale.Current["miss"] != 2 {
		t.Fatalf("stale patch: %v", err)
	}
	// Atomic: a good patch with a stale one writes nothing.
	good := kb.SectionPatch{Op: kb.PatchReplace, ID: "summary", Version: 1, HTML: replaceText(t, st, "tlb", "summary", "小さな", "とても小さな")}
	if _, err := st.ApplyPatches(ctx, u, "tlb", []kb.SectionPatch{good, patch}, model); !errors.As(err, &stale) {
		t.Fatalf("mixed patch: %v", err)
	}
	// Atomic: a page the checker rejects writes nothing.
	bad := kb.SectionPatch{Op: kb.PatchReplace, ID: "summary", Version: 1, HTML: `<section data-role="summary"><h2>概要</h2></section>`}
	if _, err := st.ApplyPatches(ctx, u, "tlb", []kb.SectionPatch{bad}, model); err == nil {
		t.Fatal("a section without id was accepted")
	}
	if p := must[*kb.Page](t)(st.Page(ctx, u, "tlb")); p.Version != 2 || strings.Contains(p.HTML, "とても") {
		t.Fatalf("a failed patch wrote: version %d", p.Version)
	}
	// Insert and delete in one patch set; a no-op replace keeps versions.
	same := kb.SectionPatch{Op: kb.PatchReplace, ID: "sources", Version: 1, HTML: must[*kb.Section](t)(st.GetSection(ctx, u, "tlb", "sources")).HTML}
	res = must[*kb.SaveResult](t)(st.ApplyPatches(ctx, u, "tlb", []kb.SectionPatch{
		{Op: kb.PatchInsert, After: "mechanism", HTML: `<section id="example" data-role="example"><h2>例</h2><p>5.16 サイクル．</p></section>`},
		{Op: kb.PatchDelete, ID: "miss", Version: 2}, same}, kb.Author{Kind: kb.ActorPerson}))
	slices.Sort(res.Changed)
	if res.Page.Version != 3 || !slices.Equal(res.Changed, []string{"example", "miss"}) || res.Sections["sources"] != 1 || res.Sections["example"] != 3 {
		t.Fatalf("insert/delete %+v", res)
	}
	secs := must[[]kb.Section](t)(st.Sections(ctx, u, "tlb"))
	var ids []string
	for _, s := range secs {
		ids = append(ids, s.ID)
	}
	if !slices.Equal(ids, []string{"summary", "checkpoints", "mechanism", "example", "sources"}) {
		t.Fatalf("order %v", ids)
	}
	// A no-op save writes no version.
	res = must[*kb.SaveResult](t)(st.ApplyPatches(ctx, u, "tlb", []kb.SectionPatch{{Op: kb.PatchReplace, ID: "sources", Version: 1,
		HTML: must[*kb.Section](t)(st.GetSection(ctx, u, "tlb", "sources")).HTML}}, model))
	if res.Page.Version != 3 || len(res.Changed) != 0 {
		t.Fatalf("no-op %+v", res)
	}
	vs := must[[]kb.PageVersion](t)(st.Versions(ctx, u, "tlb"))
	if len(vs) != 3 || vs[0].AuthorKind != kb.ActorPerson || vs[2].SessionID != "s1" {
		t.Fatalf("versions %+v", vs)
	}
	// Whole-page replace is guarded by the page version.
	if _, err := st.ReplacePage(ctx, u, "tlb", 2, pageHTML, kb.Author{Kind: kb.ActorPerson}); !errors.As(err, &stale) {
		t.Fatalf("stale replace: %v", err)
	}
	// Provenance in both directions.
	evs := must[[]kb.Event](t)(st.SectionEvents(ctx, u, "tlb", "miss"))
	if len(evs) != 3 || evs[0].Kind != kb.EventCreated || evs[1].Kind != kb.EventEdited {
		t.Fatalf("section events %+v", evs)
	}
	if evs := must[[]kb.Event](t)(st.SessionEvents(ctx, u, "s1")); len(evs) != 2 || evs[0].PageID != "tlb" {
		t.Fatalf("session events %+v", evs)
	}
	// Search: trigram and the two-character fallback.
	if hits := must[[]kb.SearchHit](t)(st.Search(ctx, u, "サイクル", 10)); len(hits) != 1 || hits[0].SectionID != "example" || hits[0].Lead == "" {
		t.Fatalf("search %+v", hits)
	}
	if hits := must[[]kb.SearchHit](t)(st.Search(ctx, u, "本文", 10)); len(hits) != 1 || hits[0].SectionID != "mechanism" {
		t.Fatalf("short search %+v", hits)
	}
	if ps := must[[]kb.Page](t)(st.Pages(ctx, u, "講義/CS6290")); len(ps) != 1 || ps[0].HTML != "" {
		t.Fatalf("pages by prefix %+v", ps)
	}
	if ps := must[[]kb.Page](t)(st.Pages(ctx, u, "講義/CS62")); len(ps) != 0 {
		t.Fatalf("a partial segment matched %+v", ps)
	}
}

func TestMarks(t *testing.T) {
	st := kbtest.Open(t)
	clock := time.UnixMilli(1000)
	st.Now = func() time.Time { return clock }
	must[*kb.SaveResult](t)(st.CreatePage(ctx, u, kb.NewPage{ID: "tlb", Path: "TLB", HTML: pageHTML}, kb.Author{Kind: kb.ActorPerson}))
	r := must[kb.MarkResult](t)(st.SetMarks(ctx, u, kb.Marks{
		Read:          []kb.ReadMark{{PageID: "tlb", SectionID: "summary", Version: 1, State: kb.StateRead, At: 500}},
		Understanding: []kb.Understanding{{ItemID: "tlb", Level: kb.Known, At: 500}},
		Positions:     []kb.ReadingPosition{{PageID: "tlb", SectionID: "mechanism", Offset: 0.5, At: 500}},
		Bookmarks:     []kb.Bookmark{{PageID: "tlb", SectionID: "miss", Active: true, At: 500}},
	}))
	if r.Applied != 4 || r.Stale != 0 {
		t.Fatalf("first batch %+v", r)
	}
	clock = time.UnixMilli(2000)
	// An older client write loses; a newer one wins.
	r = must[kb.MarkResult](t)(st.SetMarks(ctx, u, kb.Marks{
		Understanding: []kb.Understanding{{ItemID: "tlb", Level: kb.Unknown, At: 400}},
		Bookmarks:     []kb.Bookmark{{PageID: "tlb", SectionID: "miss", Active: false, At: 600}},
	}))
	if r.Applied != 1 || r.Stale != 1 {
		t.Fatalf("second batch %+v", r)
	}
	if lv := must[kb.Understanding](t)(st.ItemUnderstanding(ctx, u, "tlb")); lv.Level != kb.Known {
		t.Fatalf("older write won: %+v", lv)
	}
	if lv := must[kb.Understanding](t)(st.ItemUnderstanding(ctx, u, "other")); lv.Level != kb.Unrated {
		t.Fatalf("default %+v", lv)
	}
	if bs := must[[]kb.Bookmark](t)(st.Bookmarks(ctx, u)); len(bs) != 0 {
		t.Fatalf("removed bookmark listed %+v", bs)
	}
	var cursor int64
	var m *kb.Marks
	m, cursor, _ = st.MarksSince(ctx, u, 1500)
	if len(m.Bookmarks) != 1 || len(m.Understanding) != 0 || len(m.Read) != 0 || cursor != 2000 {
		t.Fatalf("since 1500: %+v cursor %d", m, cursor)
	}
	if m, _, _ = st.MarksSince(ctx, u, 0); len(m.Read) != 1 || len(m.Understanding) != 1 || len(m.Positions) != 1 {
		t.Fatalf("since 0: %+v", m)
	}
	unread := must[[]string](t)(st.UnreadSections(ctx, u, "tlb"))
	if slices.Contains(unread, "summary") || !slices.Contains(unread, "checkpoints") {
		t.Fatalf("unread %v", unread)
	}
	// A change to the summary makes it unread again.
	patch := kb.SectionPatch{Op: kb.PatchReplace, ID: "summary", Version: 1, HTML: replaceText(t, st, "tlb", "summary", "小さな", "小さく速い")}
	must[*kb.SaveResult](t)(st.ApplyPatches(ctx, u, "tlb", []kb.SectionPatch{patch}, kb.Author{Kind: kb.ActorModel, Model: "m"}))
	if unread := must[[]string](t)(st.UnreadSections(ctx, u, "tlb")); !slices.Contains(unread, "summary") {
		t.Fatalf("changed section still read %v", unread)
	}
	if _, err := st.SetMarks(ctx, u, kb.Marks{Understanding: []kb.Understanding{{ItemID: "x", Level: "maybe", At: 1}}}); err == nil {
		t.Fatal("bad level accepted")
	}
}

func TestLabels(t *testing.T) {
	st := kbtest.Open(t)
	items(t, st, u, "root", "health", "sleep", "deep", "work")
	must[*kb.Map](t)(st.CreateMap(ctx, u, kb.Map{ID: "life", TitleJa: "生活"}))
	for _, sp := range []kb.PlacementSpec{{ItemID: "root"}, {ItemID: "health", Parent: "root"}, {ItemID: "sleep", Parent: "health"},
		{ItemID: "deep", Parent: "sleep"}, {ItemID: "work", Parent: "root"}} {
		must[*kb.Placement](t)(st.InsertPlacement(ctx, u, "life", sp, -1))
	}
	ok(t, st.SetBranchLabel(ctx, u, "life", "health", kb.LabelAsk))
	ok(t, st.SetBranchLabel(ctx, u, "life", "deep", kb.LabelNormal)) // cannot loosen
	ok(t, st.SetBranchLabel(ctx, u, "life", "sleep", kb.LabelNever))
	for item, want := range map[string]string{"deep": kb.LabelNever, "health": kb.LabelAsk, "work": kb.LabelNormal} {
		if l, _, err := st.EffectiveBranchLabel(ctx, u, "life", item); err != nil || l != want {
			t.Errorf("%s: %s %v, want %s", item, l, err, want)
		}
	}
	html := strings.Replace(pageHTML, `data-item="tlb"`, `data-item="work"`, 1)
	html = strings.Replace(html, `data-item="tlb-miss"`, `data-item="deep"`, 1)
	must[*kb.SaveResult](t)(st.CreatePage(ctx, u, kb.NewPage{ID: "p", Path: "p", HTML: html}, kb.Author{Kind: kb.ActorPerson}))
	if l, reason, _ := st.EffectivePageLabel(ctx, u, "p"); l != kb.LabelNever || !strings.Contains(reason, "sleep") {
		t.Fatalf("page label %s (%s)", l, reason)
	}
	if l, _ := st.TypeLabel(ctx, u, "stay"); l != kb.LabelAsk {
		t.Fatalf("stay default %s", l)
	}
	if l, _ := st.TypeLabel(ctx, u, "chat_digest"); l != kb.LabelNormal {
		t.Fatalf("chat_digest default %s", l)
	}
	ok(t, st.SetTypeLabel(ctx, u, "stay", kb.LabelNever))
	if l, _ := st.TypeLabel(ctx, u, "stay"); l != kb.LabelNever {
		t.Fatalf("stay stored %s", l)
	}
	sc := must[kb.SessionScope](t)(st.SessionScope(ctx, u, "s1"))
	if sc.Scope != kb.ScopeNormal {
		t.Fatalf("default scope %+v", sc)
	}
	ok(t, st.SetSessionScope(ctx, u, kb.SessionScope{SessionID: "s1", Scope: kb.ScopeRestricted, Maps: []string{"life"}}))
	if sc := must[kb.SessionScope](t)(st.SessionScope(ctx, u, "s1")); sc.Scope != kb.ScopeRestricted || !slices.Equal(sc.Maps, []string{"life"}) {
		t.Fatalf("scope %+v", sc)
	}
	ok(t, st.SetProviderRule(ctx, u, kb.ProviderRule{Provider: "vllm", SubjectKind: "record_type", Subject: "weight", Effect: kb.LabelNever}))
	if rs := must[[]kb.ProviderRule](t)(st.ProviderRules(ctx, u, "vllm")); len(rs) != 1 {
		t.Fatalf("rules %+v", rs)
	}
}

func TestUserIsolation(t *testing.T) {
	st := kbtest.WithFixtures(t)
	const other = "user-2"
	if _, err := st.Page(ctx, other, "tlb"); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("another user's page: %v", err)
	}
	if ms := must[[]kb.Map](t)(st.Maps(ctx, other)); len(ms) != 0 {
		t.Fatalf("another user's maps %v", ms)
	}
	if hits := must[[]kb.SearchHit](t)(st.Search(ctx, other, "TLB", 10)); len(hits) != 0 {
		t.Fatalf("search leaked %v", hits)
	}
	// The same ids are free for another user.
	items(t, st, other, "vm-tlb")
	must[*kb.SaveResult](t)(st.CreatePage(ctx, other, kb.NewPage{ID: "tlb", Path: "講義/CS6290/仮想記憶/TLB", HTML: pageHTML}, kb.Author{Kind: kb.ActorPerson}))
	if _, err := st.ApplyPatches(ctx, other, "tlb", []kb.SectionPatch{{Op: kb.PatchDelete, ID: "lookup", Version: 1}}, kb.Author{Kind: kb.ActorPerson}); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("patched another user's section: %v", err)
	}
	if m, _, _ := st.MarksSince(ctx, other, 0); len(m.Understanding) != 0 {
		t.Fatalf("marks leaked %d", len(m.Understanding))
	}
	if c := must[*kb.MapCounts](t)(st.Counts(ctx, u, "ca")); c.All.Total != 155 {
		t.Fatalf("own counts %+v", c.All)
	}
	if _, err := st.Counts(ctx, other, "ca"); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("another user's map counts: %v", err)
	}
}

func TestFixturesAndAggregates(t *testing.T) {
	st := kbtest.WithFixtures(t)
	ms := must[[]kb.Map](t)(st.Maps(ctx, u))
	if len(ms) != 2 || ms[0].RootItem != "ca" || ms[1].RootItem != "os" || ms[0].Hues["vm"] != 290 {
		t.Fatalf("maps %+v", ms)
	}
	tree := must[*kb.MapTree](t)(st.Tree(ctx, u, "os"))
	if len(tree.Placements) != 30 || len(tree.Links) != 6 {
		t.Fatalf("os tree %d placements %d links", len(tree.Placements), len(tree.Links))
	}
	// The mock-up's session-1 insertion after bp-nottaken keeps its place.
	kids := children(t, st, "ca", "bp-dir")
	if i := slices.Index(kids, "bp-nottaken"); i < 0 || i+1 >= len(kids) || kids[i+1] != "bp-1bit" {
		t.Fatalf("insertion order lost: %v", kids)
	}
	shared := must[[]kb.ItemMaps](t)(st.ItemsOnMaps(ctx, u, 2))
	if len(shared) != 12 {
		t.Fatalf("shared items %d, want 12", len(shared))
	}
	none := must[[]kb.Item](t)(st.ItemsWithoutPage(ctx, u))
	if len(none) == 0 || slices.ContainsFunc(none, func(it kb.Item) bool { return it.ID == "vm-tlb" }) {
		t.Fatalf("items without page: %d", len(none))
	}
	if ps := must[[]kb.Page](t)(st.PagesOnNoMap(ctx, u)); len(ps) != 0 {
		t.Fatalf("pages on no map %+v", ps)
	}
	rel := must[[]kb.ItemRelations](t)(st.ItemsByRelations(ctx, u, 5))
	if len(rel) != 5 || rel[0].Total < rel[4].Total {
		t.Fatalf("relations %+v", rel)
	}
	c := must[*kb.MapCounts](t)(st.Counts(ctx, u, "os"))
	if c.All.Total != 30 || c.All.Known+c.All.Vague+c.All.Other != 30 || c.Regions["os-paging"].Total == 0 || c.All.Unread == 0 {
		t.Fatalf("counts %+v", c)
	}
	evs := must[[]kb.Event](t)(st.PageEvents(ctx, u, "tlb"))
	if len(evs) != 6 || evs[0].Kind != kb.EventCreated || evs[0].Model != "Claude Opus" || len(evs[0].Sections) < 10 {
		t.Fatalf("tlb provenance %+v", evs)
	}
	if ss := must[[]kb.SessionInfo](t)(st.SessionsUnder(ctx, u, "講義/CS6290/仮想記憶")); len(ss) != 5 || ss[0].SessionID != "s-1125a" {
		t.Fatalf("sessions under %+v", ss)
	}
	if evs := must[[]kb.Event](t)(st.MapEvents(ctx, u, "os")); len(evs) != 1 {
		t.Fatalf("map events %+v", evs)
	}
}

// An import authors with its own kind: no model, no provider, sections unread.
func TestImportAuthor(t *testing.T) {
	st := kbtest.Open(t)
	ok(t, st.PutSession(ctx, u, kb.SessionInfo{SessionID: "import-1", Source: kb.SourceImport, Title: "取り込み: vault", ActorKind: kb.ActorImport}))
	imp := kb.Author{Kind: kb.ActorImport, SessionID: "import-1", Summary: "import: notes/tlb.md"}
	must[*kb.SaveResult](t)(st.CreatePage(ctx, u, kb.NewPage{ID: "tlb", Path: "講義/CS6290/TLB", HTML: pageHTML}, imp))
	vs := must[[]kb.PageVersion](t)(st.Versions(ctx, u, "tlb"))
	if len(vs) != 1 || vs[0].AuthorKind != kb.ActorImport || vs[0].Model != "" || vs[0].SessionID != "import-1" {
		t.Fatalf("versions %+v", vs)
	}
	evs := must[[]kb.Event](t)(st.PageEvents(ctx, u, "tlb"))
	if len(evs) != 1 || evs[0].Kind != kb.EventCreated || evs[0].ActorKind != kb.ActorImport || evs[0].Model != "" {
		t.Fatalf("events %+v", evs)
	}
	if un := must[[]string](t)(st.UnreadSections(ctx, u, "tlb")); len(un) == 0 {
		t.Error("imported sections start read")
	}
	if _, err := st.CreatePage(ctx, u, kb.NewPage{ID: "x", Path: "x/x", HTML: pageHTML}, kb.Author{Kind: kb.ActorImport, Model: "import"}); err == nil {
		t.Error("an import author with a model was accepted")
	}
	if err := st.PutSession(ctx, u, kb.SessionInfo{SessionID: "import-2", ActorKind: kb.ActorImport, Provider: "anthropic"}); err == nil {
		t.Error("an import session with a provider was accepted")
	}
	if _, err := st.AppendEvent(ctx, u, kb.Event{PageID: "tlb", Kind: kb.EventRead, ActorKind: "robot"}); err == nil {
		t.Error("an unknown actor kind was accepted")
	}
}

// TestSearchSnippetsByName: a page is found by its id, path or item label, ahead of
// body hits and without a section; a prefix narrows both kinds.
func TestSearchSnippetsByName(t *testing.T) {
	st := kbtest.Open(t)
	_ = must[*kb.Item](t)(st.CreateItem(ctx, u, kb.Item{ID: "tlb", Ja: "変換索引バッファ", En: "translation buffer"}))
	model := kb.Author{Kind: kb.ActorModel, Model: "claude", SessionID: "s1"}
	must[*kb.SaveResult](t)(st.CreatePage(ctx, u, kb.NewPage{ID: "tlb", Path: "講義/CS6290/TLB", HTML: pageHTML}, model))
	must[*kb.SaveResult](t)(st.CreatePage(ctx, u, kb.NewPage{ID: "notes", Path: "メモ/本文", Title: "覚え書き",
		HTML: strings.Replace(pageHTML, ` data-item="tlb"`, "", 1)}, model))
	for _, q := range []string{"変換索引", "translation buffer", "cs6290"} {
		hits := must[[]kb.SnippetHit](t)(st.SearchSnippets(ctx, u, q, "", 10))
		if len(hits) == 0 || hits[0].PageID != "tlb" || hits[0].SectionID != "" || hits[0].Heading != "TLB" || hits[0].Snippet != "" {
			t.Errorf("%q: %+v", q, hits)
		}
	}
	// "本文" is the notes page's path and a section text of both pages: the name hit leads.
	hits := must[[]kb.SnippetHit](t)(st.SearchSnippets(ctx, u, "本文", "", 10))
	if len(hits) != 3 || hits[0].PageID != "notes" || hits[0].SectionID != "" || hits[1].SectionID != "mechanism" {
		t.Errorf("ranking %+v", hits)
	}
	if hits := must[[]kb.SnippetHit](t)(st.SearchSnippets(ctx, u, "本文", "講義", 10)); len(hits) != 1 || hits[0].PageID != "tlb" {
		t.Errorf("prefix %+v", hits)
	}
}
