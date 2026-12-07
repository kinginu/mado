package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/render"
	"github.com/kinginu/mado/internal/transcripts"
)

// M32: the complete session record (DESIGN §34), with synthetic transcripts only.

const (
	extCID  = "0a1b2c3d-4e5f-4061-8728-394a5b6c7d8e"
	extCID2 = "9f8e7d6c-5b4a-4392-a817-263544536271"
)

func extPath(cid string) string { return "/home/me/.claude/projects/-work-app/" + cid + ".jsonl" }

func extLine(cid string, i int, ts time.Time, typ, content string) string {
	b, _ := json.Marshal(map[string]any{"type": typ, "uuid": fmt.Sprintf("%s-%05d", cid[:8], i), "timestamp": ts.UTC().Format(time.RFC3339Nano),
		"sessionId": cid, "cwd": "/work/app", "message": map[string]any{"role": typ, "content": content}})
	return string(b)
}

func newIngestM2(t *testing.T) *m2 {
	x := newM2(t)
	x.fw.send(&proto.Hello{Machine: "box", Capabilities: []string{proto.CapIngest}, Projects: []string{"/work/app"}})
	x.fw.next(proto.TIngestRescan)
	return x
}

func (x *m2) ingest(t *testing.T, cid string, from int64, lines ...string) *proto.IngestAck {
	t.Helper()
	end := from
	for _, l := range lines {
		end += int64(len(l)) + 1
	}
	b := &proto.IngestBatch{File: proto.IngestFile{Path: extPath(cid), ConfigDir: "/home/me/.claude", DefaultConfig: true,
		ClaudeSessionID: cid, CWD: "/work/app", Size: end}, From: from, End: end, Lines: lines}
	b.ID = proto.NewID()
	x.fw.send(b)
	for {
		a := x.fw.next(proto.TIngestAck).(*proto.IngestAck)
		if a.Ref == b.ID {
			return a
		}
	}
}

