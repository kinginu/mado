package hub

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/toolname"
)

// Work items, attempts and session_start (DESIGN §39), against a hub with a fake worker.

// workHub is an m31 hub with a project page "alpha" whose defaults name the worker.
func workHub(t *testing.T) *m31 {
	t.Helper()
	x := newM31(t, allCaps)
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "alpha", "path": "Projects/alpha/alpha", "html": projectHTML("alpha", "進行中", "a")}, nil, 201)
	x.mustDo(t, "PUT", "/api/kb/projects/alpha/settings", map[string]any{"machine": "box", "cwd": "/proj/a"}, nil, 200)
	return x
}

func (x *m31) workItem(t *testing.T, kind, title string) int64 {
	t.Helper()
	var v struct{ ID int64 }
	x.mustDo(t, "POST", "/api/records", map[string]any{"type": "work", "project": "alpha",
		"data": map[string]any{"kind": kind, "title": title, "status": "active"}}, &v, 201)
	return v.ID
}

// relay calls a hub tool as a Claude Code session does and waits for its result.
func (x *m31) relay(t *testing.T, sid, callID, name, args string) *proto.ToolResult {
	t.Helper()
	x.fw.send(&proto.ToolCall{SessionID: sid, CallID: callID, Name: name, Args: json.RawMessage(args)})
	for {
		if r := x.fw.next(proto.TToolResult).(*proto.ToolResult); r.CallID == callID {
			return r
		}
	}
}

func (x *m31) projectChat(t *testing.T) string {
	t.Helper()
	id, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	x.mustDo(t, "PATCH", "/api/sessions/"+id, map[string]any{"project": "alpha"}, nil, 200)
	return id
}

func attemptData(t *testing.T, x *m31, id int64) map[string]any {
	t.Helper()
	r, err := x.h.records.Get("local", id)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]any{}
	json.Unmarshal(r.Data, &m)
	return m
}

// A session writes only its own attempt's summary; adopting is not its to do; the hub
// stamps the session, its model and the time.
func TestAttemptOnlyOwn(t *testing.T) {
	x := workHub(t)
	item := x.workItem(t, "investigation", "Ring hangs")
	a, b := x.projectChat(t), x.projectChat(t)
	if r := x.relay(t, a, "1", toolname.AttemptUpdate, `{"outcome":"x"}`); !r.IsError || !strings.Contains(r.Content, "has no attempt") {
		t.Fatalf("no attempt: %+v", r)
	}
	ra := x.relay(t, a, "2", toolname.AttemptUpdate, `{"item":`+itoa64(item)+`,"approach":"trace the stop","goal":"find where it stops"}`)
	rb := x.relay(t, b, "3", toolname.AttemptUpdate, `{"item":`+itoa64(item)+`,"approach":"split semaphores"}`)
	if ra.IsError || rb.IsError {
		t.Fatalf("open: %+v %+v", ra, rb)
	}
	var oa, ob struct{ Attempt int64 }
	json.Unmarshal([]byte(ra.Content), &oa)
	json.Unmarshal([]byte(rb.Content), &ob)
	if r := x.relay(t, a, "4", toolname.AttemptUpdate, `{"outcome":"stops on chip 6","verified":[{"statement":"6 of 20 runs hang","evidence":"run.log lines 10-40"}]}`); r.IsError {
		t.Fatalf("update: %+v", r)
	}
	da, db := attemptData(t, x, oa.Attempt), attemptData(t, x, ob.Attempt)
	if da["outcome"] != "stops on chip 6" || da["session_id"] != a || da["summary_by"] != "session" || da["model"] == nil || da["summary_at"] == nil {
		t.Fatalf("own attempt %v", da)
	}
	if db["outcome"] != nil || db["session_id"] != b {
		t.Fatalf("the other attempt changed: %v", db)
	}
	if r := x.relay(t, a, "5", toolname.AttemptUpdate, `{"status":"adopted"}`); !r.IsError || !strings.Contains(r.Content, "person") {
		t.Fatalf("adopt by the session: %+v", r)
	}
	// A record update reaches only the session's own attempt, and not its decision.
	for i, c := range []struct{ args, want string }{{`{"id":` + itoa64(ob.Attempt) + `,"data":{"outcome":"mine now"}}`, "only its own"},
		{`{"id":` + itoa64(oa.Attempt) + `,"data":{"status":"adopted"}}`, "person"}} {
		if r := x.relay(t, a, "6"+itoa64(int64(i)), toolname.RecordUpdate, c.args); !r.IsError || !strings.Contains(r.Content, c.want) {
			t.Fatalf("record_update on an attempt: %+v", r)
		}
	}
	if r := x.relay(t, a, "7", toolname.AttemptUpdate, `{"item":999,"outcome":"y"}`); !r.IsError {
		t.Fatalf("attempt on another item: %+v", r)
	}
	// Reading: the item with both attempts in time order, one in full.
	r := x.relay(t, b, "8", toolname.WorkItem, `{"id":`+itoa64(item)+`}`)
	if r.IsError || strings.Index(r.Content, "trace the stop") > strings.Index(r.Content, "split semaphores") || strings.Contains(r.Content, "brief") {
		t.Fatalf("work_item: %+v", r)
	}
	if r := x.relay(t, b, "9", toolname.WorkItem, `{"id":`+itoa64(item)+`,"attempt":`+itoa64(oa.Attempt)+`}`); r.IsError || !strings.Contains(r.Content, "run.log") {
		t.Fatalf("work_item attempt: %+v", r)
	}
	if r := x.relay(t, b, "10", toolname.WorkItems, `{}`); r.IsError || !strings.Contains(r.Content, "Ring hangs") || !strings.Contains(r.Content, "attempts 2 (2 ongoing)") {
		t.Fatalf("work_items: %+v", r)
	}
	// work_save stamps the date and keeps the kind's fields.
	if r := x.relay(t, b, "11", toolname.WorkSave, `{"id":`+itoa64(item)+`,"data":{"next_step":"compare the two"}}`); r.IsError || !strings.Contains(r.Content, `"updated"`) {
		t.Fatalf("work_save: %+v", r)
	}
}

