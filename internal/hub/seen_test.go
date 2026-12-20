package hub

import (
	"encoding/json"
	"testing"

	"github.com/kinginu/mado/internal/proto"
)

// The seen mark and the unread flag of the session list.

func TestSeenUnreadList(t *testing.T) {
	x := newM31(t, allCaps)
	id := x.newChat(t, "", "")
	if x.listed(t, id).Unread {
		t.Fatal("a new session without events is unread")
	}
	if _, err := x.store.AppendEvent(id, []byte(`{"type":"x"}`)); err != nil {
		t.Fatal(err)
	}
	if !x.listed(t, id).Unread {
		t.Fatal("a later event is not unread")
	}
	x.mustDo(t, "POST", "/api/sessions/"+id+"/seen", nil, nil, 200)
	if x.listed(t, id).Unread {
		t.Fatal("unread after seen")
	}
	x.mustDo(t, "POST", "/api/sessions/"+id+"/seen", nil, nil, 200) // repeated
	if _, err := x.store.AppendEvent(id, []byte(`{"type":"x"}`)); err != nil {
		t.Fatal(err)
	}
	if !x.listed(t, id).Unread {
		t.Fatal("a new event after seen is not unread")
	}
	// Another user cannot mark it.
	bob := x.loginAs(t, "bob-sub", false)
	var me struct{ CSRF string }
	resp, _ := bob.Get(x.srv.URL + "/api/me")
	json.NewDecoder(resp.Body).Decode(&me)
	resp.Body.Close()
	if st := apiDo(t, bob, x.srv.URL, me.CSRF, "POST", "/api/sessions/"+id+"/seen", nil, nil); st != 404 {
		t.Fatalf("another user's seen %d", st)
	}
	if !x.listed(t, id).Unread {
		t.Fatal("another user cleared unread")
	}
}

func TestSeenSessionUnread(t *testing.T) {
	for _, c := range []struct {
		v      apiSessionView
		unseen bool
		want   bool
	}{
		{apiSessionView{State: proto.StateIdle}, false, false},
		{apiSessionView{State: proto.StateIdle}, true, true},
		{apiSessionView{State: proto.StateIdle, Running: true}, true, false},
		{apiSessionView{State: proto.StateWaitingApproval}, true, false},
		{apiSessionView{State: proto.StateRunning}, true, false},
		{apiSessionView{State: proto.StateStarting}, true, false},
		{apiSessionView{State: proto.StateExited}, true, true},
		{apiSessionView{State: "exited: boom"}, true, true},
		{apiSessionView{State: proto.StateExited, Origin: OriginExternal}, true, false},
	} {
		if got := sessionUnread(&c.v, c.unseen); got != c.want {
			t.Errorf("%+v unseen=%v: %v", c.v, c.unseen, got)
		}
	}
}

func TestSeenMigrationSeeds(t *testing.T) {
	x := newM31(t, allCaps)
	id := x.newChat(t, "", "")
	if _, err := x.store.db.Exec(`DROP TABLE session_seen`); err != nil {
		t.Fatal(err)
	}
	if _, err := x.store.AppendEvent(id, []byte(`{"type":"x"}`)); err != nil {
		t.Fatal(err)
	}
	if err := x.store.setupSeen(); err != nil {
		t.Fatal(err)
	}
	if x.listed(t, id).Unread {
		t.Fatal("a session from before the table is unread")
	}
	if err := x.store.setupSeen(); err != nil { // a second run meets the table
		t.Fatal(err)
	}
	if _, err := x.store.AppendEvent(id, []byte(`{"type":"x"}`)); err != nil {
		t.Fatal(err)
	}
	if !x.listed(t, id).Unread {
		t.Fatal("a later event is not unread after the seed")
	}
}