func TestIngestExternalSessionAndReadOnly(t *testing.T) {
	x := newIngestM2(t)
	t0 := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	ls := []string{
		`{"type":"permission-mode","permissionMode":"default"}`,
		extLine(extCID, 1, t0, "user", "rename the <b>config</b> loader"),
		strings.Replace(extLine(extCID, 2, t0.Add(time.Minute), "assistant", "done"), `"role":"assistant"`, `"role":"assistant","model":"claude-opus-test"`, 1),
		"not json at all",
		"\x00\x00" + extLine(extCID, 3, t0.Add(2*time.Minute), "user", "after the crash"),
	}
	a := x.ingest(t, extCID, 0, ls...)
	if !a.OK || a.Stored != 5 || a.SessionID == "" {
		t.Fatalf("ack %+v", a)
	}
	s, err := x.th.store.Session(a.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if s.Origin != OriginExternal || s.Title != "rename the <b>config</b> loader" || s.MainModel != "claude-opus-test" ||
		s.CWD != "/work/app" || s.ClaudeSessionID != extCID || s.MachineID != x.mID || s.State != proto.StateExited || s.OwnerSub != "local" {
		t.Fatalf("session %+v", s)
	}
	if s.CreatedAt != tsString(t0.Add(2*time.Minute)) && !strings.HasPrefix(s.CreatedAt, t0.UTC().Format("2006-01-02")) {
		t.Fatalf("created_at %s", s.CreatedAt)
	}
	if s.LastTS != tsString(t0.Add(2*time.Minute)) {
		t.Fatalf("last_ts %s", s.LastTS)
	}
	// The same batch again stores nothing; a custom title wins.
	if a2 := x.ingest(t, extCID, 0, ls...); !a2.OK || a2.Stored != 0 || a2.Duplicate != 5 || a2.Dropped != 0 {
		t.Fatalf("resent: %+v", a2)
	}
	end := int64(0)
	for _, l := range ls {
		end += int64(len(l)) + 1
	}
	x.ingest(t, extCID, end, `{"type":"custom-title","customTitle":"config-loader","sessionId":"`+extCID+`"}`)
	if s, _ = x.th.store.Session(a.SessionID); s.Title != "config-loader" {
		t.Fatalf("title %q", s.Title)
	}
	csrf := apiCSRF(t, x.c, x.th.srv.URL)
	var list struct{ Sessions []apiSessionView }
	apiDo(t, x.c, x.th.srv.URL, csrf, "GET", "/api/sessions", nil, &list)
	if len(list.Sessions) != 1 || list.Sessions[0].Origin != OriginExternal || list.Sessions[0].Resumable {
		t.Fatalf("list %+v", list.Sessions)
	}
	var blocks struct{ Blocks []apiBlock }
	apiDo(t, x.c, x.th.srv.URL, csrf, "GET", "/api/sessions/"+a.SessionID+"/blocks?before=0", nil, &blocks)
	if len(blocks.Blocks) < 4 {
		t.Fatalf("blocks %+v", blocks.Blocks)
	}
	for _, path := range []string{"send", "interrupt", "stop", "mode"} {
		if st := apiDo(t, x.c, x.th.srv.URL, csrf, "POST", "/api/sessions/"+a.SessionID+"/"+path, map[string]any{"text": "hi", "mode": "default"}, nil); st != 400 {
			t.Errorf("POST %s on an external session: %d", path, st)
		}
	}
	// A frame for a path that does not match its conversation id is refused.
	bad := &proto.IngestBatch{File: proto.IngestFile{Path: "/x/y/other.jsonl", ClaudeSessionID: extCID}, Lines: []string{"{}"}}
	bad.ID = proto.NewID()
	x.fw.send(bad)
	if r := x.fw.next(proto.TIngestAck).(*proto.IngestAck); r.OK || r.Ref != bad.ID {
		t.Fatalf("bad frame acked %+v", r)
	}
	// Status frames are kept for the machine page.
	x.fw.send(&proto.IngestStatus{Enabled: true, Files: 3, Pending: 1, Backlog: 1234})
	time.Sleep(100 * time.Millisecond)
	var mi map[string]any
	apiDo(t, x.c, x.th.srv.URL, csrf, "GET", "/api/machines/box/ingest", nil, &mi)
	if st, _ := mi["status"].(map[string]any); st == nil || st["backlog"].(float64) != 1234 {
		t.Fatalf("machine ingest %+v", mi)
	}
}

func TestIngestMadoStartedConversationNotTwice(t *testing.T) {
	x := newIngestM2(t)
	st := x.th.store
	// A live mado session runs the conversation: its lines are covered.
	mado := proto.NewID()
	if err := st.CreateSession(Session{ID: mado, MachineID: x.mID, OwnerSub: "local", CWD: "/work/app", ProfileName: "subscription",
		State: proto.StateRunning, ClaudeSessionID: extCID}); err != nil {
		t.Fatal(err)
	}
	st.InsertEvent(mado, 1, []byte(`{"type":"user","message":{"content":"hi"}}`))
	now := time.Now()
	a := x.ingest(t, extCID, 0, extLine(extCID, 1, now, "user", "hi"), extLine(extCID, 2, now.Add(time.Second), "assistant", "hello"))
	if !a.OK || a.Stored != 0 || a.Covered != 2 || a.SessionID != "" {
		t.Fatalf("live mado session: %+v", a)
	}
	// It ends; ten minutes later the user resumes it in a terminal. A trailing
	// non-prompt line is dropped, the continuation starts at the prompt.
	st.SetSessionState(mado, proto.StateDetached)
	st.db.Exec(`UPDATE events SET ts=? WHERE session_id=?`, tsString(now.Add(2*time.Second)), mado)
	later := now.Add(10 * time.Minute)
	a = x.ingest(t, extCID, 500,
		`{"type":"file-history-snapshot","messageId":"m1","snapshot":{},"timestamp":"`+tsString(later)+`"}`,
		extLine(extCID, 3, later.Add(time.Second), "user", "continue in the terminal"),
		extLine(extCID, 4, later.Add(2*time.Second), "assistant", "continuing"))
	if !a.OK || a.Stored != 2 || a.Dropped != 1 || a.SessionID == "" {
		t.Fatalf("continuation: %+v", a)
	}
	var sids []string
	rows, _ := st.db.Query(`SELECT id FROM sessions WHERE claude_session_id=? ORDER BY created_at`, extCID)
	for rows.Next() {
		var id string
		rows.Scan(&id)
		sids = append(sids, id)
	}
	rows.Close()
	if len(sids) != 2 {
		t.Fatalf("sessions of the conversation: %v", sids)
	}
	// The lookup route finds both, oldest first.
	csrf := apiCSRF(t, x.c, x.th.srv.URL)
	var lk struct{ Sessions []sessionSummary }
	apiDo(t, x.c, x.th.srv.URL, csrf, "GET", "/api/sessions/lookup?claude_session_id="+extCID, nil, &lk)
	if len(lk.Sessions) != 2 || lk.Sessions[0].Origin != "mado" || lk.Sessions[1].Origin != OriginExternal || lk.Sessions[1].Events != 2 {
		t.Fatalf("lookup %+v", lk.Sessions)
	}
}

func bigToolResult(cid string, i int, ts time.Time, body string) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "uuid": fmt.Sprintf("%s-%05d", cid[:8], i), "timestamp": tsString(ts), "sessionId": cid,
		"message":       map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": body}}},
		"toolUseResult": map[string]any{"stdout": body}})
	return string(b)
}

