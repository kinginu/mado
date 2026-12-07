package hub

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/history"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/render"
	"github.com/kinginu/mado/internal/transcripts"
)

// Real transcripts are less regular than the first release assumed (DESIGN §34.2):
// these tests reproduce each measured irregularity with synthetic lines.

func lineJSON(m map[string]any) string {
	b, _ := json.Marshal(m)
	return string(b)
}

func batchEnd(lines []string) int64 {
	n := int64(0)
	for _, l := range lines {
		n += int64(len(l)) + 1
	}
	return n
}

func TestIngestTitleSources(t *testing.T) {
	x := newIngestM2(t)
	t0 := time.Now().Add(-time.Hour)
	off := int64(0)
	send := func(ls ...string) *proto.IngestAck {
		a := x.ingest(t, extCID, off, ls...)
		off += batchEnd(ls)
		return a
	}
	title := func(sid string) string {
		s, err := x.th.store.Session(sid)
		if err != nil {
			t.Fatal(err)
		}
		return s.Title
	}
	a := send(extLine(extCID, 1, t0, "user", "first prompt here"), extLine(extCID, 2, t0.Add(time.Second), "user", "second prompt"))
	if got := title(a.SessionID); got != "first prompt here" {
		t.Fatalf("prompt title %q", got)
	}
	send(`{"type":"ai-title","aiTitle":"Generated  title","sessionId":"` + extCID + `"}`)
	if got := title(a.SessionID); got != "Generated title" {
		t.Fatalf("ai title %q", got)
	}
	send(`{"type":"ai-title","aiTitle":"Better title","sessionId":"` + extCID + `"}`)
	if got := title(a.SessionID); got != "Better title" {
		t.Fatalf("newer ai title %q", got)
	}
	send(`{"type":"custom-title","customTitle":"mine","sessionId":"`+extCID+`"}`, extLine(extCID, 3, t0.Add(time.Minute), "user", "later prompt"))
	if got := title(a.SessionID); got != "mine" {
		t.Fatalf("custom title %q", got)
	}
	send(`{"type":"ai-title","aiTitle":"Not this","sessionId":"` + extCID + `"}`)
	if got := title(a.SessionID); got != "mine" {
		t.Fatalf("ai title replaced a custom one: %q", got)
	}
	x.th.store.SetSessionTitle(a.SessionID, "renamed in mado")
	send(`{"type":"custom-title","customTitle":"from the terminal","sessionId":"` + extCID + `"}`)
	if got := title(a.SessionID); got != "renamed in mado" {
		t.Fatalf("a terminal title replaced a rename in mado: %q", got)
	}
}

func TestIngestRepeatedUUIDs(t *testing.T) {
	x := newIngestM2(t)
	t0 := time.Now().Add(-time.Hour)
	msg := map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "same words"}}}
	base := map[string]any{"type": "assistant", "uuid": "aaaaaaaa-0000-4000-a000-000000000001", "timestamp": tsString(t0),
		"sessionId": extCID, "cwd": "/work/app", "parentUuid": "p1", "message": msg}
	first := lineJSON(base)
	// The observed pattern: the same uuid and message, other cwd, promptId, slug, parentUuid.
	base["cwd"], base["promptId"], base["slug"], base["parentUuid"] = "/work/app/sub", "pr-2", "brave-otter", "p2"
	again := lineJSON(base)
	// A real second line: the same uuid with another message.
	base["message"] = map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "other words"}}}
	other := lineJSON(base)
	a := x.ingest(t, extCID, 0, extLine(extCID, 1, t0, "user", "go"), first, again, other)
	if !a.OK || a.Stored != 3 || a.Duplicate != 1 {
		t.Fatalf("repeated uuids: %+v", a)
	}
	// A line stored by the first release (its key is the uuid alone) is still a duplicate.
	legacy := map[string]any{"type": "user", "uuid": "bbbbbbbb-0000-4000-a000-000000000002", "timestamp": tsString(t0), "sessionId": extCID,
		"message": map[string]any{"role": "user", "content": "old"}}
	e := history.ParseEntry([]byte(lineJSON(legacy)))
	x.th.store.db.Exec(`INSERT INTO ingest_keys(k, file_id) VALUES(?, (SELECT id FROM ingest_files LIMIT 1))`, ingestKey(x.mID, history.LegacyKey(e)))
	legacy["cwd"] = "/elsewhere"
	if a := x.ingest(t, extCID, 9999, lineJSON(legacy)); a.Stored != 0 || a.Duplicate != 1 {
		t.Fatalf("legacy key: %+v", a)
	}
	// A copy in another file (a resume) with another sessionId is a duplicate there.
	base["sessionId"] = extCID2
	copyLine := lineJSON(base)
	if a := x.ingest(t, extCID2, 0, copyLine); a.Stored != 0 || a.Duplicate != 1 {
		t.Fatalf("copy in another file: %+v", a)
	}
}

