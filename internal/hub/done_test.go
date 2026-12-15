package hub

import (
	"encoding/json"
	"testing"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/toolname"
)

// The done mark and the work item in the session views (DESIGN §41.7).

func (x *m31) view(t *testing.T, id string) apiSessionView {
	t.Helper()
	var one struct {
		Session apiSessionView `json:"session"`
	}
	x.mustDo(t, "GET", "/api/sessions/"+id, nil, &one, 200)
	return one.Session
}

func (x *m31) listed(t *testing.T, id string) apiSessionView {
	t.Helper()
	var list struct {
		Sessions []apiSessionView `json:"sessions"`
	}
	x.mustDo(t, "GET", "/api/sessions", nil, &list, 200)
	for _, s := range list.Sessions {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("%s not listed", id)
	return apiSessionView{}
}

func (x *m31) setDone(t *testing.T, id string, on bool) {
	t.Helper()
	var out struct {
		Session apiSessionView `json:"session"`
	}
	x.mustDo(t, "PATCH", "/api/sessions/"+id, map[string]any{"done": on}, &out, 200)
	if out.Session.Done != on {
		t.Fatalf("PATCH done=%v answered %+v", on, out.Session)
	}
}

func TestDoneColumnMigration(t *testing.T) {
	x := newM31(t, allCaps)
	if err := x.store.setupDone(); err != nil { // a second run meets the column
		t.Fatal(err)
	}
	var n int
	if err := x.store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('session_opts') WHERE name='done_at'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("done_at column %d %v", n, err)
	}
	id := x.newChat(t, "", "")
	if x.store.SessionDone(id) {
		t.Fatal("a new session is done")
	}
}

func TestDonePatchListAndOwnership(t *testing.T) {
	x := newM31(t, allCaps)
	chat := x.newChat(t, "", "")
	code, _ := x.createChat(t, map[string]any{"kind": "code", "machine": x.mID, "cwd": "/proj/a", "profile": "r"})
	for _, id := range []string{chat, code} {
		if x.view(t, id).Done || x.listed(t, id).Done {
			t.Fatalf("%s done before the mark", id)
		}
		x.setDone(t, id, true)
		if !x.view(t, id).Done || !x.listed(t, id).Done {
			t.Fatalf("%s: mark not in the views", id)
		}
	}
	// Another user cannot see or change it.
	bob := x.loginAs(t, "bob-sub", false)
	var me struct{ CSRF string }
	resp, _ := bob.Get(x.srv.URL + "/api/me")
	json.NewDecoder(resp.Body).Decode(&me)
	resp.Body.Close()
	if st := apiDo(t, bob, x.srv.URL, me.CSRF, "PATCH", "/api/sessions/"+chat, map[string]any{"done": false}, nil); st != 404 {
		t.Fatalf("another user's PATCH %d", st)
	}
	if !x.store.SessionDone(chat) {
		t.Fatal("another user cleared the mark")
	}
	// Worker traffic on the code session leaves the mark alone.
	x.fw.send(&proto.SessionState{SessionID: code, State: proto.StateRunning})
	x.fw.send(&proto.Event{SessionID: code, Seq: 1, Raw: json.RawMessage(`{"type":"assistant","message":{"id":"m1","model":"org/A","content":[{"type":"text","text":"working"}]}}`)})
	waitFor(t, func() bool { return x.store.MaxSeq(code) == 1 })
	x.fw.send(&proto.SessionState{SessionID: code, State: proto.StateIdle})
	waitFor(t, func() bool { s, _ := x.store.Session(code); return s.State == proto.StateIdle })
	if !x.view(t, code).Done {
		t.Fatal("worker events cleared the mark")
	}
	// Off again; a repeated value is accepted.
	x.setDone(t, chat, false)
	x.setDone(t, chat, false)
	if x.listed(t, chat).Done {
		t.Fatal("still done after done=false")
	}
}