func TestBlobsLazyLoadDedupAndDeletion(t *testing.T) {
	x := newIngestM2(t)
	st := x.th.store
	big := strings.Repeat("line of tool output that is long enough\n", 200) // ~8 KB
	now := time.Now().Add(-time.Hour)
	a1 := x.ingest(t, extCID, 0, extLine(extCID, 1, now, "user", "first"), bigToolResult(extCID, 2, now.Add(time.Second), big))
	a2 := x.ingest(t, extCID2, 0, extLine(extCID2, 1, now, "user", "second"), bigToolResult(extCID2, 2, now.Add(time.Second), big))
	if !a1.OK || !a2.OK || a1.Stored != 2 || a2.Stored != 2 {
		t.Fatalf("acks %+v %+v", a1, a2)
	}
	var raw string
	st.db.QueryRow(`SELECT raw FROM events WHERE session_id=? AND seq=2`, a1.SessionID).Scan(&raw)
	if !strings.Contains(raw, `"mado_elided"`) || len(raw) > 2500 {
		t.Fatalf("stored inline %d bytes: %.200s", len(raw), raw)
	}
	// One blob, referenced once per session: the toolUseResult copy refers to the tool_result.
	var n, refs int
	st.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(refs),0) FROM event_blobs`).Scan(&n, &refs)
	if n != 1 || refs != 2 {
		t.Fatalf("blobs %d refs %d", n, refs)
	}
	csrf := apiCSRF(t, x.c, x.th.srv.URL)
	var page struct{ Blocks []apiBlock }
	apiDo(t, x.c, x.th.srv.URL, csrf, "GET", "/api/sessions/"+a1.SessionID+"/blocks?before=0", nil, &page)
	elided := false
	for _, b := range page.Blocks {
		if b.Seq == 2 && b.Elided && len(b.Text) < 1000 {
			elided = true
		}
	}
	if !elided {
		t.Fatalf("no elided preview block: %+v", page.Blocks)
	}
	var full struct{ Blocks []apiBlock }
	apiDo(t, x.c, x.th.srv.URL, csrf, "GET", "/api/sessions/"+a1.SessionID+"/events/2", nil, &full)
	if len(full.Blocks) == 0 || full.Blocks[0].Elided || !strings.Contains(full.Blocks[0].Detail+full.Blocks[0].Text, "long enough") {
		t.Fatalf("full body %+v", full.Blocks)
	}
	// Events (the readers that need the original) get it back exactly.
	evs, _ := st.Events(a1.SessionID, 1, 10)
	var orig struct {
		ToolUseResult struct{ Stdout string } `json:"toolUseResult"`
	}
	if json.Unmarshal(evs[0].Raw, &orig); orig.ToolUseResult.Stdout != big {
		t.Fatal("rehydrated body differs")
	}
	// Deleting the first session keeps the shared blob for the second.
	if st := apiDo(t, x.c, x.th.srv.URL, csrf, "DELETE", "/api/sessions/"+a1.SessionID, nil, nil); st != 204 {
		t.Fatalf("delete %d", st)
	}
	st.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(refs),0) FROM event_blobs`).Scan(&n, &refs)
	if n != 1 || refs != 1 {
		t.Fatalf("after first delete: blobs %d refs %d", n, refs)
	}
	// A worker that re-sends the deleted file's old lines does not bring it back.
	if a := x.ingest(t, extCID, 0, extLine(extCID, 1, now, "user", "first")); a.Stored != 0 || a.Dropped != 1 {
		t.Fatalf("resent after delete: %+v", a)
	}
	// New activity in that file starts a new session.
	if a := x.ingest(t, extCID, 300, extLine(extCID, 9, time.Now().Add(time.Minute), "user", "new work")); a.Stored != 1 || a.SessionID == a1.SessionID {
		t.Fatalf("new activity after delete: %+v", a)
	}
	apiDo(t, x.c, x.th.srv.URL, csrf, "DELETE", "/api/sessions/"+a2.SessionID, nil, nil)
	st.db.QueryRow(`SELECT COUNT(*) FROM event_blobs`).Scan(&n)
	if n != 0 {
		t.Fatalf("blobs left after both deletes: %d", n)
	}
}

