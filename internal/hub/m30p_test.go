package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/kb"
)

// M30 pages-backend: the save pipeline through the routes (DESIGN §33.3, §33.11).

type saveRes struct {
	Page     kb.Page
	Sections map[string]int64
	Changed  []string
	Warnings []kb.Problem
	Error    string
	Current  map[string]int64
	Problems []kb.Problem
}

func fixtureHTML(t *testing.T, id string) string {
	t.Helper()
	fx, err := kb.Fixtures()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range fx.Pages {
		if p.ID == id {
			return p.HTML
		}
	}
	t.Fatalf("no fixture %s", id)
	return ""
}

// newPagesHub is the fixture hub with a copy of the TLB page saved through the route.
func newPagesHub(t *testing.T) (*chatHub, string) {
	t.Helper()
	x, sub := newKBHub(t)
	var res saveRes
	if st := x.do(t, "POST", "/api/kb/pages", map[string]any{"id": "tlb2", "path": "講義/CS6290/仮想記憶/TLB の写し",
		"html": fixtureHTML(t, "tlb")}, &res); st != 201 {
		t.Fatalf("create %d %+v", st, res)
	}
	return x, sub
}

func (x *chatHub) section(t *testing.T, page, id string) kb.Section {
	t.Helper()
	var s kb.Section
	if st := x.getJSON(t, "/api/kb/pages/"+page+"/sections/"+id, &s); st != 200 {
		t.Fatalf("section %s#%s: %d", page, id, st)
	}
	return s
}

func TestKBPageCreate(t *testing.T) {
	x, _ := newPagesHub(t)
	// from a type's skeleton
	var res saveRes
	if st := x.do(t, "POST", "/api/kb/pages", map[string]any{"id": "new-page", "path": "計画/知識ベース", "type": "project", "item": "vm-tlb"}, &res); st != 201 {
		t.Fatalf("skeleton %d %+v", st, res)
	}
	if res.Page.Title != "知識ベース" || res.Page.Type != "project" || res.Page.Version != 1 || len(res.Sections) != 3 || len(res.Warnings) != 3 {
		t.Errorf("skeleton result %+v", res)
	}
	for _, c := range []struct {
		body map[string]any
		want int
	}{
		{map[string]any{"id": "x1", "path": "a/b", "type": "essay"}, 400},
		{map[string]any{"id": "Bad", "path": "a/c", "type": "note"}, 400},
		{map[string]any{"id": "new-page", "path": "a/d", "type": "note"}, 409},
		{map[string]any{"id": "x2", "path": "計画/知識ベース", "type": "note"}, 409},
		{map[string]any{"id": "x3", "path": "a/e", "html": "<article><p>x</p></article>"}, 422},
	} {
		if st := x.do(t, "POST", "/api/kb/pages", c.body, &res); st != c.want {
			t.Errorf("%v: %d", c.body, st)
		}
	}
	// a rejected page reports positions and codes, and nothing is written
	bad := strings.Replace(fixtureHTML(t, "tlb"), "<h2>定義</h2>", `<h2>定義</h2><p onclick="x">a</p>`, 1)
	var rej saveRes
	if st := x.do(t, "POST", "/api/kb/pages", map[string]any{"id": "bad", "path": "a/bad", "html": bad}, &rej); st != 422 ||
		len(rej.Problems) != 1 || rej.Problems[0].Code != "event-attribute" || rej.Problems[0].Line != 28 || rej.Problems[0].Col != 14 {
		t.Errorf("rejected %d %+v", st, rej.Problems)
	}
	if st := x.getJSON(t, "/api/kb/pages/bad", nil); st != 404 {
		t.Errorf("rejected page stored: %d", st)
	}
	// unknown items are refused, the page's own items resolve
	unk := strings.Replace(fixtureHTML(t, "tlb"), `href="item:c-fa"`, `href="item:no-such-item"`, 1)
	if st := x.do(t, "POST", "/api/kb/pages", map[string]any{"id": "unk", "path": "a/unk", "html": unk}, &rej); st != 422 || rej.Problems[0].Code != "link-item-unknown" {
		t.Errorf("unknown item %d %+v", st, rej.Problems)
	}
	// list, folders, page types
	var list struct{ Pages []kb.Page }
	if st := x.getJSON(t, "/api/kb/pages?prefix=講義/CS6290/仮想記憶", &list); st != 200 || len(list.Pages) != 2 || list.Pages[0].HTML != "" {
		t.Errorf("list %d %+v", st, list.Pages)
	}
	var folders struct{ Folders []kb.Folder }
	x.getJSON(t, "/api/kb/folders", &folders)
	byPath := map[string]kb.Folder{}
	for _, f := range folders.Folders {
		byPath[f.Path] = f
	}
	if f := byPath["講義/CS6290"]; f.Total != 5 || f.Pages != 0 || f.Parent != "講義" || f.Name != "CS6290" {
		t.Errorf("folders %+v", folders.Folders)
	}
	if f := byPath["講義/CS6290/仮想記憶"]; f.Pages != 2 {
		t.Errorf("folder %+v", f)
	}
	var types struct {
		Types []struct {
			Name     string
			Title    string
			Roles    map[string]string
			Skeleton []kb.SkeletonEntry
			HTML     string
		}
	}
	x.getJSON(t, "/api/kb/page-types", &types)
	if len(types.Types) != 6 || types.Types[1].Name != "concept" || types.Types[1].Roles["definition"] != "定義" ||
		!strings.Contains(types.Types[1].HTML, `<section id="summary" data-role="summary">`) || len(types.Types[5].Skeleton) != 10 {
		t.Errorf("types %+v", types.Types)
	}
}