func TestDoneClearedByOwnerSend(t *testing.T) {
	x := newM31(t, allCaps)
	// hub chat
	chat := x.newChat(t, "", "")
	x.setDone(t, chat, true)
	x.mustDo(t, "POST", "/api/sessions/"+chat+"/send", map[string]any{"text": "hi"}, nil, 202)
	if x.store.SessionDone(chat) {
		t.Fatal("hub chat: send kept the mark")
	}
	x.h.runner.Wait(chat)
	x.setDone(t, chat, true)
	x.h.appendNoteAs(chat, "a note from an approval", "approval") // not the owner's message
	if !x.store.SessionDone(chat) {
		t.Fatal("hub chat: a note cleared the mark")
	}
	// Claude Code chat
	cc, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	x.setDone(t, cc, true)
	x.mustDo(t, "POST", "/api/sessions/"+cc+"/send", map[string]any{"text": "hi"}, nil, 202)
	x.fw.next(proto.TUserMessage)
	if x.store.SessionDone(cc) {
		t.Fatal("claude chat: send kept the mark")
	}
	// code session
	code, _ := x.createChat(t, map[string]any{"kind": "code", "machine": x.mID, "cwd": "/proj/a", "profile": "r"})
	x.setDone(t, code, true)
	x.mustDo(t, "POST", "/api/sessions/"+code+"/send", map[string]any{"text": "go on"}, nil, 202)
	x.fw.next(proto.TUserMessage)
	if x.store.SessionDone(code) {
		t.Fatal("code session: send kept the mark")
	}
	// A refused send keeps it.
	x.setDone(t, code, true)
	x.mustDo(t, "POST", "/api/sessions/"+code+"/send", map[string]any{"text": " "}, nil, 400)
	if !x.store.SessionDone(code) {
		t.Fatal("a refused send cleared the mark")
	}
	// Resume: a scheduled one carries the mark over, the owner's Resume does not.
	x.h.store.UpdateSessionState(x.mID, &proto.SessionState{SessionID: code, State: proto.StateExited, ClaudeSessionID: "5d1e2f3a-4b5c-4d6e-8f70-81a2b3c4d5e6"})
	s, _ := x.store.Session(code)
	go func() { x.fw.send(&proto.Ack{Ref: x.fw.next(proto.TStartSession).(*proto.StartSession).ID, OK: true}) }()
	auto, _, err := x.h.resumeSession(t.Context(), &WebSession{User: User{Sub: "local"}}, s)
	if err != nil || !x.store.SessionDone(auto) {
		t.Fatalf("scheduled resume %q %v done=%v", auto, err, x.store.SessionDone(auto))
	}
	x.h.store.UpdateSessionState(x.mID, &proto.SessionState{SessionID: auto, State: proto.StateExited})
	var res struct{ ID string }
	go func() { x.fw.send(&proto.Ack{Ref: x.fw.next(proto.TStartSession).(*proto.StartSession).ID, OK: true}) }()
	x.mustDo(t, "POST", "/api/sessions/"+auto+"/resume", nil, &res, 201)
	if res.ID == "" || x.store.SessionDone(res.ID) {
		t.Fatalf("owner's resume %q done=%v", res.ID, x.store.SessionDone(res.ID))
	}
}

// A session started from a work item is titled by its approach alone; the item is in the
// views. Approving changes nothing on the calling chat.
func TestWorkSessionTitleAndItem(t *testing.T) {
	x := workHub(t)
	item := x.workItem(t, "issue", "Ring hangs")
	a := x.projectChat(t)
	r := x.relay(t, a, "s1", toolname.SessionStart, `{"kind":"code","item":`+itoa64(item)+`,"approach":"dump credits","brief":"Goal: find the stall."}`)
	var card struct {
		ApprovalID string `json:"approval_id"`
	}
	json.Unmarshal(r.Event, &card)
	done := make(chan struct{})
	go func() {
		x.do(t, "POST", "/api/approvals/"+card.ApprovalID, map[string]any{"decision": "approve"}, nil)
		close(done)
	}()
	sf := x.fw.next(proto.TStartSession).(*proto.StartSession)
	x.fw.send(&proto.Ack{Ref: sf.ID, OK: true})
	<-done
	x.fw.next(proto.TUserMessage) // the brief
	x.fw.next(proto.TUserMessage) // the caller's note
	if v := x.view(t, sf.SessionID); v.Title != "dump credits" || v.Item != item {
		t.Fatalf("started session %+v", v)
	}
	if v := x.listed(t, sf.SessionID); v.Title != "dump credits" || v.Item != item {
		t.Fatalf("listed %+v", v)
	}
	if v := x.listed(t, a); v.Done || v.Item != 0 {
		t.Fatalf("caller %+v", v)
	}
	var view map[string]any
	x.getJSON(t, "/api/approvals/"+card.ApprovalID, &view)
	if view["session_id"] != a || (view["tool"] != toolname.SessionStart && view["propose_kind"] != proposeSession) || view["state"] != apDone {
		t.Fatalf("approval view %v", view)
	}
}