func TestSessionFindSummaryAndIsolation(t *testing.T) {
	x := newIngestM2(t)
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	a := x.ingest(t, extCID, 0, extLine(extCID, 1, t0, "user", "tune the parser"), extLine(extCID, 2, t0.Add(time.Hour), "assistant", "ok"))
	b2 := &proto.IngestBatch{File: proto.IngestFile{Path: "/home/me/.claude/projects/-work-lib/" + extCID2 + ".jsonl", ClaudeSessionID: extCID2, CWD: "/work/lib/sub"},
		Lines: []string{strings.Replace(extLine(extCID2, 1, t0.AddDate(0, 0, 3), "user", "release notes"), "/work/app", "/work/lib/sub", 1)}}
	b2.ID = proto.NewID()
	x.fw.send(b2)
	x.fw.next(proto.TIngestAck)
	csrf := apiCSRF(t, x.c, x.th.srv.URL)
	find := func(q string) []sessionSummary {
		var r struct{ Sessions []sessionSummary }
		if st := apiDo(t, x.c, x.th.srv.URL, csrf, "GET", "/api/sessions/find?"+q, nil, &r); st != 200 {
			t.Fatalf("find %s: %d", q, st)
		}
		return r.Sessions
	}
	if r := find("q=parser"); len(r) != 1 || r[0].ID != a.SessionID {
		t.Fatalf("q: %+v", r)
	}
	if r := find("cwd=/work/lib&under=1"); len(r) != 1 || r[0].CWD != "/work/lib/sub" {
		t.Fatalf("under: %+v", r)
	}
	if r := find("cwd=/work/lib"); len(r) != 0 {
		t.Fatalf("exact cwd: %+v", r)
	}
	if r := find("machine=box&origin=external"); len(r) != 2 {
		t.Fatalf("machine: %+v", r)
	}
	if r := find("origin=mado"); len(r) != 0 {
		t.Fatalf("origin mado: %+v", r)
	}
	if r := find("since=2026-11-22&until=2026-11-30"); len(r) != 1 || r[0].CWD != "/work/lib/sub" {
		t.Fatalf("range: %+v", r)
	}
	if r := find("since=2026-11-20T09:30:00Z&until=2026-11-20T23:00:00Z"); len(r) != 1 || r[0].ID != a.SessionID {
		t.Fatalf("active in range: %+v", r)
	}
	var sum sessionSummary
	apiDo(t, x.c, x.th.srv.URL, csrf, "GET", "/api/sessions/"+a.SessionID+"/summary", nil, &sum)
	if sum.Origin != OriginExternal || sum.Machine != "box" || sum.Events != 2 || sum.StartedAt != tsString(t0) ||
		sum.EndedAt != tsString(t0.Add(time.Hour)) || sum.LinkEvent != "/s/"+a.SessionID+"?seq={seq}" {
		t.Fatalf("summary %+v", sum)
	}

	// Another user sees none of it.
	oc := (&chatHub{testHub: x.th}).loginAs(t, "other", false)
	ocsrf := apiCSRF(t, oc, x.th.srv.URL)
	var r struct{ Sessions []sessionSummary }
	apiDo(t, oc, x.th.srv.URL, ocsrf, "GET", "/api/sessions/find?origin=external", nil, &r)
	if len(r.Sessions) != 0 {
		t.Fatalf("other user sees %+v", r.Sessions)
	}
	if st := apiDo(t, oc, x.th.srv.URL, ocsrf, "GET", "/api/sessions/"+a.SessionID+"/summary", nil, nil); st != 404 {
		t.Fatalf("other user's summary: %d", st)
	}
	apiDo(t, oc, x.th.srv.URL, ocsrf, "GET", "/api/sessions/lookup?claude_session_id="+extCID, nil, &r)
	if len(r.Sessions) != 0 {
		t.Fatalf("other user's lookup %+v", r.Sessions)
	}
	// With two users and no owner, the machine's batches wait.
	if a := x.ingest(t, "11111111-2222-4333-a444-555555555555", 0, extLine(extCID, 50, time.Now(), "user", "x")); a.OK || a.RetryAfterMS == 0 {
		t.Fatalf("no owner: %+v", a)
	}
	// The admin names the owner (the local user is an admin); batches go to them.
	if st := apiDo(t, x.c, x.th.srv.URL, csrf, "PUT", "/api/admin/machines/box/owner", map[string]string{"user": "other@example.org"}, nil); st != 200 {
		t.Fatalf("set owner %d", st)
	}
	x.fw.next(proto.TIngestRescan)
	a3 := x.ingest(t, "11111111-2222-4333-a444-555555555555", 0, extLine("11111111-2222-4333-a444-555555555555", 50, time.Now(), "user", "x"))
	if s, _ := x.th.store.Session(a3.SessionID); !a3.OK || s.OwnerSub != "other" {
		t.Fatalf("owner after set: %+v", a3)
	}
	var mine storageFigure
	apiDo(t, oc, x.th.srv.URL, ocsrf, "GET", "/api/me/storage", nil, &mine)
	if mine.Sessions != 1 || mine.External != 1 || mine.Inline == 0 {
		t.Fatalf("storage %+v", mine)
	}
	var all map[string]any
	if st := apiDo(t, x.c, x.th.srv.URL, csrf, "GET", "/api/admin/storage", nil, &all); st != 200 || all["total"] == nil {
		t.Fatalf("admin storage %d %+v", st, all)
	}
}