func TestKBPageView(t *testing.T) {
	x, _ := newPagesHub(t)
	var pv struct {
		Page        kb.Page
		Sections    []kb.Section
		Links       []kb.ItemLink
		Refs        []kb.Ref
		Attachments []kb.Attachment
		Label       map[string]string
		Items       []kb.Item
		Placements  []kb.Placement
	}
	if st := x.getJSON(t, "/api/kb/pages/tlb2", &pv); st != 200 {
		t.Fatal(st)
	}
	if !strings.HasPrefix(pv.Page.HTML, "<article") || len(pv.Sections) != 13 || pv.Label["effective"] != "normal" ||
		len(pv.Items) != 4 || len(pv.Placements) < 4 || len(pv.Links) != 4 || pv.Attachments == nil {
		t.Errorf("page view %d sections, %d items, %d placements, %d links, label %v", len(pv.Sections), len(pv.Items), len(pv.Placements), len(pv.Links), pv.Label)
	}
	s := x.section(t, "tlb2", "tlb-miss")
	if s.Version != 1 || !strings.HasPrefix(s.HTML, `<section id="tlb-miss"`) || !strings.Contains(s.Text, "ページテーブルウォーク") {
		t.Errorf("section %+v", s)
	}
	if st := x.getJSON(t, "/api/kb/pages/tlb2/sections/nope", nil); st != 404 {
		t.Errorf("unknown section %d", st)
	}
	var rd struct {
		Text       string
		NextCursor int `json:"next_cursor"`
	}
	x.getJSON(t, "/api/kb/pages/tlb2/reader", &rd)
	if !strings.HasPrefix(rd.Text, "# TLB {#tlb2}\n種類: 概念 | 項目: item:vm-tlb | 章: 13\n") || rd.NextCursor != 0 {
		t.Errorf("reader %q %d", rd.Text[:80], rd.NextCursor)
	}
	x.getJSON(t, "/api/kb/pages/tlb2/reader?section=tlb-miss&versions=1", &rd)
	if !strings.HasPrefix(rd.Text, "### TLB ミス {#tlb-miss role=part item=vm-tlb-miss v=1}") {
		t.Errorf("section reader %q", rd.Text)
	}
	x.getJSON(t, "/api/kb/pages/tlb2/reader?max=1000", &rd)
	if rd.NextCursor == 0 || !strings.Contains(rd.Text, "[続き cursor=") {
		t.Errorf("paginated %d", rd.NextCursor)
	}
	next := rd.NextCursor
	x.getJSON(t, "/api/kb/pages/tlb2/reader?max=1000&cursor="+strconv.Itoa(next), &rd)
	if strings.HasPrefix(rd.Text, "# TLB") || rd.NextCursor <= next {
		t.Errorf("second part %q", rd.Text[:40])
	}
	if st := x.getJSON(t, "/api/kb/pages/tlb2/reader?cursor=x", nil); st != 400 {
		t.Errorf("bad cursor %d", st)
	}
	// the live checker answers without saving
	var ck struct {
		OK       bool
		Problems []kb.Problem
		HTML     string
	}
	x.do(t, "POST", "/api/kb/check", map[string]any{"html": fixtureHTML(t, "tomasulo"), "page": "tomasulo"}, &ck)
	if !ck.OK || len(ck.Problems) != 0 || !strings.HasPrefix(ck.HTML, "<article") {
		t.Errorf("check %+v", ck.Problems)
	}
	x.do(t, "POST", "/api/kb/check", map[string]any{"html": "<article data-type=\"concept\"><p>x</p></article>"}, &ck)
	if ck.OK || len(ck.Problems) == 0 {
		t.Error("check of a broken page")
	}
}