// session_start always raises a card, even with a grant and auto_allow_all; Edit changes
// the brief; the approval starts the session with its attempt and the brief as the first
// message; the caller gets the two ids; the daily cap refuses with a reason.
func TestSessionStartAlwaysAsks(t *testing.T) {
	x := workHub(t)
	p, _ := x.store.Profile("r")
	p.AutoAllowAll = true
	if err := x.store.PutProfile(*p); err != nil {
		t.Fatal(err)
	}
	item := x.workItem(t, "issue", "Ring hangs")
	a := x.projectChat(t)
	// a grant for the tool with every key there could be: it must not apply
	for _, tool := range []string{toolname.SessionStart, toolname.Propose} {
		for _, key := range []string{"", tool, "session"} {
			x.store.InsertGrant(&toolGrant{ID: proto.NewID(), SessionID: a, Owner: "local", Tool: tool, GrantKey: key, Risk: "other",
				Scope: "session", Title: "x", ApprovalID: "y", CreatedAt: nowMS()})
		}
	}
	// The old name (through the alias) and the new call both ask.
	start := `{"kind":"code","item":` + itoa64(item) + `,"approach":"dump credits","brief":"Goal: find the stall."}`
	if r := x.relay(t, a, "s0", toolname.Propose, `{"kind":"session","session_kind":"code","item":`+itoa64(item)+`,"approach":"x","brief":"y"}`); r.IsError ||
		!strings.Contains(r.Content, "has NOT run") {
		t.Fatalf("propose kind=session ran without a card: %+v", r)
	}
	if ap, _ := x.store.toolApprovals(`session_id=? AND state=?`, a, apPending); len(ap) == 1 {
		x.mustDo(t, "POST", "/api/approvals/"+ap[0].ID, map[string]any{"decision": "reject"}, nil, 200)
		x.fw.next(proto.TUserMessage)
	}
	r := x.relay(t, a, "s1", toolname.SessionStart, start)
	var card struct {
		ApprovalID string `json:"approval_id"`
	}
	json.Unmarshal(r.Event, &card)
	if r.IsError || !strings.Contains(r.Content, "has NOT run") || card.ApprovalID == "" {
		t.Fatalf("session_start ran without a card: %+v", r)
	}
	var view map[string]any
	x.getJSON(t, "/api/approvals/"+card.ApprovalID, &view)
	if d := view["detail"].(map[string]any); d["text"] != "Goal: find the stall." || !strings.Contains(asJSON(d["fields"]), "/proj/a") {
		t.Fatalf("card %v", view)
	}
	done := make(chan map[string]any, 1)
	go func() {
		var out map[string]any
		x.do(t, "POST", "/api/approvals/"+card.ApprovalID, map[string]any{"decision": "approve", "edit": map[string]any{"brief": "Goal: dump the credits."}}, &out)
		done <- out
	}()
	sf := x.fw.next(proto.TStartSession).(*proto.StartSession)
	if sf.CWD != "/proj/a" {
		t.Fatalf("start %+v", sf)
	}
	x.fw.send(&proto.Ack{Ref: sf.ID, OK: true})
	<-done
	um := x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if um.SessionID != sf.SessionID || um.Text != "Goal: dump the credits." || !strings.Contains(string(um.Content), prompts.AttemptNote[strings.LastIndex(prompts.AttemptNote, "%s)")+3:]) {
		t.Fatalf("first message %+v %s", um, um.Content)
	}
	note := x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if note.SessionID != a || !strings.Contains(note.Text, "session_id: "+sf.SessionID) || !strings.Contains(note.Text, "attempt_id: ") {
		t.Fatalf("caller's note %+v", note)
	}
	att := x.h.sessionAttempt("local", sf.SessionID)
	if att == nil {
		t.Fatal("no attempt")
	}
	d := dataOf(att)
	if d["brief"] != "Goal: dump the credits." || iOf(d, "item") != item || d["started_by"] != a || d["status"] != "ongoing" || att.Project != "alpha" {
		t.Fatalf("attempt %v", d)
	}
	if x.store.SessionProject(sf.SessionID) != "alpha" {
		t.Fatal("the new session has no project")
	}
	if r := x.relay(t, a, "s2", toolname.SessionStatus, `{"session":"`+sf.SessionID+`"}`); r.IsError || !strings.Contains(r.Content, `"approach":"dump credits"`) {
		t.Fatalf("session_status %+v", r)
	}
	// The cap counts the day's requests that were not turned down.
	x.h.cfg.Work.StartsPerDay = 2
	if r := x.relay(t, a, "s3", toolname.SessionStart, start); r.IsError {
		t.Fatalf("second: %+v", r)
	}
	if r := x.relay(t, a, "s4", toolname.SessionStart, start); !r.IsError || !strings.Contains(r.Content, "starts_per_day") {
		t.Fatalf("over the cap: %+v", r)
	}
	recs, _, _ := x.h.records.Find("local", records.Query{Types: []string{attemptType}})
	if len(recs) != 1 {
		t.Fatalf("attempts %d", len(recs))
	}
}

func asJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

// The tool definitions are the same bytes for every session and every turn.
func TestWorkToolDefsStable(t *testing.T) {
	x := workHub(t)
	a, b := x.projectChat(t), x.projectChat(t)
	sa, _ := x.store.Session(a)
	sb, _ := x.store.Session(b)
	da, _ := json.Marshal(x.h.toolsFor(x.h.sessionToolCtx(sa)).ToolDefs())
	db, _ := json.Marshal(x.h.toolsFor(x.h.sessionToolCtx(sb)).ToolDefs())
	x.mustDo(t, "PATCH", "/api/sessions/"+a, map[string]any{"project": ""}, nil, 200)
	da2, _ := json.Marshal(x.h.toolsFor(x.h.sessionToolCtx(sa)).ToolDefs())
	if string(da) != string(db) || string(da) != string(da2) || !strings.Contains(string(da), `"name":"propose"`) {
		t.Fatal("the definitions differ between sessions or after a project change")
	}
}

// A session that stops without a summary gets the hub's draft from its transcript:
// marked, with unproven results under inferred, written once, never over a session's.
func TestAttemptDraftFromTranscript(t *testing.T) {
	x := newDigestHub(t, t.TempDir(), nil)
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "alpha", "path": "Projects/alpha/alpha", "html": projectHTML("alpha", "進行中", "a")}, nil, 201)
	var it struct{ ID int64 }
	x.mustDo(t, "POST", "/api/records", map[string]any{"type": "work", "project": "alpha",
		"data": map[string]any{"kind": "investigation", "title": "Ring hangs", "status": "active"}}, &it, 201)
	add := func(sid string, extra map[string]any) int64 {
		d := map[string]any{"item": it.ID, "session_id": sid, "approach": "trace it", "status": "ongoing", "brief": "Goal: trace.",
			"outcome": "stale summary text"}
		for k, v := range extra {
			d[k] = v
		}
		b, _ := json.Marshal(d)
		r, err := x.h.records.Add("local", "Asia/Tokyo", records.NewRecord{Type: attemptType, Data: b, Project: "alpha",
			SourceKind: records.SourceJob, SourceSessionID: sid}, records.Editor{Kind: records.EditorJob})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	quiet := x.chatSession(t, "local", KindChat)
	x.addEvents(t, quiet, time.Now().Add(-2*time.Hour), userEv("Trace where the ring stops."),
		asstEv("I ran the ring 20 times: 6 runs hung on chip 6 (run.log). Probably the semaphore is reused."))
	own := x.chatSession(t, "local", KindChat)
	x.addEvents(t, own, time.Now().Add(-2*time.Hour), userEv("Another try."), asstEv("Done."))
	busy := x.chatSession(t, "local", KindChat)
	x.addEvents(t, busy, time.Now().Add(-time.Minute), userEv("Still going."), asstEv("Working."))
	drafted := add(quiet, nil)
	written := add(own, map[string]any{"summary_by": "session"})
	recent := add(busy, nil)
	answer, _ := json.Marshal(map[string]any{"goal": "find the stop", "outcome": "stops on chip 6",
		"verified":  []map[string]string{{"statement": "6 of 20 runs hang", "evidence": "run.log: 6/20 hung"}, {"statement": "chip 6 is the one", "evidence": ""}},
		"inferred":  []string{"the semaphore is reused"},
		"dead_ends": []string{}, "next_step": "split the semaphore"})
	x.script(chatStream("a1", string(answer)))
	x.h.digests.draftAttempts(time.Now())
	if n := x.llm.count(); n != 1 {
		t.Fatalf("model calls %d", n)
	}
	in := lastUserText(x.llm.req(0))
	if sys, _ := x.llm.req(0)["system"].(string); sys != prompts.AttemptDraft || !strings.Contains(in, "6 runs hung on chip 6") || strings.Contains(in, "stale summary") {
		t.Fatalf("draft input %s", in)
	}
	d := attemptDataOf(t, x.h, drafted)
	if d["summary_by"] != "hub" || d["outcome"] != "stops on chip 6" || len(d["verified"].([]any)) != 1 ||
		!strings.Contains(asJSON(d["inferred"]), "chip 6 is the one") || !strings.Contains(asJSON(d["inferred"]), "semaphore") {
		t.Fatalf("draft %v", d)
	}
	if d := attemptDataOf(t, x.h, written); d["summary_by"] != "session" || d["outcome"] != "stale summary text" {
		t.Fatalf("a session's summary was replaced: %v", d)
	}
	if d := attemptDataOf(t, x.h, recent); d["summary_by"] != nil {
		t.Fatalf("a running session was drafted: %v", d)
	}
	x.h.digests.draftAttempts(time.Now())
	if n := x.llm.count(); n != 1 {
		t.Fatalf("drafted twice: %d calls", n)
	}
}