func TestStoragePassMigratesOldEvents(t *testing.T) {
	x := newM2(t)
	st := x.th.store
	sid := proto.NewID()
	st.CreateSession(Session{ID: sid, MachineID: x.mID, OwnerSub: "local", State: proto.StateExited})
	big := strings.Repeat("old tool output\n", 500)
	ev, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "content": big}}}})
	// As an older hub stored them: raw rows, no counters, storage_v 0.
	for i := 1; i <= 5; i++ {
		st.db.Exec(`INSERT INTO events(session_id, seq, ts, raw) VALUES(?,?,?,?)`, sid, i, now(), string(ev))
	}
	st.db.Exec(`UPDATE sessions SET storage_v=0, bytes_inline=0 WHERE id=?`, sid)
	for i := 0; i < 10; i++ {
		more, err := st.MigrateStorageStep(2)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
	}
	var v, inline, blob, rawBytes int64
	st.db.QueryRow(`SELECT storage_v, bytes_inline, bytes_blob, bytes_raw FROM sessions WHERE id=?`, sid).Scan(&v, &inline, &blob, &rawBytes)
	if v != storageCurrent || inline == 0 || inline > 5*1000 || blob == 0 || rawBytes < int64(5*len(big)) {
		t.Fatalf("after the pass: v=%d inline=%d blob=%d raw=%d", v, inline, blob, rawBytes)
	}
	evs, _ := st.Events(sid, 0, 10)
	var back struct {
		Message struct{ Content []struct{ Content string } }
	}
	if len(evs) == 5 {
		json.Unmarshal(evs[4].Raw, &back)
	}
	if len(evs) != 5 || len(back.Message.Content) != 1 || back.Message.Content[0].Content != big {
		t.Fatal("events not restored after the pass")
	}
}