func TestKBPatchPipeline(t *testing.T) {
	x, sub := newPagesHub(t)
	newWhy := `<section id="why" data-role="why">
  <h2>背景</h2>
  <p>書き換えた背景．</p>
</section>`
	var res saveRes
	if st := x.do(t, "PATCH", "/api/kb/pages/tlb2", map[string]any{"summary": "背景を短く", "patches": []map[string]any{
		{"op": "replace", "id": "why", "version": 1, "html": newWhy},
		{"op": "insert", "after": "lookup", "html": `<section id="tlb-hit" data-role="part"><h3>TLB ヒット</h3><p>速い．</p></section>`},
	}}, &res); st != 200 {
		t.Fatalf("patch %d %+v", st, res)
	}
	slices.Sort(res.Changed)
	if !slices.Equal(res.Changed, []string{"tlb-hit", "why"}) || res.Sections["why"] != 2 || res.Sections["tlb-hit"] != 2 ||
		res.Sections["mechanism"] != 1 || res.Sections["summary"] != 1 || res.Page.Version != 2 {
		t.Fatalf("result %+v", res)
	}
	// the person's own edit counts as read
	var marks struct{ Unread []string }
	x.getJSON(t, "/api/kb/marks/pages/tlb2", &marks)
	if len(marks.Unread) != 0 {
		t.Errorf("unread after the person's edit: %v", marks.Unread)
	}
	// stale: 409 with the current versions, nothing written
	if st := x.do(t, "PATCH", "/api/kb/pages/tlb2", map[string]any{"patches": []map[string]any{
		{"op": "replace", "id": "why", "version": 1, "html": newWhy}, {"op": "delete", "id": "walk", "version": 1}}}, &res); st != 409 ||
		res.Current["why"] != 2 || len(res.Current) != 1 {
		t.Errorf("stale %d %+v", st, res.Current)
	}
	// the checker refuses: 422 with problems, nothing written
	if st := x.do(t, "PATCH", "/api/kb/pages/tlb2", map[string]any{"patches": []map[string]any{
		{"op": "delete", "id": "walk", "version": 1},
		{"op": "replace", "id": "why", "version": 2, "html": `<section id="why" data-role="why"><h2>背景</h2><p>a<script>x</script></p></section>`}}}, &res); st != 422 ||
		res.Problems[0].Code != "unknown-element" || res.Problems[0].Section != "why" {
		t.Errorf("rejected %d %+v", st, res.Problems)
	}
	if s := x.section(t, "tlb2", "walk"); s.Version != 1 {
		t.Error("a rejected patch was partly applied")
	}
	// all or nothing also for a bad anchor
	if st := x.do(t, "PATCH", "/api/kb/pages/tlb2", map[string]any{"patches": []map[string]any{
		{"op": "delete", "id": "walk", "version": 1}, {"op": "insert", "after": "nope", "html": newWhy}}}, &res); st != 404 {
		t.Errorf("bad anchor %d", st)
	}
	var vs struct{ Versions []kb.PageVersion }
	x.getJSON(t, "/api/kb/pages/tlb2/versions", &vs)
	if len(vs.Versions) != 2 || vs.Versions[0].Summary != "背景を短く" || vs.Versions[0].AuthorKind != "person" {
		t.Fatalf("versions %+v", vs.Versions)
	}
	// no-op save writes nothing
	var pv struct{ Page kb.Page }
	x.getJSON(t, "/api/kb/pages/tlb2", &pv)
	if st := x.do(t, "PUT", "/api/kb/pages/tlb2", map[string]any{"version": 2, "html": pv.Page.HTML}, &res); st != 200 || len(res.Changed) != 0 || res.Page.Version != 2 {
		t.Errorf("no-op %d %+v", st, res)
	}
	if st := x.do(t, "PATCH", "/api/kb/pages/tlb2", map[string]any{"patches": []map[string]any{{"op": "replace", "id": "why", "version": 2, "html": newWhy}}}, &res); st != 200 || len(res.Changed) != 0 {
		t.Errorf("no-op patch %d %+v", st, res)
	}
	x.getJSON(t, "/api/kb/pages/tlb2/versions", &vs)
	if len(vs.Versions) != 2 {
		t.Errorf("no-op wrote a version: %d", len(vs.Versions))
	}
	// whole-page replace, guarded by the page version; problems refer to the HTML as sent
	edited := strings.Replace(pv.Page.HTML, "<h2>注意点</h2>", "<h2>注意点</h2>\n  <p>先に一言．</p>", 1)
	if st := x.do(t, "PUT", "/api/kb/pages/tlb2", map[string]any{"version": 1, "html": edited}, &res); st != 409 || res.Current[""] != 2 {
		t.Errorf("stale replace %d %+v", st, res.Current)
	}
	if st := x.do(t, "PUT", "/api/kb/pages/tlb2", map[string]any{"version": 2, "html": edited, "summary": "注意点に前置き"}, &res); st != 200 ||
		!slices.Equal(res.Changed, []string{"pitfalls"}) || res.Sections["pitfalls"] != 3 {
		t.Errorf("replace %d %+v", st, res)
	}
	// fix text in place
	if st := x.do(t, "POST", "/api/kb/pages/tlb2/sections/summary/text", map[string]any{"version": 1, "old": "小さく高速な", "new": "小さくて速い"}, &res); st != 200 ||
		!slices.Equal(res.Changed, []string{"summary"}) || res.Sections["summary"] != 4 {
		t.Fatalf("text fix %d %+v", st, res)
	}
	if s := x.section(t, "tlb2", "summary"); !strings.Contains(s.Text, "小さくて速いキャッシュ") {
		t.Errorf("text fix not applied: %s", s.Text)
	}
	for _, c := range []struct {
		body map[string]any
		want int
	}{
		{map[string]any{"version": 1, "old": "TLB", "new": "x"}, 409},
		{map[string]any{"version": 4, "old": "TLB", "new": "x"}, 400},
		{map[string]any{"version": 4, "old": "存在しない", "new": "x"}, 404},
	} {
		if st := x.do(t, "POST", "/api/kb/pages/tlb2/sections/summary/text", c.body, &res); st != c.want {
			t.Errorf("text fix %v: %d %s", c.body, st, res.Error)
		}
	}
	// versions and the per-section diff
	var v1 kb.PageVersion
	if st := x.getJSON(t, "/api/kb/pages/tlb2/versions/1", &v1); st != 200 || !strings.Contains(v1.HTML, "そこで変換をキャッシュする") {
		t.Errorf("version 1 %d", st)
	}
	var diff struct {
		From, To int64
		Sections []kb.SectionDiff
	}
	x.getJSON(t, "/api/kb/pages/tlb2/diff?from=1", &diff)
	status := map[string]string{}
	for _, s := range diff.Sections {
		status[s.ID] = s.Status
	}
	if diff.From != 1 || diff.To != 4 || len(status) != 4 || status["why"] != "changed" || status["tlb-hit"] != "added" ||
		status["summary"] != "changed" || status["pitfalls"] != "changed" {
		t.Errorf("diff %+v", status)
	}
	x.getJSON(t, "/api/kb/pages/tlb2/diff", &diff)
	if diff.From != 3 || len(diff.Sections) != 1 || diff.Sections[0].ID != "summary" || len(diff.Sections[0].Diff) < 3 {
		t.Errorf("last diff %+v", diff)
	}
	if st := x.getJSON(t, "/api/kb/pages/tlb2/diff?from=9", nil); st != 404 {
		t.Errorf("diff of a missing version %d", st)
	}
	// provenance of the person's edits
	var prov struct {
		Events   []kb.Event
		Sessions map[string]kb.SessionInfo
	}
	x.getJSON(t, "/api/kb/pages/tlb2/provenance?section=why", &prov)
	if len(prov.Events) != 2 || prov.Events[0].ActorKind != "person" {
		t.Errorf("why provenance %+v", prov.Events)
	}
	_ = sub
}

