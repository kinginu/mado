package hub

import (
	"encoding/json"
	"regexp"
	"testing"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/toolname"
)

// started_from in the session views (DESIGN §41.9).

// startFrom approves a session_start of caller (a Claude Code chat) and returns the new session.
func (x *m31) startFrom(t *testing.T, caller string, item int64, approach string) string {
	t.Helper()
	r := x.relay(t, caller, "s-"+approach, toolname.SessionStart, `{"kind":"chat","item":`+itoa64(item)+`,"approach":"`+approach+`","brief":"Goal: x."}`)
	var card struct {
		ApprovalID string `json:"approval_id"`
	}
	json.Unmarshal(r.Event, &card)
	go x.do(t, "POST", "/api/approvals/"+card.ApprovalID, map[string]any{"decision": "approve"}, nil)
	sf := x.fw.next(proto.TStartSession).(*proto.StartSession)
	x.fw.send(&proto.Ack{Ref: sf.ID, OK: true})
	x.fw.next(proto.TUserMessage) // the brief
	x.fw.next(proto.TUserMessage) // the note to the caller
	a := x.waitApproval(t, card.ApprovalID, apDone, apFailed)
	m := regexp.MustCompile(`session_id: (\S+)`).FindStringSubmatch(a.Outcome)
	if a.State != apDone || m == nil || m[1] != sf.SessionID {
		t.Fatalf("start %s: %+v", approach, a)
	}
	return m[1]
}

// listFrom is started_from per listed session, and whether each id is listed.
func listFrom(t *testing.T, do func(method, path string, body, v any) int) map[string]string {
	t.Helper()
	var list struct {
		Sessions []apiSessionView `json:"sessions"`
	}
	if st := do("GET", "/api/sessions", nil, &list); st != 200 {
		t.Fatalf("list %d", st)
	}
	out := map[string]string{}
	for _, s := range list.Sessions {
		out[s.ID] = s.StartedFrom
	}
	return out
}

// chain makes next continue prev, as a Resume does.
func (x *m31) chain(t *testing.T, prev, next string) {
	t.Helper()
	if err := x.store.SetResumedBy(prev, next); err != nil {
		t.Fatal(err)
	}
	if _, err := x.store.db.Exec(`UPDATE sessions SET resumed_from=? WHERE id=?`, prev, next); err != nil {
		t.Fatal(err)
	}
}

func TestStartedFromInViews(t *testing.T) {
	x := workHub(t)
	do := func(method, path string, body, v any) int { return x.do(t, method, path, body, v) }
	item := x.workItem(t, "issue", "Ring hangs")
	a := x.projectChat(t)
	s1 := x.startFrom(t, a, item, "first")
	s2 := x.startFrom(t, a, item, "second")
	l := listFrom(t, do)
	if l[s1] != a || l[s2] != a || l[a] != "" {
		t.Fatalf("list %v", l)
	}
	if v := x.view(t, s1); v.StartedFrom != a {
		t.Fatalf("single view %+v", v)
	}
	// A resumed child keeps its origin; a resumed parent keeps its children.
	n1 := x.newChat(t, "", "")
	x.chain(t, s2, n1)
	pa := x.newChat(t, "", "")
	x.chain(t, a, pa)
	l = listFrom(t, do)
	if _, listed := l[s2]; listed || l[n1] != pa || l[s1] != pa || l[pa] != "" {
		t.Fatalf("after resumes %v", l)
	}
	if v := x.view(t, n1); v.StartedFrom != pa {
		t.Fatalf("single view of the resumed child %+v", v)
	}
	// A deleted origin leaves no id behind.
	b := x.projectChat(t)
	s3 := x.startFrom(t, b, item, "third")
	if _, err := x.store.db.Exec(`DELETE FROM sessions WHERE id=?`, b); err != nil {
		t.Fatal(err)
	}
	if l = listFrom(t, do); l[s3] != "" {
		t.Fatalf("dangling origin %q", l[s3])
	}
}

func TestStartedFromOwnerOnly(t *testing.T) {
	x := workHub(t)
	item := x.workItem(t, "issue", "Ring hangs")
	a := x.projectChat(t)
	x.startFrom(t, a, item, "mine")
	// bob's attempt naming the local chat as its starter, and bob's own session
	x.store.UpsertUser(User{Sub: "bob-sub"})
	other := Session{ID: proto.NewID(), OwnerSub: "bob-sub", Kind: KindChat, Model: "glm-5.3", Title: "bob's", State: "idle"}
	if err := x.store.CreateSession(other); err != nil {
		t.Fatal(err)
	}
	if _, err := x.store.db.Exec(`INSERT INTO records(user_id, type, ts, tz, local_date, data, source_kind, source_session_id, created_at, updated_at)
		VALUES('bob-sub','attempt',1,'UTC','2026-01-01',?,'job',?,1,1)`, `{"item":1,"started_by":"`+a+`"}`, other.ID); err != nil {
		t.Fatal(err)
	}
	bob := x.loginAs(t, "bob-sub", false)
	var me struct{ CSRF string }
	resp, _ := bob.Get(x.srv.URL + "/api/me")
	json.NewDecoder(resp.Body).Decode(&me)
	resp.Body.Close()
	bobDo := func(method, path string, body, v any) int {
		return apiDo(t, bob, x.srv.URL, me.CSRF, method, path, body, v)
	}
	if l := listFrom(t, bobDo); len(l) != 1 || l[other.ID] != "" {
		t.Fatalf("bob's list %v", l)
	}
	if st := bobDo("GET", "/api/sessions/"+a, nil, nil); st != 404 {
		t.Fatalf("other user %d", st)
	}
	for id, from := range listFrom(t, func(method, path string, body, v any) int { return x.do(t, method, path, body, v) }) {
		if id == other.ID || from == other.ID {
			t.Fatalf("bob's session in the owner's list: %s %s", id, from)
		}
	}
}