func TestIngestDigestEligibilityAndBackfill(t *testing.T) {
	for _, include := range []bool{true, false} {
		x := newDigestHub(t, t.TempDir(), func(c *Config) { c.Records.Digest.IncludeExternalSessions = &include })
		code, _ := x.store.CreateEnrollCode("box", time.Minute)
		tok, _ := x.store.Enroll("box", code)
		mid := x.store.MachineByTokenID(t, tok)
		old := time.Now().AddDate(0, 0, -40)
		recent := time.Now().Add(-3 * time.Hour)
		b := &proto.IngestBatch{File: proto.IngestFile{Path: extPath(extCID), ClaudeSessionID: extCID}, Lines: []string{
			extLine(extCID, 1, old, "user", "an old question about the parser that is long enough to pass the skip rule"),
			extLine(extCID, 2, old.Add(time.Minute), "assistant", longAnswer),
			extLine(extCID, 3, recent, "user", "a recent question about the release that is long enough to pass the rule"),
			extLine(extCID, 4, recent.Add(time.Minute), "assistant", longAnswer),
		}}
		res, err := x.store.StoreIngest(mid, "local", b, nil, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		x.h.ingestDigestBaseline(res.SessionID, "local")
		cs, _ := x.h.digests.candidates("local")
		s, _ := x.store.Session(res.SessionID)
		if !include {
			if len(cs) != 0 || x.h.digests.eligible(s) == nil {
				t.Fatalf("include off: candidates %+v", cs)
			}
			continue
		}
		if len(cs) != 1 || cs[0].State.DigestedSeq != 2 {
			t.Fatalf("candidates %+v (the old day must count as digested)", cs)
		}
		x.script(digestAnswer("d1", "Release"))
		if err := x.h.digests.run(res.SessionID, time.Now(), false); err != nil {
			t.Fatal(err)
		}
		if x.llm.count() != 1 || len(x.digestRecords(t, res.SessionID)) != 1 {
			t.Fatalf("calls %d", x.llm.count())
		}
	}
}

// MachineByTokenID is the machine id of a token, for tests.
func (s *Store) MachineByTokenID(t *testing.T, tok string) string {
	m, err := s.MachineByToken(tok)
	if err != nil {
		t.Fatal(err)
	}
	return m.ID
}

// TestSyncerEndToEnd runs the worker's engine against the hub over the worker socket,
// with a fake config dir of synthetic transcripts.
func TestSyncerEndToEnd(t *testing.T) {
	x := newIngestM2(t)
	home := filepath.Join(t.TempDir(), "claude")
	cids := []string{extCID, extCID2}
	var total int
	for i, cid := range cids {
		ls := transcripts.SyntheticLines(transcripts.SynthOptions{Seed: int64(i + 1), SessionID: cid, CWD: "/work/app",
			Start: time.Now().Add(-time.Duration(48-i) * time.Hour), Turns: 6, Title: fmt.Sprintf("synthetic %d", i)})
		total += len(ls)
		p := filepath.Join(home, "projects", "-work-app", cid+".jsonl")
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte(strings.Join(ls, "\n")+"\n"), 0o600)
	}
	send := func(ctx context.Context, b *proto.IngestBatch) (*proto.IngestAck, error) {
		b.ID = proto.NewID()
		x.fw.send(b)
		for {
			a := x.fw.next(proto.TIngestAck).(*proto.IngestAck)
			if a.Ref == b.ID {
				return a, nil
			}
		}
	}
	sy := transcripts.New(transcripts.Options{Dirs: []transcripts.Dir{{Path: home, Default: true}},
		StatePath: filepath.Join(t.TempDir(), "state.json"), BatchBytes: 128 << 10})
	if err := sy.Scan(context.Background(), send); err != nil {
		t.Fatal(err)
	}
	var stored int
	x.th.store.db.QueryRow(`SELECT COUNT(*) FROM events e JOIN sessions s ON s.id=e.session_id WHERE s.origin='external'`).Scan(&stored)
	if stored != total {
		t.Fatalf("stored %d of %d lines", stored, total)
	}
	var titles []string
	rows, _ := x.th.store.db.Query(`SELECT title FROM sessions WHERE origin='external' ORDER BY created_at`)
	for rows.Next() {
		var s string
		rows.Scan(&s)
		titles = append(titles, s)
	}
	rows.Close()
	if len(titles) != 2 || titles[0] != "synthetic 0" || titles[1] != "synthetic 1" {
		t.Fatalf("titles %v", titles)
	}
	if st := sy.Status(); st.Tracked != 2 || st.Pending != 0 {
		t.Fatalf("status %+v", st)
	}
}

