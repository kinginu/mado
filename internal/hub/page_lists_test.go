package hub

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/toolname"
)

// Page lists with header properties and header edits through the tools (DESIGN §41.6).

// listHTML is a note page that embeds a page list.
func listHTML(title, ref string) string {
	return `<article data-type="note">
<header><h1>` + title + `</h1></header>
<section id="summary" data-role="summary"><h2>概要</h2><p>子の一覧．</p></section>
<section id="body" data-role="part"><h2>一覧</h2>
<figure><div data-pages="` + ref + `"></div><figcaption>子ページ</figcaption></figure>
</section>
</article>`
}

func TestPageListsAndHeaderTools(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	x.project(t, "alpha", "Projects/alpha/alpha", "進行中", "a")
	for i, st := range []string{"完了", "中断", "進行中", "計画", "保留"} {
		id := fmt.Sprintf("c%d", i+1)
		x.project(t, id, "Projects/alpha/"+id+"/"+id, st, "子 "+id)
	}
	if c := x.do(t, "POST", "/api/kb/pages", map[string]any{"id": "alpha-list", "path": "Projects/alpha/一覧",
		"html": listHTML("一覧", ".?type=project&amp;recursive=1&amp;sort=status&amp;cols=title,status,folder")}, nil); c != 201 {
		t.Fatalf("list page %d", c)
	}
	if c := x.do(t, "POST", "/api/kb/pages", map[string]any{"id": "bad-list", "path": "Projects/alpha/bad",
		"html": listHTML("bad", ".?sort=nope")}, nil); c == 201 {
		t.Fatal("a bad page list reference saved")
	}

	// the pages list carries the properties; the backfill restores a lost index
	var pl struct{ Pages []kb.Page }
	x.getJSON(t, "/api/kb/pages?prefix=Projects/alpha", &pl)
	props := map[string]string{}
	for _, p := range pl.Pages {
		props[p.ID] = p.Props["状態"]
	}
	if props["c1"] != "完了" || props["alpha"] != "進行中" || props["alpha-list"] != "" {
		t.Fatalf("props %v", props)
	}
	if _, err := x.store.db.Exec(`DELETE FROM kb_refs WHERE kind='property'`); err != nil {
		t.Fatal(err)
	}
	if n, err := x.h.kb.store.BackfillPropertyRefs(ctx); err != nil || n < 6 {
		t.Fatalf("backfill %d %v", n, err)
	}
	if n, _ := x.h.kb.store.BackfillPropertyRefs(ctx); n != 0 {
		t.Fatalf("second backfill %d", n)
	}

	// the person's embed: sorted by status, the page itself left out
	var recs struct{ Records map[string]kb.PageList }
	x.getJSON(t, "/api/kb/pages/alpha-list/records", &recs)
	l := recs.Records["pages:.?type=project&recursive=1&sort=status&cols=title,status,folder"]
	var order []string
	for _, r := range l.Rows {
		order = append(order, r.ID)
	}
	if l.Folder != "Projects/alpha" || l.Total != 6 || strings.Join(order, " ") != "c2 c5 c1 c4 alpha c3" {
		t.Fatalf("list %+v (%v)", l, order)
	}

	// the model's reader view: a never page is absent, an ask page shows its title only
	x.mustDo(t, "PATCH", "/api/kb/pages/c1/meta", map[string]any{"label": "never"}, nil, 200)
	x.mustDo(t, "PATCH", "/api/kb/pages/c2/meta", map[string]any{"label": "ask"}, nil, 200)
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription"})
	read := x.ok(t, sid, toolname.Read, `{"handle":"page:alpha-list"}`, "[ページ一覧: 子ページ]", "| ページ | 状態 | フォルダ |",
		"| c4 (page:c4) | 計画 | c4 |", "| c3 (page:c3) | 進行中 | c3 |\n| c2 (page:c2) [ask] |  |  |\n（5 件）")
	if strings.Contains(read, "page:c1") {
		t.Fatalf("a never page is listed:\n%s", read)
	}

	// header properties through page_write: on create and as a header-only version
	x.ok(t, sid, toolname.PageWrite, jsonArgs(map[string]any{"op": "create", "page": "c6", "type": "project", "path": "Projects/alpha/c6/c6",
		"title": "c6", "summary": "new", "props": map[string]any{"状態": "計画", "期間": "2026-12"}, "basis": "hypothesis"}), "created page c6 v1")
	p, _ := x.h.kb.store.Page(ctx, "local", "c6")
	if hp := kb.HeaderProps(p.HTML); hp["状態"] != "計画" || hp["期間"] != "2026-12" || !strings.Contains(p.HTML, `data-basis="hypothesis"`) {
		t.Fatalf("created header %v\n%s", hp, p.HTML)
	}
	x.fails(t, sid, toolname.PageWrite, `{"op":"header","page":"c6","props":{"章":"1"}}`, `"章" is not a property of the type project`)
	x.ok(t, sid, toolname.PageWrite, `{"op":"header","page":"c6","summary":"started","title":"c6 改","props":{"状態":"進行中","期間":""},"basis":""}`,
		"saved page c6 v2", "changed: header")
	p, _ = x.h.kb.store.Page(ctx, "local", "c6")
	vs, _ := x.h.kb.store.Versions(ctx, "local", "c6")
	if hp := kb.HeaderProps(p.HTML); p.Title != "c6 改" || hp["状態"] != "進行中" || hp["期間"] != "" || strings.Contains(p.HTML, "data-basis") ||
		len(vs) != 2 || vs[0].Summary != "started" {
		t.Fatalf("header edit %+v %v\n%s", vs, hp, p.HTML)
	}
	x.getJSON(t, "/api/kb/pages?prefix=Projects/alpha/c6", &pl)
	if len(pl.Pages) != 1 || pl.Pages[0].Props["状態"] != "進行中" {
		t.Fatalf("index after the edit %+v", pl.Pages)
	}
	x.ok(t, sid, toolname.PageWrite, `{"op":"header","page":"c6","props":{"状態":"進行中"}}`, "changed: nothing")
}