// A model's save through the internal function: attributed, registers the mado
// session, and does not mark anything read.
func TestKBModelSaveAndSessions(t *testing.T) {
	x, sub := newPagesHub(t)
	sid := x.newChat(t, "glm-5.3", "")
	a := kb.Author{Kind: kb.ActorModel, Model: "zai-org/glm-5.3", SessionID: sid, Summary: "例を追加"}
	res, err := x.h.kbPatchPage(context.Background(), sub, "tlb2", []kb.SectionPatch{{Op: kb.PatchInsert, Parent: "example",
		HTML: `<section id="ex-reach" data-role="part"><h3>リーチの例</h3><p>2 MB ページなら 128 MB．</p></section>`}}, a)
	if err != nil || !slices.Equal(res.Changed, []string{"ex-reach"}) {
		t.Fatalf("model patch %v %+v", err, res)
	}
	var marks struct{ Unread []string }
	x.getJSON(t, "/api/kb/marks/pages/tlb2", &marks)
	if !slices.Equal(marks.Unread, []string{"ex-reach"}) {
		t.Errorf("unread after a model's edit: %v", marks.Unread)
	}
	// the person reviews it: an event and a read mark
	var ev struct{ ID int64 }
	if st := x.do(t, "POST", "/api/kb/pages/tlb2/events", map[string]any{"kind": "reviewed", "sections": []string{"ex-reach"}, "summary": "確認"}, &ev); st != 200 || ev.ID == 0 {
		t.Errorf("review %d", st)
	}
	x.getJSON(t, "/api/kb/marks/pages/tlb2", &marks)
	if len(marks.Unread) != 0 {
		t.Errorf("unread after review: %v", marks.Unread)
	}
	if st := x.do(t, "POST", "/api/kb/pages/tlb2/events", map[string]any{"kind": "read"}, nil); st != 400 {
		t.Errorf("person read event %d", st)
	}
	// page → events and their sessions
	var prov struct {
		Events   []kb.Event
		Sessions map[string]kb.SessionInfo
	}
	x.getJSON(t, "/api/kb/pages/tlb2/provenance", &prov)
	kinds := []string{}
	for _, e := range prov.Events {
		kinds = append(kinds, e.Kind)
	}
	if len(prov.Events) != 3 || prov.Sessions[sid].Source != "mado" || prov.Sessions[sid].Model != "zai-org/glm-5.3" {
		t.Errorf("provenance %v %+v", kinds, prov.Sessions)
	}
	// session → events and pages
	var ss struct {
		Session kb.SessionInfo
		Events  []kb.Event
		Pages   []kb.SessionPage
	}
	if st := x.getJSON(t, "/api/kb/sessions/"+sid, &ss); st != 200 || ss.Session.ActorKind != "model" || len(ss.Events) != 1 ||
		len(ss.Pages) != 1 || ss.Pages[0].PageID != "tlb2" || !slices.Equal(ss.Pages[0].Kinds, []string{"edited"}) {
		t.Errorf("session %d %+v", st, ss)
	}
	var list struct{ Sessions []kb.SessionInfo }
	x.getJSON(t, "/api/kb/sessions?prefix=講義/CS6290/仮想記憶", &list)
	if !slices.ContainsFunc(list.Sessions, func(s kb.SessionInfo) bool { return s.SessionID == sid }) {
		t.Errorf("sessions under the folder %+v", list.Sessions)
	}
	x.getJSON(t, "/api/kb/sessions", &list)
	if len(list.Sessions) < 13 {
		t.Errorf("all sessions %d", len(list.Sessions))
	}
	// a fixture session without a registered row but with events, and an unknown one
	if st := x.getJSON(t, "/api/kb/sessions/nope", nil); st != 404 {
		t.Errorf("unknown session %d", st)
	}
}