// A body past the transcript's cap pages in characters and downloads whole, for its
// owner only, whether the event is elided or inline.
func TestEventBodyPagesAndDownload(t *testing.T) {
	x := newIngestM2(t)
	now := time.Now().Add(-time.Hour)
	big := strings.Repeat("あい漢字🙂x\n", 3000) // 7 runes, 15 bytes each
	input := map[string]any{}
	for i := range 600 {
		input[fmt.Sprintf("k%03d", i)] = "short value"
	}
	asst, _ := json.Marshal(map[string]any{"type": "assistant", "uuid": extCID[:8] + "-00003", "timestamp": tsString(now.Add(2 * time.Second)),
		"sessionId": extCID, "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": "editing"},
			map[string]any{"type": "tool_use", "id": "t2", "name": "Edit", "input": input}}}})
	a := x.ingest(t, extCID, 0, extLine(extCID, 1, now, "user", "go"), bigToolResult(extCID, 2, now.Add(time.Second), big), string(asst))
	if !a.OK || a.Stored != 3 {
		t.Fatalf("ack %+v", a)
	}
	st := x.th.store
	var raw3 string
	st.db.QueryRow(`SELECT raw FROM events WHERE session_id=? AND seq=3`, a.SessionID).Scan(&raw3)
	if strings.Contains(raw3, `"mado_elided"`) {
		t.Fatal("the inline event was elided")
	}
	csrf := apiCSRF(t, x.c, x.th.srv.URL)
	base := "/api/sessions/" + a.SessionID + "/events/"
	type page struct {
		Text   string
		Offset int
		Total  int
		More   bool
		Next   *int
	}
	get := func(c *http.Client, csrf, path string) (int, page) {
		var p page
		return apiDo(t, c, x.th.srv.URL, csrf, "GET", path, nil, &p), p
	}

	// The elided event: the full render carries a reference to the whole body.
	var ev struct{ Blocks []apiBlock }
	apiDo(t, x.c, x.th.srv.URL, csrf, "GET", base+"2", nil, &ev)
	total := utf8.RuneCountInString(big)
	if len(ev.Blocks) != 1 || ev.Blocks[0].Full == nil || *ev.Blocks[0].Full != (apiFull{Part: 0, Chars: total, Shown: render.MaxDetail}) {
		t.Fatalf("full ref %+v", ev.Blocks)
	}
	shown := strings.TrimSuffix(ev.Blocks[0].Detail, "…")
	if utf8.RuneCountInString(shown) != render.MaxDetail || !strings.HasPrefix(big, shown) {
		t.Fatal("the shown part is not the body's first characters")
	}
	// Pages of 4999 characters from the shown part to the end rebuild it exactly.
	got, off := shown, render.MaxDetail
	for n := 0; ; n++ {
		code, p := get(x.c, csrf, fmt.Sprintf("%s2/body?part=0&offset=%d&limit=4999", base, off))
		if code != 200 || p.Offset != off || p.Total != total || !utf8.ValidString(p.Text) {
			t.Fatalf("page at %d: %d %+v", off, code, p)
		}
		got += p.Text
		if !p.More {
			if p.Next != nil || off+utf8.RuneCountInString(p.Text) != total {
				t.Fatalf("last page %+v", p)
			}
			break
		}
		if *p.Next != off+4999 || n > 10 {
			t.Fatalf("next %d after %d", *p.Next, off)
		}
		off = *p.Next
	}
	if got != big {
		t.Fatal("paged body differs")
	}
	// At and past the end: empty, nothing more; the default limit takes all of it.
	for _, o := range []int{total, total + 5} {
		if code, p := get(x.c, csrf, fmt.Sprintf("%s2/body?part=0&offset=%d", base, o)); code != 200 || p.Text != "" || p.More || p.Offset != total {
			t.Fatalf("offset %d: %d %+v", o, code, p)
		}
	}
	if _, p := get(x.c, csrf, base+"2/body?part=0"); p.Text != big || p.More {
		t.Fatal("one default page")
	}
	for path, want := range map[string]int{"2/body?part=1": 404, "2/body?part=x": 404, "2/body?part=0&offset=-1": 400,
		"2/body?part=0&limit=0": 400, "9/body?part=0": 404} {
		if code, _ := get(x.c, csrf, base+path); code != want {
			t.Errorf("%s: %d, want %d", path, code, want)
		}
	}

	// The download is the whole body as a text attachment.
	resp, err := x.c.Get(x.th.srv.URL + base + "2/body?part=0&download=1")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	hd := resp.Header
	if resp.StatusCode != 200 || string(body) != big || hd.Get("Content-Type") != "text/plain; charset=utf-8" ||
		!strings.HasPrefix(hd.Get("Content-Disposition"), "attachment;") || !strings.Contains(hd.Get("Content-Disposition"), "event-2-part-0.txt") ||
		hd.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("download %d %v (%d bytes)", resp.StatusCode, hd, len(body))
	}

	// The inline event: its transcript block already carries the reference.
	var tr struct{ Blocks []apiBlock }
	apiDo(t, x.c, x.th.srv.URL, csrf, "GET", "/api/sessions/"+a.SessionID+"/blocks?before=0", nil, &tr)
	var use *apiBlock
	for i, b := range tr.Blocks {
		if b.Seq == 2 && b.Full != nil {
			t.Fatal("an elided preview carries a reference")
		}
		if b.Seq == 3 && b.Kind == render.KindToolUse {
			use = &tr.Blocks[i]
		}
	}
	if use == nil || use.Elided || use.Full == nil || use.Full.Part != 1 {
		t.Fatalf("inline tool_use %+v", use)
	}
	code, p := get(x.c, csrf, base+"3/body?part=1&limit=500000")
	var back map[string]any
	if code != 200 || p.Total != use.Full.Chars || json.Unmarshal([]byte(p.Text), &back) != nil || len(back) != 600 {
		t.Fatalf("inline body %d total %d", code, p.Total)
	}

	// Another user gets 404 for the page and the download.
	oc := (&chatHub{testHub: x.th}).loginAs(t, "other", false)
	ocsrf := apiCSRF(t, oc, x.th.srv.URL)
	for _, path := range []string{"2/body?part=0", "2/body?part=0&download=1", "3/body?part=1"} {
		if code, p := get(oc, ocsrf, base+path); code != 404 || p.Text != "" {
			t.Errorf("other user %s: %d", path, code)
		}
	}
}

