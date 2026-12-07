package hub

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/proto"
)

// A session's home folder (DESIGN §41.2).

func TestHomeMigrationFromProject(t *testing.T) {
	x := newKBX(t)
	x.project(t, "homelab", "Projects/homelab/homelab", "継続", "保つ．")
	id, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription", "project": "homelab"})
	if got := x.store.SessionHome(id); got != "Projects/homelab" {
		t.Fatalf("home at start %q", got)
	}
	// a row from before homes: the project only
	if _, err := x.store.db.Exec(`UPDATE session_opts SET home='' WHERE session_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if err := x.h.backfillHomes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := x.store.SessionHome(id); got != "Projects/homelab" {
		t.Fatalf("home after the backfill %q", got)
	}
	var one struct {
		Session apiSessionView `json:"session"`
	}
	x.getJSON(t, "/api/sessions/"+id, &one)
	if one.Session.Home != "Projects/homelab" || one.Session.Project != "homelab" {
		t.Fatalf("view %+v", one.Session)
	}
	// the project page moves: the home follows it
	if c := x.do(t, "PATCH", "/api/kb/pages/homelab/meta", map[string]any{"path": "Archive2/homelab/homelab"}, nil); c != 200 {
		t.Fatalf("move %d", c)
	}
	x.getJSON(t, "/api/sessions/"+id, &one)
	if one.Session.Home != "Archive2/homelab" {
		t.Fatalf("after the move %+v", one.Session)
	}
}

func TestFolderHomeContextNote(t *testing.T) {
	x := newKBX(t)
	x.project(t, "homelab", "Projects/homelab/homelab", "継続", "保つ．")
	for _, p := range [][2]string{{"cs6290", "Courses/cs6290/cs6290"}, {"cs-tlb", "Courses/cs6290/TLB"}} {
		if c := x.do(t, "POST", "/api/kb/pages", map[string]any{"id": p[0], "path": p[1], "html": noteHTML(p[0], "<p>x</p>")}, nil); c != 201 {
			t.Fatalf("page %s: %d", p[0], c)
		}
	}
	id, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription", "home": "Courses/cs6290"})
	var one struct {
		Session apiSessionView `json:"session"`
	}
	x.getJSON(t, "/api/sessions/"+id, &one)
	if one.Session.Home != "Courses/cs6290" || one.Session.Project != "" || len(one.Session.Context) != 2 {
		t.Fatalf("session %+v", one.Session)
	}
	x.do(t, "POST", "/api/sessions/"+id+"/send", map[string]any{"text": "hello"}, nil)
	um := x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if !strings.Contains(string(um.Content), "read page:cs6290") || !strings.Contains(string(um.Content), "Courses/cs6290 (use it as the prefix") ||
		strings.Contains(string(um.Content), "概要") {
		t.Fatalf("first message %s", um.Content)
	}
	// a folder without an index page names the folder only
	id2, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription", "home": "Courses"})
	x.getJSON(t, "/api/sessions/"+id2, &one)
	if len(one.Session.Context) != 1 || one.Session.Context[0].Kind != "folder" {
		t.Fatalf("no index %+v", one.Session.Context)
	}

	// Filing it under a project's folder makes it the project's; "" unfiles it.
	if c := x.do(t, "PATCH", "/api/sessions/"+id, map[string]any{"home": "Projects/homelab"}, nil); c != 200 {
		t.Fatalf("patch %d", c)
	}
	if x.store.SessionProject(id) != "homelab" || x.store.SessionHome(id) != "Projects/homelab" {
		t.Fatalf("project %q home %q", x.store.SessionProject(id), x.store.SessionHome(id))
	}
	if c := x.do(t, "PATCH", "/api/sessions/"+id, map[string]any{"home": "Knowledge"}, nil); c != 200 || x.store.SessionProject(id) != "" {
		t.Fatalf("to a plain folder %d %q", c, x.store.SessionProject(id))
	}
	if c := x.do(t, "PATCH", "/api/sessions/"+id, map[string]any{"home": ""}, nil); c != 200 || x.store.SessionHome(id) != "" {
		t.Fatalf("unfile %d", c)
	}
	if c := x.do(t, "PATCH", "/api/sessions/"+id, map[string]any{"home": "a//b"}, nil); c != 400 {
		t.Fatalf("bad path %d", c)
	}
	var list struct {
		Sessions []apiSessionView `json:"sessions"`
	}
	x.getJSON(t, "/api/sessions", &list)
	for _, s := range list.Sessions {
		if s.ID == id2 && s.Home != "Courses" {
			t.Fatalf("list %+v", s)
		}
	}
}

func meetingHTML(title, date string, people ...int64) string {
	var links []string
	for _, id := range people {
		links = append(links, `<a href="record:`+strconv.FormatInt(id, 10)+`">p`+strconv.FormatInt(id, 10)+`</a>`)
	}
	return `<article data-type="meeting"><header><h1>` + title + `</h1><dl><dt>日付</dt><dd>` + date + `</dd><dt>参加者</dt><dd>` +
		strings.Join(links, "，") + `</dd></dl></header>
<section id="summary" data-role="summary"><h2>概要</h2><p>打ち合わせ．</p></section>
<section id="discussion" data-role="discussion"><h2>話した内容</h2><p>色々．</p></section>
<section id="next" data-role="next"><h2>次にやること</h2><ul><li>続ける．</li></ul></section></article>`
}

func TestMountsPeopleAndMeetings(t *testing.T) {
	x := newKBX(t)
	var me struct {
		Mounts []mountView `json:"mounts"`
	}
	x.getJSON(t, "/api/me", &me)
	got := map[string]string{}
	for _, m := range me.Mounts {
		got[m.View] = m.Path
	}
	if got["people"] != "People" || got["maps"] != "Maps" || got["archive"] != "Archive" {
		t.Fatalf("mounts %+v", me.Mounts)
	}
	// moved and hidden mounts; an unknown view is refused
	x.mustDo(t, "PATCH", "/api/me", map[string]any{"mounts": map[string]string{"people": "Friends", "maps": ""}}, nil, 200)
	x.mustDo(t, "PATCH", "/api/me", map[string]any{"mounts": map[string]string{"nope": "X"}}, nil, 400)
	if x.h.mountPath("local", "people") != "Friends" || x.h.mountPath("local", "maps") != "" {
		t.Fatalf("after patch %+v", x.h.mounts("local"))
	}
	// a feature that is off hides its mount
	rs, ib := x.h.records, x.h.inbox
	x.h.records, x.h.inbox = nil, nil
	for _, m := range x.h.mounts("local") {
		if m.View == "people" || m.View == "life" || m.View == "inbox" {
			t.Fatalf("mount shown with its feature off: %+v", m)
		}
	}
	x.h.records, x.h.inbox = rs, ib
	x.mustDo(t, "PATCH", "/api/me", map[string]any{"mounts": map[string]string{"people": "People"}}, nil, 200)

	// person records, ask by default
	var a, b struct{ ID int64 }
	x.mustDo(t, "POST", "/api/records", map[string]any{"type": "person", "data": map[string]any{"name": "田中"}}, &a, 201)
	x.mustDo(t, "POST", "/api/records", map[string]any{"type": "person", "data": map[string]any{"name": "Lee"}}, &b, 201)
	if l, _ := x.h.kb.store.TypeLabel(context.Background(), "local", "person"); l != "ask" {
		t.Fatalf("person label %q", l)
	}
	// meetings under People start as ask; elsewhere normal
	for _, m := range []struct {
		id, path, date string
		who            []int64
	}{{"m1", "People/Meetings/m1", "2026-11-02", []int64{a.ID}}, {"m2", "People/Meetings/m2", "2026-12-01", []int64{a.ID, b.ID}},
		{"m3", "Projects/m3", "2026-10-01", []int64{b.ID}}} {
		x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": m.id, "path": m.path, "html": meetingHTML(m.id, m.date, m.who...)}, nil, 201)
	}
	for id, want := range map[string]string{"m1": "ask", "m2": "ask", "m3": "normal"} {
		if p, err := x.h.kb.store.Page(context.Background(), "local", id); err != nil || p.Label != want {
			t.Fatalf("%s label %v %v", id, p, err)
		}
	}
	var pages struct {
		Pages []recordPage `json:"pages"`
	}
	x.getJSON(t, "/api/kb/records/"+strconv.FormatInt(a.ID, 10)+"/pages", &pages)
	if len(pages.Pages) != 2 || pages.Pages[0].ID != "m2" || pages.Pages[0].Date != "2026-12-01" || pages.Pages[1].ID != "m1" {
		t.Fatalf("meetings of a %+v", pages.Pages)
	}
	var people struct {
		People []personView `json:"people"`
	}
	x.getJSON(t, "/api/kb/people", &people)
	if len(people.People) != 2 || people.People[0].LastMeeting != "2026-12-01" || people.People[0].Meetings != 2 && people.People[0].Meetings != 1 {
		t.Fatalf("people %+v", people.People)
	}
	for _, p := range people.People {
		if p.ID == b.ID && (p.Meetings != 2 || p.LastMeeting != "2026-12-01") {
			t.Fatalf("Lee %+v", p)
		}
	}
	// a removed link drops the meeting
	x.mustDo(t, "PUT", "/api/kb/pages/m2", map[string]any{"html": meetingHTML("m2", "2026-12-01", b.ID), "version": 1}, nil, 200)
	x.getJSON(t, "/api/kb/records/"+strconv.FormatInt(a.ID, 10)+"/pages", &pages)
	if len(pages.Pages) != 1 || pages.Pages[0].ID != "m1" {
		t.Fatalf("after the edit %+v", pages.Pages)
	}
}

func TestMapFolder(t *testing.T) {
	x := newKBX(t)
	var out struct {
		Maps []struct {
			ID     string `json:"id"`
			Folder string `json:"folder"`
			Nodes  int    `json:"nodes"`
		} `json:"maps"`
	}
	x.getJSON(t, "/api/kb/maps", &out)
	if len(out.Maps) == 0 {
		t.Fatal("no maps in the fixtures")
	}
	id := out.Maps[0].ID
	x.mustDo(t, "PUT", "/api/kb/maps/"+id+"/folder", map[string]any{"folder": "Courses/cs6290"}, nil, 200)
	x.getJSON(t, "/api/kb/maps", &out)
	for _, m := range out.Maps {
		if m.ID == id && (m.Folder != "Courses/cs6290" || m.Nodes == 0) {
			t.Fatalf("map %+v", m)
		}
	}
	if c := commonFolder("a/b/c", "a/b/d"); c != "a/b" {
		t.Fatalf("common %q", c)
	}
	if c := commonFolder("a", "b"); c != "" {
		t.Fatalf("common %q", c)
	}
}

func TestFolderOrder(t *testing.T) {
	x := newKBX(t)
	var me struct {
		FolderOrder []string `json:"folder_order"`
	}
	x.getJSON(t, "/api/me", &me)
	want := "Inbox Projects Knowledge Courses Reading Thoughts People Life Maps Archive"
	if strings.Join(me.FolderOrder, " ") != want {
		t.Fatalf("default %v", me.FolderOrder)
	}
	// the default follows a moved or hidden mount
	x.mustDo(t, "PATCH", "/api/me", map[string]any{"mounts": map[string]string{"people": "Contacts/Friends", "maps": ""}}, nil, 200)
	x.getJSON(t, "/api/me", &me)
	if strings.Join(me.FolderOrder, "|") != "Inbox|Projects|Knowledge|Courses|Reading|Thoughts|Contacts|Life|Maps|Archive" {
		t.Fatalf("with mounts %v", me.FolderOrder)
	}
	// the user's own order; bad names are refused and leave it unchanged
	x.mustDo(t, "PATCH", "/api/me", map[string]any{"folder_order": []string{" Life ", "Courses"}}, &me, 200)
	if strings.Join(me.FolderOrder, "|") != "Life|Courses" {
		t.Fatalf("set %v", me.FolderOrder)
	}
	for _, bad := range [][]string{{"a/b"}, {""}, {"Life", "Life"}, {"x\x01"}} {
		x.mustDo(t, "PATCH", "/api/me", map[string]any{"folder_order": bad}, nil, 400)
	}
	long := make([]string, maxFolderOrder+1)
	for i := range long {
		long[i] = "f" + strconv.Itoa(i)
	}
	x.mustDo(t, "PATCH", "/api/me", map[string]any{"folder_order": long}, nil, 400)
	// a PATCH without the field keeps it; an empty list returns to the default
	x.mustDo(t, "PATCH", "/api/me", map[string]any{"theme": "dark"}, &me, 200)
	if strings.Join(me.FolderOrder, "|") != "Life|Courses" {
		t.Fatalf("kept %v", me.FolderOrder)
	}
	x.mustDo(t, "PATCH", "/api/me", map[string]any{"folder_order": []string{}}, &me, 200)
	if len(me.FolderOrder) != 10 || me.FolderOrder[6] != "Contacts" {
		t.Fatalf("reset %v", me.FolderOrder)
	}
}
