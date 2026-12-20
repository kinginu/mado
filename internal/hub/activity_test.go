package hub

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
)

func listedIDs(t *testing.T, x *m31) []string {
	t.Helper()
	var list struct {
		Sessions []apiSessionView `json:"sessions"`
	}
	x.mustDo(t, "GET", "/api/sessions", nil, &list, 200)
	var ids []string
	for _, s := range list.Sessions {
		if s.LastActivity == 0 {
			t.Fatalf("%s listed without last_activity", s.ID)
		}
		ids = append(ids, s.ID)
	}
	return ids
}

// The session list is ordered by the newest event, not by creation.
func TestSessionsOrderedByLastActivity(t *testing.T) {
	x := newM31(t, allCaps)
	old, _ := x.createChat(t, map[string]any{"kind": "code", "machine": x.mID, "cwd": "/proj/a", "profile": "r"})
	time.Sleep(5 * time.Millisecond)
	mid := x.newChat(t, "", "")
	time.Sleep(5 * time.Millisecond)
	young := x.newChat(t, "", "")
	if ids := listedIDs(t, x); len(ids) != 3 || ids[0] != young || ids[1] != mid || ids[2] != old {
		t.Fatalf("before any event: %v, want %v", ids, []string{young, mid, old})
	}
	time.Sleep(5 * time.Millisecond)
	x.fw.send(&proto.Event{SessionID: old, Seq: 1, Raw: json.RawMessage(`{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"hi"}]}}`)})
	waitFor(t, func() bool { return x.store.MaxSeq(old) == 1 })
	if ids := listedIDs(t, x); ids[0] != old || ids[1] != young || ids[2] != mid {
		t.Fatalf("after an event on the oldest: %v", ids)
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := x.store.AppendEvent(mid, []byte(`{"type":"user","message":{"content":"x"}}`)); err != nil {
		t.Fatal(err)
	}
	if ids := listedIDs(t, x); ids[0] != mid || ids[1] != old || ids[2] != young {
		t.Fatalf("after a hub event on mid: %v", ids)
	}
	// A duplicate (resync) does not move a session.
	before := x.listed(t, old).LastActivity
	time.Sleep(5 * time.Millisecond)
	x.fw.send(&proto.Event{SessionID: old, Seq: 1, Raw: json.RawMessage(`{"type":"assistant","message":{"id":"m1","content":[]}}`)})
	time.Sleep(50 * time.Millisecond)
	if got := x.listed(t, old).LastActivity; got != before {
		t.Fatalf("a duplicate moved last_activity %d -> %d", before, got)
	}
}

// The cap keeps the 200 most recently active sessions.
func TestSessionsCapKeepsMostRecentlyActive(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "h.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var first string
	for i := 0; i < 205; i++ {
		id := proto.NewID()
		if i == 0 {
			first = id
		}
		if err := st.CreateSession(Session{ID: id, OwnerSub: "u", Kind: KindChat}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.db.Exec(`UPDATE sessions SET last_activity_at=last_activity_at-60000`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendEvent(first, []byte(`{"type":"user"}`)); err != nil {
		t.Fatal(err)
	}
	ss, err := st.SessionsByOwner("u")
	if err != nil || len(ss) != 200 || ss[0].ID != first {
		t.Fatalf("got %d rows, first %v (want %s), err %v", len(ss), ss[0].ID, first, err)
	}
}

// The migration fills rows left at 0 (an older binary's) from the newest event, else
// from created_at, and a second run keeps the values.
func TestLastActivityBackfill(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if err := st.CreateSession(Session{ID: id, OwnerSub: "u", Kind: KindChat}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.db.Exec(`INSERT INTO events(session_id,seq,ts,raw) VALUES('a',1,'2030-01-02T03:04:05.678Z','{}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE sessions SET last_activity_at=0, created_at='2029-05-06T07:08:09.123456789Z'`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	for run := 0; run < 2; run++ {
		st, err = OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		a, _ := st.Session("a")
		b, _ := st.Session("b")
		wantA := time.Date(2030, 1, 2, 3, 4, 5, 678e6, time.UTC).UnixMilli()
		wantB := time.Date(2029, 5, 6, 7, 8, 9, 123e6, time.UTC).UnixMilli()
		if a.LastActivity != wantA || b.LastActivity != wantB {
			t.Fatalf("run %d: a %d (want %d), b %d (want %d)", run, a.LastActivity, wantA, b.LastActivity, wantB)
		}
		st.Close()
	}
}