// Retention deletes the external sessions whose last line is older than the limit and
// leaves newer ones and the hub's own sessions alone.
func TestIngestRetentionDeletesOnlyOldExternal(t *testing.T) {
	x := newIngestM2(t)
	now := time.Now().Truncate(time.Second)
	old := x.ingest(t, extCID, 0, extLine(extCID, 1, now.Add(-2*time.Hour), "user", "old work"))
	fresh := x.ingest(t, extCID2, 0, extLine(extCID2, 1, now, "user", "new work"))
	own := x.session(t, "r", proto.StateIdle, "")
	if !old.OK || old.SessionID == "" || !fresh.OK || fresh.SessionID == "" {
		t.Fatalf("ingest %+v %+v", old, fresh)
	}
	x.th.h.cfg.Ingest.RetentionDays = 1
	x.th.h.retainExternal(now.Add(23 * time.Hour)) // the limit falls between the two
	if _, err := x.th.store.Session(old.SessionID); err == nil {
		t.Error("old external session kept")
	}
	for _, id := range []string{fresh.SessionID, own} {
		if _, err := x.th.store.Session(id); err != nil {
			t.Errorf("session %s deleted: %v", id, err)
		}
	}
}

// LastEvents (the auto-approval classifier's context) must not deadlock the one-connection
// store when the recent events have elided parts: rehydrating them queries event_blobs.
func TestLastEventsRehydratesWithoutDeadlock(t *testing.T) {
	x := newIngestM2(t)
	st := x.th.store
	big := strings.Repeat("line of tool output that is long enough\n", 200)
	now := time.Now().Add(-time.Hour)
	a := x.ingest(t, extCID, 0, extLine(extCID, 1, now, "user", "first"), bigToolResult(extCID, 2, now.Add(time.Second), big))
	if !a.OK || a.Stored != 2 {
		t.Fatalf("ack %+v", a)
	}
	type result struct {
		evs [][]byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		evs, err := st.LastEvents(a.SessionID, 10)
		done <- result{evs, err}
	}()
	select {
	case r := <-done:
		if r.err != nil || len(r.evs) != 2 {
			t.Fatalf("LastEvents: %d events, err %v", len(r.evs), r.err)
		}
		if strings.Contains(string(r.evs[1]), `"mado_elided"`) || !strings.Contains(string(r.evs[1]), "long enough") {
			t.Fatalf("event not rehydrated: %.200s", r.evs[1])
		}
	case <-time.After(5 * time.Second):
		// panic, not t.Fatal: the cleanup's store close would wait on the stuck connection.
		panic("LastEvents deadlocked on the store's single connection")
	}
	// The store still answers afterwards.
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("store after LastEvents: n=%d err=%v", n, err)
	}
}
