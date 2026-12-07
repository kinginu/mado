package hub

import (
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/proto"
)

// Projects and the session's primary project (DESIGN §37.3).

func projectHTML(title, status, goal string) string {
	return `<article data-type="project"><header><h1>` + title + `</h1><dl><dt>状態</dt><dd>` + status + `</dd><dt>期間</dt><dd>2026-11</dd></dl></header>
<section id="summary" data-role="summary"><h2>概要</h2><p>` + title + ` の概要．</p></section>
<section id="checkpoints" data-role="checkpoints"><h2>要点</h2><ul><li>一つ目．</li><li>二つ目．</li><li>三つ目．</li></ul></section>
<section id="goal" data-role="goal"><h2>目的</h2><p>` + goal + `</p></section>
<section id="progress" data-role="progress"><h2>進捗</h2><p>始めた．</p></section>
</article>`
}

func (x *kbx) project(t *testing.T, id, path, status, goal string) {
	t.Helper()
	if st := x.do(t, "POST", "/api/kb/pages", map[string]any{"id": id, "path": path, "html": projectHTML(id, status, goal)}, nil); st != 201 {
		t.Fatalf("create project %s: %d", id, st)
	}
}

type projectsOut struct {
	Projects []projectView `json:"projects"`
}

func TestProjectsListAndSessionProject(t *testing.T) {
	x := newKBX(t)
	x.project(t, "flash-comm", "Projects/flash-comm", "進行中", "デコード時の all-reduce を量子化して送る．")
	x.project(t, "homelab", "Projects/homelab", "継続", "機械を落ちずに使える状態に保つ．")

	var pl projectsOut
	x.getJSON(t, "/api/kb/projects", &pl)
	if len(pl.Projects) != 2 {
		t.Fatalf("projects %+v", pl.Projects)
	}
	var fc projectView
	for _, p := range pl.Projects {
		if p.ID == "flash-comm" {
			fc = p
		}
	}
	if fc.Status != "進行中" || !strings.Contains(fc.Goal, "all-reduce") || fc.Path != "Projects/flash-comm" || fc.Sessions != 0 {
		t.Fatalf("flash-comm %+v", fc)
	}

	// A chat started from the project gets it, with the default context chips.
	id, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription", "project": "flash-comm"})
	var one struct {
		Session apiSessionView `json:"session"`
	}
	x.getJSON(t, "/api/sessions/"+id, &one)
	if one.Session.Project != "flash-comm" || one.Session.ProjectTitle != "flash-comm" || len(one.Session.Context) < 2 ||
		one.Session.Context[0].Kind != "page" || one.Session.Context[1].ID != "Projects" {
		t.Fatalf("session %+v", one.Session)
	}
	// The first message names the page and folder once, in the context block only.
	if c := x.do(t, "POST", "/api/sessions/"+id+"/send", map[string]any{"text": "hello"}, nil); c != 202 {
		t.Fatalf("send %d", c)
	}
	um := x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if !strings.Contains(string(um.Content), "read page:flash-comm") ||
		strings.Contains(string(um.Echo), "flash-comm") {
		t.Fatalf("first message %s / %s", um.Content, um.Echo)
	}
	x.do(t, "POST", "/api/sessions/"+id+"/send", map[string]any{"text": "again"}, nil)
	if um = x.fw.next(proto.TUserMessage).(*proto.UserMessage); strings.Contains(string(um.Content), "flash-comm") {
		t.Fatalf("context repeated: %s", um.Content)
	}
	one.Session = apiSessionView{}
	x.getJSON(t, "/api/sessions/"+id, &one)
	if len(one.Session.Context) != 0 {
		t.Fatalf("chips after the first message: %+v", one.Session.Context)
	}

	// The list carries the project; the project counts the session.
	var list struct {
		Sessions []apiSessionView `json:"sessions"`
	}
	x.getJSON(t, "/api/sessions", &list)
	found := false
	for _, s := range list.Sessions {
		if s.ID == id {
			found = s.Project == "flash-comm" && s.ProjectTitle == "flash-comm"
		}
	}
	if !found {
		t.Fatalf("list %+v", list.Sessions)
	}
	var pr struct {
		Project  projectView          `json:"project"`
		Sessions []projectSessionView `json:"sessions"`
		Settings ProjectSettings      `json:"settings"`
	}
	x.getJSON(t, "/api/kb/projects/flash-comm", &pr)
	if pr.Project.Sessions != 1 || len(pr.Sessions) != 1 || pr.Sessions[0].ID != id || pr.Sessions[0].LastAt == 0 {
		t.Fatalf("project %+v", pr)
	}

	// Moved to another project, then cleared; a page of another type is refused.
	if c := x.do(t, "PATCH", "/api/sessions/"+id, map[string]any{"project": "homelab"}, nil); c != 200 {
		t.Fatalf("patch %d", c)
	}
	if got := x.store.SessionProject(id); got != "homelab" {
		t.Fatalf("project %q", got)
	}
	if c := x.do(t, "PATCH", "/api/sessions/"+id, map[string]any{"project": "tlb"}, nil); c != 400 {
		t.Fatalf("non-project page %d", c)
	}
	if c := x.do(t, "PATCH", "/api/sessions/"+id, map[string]any{"project": ""}, nil); c != 200 || x.store.SessionProject(id) != "" {
		t.Fatalf("clear %d", c)
	}
	if c := x.do(t, "POST", "/api/sessions", map[string]any{"kind": "chat", "project": "nope"}, nil); c != 400 {
		t.Fatalf("unknown project %d", c)
	}
}