func attemptDataOf(t *testing.T, h *Hub, id int64) map[string]any {
	t.Helper()
	r, err := h.records.Get("local", id)
	if err != nil {
		t.Fatal(err)
	}
	return dataOf(r)
}

// The browser's work views: the project's items with attempt counts, the prefilled
// brief, adopt by the person.
func TestWorkAPI(t *testing.T) {
	x := workHub(t)
	item := x.workItem(t, "design", "Scale granularity")
	a := x.projectChat(t)
	r := x.relay(t, a, "1", toolname.AttemptUpdate, `{"item":`+itoa64(item)+`,"approach":"per 32 elements","outcome":"PCC 0.9998"}`)
	var oa struct{ Attempt int64 }
	json.Unmarshal([]byte(r.Content), &oa)
	var list struct {
		Items []struct {
			ID       int64
			Attempts int
			Ongoing  int
		}
	}
	x.mustDo(t, "GET", "/api/kb/projects/alpha/work", nil, &list, 200)
	if len(list.Items) != 1 || list.Items[0].Attempts != 1 || list.Items[0].Ongoing != 1 {
		t.Fatalf("work list %+v", list)
	}
	var brief struct{ Brief, Machine, CWD string }
	x.mustDo(t, "GET", "/api/work/"+itoa64(item)+"/brief", nil, &brief, 200)
	if !strings.Contains(brief.Brief, "per 32 elements (ongoing): PCC 0.9998") || !strings.Contains(brief.Brief, prompts.BriefWorktreeLine) ||
		!strings.Contains(brief.Brief, "Out of scope:") || brief.Machine != "box" {
		t.Fatalf("brief %+v", brief)
	}
	x.mustDo(t, "POST", "/api/attempts/"+itoa64(oa.Attempt)+"/decide", map[string]any{"decision": "adopt", "note": "smaller error"}, nil, 200)
	var one struct {
		Item     apiRecord
		Attempts []apiRecord
	}
	x.mustDo(t, "GET", "/api/work/"+itoa64(item), nil, &one, 200)
	if !strings.Contains(string(one.Item.Data), `"adopted":`+itoa64(oa.Attempt)) || !strings.Contains(string(one.Attempts[0].Data), `"status":"adopted"`) {
		t.Fatalf("adopt %s %s", one.Item.Data, one.Attempts[0].Data)
	}
	// The session cannot reopen it.
	if r := x.relay(t, a, "2", toolname.AttemptUpdate, `{"status":"ongoing","next_step":"x"}`); r.IsError || !strings.Contains(r.Content, `"status":"adopted"`) {
		t.Fatalf("session status after adopt %+v", r)
	}
}