func TestKBSearch(t *testing.T) {
	x, _ := newPagesHub(t)
	var res struct{ Hits []kb.SnippetHit }
	x.getJSON(t, "/api/kb/search?q="+url.QueryEscape("シュートダウン"), &res)
	pages := map[string]bool{}
	for _, h := range res.Hits {
		pages[h.PageID] = true
		if h.Title == "" || h.Path == "" || h.Lead == "" || h.Heading == "" || !strings.Contains(h.Snippet, "シュートダウン") {
			t.Errorf("hit %+v", h)
		}
	}
	if !pages["tlb"] || !pages["tlb2"] {
		t.Errorf("trigram search %v", pages)
	}
	// two-character Japanese terms go through LIKE
	x.getJSON(t, "/api/kb/search?q="+url.QueryEscape("連想"), &res)
	if len(res.Hits) == 0 || !strings.Contains(res.Hits[0].Snippet, "連想") {
		t.Errorf("two characters %+v", res.Hits)
	}
	res.Hits = nil
	x.getJSON(t, "/api/kb/search?q="+url.QueryEscape("TLB ミス")+"&prefix="+url.QueryEscape("講義/CS6290/仮想記憶/TLB の写し"), &res)
	if len(res.Hits) == 0 || slices.ContainsFunc(res.Hits, func(h kb.SnippetHit) bool { return h.PageID != "tlb2" }) {
		t.Errorf("prefix %+v", res.Hits)
	}
	x.getJSON(t, "/api/kb/search?q=", &res)
	if len(res.Hits) != 0 {
		t.Error("empty query")
	}
}