func TestProjectContextChipsAndSettings(t *testing.T) {
	x := newKBX(t)
	x.project(t, "flash-comm", "Projects/flash-comm", "進行中", "目的．")
	id, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription", "project": "flash-comm",
		"context": []map[string]any{{"kind": "page", "id": "flash-comm", "title": "flash-comm"}}})
	// Removing every chip leaves the first message without a note.
	if c := x.do(t, "PATCH", "/api/sessions/"+id, map[string]any{"context": []any{}}, nil); c != 200 {
		t.Fatalf("patch %d", c)
	}
	x.do(t, "POST", "/api/sessions/"+id+"/send", map[string]any{"text": "hi"}, nil)
	if um := x.fw.next(proto.TUserMessage).(*proto.UserMessage); strings.Contains(string(um.Content), "flash-comm") {
		t.Fatalf("removed chips sent: %s", um.Content)
	}
	if c := x.do(t, "PATCH", "/api/sessions/"+id, map[string]any{"context": []map[string]any{{"kind": "shell", "id": "x"}}}, nil); c != 400 {
		t.Fatalf("bad chip %d", c)
	}

	var ps ProjectSettings
	if c := x.do(t, "PUT", "/api/kb/projects/flash-comm/settings", map[string]any{"machine": "box", "cwd": "/proj/a", "chat_backend": "claude"}, &ps); c != 200 || ps.CWD != "/proj/a" {
		t.Fatalf("settings %d %+v", c, ps)
	}
	if c := x.do(t, "PUT", "/api/kb/projects/flash-comm/settings", map[string]any{"cwd": "relative"}, nil); c != 400 {
		t.Fatalf("relative cwd %d", c)
	}
	if c := x.do(t, "PUT", "/api/kb/projects/tlb/settings", map[string]any{}, nil); c != 400 {
		t.Fatalf("settings on a concept %d", c)
	}
	var pr struct {
		Settings ProjectSettings `json:"settings"`
	}
	x.getJSON(t, "/api/kb/projects/flash-comm", &pr)
	if pr.Settings.Machine != "box" {
		t.Fatalf("settings %+v", pr.Settings)
	}
}

func TestHeaderPropsAndGoal(t *testing.T) {
	p := headerProps(projectHTML("x", "保留", "g"))
	if p["状態"] != "保留" || p["期間"] != "2026-11" {
		t.Fatalf("%v", p)
	}
	if got := contextNote([]ContextRef{{Kind: "page", ID: "p", Title: "P"}, {Kind: "folder", ID: "Projects"}, {Kind: "map", ID: "m", Title: "M"}}); !strings.Contains(got, "page:p ") ||
		!strings.Contains(got, "Projects") || !strings.Contains(got, "map:m ") {
		t.Fatal(got)
	}
}

// A code session started from a project gets the note with its first message; the
// transcript's echo is the text alone. Resume keeps the project.
func TestProjectCodeSessionNote(t *testing.T) {
	x := newKBX(t)
	x.project(t, "flash-comm", "Projects/flash-comm", "進行中", "目的．")
	id, _ := x.createChat(t, map[string]any{"kind": "code", "machine": "box", "cwd": "/proj/a", "profile": "subscription", "project": "flash-comm"})
	if c := x.do(t, "POST", "/api/sessions/"+id+"/send", map[string]any{"text": "fix it"}, nil); c != 202 {
		t.Fatalf("send %d", c)
	}
	um := x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if um.Text != "fix it" || !strings.Contains(string(um.Content), "page:flash-comm") || strings.Contains(string(um.Echo), "flash-comm") {
		t.Fatalf("code message %q %s / %s", um.Text, um.Content, um.Echo)
	}
	x.do(t, "POST", "/api/sessions/"+id+"/send", map[string]any{"text": "more"}, nil)
	if um = x.fw.next(proto.TUserMessage).(*proto.UserMessage); len(um.Content) != 0 {
		t.Fatalf("second message has content %s", um.Content)
	}
}

// A chat about one section of a page outside any project: the chip names the section.
func TestPageSectionChat(t *testing.T) {
	x := newKBX(t)
	id, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription",
		"context": []map[string]any{{"kind": "section", "id": "tlb#summary", "title": "概要"}}})
	if x.store.SessionProject(id) != "" {
		t.Fatal("a project was set")
	}
	x.do(t, "POST", "/api/sessions/"+id+"/send", map[string]any{"text": "?"}, nil)
	if um := x.fw.next(proto.TUserMessage).(*proto.UserMessage); !strings.Contains(string(um.Content), "read page:tlb#summary") {
		t.Fatalf("section note: %s", um.Content)
	}
}
