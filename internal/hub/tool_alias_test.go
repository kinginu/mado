package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/inbox"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/tools"
)

// The alias table (DESIGN §35.2): every old tool name maps, and the new call has the
// effect the old tool had on a seeded store. Reads are compared with the operation
// that served the old name; writes by what they leave in the store.

type aliasFixture struct {
	*inboxHub
	sid, task  string
	tc         toolCtx
	item, att  int64
	inboxItem  int64
	inboxTask  int64
	weight     int64
	ctx        context.Context
	pitfallsV0 int64
}

func newAliasFixture(t *testing.T) *aliasFixture {
	t.Helper()
	x := &aliasFixture{inboxHub: newInboxHub(t, nil), ctx: context.Background()}
	if err := kb.LoadFixtures(x.ctx, x.store.KBStore(), x.sub, nil); err != nil {
		t.Fatal(err)
	}
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "alpha", "path": "Projects/alpha/alpha", "html": projectHTML("alpha", "進行中", "a")}, nil, 201)
	var v struct{ ID int64 }
	x.mustDo(t, "POST", "/api/records", map[string]any{"type": "work", "project": "alpha",
		"data": map[string]any{"kind": "investigation", "title": "Ring hangs", "status": "active"}}, &v, 201)
	x.item = v.ID
	x.mustDo(t, "POST", "/api/records", map[string]any{"type": "weight", "data": map[string]any{"kg": 70}}, &v, 201)
	x.weight = v.ID
	if st, out := x.ingest(t, "angel", ingestToken, `{"text":"the quarterly numbers are in","author":"dana","title":"Numbers"}`); st != 201 && st != 200 {
		t.Fatalf("ingest %d %v", st, out)
	}
	x.inboxItem = x.items(t, "")[0].ID
	tk := &inbox.Task{OwnerSub: x.sub, Title: "Reply to Dana", State: inbox.TaskOpen, Source: inbox.TaskByUser}
	if err := x.h.inbox.store.InsertTask(tk); err != nil {
		t.Fatal(err)
	}
	x.inboxTask = tk.ID
	x.h.migrateInboxTasks()
	x.sid = x.newChat(t, "glm-5.3", "")
	x.mustDo(t, "PATCH", "/api/sessions/"+x.sid, map[string]any{"project": "alpha"}, nil, 200)
	s, _ := x.store.Session(x.sid)
	x.tc = x.h.sessionToolCtx(s)
	sec, _ := x.h.kb.store.GetSection(x.ctx, x.sub, "tlb", "pitfalls")
	x.pitfallsV0 = sec.Version
	return x
}

// viaAlias runs an old call the way the relay does.
func (x *aliasFixture) viaAlias(t *testing.T, name string, args any) (string, tools.Result, error) {
	t.Helper()
	b, _ := json.Marshal(args)
	n, in, ok, err := x.h.aliasCall(x.tc, name, b)
	if !ok || err != nil {
		t.Fatalf("%s: no alias (%v)", name, err)
	}
	if !x.h.toolsFor(x.tc).has(n) {
		t.Fatalf("%s maps to %s, which the session is not offered", name, n)
	}
	res, err := approvalGate{h: x.h, sessionID: x.sid, owner: x.sub, inner: &hubTools{h: x.h, c: x.tc}}.Run(x.ctx, n, in)
	return n, res, err
}

// direct runs the operation that served the old name before the consolidation.
func (x *aliasFixture) direct(t *testing.T, name string, args any) (tools.Result, error) {
	t.Helper()
	b, _ := json.Marshal(args)
	switch {
	case strings.HasPrefix(name, "kb_"):
		return (&kbToolSet{h: x.h, c: x.tc}).Run(x.ctx, name, b)
	case strings.HasPrefix(name, "record_"):
		return x.h.kbRecordTools(x.tc).Run(x.ctx, name, b)
	case name == toolname.GetItem || name == toolname.SearchInbox:
		return inbox.ChatTools{Store: x.h.inbox.store, Owner: x.sub}.Run(x.ctx, name, b)
	}
	return x.h.workToolSet(x.tc).Run(x.ctx, name, b)
}