func TestKBPageMetaAndDelete(t *testing.T) {
	x, _ := newPagesHub(t)
	var p kb.Page
	if st := x.do(t, "PATCH", "/api/kb/pages/tlb2/meta", map[string]any{"path": "メモ/TLB", "label": "ask"}, &p); st != 200 || p.Path != "メモ/TLB" || p.Label != "ask" || p.HTML != "" {
		t.Errorf("meta %d %+v", st, p)
	}
	if st := x.do(t, "PATCH", "/api/kb/pages/tlb2/meta", map[string]any{"path": "講義/CS6290/仮想記憶/TLB"}, nil); st != 409 {
		t.Errorf("taken path %d", st)
	}
	if st := x.do(t, "PATCH", "/api/kb/pages/tlb2/meta", map[string]any{"label": "secret"}, nil); st != 400 {
		t.Errorf("bad label %d", st)
	}
	var lb map[string]string
	x.getJSON(t, "/api/kb/pages/tlb2/label", &lb)
	if lb["own"] != "ask" || lb["effective"] != "ask" {
		t.Errorf("label %v", lb)
	}
	if st := x.do(t, "DELETE", "/api/kb/pages/tlb2", nil, nil); st != 204 {
		t.Errorf("delete %d", st)
	}
	if st := x.getJSON(t, "/api/kb/pages/tlb2", nil); st != 404 {
		t.Errorf("deleted page %d", st)
	}
	if st := x.do(t, "DELETE", "/api/kb/pages/tlb2", nil, nil); st != 404 {
		t.Errorf("delete again %d", st)
	}
}

var testPNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")