func TestIngestNonMonotonicTimes(t *testing.T) {
	x := newIngestM2(t)
	st := x.th.store
	t0 := time.Now().Add(-6 * time.Hour).Truncate(time.Second)
	// A mado session ran the conversation from t0 to t0+1h and ended.
	mado := proto.NewID()
	st.CreateSession(Session{ID: mado, MachineID: x.mID, OwnerSub: "local", CWD: "/work/app", ProfileName: "subscription",
		State: proto.StateRunning, ClaudeSessionID: extCID})
	st.db.Exec(`UPDATE sessions SET created_at=? WHERE id=?`, tsString(t0), mado)
	st.InsertEvent(mado, 1, []byte(`{"type":"user","message":{"content":"hi"}}`))
	st.db.Exec(`UPDATE events SET ts=? WHERE session_id=?`, tsString(t0.Add(time.Hour)), mado)
	st.SetSessionState(mado, proto.StateDetached)
	// Its transcript: lines inside the span, one stale line from before the session
	// started (still the mado run: file order says so), then a terminal continuation
	// two hours later whose second prompt carries a stale time inside the span.
	run := []string{
		extLine(extCID, 1, t0.Add(time.Minute), "user", "hi"),
		extLine(extCID, 2, t0.Add(-20*time.Minute), "assistant", "stale but covered"),
		extLine(extCID, 3, t0.Add(50*time.Minute), "assistant", "bye"),
	}
	cont := []string{
		extLine(extCID, 4, t0.Add(3*time.Hour), "user", "continue in the terminal"),
		extLine(extCID, 5, t0.Add(30*time.Minute), "user", "a queued prompt with an old time"),
		extLine(extCID, 6, t0.Add(3*time.Hour+time.Minute), "assistant", "done"),
	}
	a := x.ingest(t, extCID, 0, append(run, cont...)...)
	if !a.OK || a.Covered != 3 || a.Stored != 3 {
		t.Fatalf("span rule with stale lines: %+v", a)
	}
	s, _ := st.Session(a.SessionID)
	if s.CreatedAt != tsString(t0.Add(30*time.Minute)) || s.LastTS != tsString(t0.Add(3*time.Hour+time.Minute)) {
		t.Fatalf("span of the session: %s .. %s", s.CreatedAt, s.LastTS)
	}
	// The digest baseline does not let a stale line mark newer ones as digested.
	st.db.Exec(`INSERT INTO events(session_id, seq, ts, raw) VALUES('dg', 1, ?, '{}'), ('dg', 2, ?, '{}'), ('dg', 3, ?, '{}')`,
		tsString(t0.Add(-100*time.Hour)), tsString(t0), tsString(t0.Add(-100*time.Hour)))
	var dg int64
	st.db.QueryRow(`SELECT `+digestedBefore("?"), "dg", tsString(t0.Add(-50*time.Hour)), "dg").Scan(&dg)
	if dg != 1 {
		t.Fatalf("digested before the cut: %d, want 1", dg)
	}
}