func (x *aliasFixture) record(t *testing.T, id int64) *records.Record {
	t.Helper()
	r, err := x.h.records.Get(x.sub, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAliasEveryOldName(t *testing.T) {
	x := newAliasFixture(t)
	ctx := x.ctx
	covered := map[string]bool{}
	// same: the new call's text equals (or holds) what the old operation answered.
	same := func(name string, args any, contains bool) {
		t.Helper()
		covered[name] = true
		want, werr := x.direct(t, name, args)
		_, got, gerr := x.viaAlias(t, name, args)
		if (werr == nil) != (gerr == nil) || werr != nil && werr.Error() != gerr.Error() {
			t.Fatalf("%s: errors differ: %v / %v", name, werr, gerr)
		}
		if contains && !strings.Contains(got.Text, strings.TrimSpace(want.Text)) || !contains && got.Text != want.Text {
			t.Fatalf("%s: results differ\nold: %s\nnew: %s", name, want.Text, got.Text)
		}
	}
	// effect: the new call's result passes check.
	effect := func(name string, args any, check func(res tools.Result, err error)) {
		t.Helper()
		covered[name] = true
		_, res, err := x.viaAlias(t, name, args)
		check(res, err)
	}
	ok := func(name string, want ...string) func(tools.Result, error) {
		return func(res tools.Result, err error) {
			t.Helper()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for _, w := range want {
				if !strings.Contains(res.Text, w) {
					t.Fatalf("%s: no %q in %s", name, w, res.Text)
				}
			}
		}
	}

	same(toolname.KBOutline, map[string]any{}, false)
	same(toolname.KBMap, map[string]any{"map": "os", "root": "os-translate", "depth": 2}, false)
	same(toolname.KBRead, map[string]any{"page": "tlb", "section": "pitfalls"}, false)
	same(toolname.KBMore, map[string]any{"handle": "h-none", "cursor": 3}, false)
	same(toolname.KBSearch, map[string]any{"q": "TLB ミス", "limit": 3}, true)
	same(toolname.KBGuide, map[string]any{"topic": "workflow"}, false)
	same(toolname.KBItem, map[string]any{"op": "find", "q": "TLB"}, true)
	same(toolname.WorkItems, map[string]any{"kind": "investigation", "status": []string{"active"}}, false)
	same(toolname.WorkItem, map[string]any{"id": x.item}, false)
	same(toolname.SessionStatus, map[string]any{"session": x.sid}, false)
	same(toolname.RecordTypes, map[string]any{"type": "weight"}, false)
	same(toolname.GetItem, map[string]any{"id": x.inboxItem}, true) // the new call adds the Untrusted rule
	effect(toolname.SearchInbox, map[string]any{"query": "quarterly"}, ok("search_inbox", fmt.Sprintf("inbox:%d", x.inboxItem), "Numbers", "third-party"))

	// Pages: create, patch, verify, correct.
	effect(toolname.KBPageCreate, map[string]any{"type": "note", "id": "alias-note", "path": "Notes/alias", "title": "別名",
		"sections": []string{`<section id="summary" data-role="summary"><h2>概要</h2><p>別名のテスト．</p></section>`}}, ok("kb_page_create", "created page alias-note v1"))
	effect(toolname.KBPatch, map[string]any{"page": "tlb", "summary": "s", "patches": []any{map[string]any{"op": "replace", "id": "pitfalls", "version": x.pitfallsV0,
		"html": `<section id="pitfalls" data-role="pitfalls"><h2>注意点</h2><p>TLB ミスとページフォールトは別．</p></section>`}}}, ok("kb_patch", "saved page tlb"))
	effect(toolname.KBVerify, map[string]any{"page": "tlb", "section": "summary", "evidence": "re-read the manual"}, func(_ tools.Result, err error) {
		var n int
		x.store.db.QueryRow(`SELECT COUNT(*) FROM kb_verifications WHERE page_id='tlb' AND section_id='summary'`).Scan(&n)
		if err != nil || n != 1 {
			t.Fatalf("kb_verify: %v %d", err, n)
		}
	})
	effect(toolname.KBCorrect, map[string]any{"page": "tlb", "section": "summary", "was": "a", "now": "b", "evidence": "a log"}, func(_ tools.Result, err error) {
		var n int
		x.store.db.QueryRow(`SELECT COUNT(*) FROM kb_corrections WHERE page_id='tlb' AND section_id='summary'`).Scan(&n)
		if err != nil || n != 1 {
			t.Fatalf("kb_correct: %v %d", err, n)
		}
	})
	// Items and node status (the fixtures' maps are subject maps: the same refusal).
	effect(toolname.KBItem, map[string]any{"op": "create", "id": "vm-alias", "ja": "別名", "en": "Alias"}, ok("kb_item create", "created item vm-alias"))
	if it, err := x.h.kb.store.Item(ctx, x.sub, "vm-alias"); err != nil || it.En != "Alias" {
		t.Fatalf("item %+v %v", it, err)
	}
	same(toolname.KBStatus, map[string]any{"map": "os", "item": "vm-tlb", "status": "verified"}, false)
	effect(toolname.KBPropose, map[string]any{"map": "os", "reason": "r", "changes": []any{map[string]any{"op": "insert", "item": "vm-alias", "parent": "vm-tlb"}}},
		func(res tools.Result, err error) {
			if err != nil || !strings.Contains(res.Text, "has NOT run") {
				t.Fatalf("kb_propose %+v %v", res, err)
			}
		})
	// Records and work items.
	effect(toolname.RecordAdd, map[string]any{"type": "weight", "data": map[string]any{"kg": 71.5}}, ok("record_add", `"summary":"71.5 kg"`))
	effect(toolname.RecordUpdate, map[string]any{"id": x.weight, "data": map[string]any{"kg": 69}}, ok("record_update", `"updated":`))
	if d := dataOf(x.record(t, x.weight)); d["kg"] != float64(69) {
		t.Fatalf("record_update %v", d)
	}
	effect(toolname.RecordDelete, map[string]any{"id": x.weight}, ok("record_delete", `"deleted"`))
	if r := x.record(t, x.weight); r.DeletedAt == 0 {
		t.Fatal("record_delete left the record")
	}
	effect(toolname.WorkSave, map[string]any{"id": x.item, "data": map[string]any{"next_step": "bisect"}}, ok("work_save", `"next_step":"bisect"`, `"updated"`))
	effect(toolname.WorkSave, map[string]any{"data": map[string]any{"kind": "task", "title": "Write it up", "status": "planned"}}, ok("work_save new", `"project":"alpha"`))
	effect(toolname.AttemptUpdate, map[string]any{"item": x.item, "approach": "trace", "outcome": "stops on chip 6"}, ok("attempt_update", `"outcome":"stops on chip 6"`))
	if a := x.h.sessionAttempt(x.sub, x.sid); a == nil || sOf(dataOf(a), "summary_by") != "session" {
		t.Fatalf("attempt %+v", a)
	}
	effect(toolname.ProposeRecordType, map[string]any{"definition": map[string]any{"name": "mood", "title": "Mood", "fields": []any{map[string]any{"key": "score", "type": "integer"}}}},
		ok("propose_record_type", "not active yet"))
	effect(toolname.SessionStart, map[string]any{"kind": "chat", "item": x.item, "approach": "ask a chat", "brief": "Goal: x."}, ok("session_start", "has NOT run"))
	for _, k := range []string{proposeRecordType, proposeMap, proposeSession} {
		var n int
		x.store.db.QueryRow(`SELECT COUNT(*) FROM tool_approvals WHERE session_id=? AND tool=? AND json_extract(req, '$.continuation.kind')=? AND state=?`,
			x.sid, toolname.Propose, k, apPending).Scan(&n)
		if n != 1 {
			t.Errorf("propose kind %s: %d pending", k, n)
		}
	}
	// The inbox's tasks: now work items in the inbox.
	effect(toolname.ListTasks, map[string]any{"state": "open"}, ok("list_tasks", "Reply to Dana"))
	effect(toolname.CreateTask, map[string]any{"title": "Call the bank", "body": "before Friday"}, ok("create_task", `"project":""`, `"kind":"task"`))
	effect(toolname.UpdateTask, map[string]any{"id": x.inboxTask, "state": "done"}, ok("update_task", `"status":"done"`))
	if r := x.record(t, x.h.inboxTaskWorkID(x.sub, x.inboxTask)); sOf(dataOf(r), "status") != "done" || r.Project != "" {
		t.Fatalf("task %+v", r)
	}
	// The concierge's looks map to inspect.
	for old, what := range map[string]string{toolname.ListMachines: "machines", toolname.ListProjects: "projects", toolname.InspectDir: "dir", toolname.ListProfiles: "profiles"} {
		covered[old] = true
		n, in, ok, err := x.h.aliasCall(x.tc, old, json.RawMessage(`{"machine":"box","path":"/p"}`))
		if !ok || err != nil || n != toolname.Inspect || !strings.Contains(string(in), `"what":"`+what+`"`) {
			t.Errorf("%s -> %s %s %v", old, n, in, err)
		}
	}
	for name := range toolAliases {
		if !covered[name] {
			t.Errorf("old name %s has no case", name)
		}
	}
}

// Through the relay, an old name from a Claude Code session runs as its new call; an
// old grant of the same meaning is moved to the new key at start.
func TestAliasRelayAndGrantMigration(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	x.ok(t, sid, toolname.KBRead, `{"page":"tlb","section":"summary"}`, "## 概要 {#summary v=")
	if err := x.h.kb.store.SetPageLabel(ctx, "local", "tlb", kb.LabelAsk); err != nil {
		t.Fatal(err)
	}
	for _, g := range []struct{ tool, key string }{{toolname.KBRead, "kb_read:tlb"}, {toolname.KBMap, "kb_read:branch:os/vm-tlb"},
		{toolname.RecordQuery, "kb_read:type:weight"}, {toolname.KBPropose, "kb_structure:os"}} {
		x.store.InsertGrant(&toolGrant{ID: proto.NewID(), SessionID: sid, Owner: "local", Tool: g.tool, GrantKey: g.key, Risk: "other",
			Scope: "session", Title: "t", ApprovalID: "a", CreatedAt: nowMS()})
	}
	if err := x.store.migrateGrantKeys(); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, g := range x.store.LiveGrants(sid, nowMS()) {
		got[g.GrantKey] = g.Tool
	}
	if got["read:page:tlb"] != toolname.Read || got["read:branch:os/vm-tlb"] != toolname.Read || got["read:type:weight"] != toolname.RecordQuery ||
		got["kb_structure:os"] != toolname.KBPropose {
		t.Fatalf("grants %v", got)
	}
	// The migrated grant covers the new call and the old name alike: no card.
	x.ok(t, sid, toolname.Read, `{"handle":"page:tlb#summary"}`, "## 概要 {#summary v=")
	x.ok(t, sid, toolname.KBRead, `{"page":"tlb","section":"pitfalls"}`, "## 注意点 {#pitfalls v=")
	if a, _ := x.store.toolApprovals(`session_id=? AND state=?`, sid, apPending); len(a) != 0 {
		t.Fatalf("a card under the grant %+v", a)
	}
}

// An ask page read through read raises the card with the new key; propose always asks,
// and a session start is never covered by a grant of any key.
func TestHubToolApprovals(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	if err := x.h.kb.store.SetPageLabel(ctx, "local", "tlb", kb.LabelAsk); err != nil {
		t.Fatal(err)
	}
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	r := x.call(t, sid, toolname.Read, `{"handle":"page:tlb"}`)
	if r.IsError || !strings.Contains(r.Content, "has NOT run") {
		t.Fatalf("ask read %+v", r)
	}
	a, _ := x.store.toolApprovals(`session_id=?`, sid)
	if len(a) != 1 || a[0].Tool != toolname.Read || a[0].Doc.GrantKey != "read:page:tlb" {
		t.Fatalf("request %+v", a)
	}
	x.approve(t, r.Event, "session")
	if um := x.fw.next(proto.TUserMessage).(*proto.UserMessage); !strings.Contains(um.Text, "TLB") {
		t.Fatalf("note %+v", um)
	}
	x.ok(t, sid, toolname.Read, `{"handle":"page:tlb#summary"}`, "## 概要 {#summary v=")
	// A search names the ask page by handle and title only.
	if s := x.ok(t, sid, toolname.Search, `{"q":"シュートダウン","store":"pages"}`); !strings.Contains(s, "page:tlb") {
		t.Fatalf("search %s", s)
	}
	// Map proposals: a grant of any key does not cover them.
	for _, key := range []string{"", "kb_structure:os"} {
		x.store.InsertGrant(&toolGrant{ID: proto.NewID(), SessionID: sid, Owner: "local", Tool: toolname.Propose, GrantKey: key, Risk: "other",
			Scope: "session", Title: "x", ApprovalID: "y", CreatedAt: nowMS()})
	}
	r = x.call(t, sid, toolname.Propose, `{"kind":"map","map":"os","reason":"r","changes":[{"op":"insert","item":"vm-tlb2","new":{"id":"vm-tlb2","ja":"二","en":"Two"},"parent":"vm-tlb"}]}`)
	if r.IsError || !strings.Contains(r.Content, "has NOT run") {
		t.Fatalf("map proposal ran: %+v", r)
	}
	r = x.call(t, sid, toolname.Propose, `{"kind":"nope"}`)
	if !r.IsError || !strings.Contains(r.Content, "record_type, map or session") {
		t.Fatalf("bad kind %+v", r)
	}
}

// The inbox's tasks are copied to work items once, at start: the state maps to a
// status, the items become links, the revision is the job's, and a second run copies
// nothing.
func TestInboxTasksBecomeWorkItems(t *testing.T) {
	x := newInboxHub(t, nil)
	x.ingest(t, "angel", ingestToken, `{"text":"review PR 42","author":"carol"}`)
	item := x.items(t, "")[0].ID
	st := x.h.inbox.store
	ids := map[string]int64{}
	for _, state := range []string{inbox.TaskProposed, inbox.TaskOpen, inbox.TaskDone, inbox.TaskDismissed} {
		tk := &inbox.Task{OwnerSub: x.sub, Title: "Task " + state, Body: "why " + state, State: state, Source: inbox.TaskByModel,
			ItemIDs: []int64{item}, Due: "2026-12-24"}
		if err := st.InsertTask(tk); err != nil {
			t.Fatal(err)
		}
		ids[state] = tk.ID
	}
	x.h.migrateInboxTasks()
	x.h.migrateInboxTasks()
	recs, _, _ := x.h.records.Find(x.sub, records.Query{Types: []string{workType}, NoProject: true})
	if len(recs) != 4 {
		t.Fatalf("work items %d", len(recs))
	}
	want := map[string]string{inbox.TaskProposed: "proposed", inbox.TaskOpen: "planned", inbox.TaskDone: "done", inbox.TaskDismissed: "closed"}
	for state, id := range ids {
		r, err := x.h.records.Get(x.sub, x.h.inboxTaskWorkID(x.sub, id))
		if err != nil {
			t.Fatal(err)
		}
		d := dataOf(r)
		if d["kind"] != "task" || d["status"] != want[state] || d["summary"] != "why "+state || d["due"] != "2026-12-24" ||
			asJSON(d["links"]) != fmt.Sprintf(`["inbox:%d"]`, item) || r.Project != "" {
			t.Errorf("%s: %+v %v", state, d, r.Project)
		}
		revs, _ := x.h.records.Revisions(x.sub, r.ID)
		if len(revs) != 1 || revs[0].EditorKind != records.EditorJob {
			t.Errorf("%s: revisions %+v", state, revs)
		}
	}
	if tk := inboxWork(t, x.chatHub); len(tk) != 4 {
		t.Fatalf("inbox work %d", len(tk))
	}
}
