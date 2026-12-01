package hub

import (
	"context"
	"strconv"
	"testing"

	"github.com/kinginu/mado/internal/kb"
)

// M30 K0: the knowledge base's items, marks and aggregation routes, and the stubs
// (DESIGN §33.11).

func newKBHub(t *testing.T) (*chatHub, string) {
	t.Helper()
	x := newChatHub(t)
	var me struct{ Sub string }
	x.getJSON(t, "/api/me", &me)
	if err := kb.LoadFixtures(context.Background(), x.store.KBStore(), me.Sub, nil); err != nil {
		t.Fatal(err)
	}
	return x, me.Sub
}

func TestKBItemsRoutes(t *testing.T) {
	x, _ := newKBHub(t)
	var list struct{ Items []kb.Item }
	if st := x.getJSON(t, "/api/kb/items?q=TLB", &list); st != 200 || len(list.Items) == 0 {
		t.Fatalf("items %d %d", st, len(list.Items))
	}
	var one struct {
		Item          kb.Item
		Placements    []kb.Placement
		Links         []kb.ItemLink
		Understanding kb.Understanding
	}
	if st := x.getJSON(t, "/api/kb/items/vm-tlb", &one); st != 200 || len(one.Placements) != 2 || len(one.Links) == 0 || one.Understanding.Level == "" {
		t.Fatalf("item %d %+v", st, one)
	}
	if st := x.do(t, "POST", "/api/kb/items", map[string]any{"id": "new-item", "ja": "新しい項目"}, nil); st != 201 {
		t.Fatalf("create %d", st)
	}
	if st := x.do(t, "POST", "/api/kb/items", map[string]any{"id": "new-item", "ja": "again"}, nil); st != 409 {
		t.Fatalf("duplicate %d", st)
	}
	if st := x.do(t, "POST", "/api/kb/items", map[string]any{"id": "Bad Id", "ja": "x"}, nil); st != 400 {
		t.Fatalf("bad id %d", st)
	}
	var it kb.Item
	if st := x.do(t, "PATCH", "/api/kb/items/new-item", map[string]any{"en": "New item"}, &it); st != 200 || it.Ja != "新しい項目" || it.En != "New item" {
		t.Fatalf("patch %d %+v", st, it)
	}
	if st := x.do(t, "DELETE", "/api/kb/items/vm-tlb", nil, nil); st != 409 {
		t.Fatalf("delete placed item %d", st)
	}
	if st := x.do(t, "DELETE", "/api/kb/items/new-item", nil, nil); st != 204 {
		t.Fatalf("delete %d", st)
	}
	if st := x.getJSON(t, "/api/kb/items/new-item", nil); st != 404 {
		t.Fatalf("deleted item %d", st)
	}
}

func TestKBMarksRoutes(t *testing.T) {
	x, _ := newKBHub(t)
	var got struct {
		Marks  kb.Marks
		Cursor int64
	}
	if st := x.getJSON(t, "/api/kb/marks", &got); st != 200 || len(got.Marks.Understanding) != 173 || got.Cursor == 0 {
		t.Fatalf("marks %d %d", st, len(got.Marks.Understanding))
	}
	cursor := got.Cursor
	var res kb.MarkResult
	body := map[string]any{
		"read":          []map[string]any{{"page_id": "tlb", "section_id": "summary", "version": 1, "state": "read", "at": 2_000_000_000_000}},
		"understanding": []map[string]any{{"item_id": "vm-tlb", "level": "vague", "at": 1}}, // older than the fixture's
		"bookmarks":     []map[string]any{{"page_id": "tlb", "section_id": "lookup", "active": true, "at": 2_000_000_000_000}},
	}
	if st := x.do(t, "POST", "/api/kb/marks", body, &res); st != 200 || res.Applied != 2 || res.Stale != 1 {
		t.Fatalf("set %d %+v", st, res)
	}
	got = struct {
		Marks  kb.Marks
		Cursor int64
	}{}
	if st := x.getJSON(t, "/api/kb/marks?since="+strconv.FormatInt(cursor, 10), &got); st != 200 || len(got.Marks.Read) != 1 || len(got.Marks.Bookmarks) != 1 || len(got.Marks.Understanding) != 0 {
		t.Fatalf("since %d %+v", st, got.Marks)
	}
	var page struct {
		Marks  kb.Marks
		Unread []string
	}
	if st := x.getJSON(t, "/api/kb/marks/pages/tlb", &page); st != 200 || len(page.Marks.Read) != 1 || len(page.Unread) == 0 {
		t.Fatalf("page marks %d %+v", st, page)
	}
	for _, u := range page.Unread {
		if u == "summary" {
			t.Fatal("summary still unread")
		}
	}
	var bs struct{ Bookmarks []kb.Bookmark }
	if st := x.getJSON(t, "/api/kb/bookmarks", &bs); st != 200 || len(bs.Bookmarks) != 1 {
		t.Fatalf("bookmarks %d %+v", st, bs)
	}
	if st := x.do(t, "POST", "/api/kb/marks", map[string]any{"understanding": []map[string]any{{"item_id": "x", "level": "maybe", "at": 1}}}, nil); st != 400 {
		t.Fatalf("bad level %d", st)
	}
	if st := x.getJSON(t, "/api/kb/marks/pages/nope", nil); st != 404 {
		t.Fatalf("missing page %d", st)
	}
}

func TestKBAggregateRoutes(t *testing.T) {
	x, _ := newKBHub(t)
	var shared struct{ Items []kb.ItemMaps }
	if st := x.getJSON(t, "/api/kb/aggregate/shared", &shared); st != 200 || len(shared.Items) != 12 {
		t.Fatalf("shared %d %d", st, len(shared.Items))
	}
	var none struct{ Items []kb.Item }
	if st := x.getJSON(t, "/api/kb/aggregate/no-page", &none); st != 200 || len(none.Items) == 0 {
		t.Fatalf("no page %d", st)
	}
	var nomap struct{ Pages []kb.Page }
	if st := x.getJSON(t, "/api/kb/aggregate/no-map", &nomap); st != 200 || nomap.Pages == nil {
		t.Fatalf("no map %d", st)
	}
	var rel struct{ Items []kb.ItemRelations }
	if st := x.getJSON(t, "/api/kb/aggregate/relations?limit=3", &rel); st != 200 || len(rel.Items) != 3 {
		t.Fatalf("relations %d %d", st, len(rel.Items))
	}
	var counts struct {
		Counts kb.MapCounts
		Nodes  []kb.NodeState
	}
	if st := x.getJSON(t, "/api/kb/aggregate/maps/os", &counts); st != 200 || counts.Counts.All.Total != 30 || len(counts.Nodes) != 30 {
		t.Fatalf("map counts %d %+v", st, counts.Counts)
	}
	if st := x.getJSON(t, "/api/kb/aggregate/maps/nope", nil); st != 404 {
		t.Fatalf("missing map %d", st)
	}
}

func TestKBShell(t *testing.T) {
	x, _ := newKBHub(t)
	for _, p := range []string{"/kb", "/kb/pages/tlb", "/kb/maps/ca", "/kb/reading", "/kb/links", "/kb/sessions/s-1", "/kb/access"} {
		resp, err := x.c.Get(x.srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("X-Mado-Shell") == "" {
			t.Errorf("shell %s: %d", p, resp.StatusCode)
		}
	}
}