// fpuHTML is a note page with an Observed section carrying its facts.
func fpuHTML(rule string) string {
	return `<article data-type="note"><header><h1>FPU rounding</h1></header>
<section id="summary" data-role="summary"><h2>概要</h2><p>丸めの規則．</p></section>
<section id="rounding" data-role="part" data-basis="observed" data-observed="2026-11-20" data-commit="9f3c2e1" data-env="P300" data-depends="tt_llk/sfpu_add.h"><h2>丸めの規則</h2><p>` + rule + `</p></section>
<section id="bh" data-role="part" data-basis="hypothesis"><h2>Blackhole</h2><p>同じと考えている．</p></section>
<section id="sources" data-role="sources"><h2>出典</h2><ul><li>なし．</li></ul></section></article>`
}

const citingHTML = `<article data-type="note"><header><h1>GEMM error</h1></header>
<section id="summary" data-role="summary"><h2>概要</h2><p>誤差の見積もり．</p></section>
<section id="bias" data-role="part"><h2>誤差の偏り</h2><p>丸めは <a href="page:fpu#rounding">切り捨て</a> なので偏る．</p></section>
<section id="sources" data-role="sources"><h2>出典</h2><ul><li>なし．</li></ul></section></article>`

// A correction keeps what was believed and flags the citing page; the reader view tags
// each section; Still holds clears the flag; the attempt lists the change.
func TestBasisCorrectionAndTags(t *testing.T) {
	x := workHub(t)
	x.mustDo(t, "PUT", "/api/kb/folders/basis", map[string]any{"path": "Projects", "basis": "observed"}, nil, 200)
	x.mustDo(t, "PUT", "/api/kb/folders/basis", map[string]any{"path": "Textbook", "basis": "settled"}, nil, 200)
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "fpu", "path": "Projects/alpha/fpu", "html": fpuHTML("add は切り捨て．")}, nil, 201)
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "gemm", "path": "Textbook/gemm", "html": citingHTML}, nil, 201)
	if st := x.do(t, "POST", "/api/kb/pages", map[string]any{"id": "bad", "path": "Projects/alpha/bad",
		"html": strings.Replace(fpuHTML("x"), `data-basis="hypothesis"`, `data-basis="maybe"`, 1)}, nil); st != 422 {
		t.Fatalf("a bad label was saved: %d", st)
	}
	item := x.workItem(t, "investigation", "Rounding")
	a := x.projectChat(t)
	x.relay(t, a, "0", toolname.AttemptUpdate, `{"item":`+itoa64(item)+`,"approach":"sweep all exponent gaps"}`)
	r := x.relay(t, a, "1", toolname.KBRead, `{"page":"fpu"}`)
	for _, want := range []string{"[page default observed]", "[observed 2026-11-20 9f3c2e1 P300; depends tt_llk/sfpu_add.h]", "{#bh role=part v=1} [hypothesis]"} {
		if !strings.Contains(r.Content, want) {
			t.Fatalf("reader view lacks %q:\n%s", want, r.Content)
		}
	}
	if !strings.Contains(r.Content, "{#summary v=1} [observed ") {
		t.Fatalf("the summary does not inherit the folder's label:\n%s", r.Content)
	}
	today := x.h.today("local")
	if r := x.relay(t, a, "2", toolname.KBVerify, `{"page":"fpu","section":"rounding","evidence":"rounding_sweep.py, 65536 pairs"}`); r.IsError {
		t.Fatalf("verify %+v", r)
	}
	// An ordinary patch of an Observed section saves and points at kb_correct.
	r = x.relay(t, a, "3", toolname.KBPatch, `{"page":"fpu","summary":"wording","patches":[{"op":"replace","id":"rounding","version":1,"html":`+
		jsonStr(`<section id="rounding" data-role="part" data-basis="observed" data-observed="2026-11-20" data-commit="9f3c2e1" data-env="P300"><h2>丸めの規則</h2><p>add は切り捨てる．</p></section>`)+`}]}`)
	if r.IsError || !strings.Contains(r.Content, "rounding is Observed") || !strings.Contains(r.Content, "op=correct") {
		t.Fatalf("patch %+v", r)
	}
	r = x.relay(t, a, "4", toolname.KBCorrect, `{"page":"fpu","section":"rounding","version":2,"was":"add/sub truncate (RTZ)","now":"round to nearest even below a gap of 10",`+
		`"evidence":"rounding_sweep.py over every exponent gap","html":`+jsonStr(`<section id="rounding" data-role="part" data-basis="observed" data-observed="`+today+`" data-commit="9f3c2e1" data-env="P300"><h2>丸めの規則</h2><p>指数差 9 以下は最近接偶数．</p></section>`)+`}`)
	if r.IsError || !strings.Contains(r.Content, "1 citing section(s) flagged") {
		t.Fatalf("correct %+v", r)
	}
	r = x.relay(t, a, "5", toolname.KBRead, `{"page":"fpu","section":"rounding"}`)
	if !strings.Contains(r.Content, "[corrected "+today+`: was "add/sub truncate (RTZ)"]`) || !strings.Contains(r.Content, "re-verified "+today) {
		t.Fatalf("corrected tag:\n%s", r.Content)
	}
	r = x.relay(t, a, "6", toolname.KBRead, `{"page":"gemm"}`)
	if !strings.Contains(r.Content, "[page default settled]") || !strings.Contains(r.Content, "[basis changed: cites fpu#rounding, corrected "+today) {
		t.Fatalf("citing tag:\n%s", r.Content)
	}
	// History: the old text is in the versions, the correction in the list.
	var n int
	x.store.db.QueryRow(`SELECT COUNT(*) FROM kb_page_versions WHERE page_id='fpu' AND html LIKE '%add は切り捨て．%'`).Scan(&n)
	if n == 0 {
		t.Fatal("the old statement is gone from the versions")
	}
	var cs struct{ Corrections []basisCorrection }
	x.mustDo(t, "GET", "/api/kb/projects/alpha/corrections", nil, &cs, 200)
	if len(cs.Corrections) != 1 || cs.Corrections[0].SessionID != a || cs.Corrections[0].Heading != "丸めの規則" {
		t.Fatalf("corrections %+v", cs)
	}
	var basis pageBasisView
	x.mustDo(t, "GET", "/api/kb/pages/fpu/basis", nil, &basis, 200)
	if s := basis.Sections["rounding"]; s.Label != "observed" || len(s.Verified) != 1 || len(s.Corrections) != 1 || s.Session != a {
		t.Fatalf("basis %+v", s)
	}
	if d := dataOf(x.h.sessionAttempt("local", a)); !strings.Contains(asJSON(d["changed"]), `"correction":`+itoa64(cs.Corrections[0].ID)) {
		t.Fatalf("attempt changed %v", d["changed"])
	}
	var review struct{ Flags []basisFlag }
	x.mustDo(t, "GET", "/api/kb/review", nil, &review, 200)
	if len(review.Flags) != 1 || review.Flags[0].PageID != "gemm" || review.Flags[0].SectionID != "bias" {
		t.Fatalf("review %+v", review)
	}
	x.mustDo(t, "POST", "/api/kb/review", map[string]any{"page": "gemm", "section": "bias", "correction": cs.Corrections[0].ID, "state": "holds"}, nil, 200)
	x.mustDo(t, "GET", "/api/kb/review", nil, &review, 200)
	if len(review.Flags) != 0 {
		t.Fatalf("still open %+v", review)
	}
	if r := x.relay(t, a, "7", toolname.KBRead, `{"page":"gemm"}`); strings.Contains(r.Content, "basis changed") {
		t.Fatalf("flag after Still holds:\n%s", r.Content)
	}
}