func TestIngestSeveralCWDs(t *testing.T) {
	x := newIngestM2(t)
	t0 := time.Now().Add(-time.Hour)
	l2 := strings.Replace(extLine(extCID, 2, t0.Add(time.Second), "user", "in a subdir"), `"cwd":"/work/app"`, `"cwd":"/srv/other/tool"`, 1)
	a := x.ingest(t, extCID, 0, extLine(extCID, 1, t0, "user", "start"), l2)
	s, _ := x.th.store.Session(a.SessionID)
	if s.CWD != "/work/app" {
		t.Fatalf("cwd %q", s.CWD)
	}
	for _, f := range []sessionFilter{{CWD: "/srv/other/tool"}, {CWD: "/srv", Under: true}, {CWD: "/work/app"}} {
		got, err := x.th.store.FindSessions("local", f)
		if err != nil || len(got) != 1 {
			t.Fatalf("find %+v: %v %v", f, got, err)
		}
	}
}

func TestIngestLineTypesRender(t *testing.T) {
	x := newIngestM2(t)
	t0 := time.Now().Add(-time.Hour)
	ls := []string{
		extLine(extCID, 1, t0, "user", "the real prompt"),
		lineJSON(map[string]any{"type": "attachment", "uuid": "cccccccc-0000-4000-a000-000000000001", "timestamp": tsString(t0),
			"attachment": map[string]any{"type": "nested_memory", "path": "/work/app/CLAUDE.md", "content": strings.Repeat("memory ", 400)}}),
		`{"type":"queue-operation","operation":"enqueue","content":"x","sessionId":"` + extCID + `"}`,
		`{"type":"some-future-type","sessionId":"` + extCID + `"}`,
		`{"type":"assistant","uuid":"dddddddd-0000-4000-a000-000000000001","message":{"role":"assistant","content":[{"type":"fallback","text":"switched model"},{"type":"text","text":"ok"}]}}`,
		"\x00{\"type\":\"user\",\"message\":{\"role\":\"user\",\"content\":\"after a crash\"}}",
		"{broken",
	}
	a := x.ingest(t, extCID, 0, ls...)
	if !a.OK || a.Stored != len(ls) {
		t.Fatalf("ack %+v", a)
	}
	var unp, nul int
	x.th.store.db.QueryRow(`SELECT unparsable, nul FROM ingest_files`).Scan(&unp, &nul)
	if unp != 1 || nul != 1 {
		t.Fatalf("counted unparsable %d, nul %d", unp, nul)
	}
	evs, _ := x.th.store.Events(a.SessionID, 0, 100)
	var kinds []string
	for _, e := range evs {
		for _, b := range render.Blocks(e.Raw) {
			kinds = append(kinds, fmt.Sprintf("%s/%s/%v", b.Kind, b.Label, b.Noise))
		}
	}
	want := []string{"user/user/false", "system/attachment/false", "system/queue-operation/true", "system/some-future-type/true",
		"system/fallback/false", "assistant/assistant/false", "user/user/false", "system/unparsable/true"}
	if strings.Join(kinds, " ") != strings.Join(want, " ") {
		t.Fatalf("blocks\n got %v\nwant %v", kinds, want)
	}
	s, _ := x.th.store.Session(a.SessionID)
	if s.Title != "the real prompt" {
		t.Fatalf("title %q", s.Title)
	}
}

// TestIngestRealisticCorpusSpans ingests realistic files (stale times, several cwds,
// repeated uuids) as a terminal continuation of mado sessions: nothing is lost or
// stored twice whatever the clocks say.
func TestIngestRealisticCorpusSpans(t *testing.T) {
	x := newIngestM2(t)
	ls := transcripts.RealisticLines(transcripts.RealisticOptions{Seed: 5, SessionID: extCID, CWD: "/work/app",
		Start: time.Now().Add(-48 * time.Hour), Lines: 1000}) // one batch; small enough for -race
	a := x.ingest(t, extCID, 0, ls...)
	if !a.OK || a.Stored+a.Duplicate != len(ls) || a.Covered != 0 {
		t.Fatalf("realistic file: %+v of %d lines", a, len(ls))
	}
	if a2 := x.ingest(t, extCID, 0, ls...); a2.Stored != 0 || a2.Duplicate != len(ls) {
		t.Fatalf("resent: %+v", a2)
	}
}