// record_query keeps the project filter without other filters; listing every type of a
// project includes its attempts and other project records, not only work items.
func TestRecordQueryProjectFilter(t *testing.T) {
	x := workHub(t)
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "beta", "path": "Projects/beta/beta", "html": projectHTML("beta", "進行中", "b")}, nil, 201)
	var first int64
	for i := 0; i < 7; i++ {
		if id := x.workItem(t, "task", fmt.Sprintf("a%d", i)); i == 0 {
			first = id
		}
	}
	x.mustDo(t, "POST", "/api/records", map[string]any{"type": "attempt", "project": "alpha",
		"data": map[string]any{"item": first, "approach": "try", "status": "ongoing"}}, nil, 201)
	for i := 0; i < 4; i++ {
		x.mustDo(t, "POST", "/api/records", map[string]any{"type": "work", "project": "beta",
			"data": map[string]any{"kind": "task", "title": fmt.Sprintf("b%d", i), "status": "active"}}, nil, 201)
	}
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	count := func(args string) int {
		r := x.relay(t, sid, "q"+args, toolname.RecordQuery, args)
		if r.IsError {
			t.Fatalf("%s: %s", args, r.Content)
		}
		if n := 0; strings.HasPrefix(r.Content, "records ") {
			fmt.Sscanf(r.Content, "records %d", &n)
			return n
		}
		return strings.Count(r.Content, "record:")
	}
	if n := count(`{"type":"work","project":"alpha"}`); n != 7 {
		t.Errorf("work of alpha: %d", n)
	}
	if n := count(`{"project":"alpha"}`); n != 8 { // the attempt too
		t.Errorf("every type of alpha: %d", n)
	}
	if n := count(`{"project":"beta"}`); n != 4 {
		t.Errorf("every type of beta: %d", n)
	}
	if n := count(`{"type":"work"}`); n != 11 { // a session without a project: every project
		t.Errorf("work without a project: %d", n)
	}
	if n := count(`{"type":"work","project":"*"}`); n != 11 {
		t.Errorf("work of every project: %d", n)
	}
	var v struct{ Projects []projectView }
	x.getJSON(t, "/api/kb/projects", &v)
	for _, p := range v.Projects {
		if want := map[string]int{"alpha": 7, "beta": 4}[p.ID]; p.OpenWork != want {
			t.Errorf("open work of %s: %d", p.ID, p.OpenWork)
		}
	}
}