func jsonStr(s string) string { b, _ := json.Marshal(s); return string(b) }

// An archive of the project holds its work items, attempts, corrections, verifications
// and flags, and the restore brings them back.
func TestArchiveKeepsWorkAndCorrections(t *testing.T) {
	x := workHub(t)
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "fpu", "path": "Projects/alpha/fpu", "html": fpuHTML("add は切り捨て．")}, nil, 201)
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "gemm", "path": "Projects/alpha/gemm", "html": citingHTML}, nil, 201)
	item := x.workItem(t, "issue", "Rounding")
	b, _ := json.Marshal(map[string]any{"item": item, "approach": "sweep", "status": "ongoing"})
	if _, err := x.h.records.Add("local", "UTC", records.NewRecord{Type: attemptType, Data: b, Project: "alpha", SourceKind: records.SourceJob},
		records.Editor{Kind: records.EditorJob}); err != nil {
		t.Fatal(err)
	}
	x.mustDo(t, "POST", "/api/kb/pages/fpu/sections/rounding/verify", map[string]any{"evidence": "sweep"}, nil, 201)
	x.mustDo(t, "POST", "/api/kb/pages/fpu/sections/rounding/corrections", map[string]any{"was": "RTZ", "now": "RNE", "evidence": "sweep"}, nil, 201)
	count := func() string {
		var out []string
		for _, q := range []string{`SELECT COUNT(*) FROM records WHERE project='alpha' AND type IN ('work','attempt')`,
			`SELECT COUNT(*) FROM kb_corrections`, `SELECT COUNT(*) FROM kb_verifications`, `SELECT COUNT(*) FROM kb_basis_flags`} {
			var n int
			x.store.db.QueryRow(q).Scan(&n)
			out = append(out, itoa64(int64(n)))
		}
		return strings.Join(out, ",")
	}
	if c := count(); c != "2,1,1,1" {
		t.Fatalf("before %s", c)
	}
	var row ArchiveRow
	x.mustDo(t, "POST", "/api/kb/projects/alpha/archive", map[string]any{"scope": "all"}, &row, 200)
	if c := count(); c != "0,0,0,0" {
		t.Fatalf("after the archive %s", c)
	}
	x.mustDo(t, "POST", "/api/kb/archives/"+row.ID+"/restore", nil, &row, 200)
	if c := count(); c != "2,1,1,1" || row.State != "restored" {
		t.Fatalf("after the restore %s %+v", c, row)
	}
	var review struct{ Flags []basisFlag }
	x.mustDo(t, "GET", "/api/kb/review?project=alpha", nil, &review, 200)
	if len(review.Flags) != 1 || review.Flags[0].Correction.Was != "RTZ" {
		t.Fatalf("review after the restore %+v", review)
	}
}