func (x *chatHub) uploadAttachment(t *testing.T, page, name string, data []byte) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", name)
	fw.Write(data)
	mw.Close()
	req, _ := http.NewRequest("POST", x.srv.URL+"/api/kb/pages/"+page+"/attachments", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", x.srv.URL)
	req.Header.Set("X-CSRF-Token", x.csrf)
	resp, err := x.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestKBAttachmentsAndRecords(t *testing.T) {
	x, sub := newPagesHub(t)
	if st, out := x.uploadAttachment(t, "tlb2", "図 1:概要.png", testPNG); st != 201 || out["name"] != "図 1-概要.png" || out["mime"] != "image/png" {
		t.Fatalf("upload %d %v", st, out)
	}
	if st, _ := x.uploadAttachment(t, "tlb2", "図 1:概要.png", testPNG); st != 409 {
		t.Errorf("duplicate %d", st)
	}
	if st, _ := x.uploadAttachment(t, "nope", "a.png", testPNG); st != 404 {
		t.Errorf("unknown page %d", st)
	}
	var list struct{ Attachments []kb.Attachment }
	x.getJSON(t, "/api/kb/pages/tlb2/attachments", &list)
	if len(list.Attachments) != 1 || list.Attachments[0].Size != int64(len(testPNG)) {
		t.Errorf("list %+v", list)
	}
	resp, err := x.c.Get(x.srv.URL + "/api/kb/pages/tlb2/attachments/" + "図 1-概要.png")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(body, testPNG) || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("bytes %d", resp.StatusCode)
	}
	// link it from a section; an unknown attachment is refused
	link := func(name string) map[string]any {
		return map[string]any{"patches": []map[string]any{{"op": "replace", "id": "why", "version": 1,
			"html": `<section id="why" data-role="why"><h2>背景</h2><p><a href="attachment:` + name + `">図</a>を見よ．</p></section>`}}}
	}
	var res saveRes
	if st := x.do(t, "PATCH", "/api/kb/pages/tlb2", link("nope.pdf"), &res); st != 422 || res.Problems[0].Code != "link-attachment-unknown" {
		t.Errorf("unknown attachment %d %+v", st, res.Problems)
	}
	if st := x.do(t, "PATCH", "/api/kb/pages/tlb2", link("図 1-概要.png"), &res); st != 200 {
		t.Fatalf("link %d %+v", st, res)
	}
	// housekeeping keeps an attachment's file
	x.h.housekeep(time.Now().Add(48 * time.Hour))
	if r, _ := x.c.Get(x.srv.URL + "/api/kb/pages/tlb2/attachments/" + "図 1-概要.png"); r.StatusCode != 200 {
		t.Errorf("after housekeeping %d", r.StatusCode)
	}
	if st := x.do(t, "DELETE", "/api/kb/pages/tlb2/attachments/図 1-概要.png", nil, nil); st != 409 {
		t.Errorf("delete while linked %d", st)
	}
	// a record embed: one record and the latest of a type
	var rec struct{ ID int64 }
	if st := x.do(t, "POST", "/api/records", map[string]any{"type": "weight", "data": map[string]any{"kg": 61.5}, "date": "2026-11-30"}, &rec); st != 201 {
		t.Fatalf("record %d", st)
	}
	embed := `<section id="why" data-role="why"><h2>背景</h2><p>本文．</p>
  <figure id="w"><div data-record="` + strconv.FormatInt(rec.ID, 10) + `"></div><figcaption>体重</figcaption></figure>
  <figure id="w2"><div data-record="type:weight"></div><figcaption>最近の体重</figcaption></figure>
  <figure id="w3"><div data-record="999999"></div><figcaption>消えた記録</figcaption></figure>
</section>`
	if st := x.do(t, "PATCH", "/api/kb/pages/tlb2", map[string]any{"patches": []map[string]any{{"op": "replace", "id": "why", "version": 2, "html": embed}}}, &res); st != 200 ||
		len(res.Warnings) != 1 || res.Warnings[0].Code != "record-unknown" {
		t.Fatalf("embed %d %+v", st, res)
	}
	var recs struct{ Records map[string]RecordTable }
	x.getJSON(t, "/api/kb/pages/tlb2/records", &recs)
	one := recs.Records[strconv.FormatInt(rec.ID, 10)]
	if one.Type != "weight" || len(one.Rows) != 1 || one.Rows[0][0] != "2026-11-30" || one.Rows[0][1] != "61.5" || one.Columns[0] != "日付" {
		t.Errorf("record table %+v", one)
	}
	if recs.Records["type:weight"].Error != "" || len(recs.Records["type:weight"].Rows) != 1 || recs.Records["999999"].Error == "" {
		t.Errorf("records %+v", recs.Records)
	}
	var rd struct{ Text string }
	x.getJSON(t, "/api/kb/pages/tlb2/reader?section=why", &rd)
	if !strings.Contains(rd.Text, "[データ: 体重] {#w}（記録 "+strconv.FormatInt(rec.ID, 10)+" から生成）\n| 日付 | kg |") || !strings.Contains(rd.Text, "| 2026-11-30 | 61.5 |") ||
		!strings.Contains(rd.Text, "記録 999999 は読めない") {
		t.Errorf("reader with records:\n%s", rd.Text)
	}
	// unlink, then delete the attachment; deleting the page drops the rest
	if st := x.do(t, "PATCH", "/api/kb/pages/tlb2", map[string]any{"patches": []map[string]any{{"op": "replace", "id": "why", "version": 3,
		"html": `<section id="why" data-role="why"><h2>背景</h2><p>本文．</p></section>`}}}, &res); st != 200 {
		t.Fatalf("unlink %d", st)
	}
	if st := x.do(t, "DELETE", "/api/kb/pages/tlb2/attachments/図 1-概要.png", nil, nil); st != 204 {
		t.Errorf("delete %d", st)
	}
	if st := x.do(t, "DELETE", "/api/kb/pages/tlb2/attachments/図 1-概要.png", nil, nil); st != 404 {
		t.Errorf("delete again %d", st)
	}
	x.uploadAttachment(t, "tlb2", "b.png", testPNG)
	var files int
	x.store.db.QueryRow(`SELECT COUNT(*) FROM files WHERE owner_sub=? AND origin='kb'`, sub).Scan(&files)
	if files != 1 {
		t.Errorf("file rows %d", files)
	}
	x.do(t, "DELETE", "/api/kb/pages/tlb2", nil, nil)
	x.store.db.QueryRow(`SELECT COUNT(*) FROM files WHERE owner_sub=? AND origin='kb'`, sub).Scan(&files)
	if files != 0 {
		t.Errorf("file rows after the page's deletion %d", files)
	}
}

// Housekeeping neither deletes nor lists a page attachment's file; once the attachment
// row is gone (directly or with its page), the file is an unsent upload again.
func TestKBAttachmentHousekeeping(t *testing.T) {
	x, sub := newPagesHub(t)
	ctx := context.Background()
	ks := x.store.KBStore()
	x.do(t, "POST", "/api/kb/pages", map[string]any{"id": "tlb3", "path": "講義/CS6290/仮想記憶/TLB の写し 2",
		"html": fixtureHTML(t, "tlb")}, nil)
	fileOf := func(page, name string) string {
		t.Helper()
		if st, out := x.uploadAttachment(t, page, name, testPNG); st != 201 {
			t.Fatalf("upload %s %d %v", page, st, out)
		}
		as, _ := ks.Attachments(ctx, sub, page)
		for _, a := range as {
			if a.Name == name {
				return a.FileID
			}
		}
		t.Fatalf("no attachment %s", name)
		return ""
	}
	a, b := fileOf("tlb2", "a.png"), fileOf("tlb3", "b.png")
	later := time.Now().Add(48 * time.Hour)
	if fs, _ := x.store.UnreferencedFilesBefore(later.UTC().Format(time.RFC3339Nano)); len(fs) != 0 {
		t.Errorf("attachments listed as unsent uploads: %+v", fs)
	}
	x.h.housekeep(later)
	for _, id := range []string{a, b} {
		if _, err := x.store.File(id); err != nil {
			t.Errorf("attachment file %s collected", id)
		}
	}
	if st := x.do(t, "DELETE", "/api/files/"+a, nil, nil); st != 409 {
		t.Errorf("file delete of an attachment %d", st)
	}
	// drop the rows without the handlers, which would delete the files themselves
	if err := ks.RemoveAttachment(ctx, sub, "tlb2", "a.png"); err != nil {
		t.Fatal(err)
	}
	if err := ks.DeletePage(ctx, sub, "tlb3"); err != nil {
		t.Fatal(err)
	}
	x.h.housekeep(later)
	for _, id := range []string{a, b} {
		if _, err := x.store.File(id); err == nil {
			t.Errorf("file %s survived without its attachment", id)
		}
	}
}

// Another user sees nothing of the first user's pages and cannot change them.
func TestKBPagesUserIsolation(t *testing.T) {
	x, _ := newPagesHub(t)
	other := x.loginAs(t, "intruder", false)
	var me struct{ CSRF string }
	resp, _ := other.Get(x.srv.URL + "/api/me")
	json.NewDecoder(resp.Body).Decode(&me)
	resp.Body.Close()
	get := func(path string, v any) int {
		r, err := other.Get(x.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		if v != nil {
			json.NewDecoder(r.Body).Decode(v)
		}
		return r.StatusCode
	}
	for _, p := range []string{"/api/kb/pages/tlb2", "/api/kb/pages/tlb2/sections/why", "/api/kb/pages/tlb2/reader", "/api/kb/pages/tlb2/versions",
		"/api/kb/pages/tlb2/versions/1", "/api/kb/pages/tlb2/diff", "/api/kb/pages/tlb2/provenance", "/api/kb/pages/tlb2/attachments",
		"/api/kb/pages/tlb2/label", "/api/kb/pages/tlb2/records"} {
		if st := get(p, nil); st != 404 {
			t.Errorf("%s: %d", p, st)
		}
	}
	var list struct{ Pages []kb.Page }
	var hits struct{ Hits []kb.SnippetHit }
	var folders struct{ Folders []kb.Folder }
	get("/api/kb/pages", &list)
	get("/api/kb/search?q=TLB", &hits)
	get("/api/kb/folders", &folders)
	if len(list.Pages) != 0 || len(hits.Hits) != 0 || len(folders.Folders) != 0 {
		t.Errorf("leak: %d pages, %d hits, %d folders", len(list.Pages), len(hits.Hits), len(folders.Folders))
	}
	do := func(method, path string, body any) int {
		return apiDo(t, other, x.srv.URL, me.CSRF, method, path, body, nil)
	}
	if st := do("PATCH", "/api/kb/pages/tlb2", map[string]any{"patches": []map[string]any{{"op": "delete", "id": "walk", "version": 1}}}); st != 404 {
		t.Errorf("patch %d", st)
	}
	if st := do("PUT", "/api/kb/pages/tlb2", map[string]any{"version": 1, "html": fixtureHTML(t, "tlb")}); st != 404 {
		t.Errorf("put %d", st)
	}
	if st := do("DELETE", "/api/kb/pages/tlb2", nil); st != 404 {
		t.Errorf("delete %d", st)
	}
	if st := do("POST", "/api/kb/pages/tlb2/sections/summary/text", map[string]any{"version": 1, "old": "TLB は", "new": "x"}); st != 404 {
		t.Errorf("text %d", st)
	}
	// the intruder's own page with the same id and path is a different page; the
	// first user's items do not resolve for it
	if st := do("POST", "/api/kb/pages", map[string]any{"id": "tlb2", "path": "講義/CS6290/仮想記憶/TLB の写し", "html": fixtureHTML(t, "tlb")}); st != 422 {
		t.Errorf("intruder's page with the owner's items: %d", st)
	}
	if st := do("POST", "/api/kb/pages", map[string]any{"id": "tlb2", "path": "講義/CS6290/仮想記憶/TLB の写し", "type": "note"}); st != 201 {
		t.Errorf("intruder's own page: %d", st)
	}
	var pv struct{ Page kb.Page }
	x.getJSON(t, "/api/kb/pages/tlb2", &pv)
	if pv.Page.Type != "concept" {
		t.Errorf("owner's page changed: %+v", pv.Page)
	}
}
