package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/usage"
)

// M26c: chat digests as records (DESIGN §29.10).

var tokyo, _ = time.LoadLocation("Asia/Tokyo")

// The tests drive the digester themselves; the minute tick must not race them.
func init() { chatDigestTick = time.Hour }

// newDigestHub is a chat hub with [records.digest] on the fake model, in dir (so a
// second hub can reopen the database), the local user in Asia/Tokyo.
func newDigestHub(t *testing.T, dir string, mutate func(*Config)) *chatHub {
	t.Helper()
	llm := newFakeLLM(t)
	var handler http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	cfg := &Config{BaseURL: srv.URL, Listen: "127.0.0.1:0",
		Chat: ChatConfig{Enabled: true, DataDir: filepath.Join(dir, "files"), MaxFileMB: 1, UserQuotaMB: 2, MaxToolRounds: 8,
			Models: []ChatModelConfig{
				{Name: "glm-5.3", Label: "GLM 5.3", BaseURL: llm.srv.URL, Model: "zai-org/glm-5.3", KeyRef: "aiand", Default: true},
				{Name: "digester", BaseURL: llm.srv.URL, Model: "zai-org/glm-5.3-air", KeyRef: "aiand"},
			}},
		Prices:  usage.Prices{{Model: "zai-org/glm-*", Input: 0.6, Output: 2.2, CacheRead: 0.1}},
		Records: RecordsConfig{Digest: RecordsDigestConfig{Model: "digester"}}}
	if mutate != nil {
		mutate(cfg)
	}
	if err := cfg.Chat.applyDefaults(); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	h, err := New(cfg, store, &Secrets{Keys: map[string]string{"aiand": "sk-test"}}, Options{LocalLogin: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	handler = h.Handler()
	x := &chatHub{testHub: &testHub{h: h, srv: srv, store: store}, c: browser(), llm: llm, dir: dir}
	x.c.Post(srv.URL+"/local-login", "", nil)
	var me struct{ CSRF string }
	x.getJSON(t, "/api/me", &me)
	x.csrf = me.CSRF
	if err := store.SetUserTimezone("local", "Asia/Tokyo"); err != nil {
		t.Fatal(err)
	}
	return x
}

// day is a local time on a recent day in Tokyo: daysAgo days before today.
func day(daysAgo, hour, minute int) time.Time {
	n := time.Now().In(tokyo)
	return time.Date(n.Year(), n.Month(), n.Day()-daysAgo, hour, minute, 0, 0, tokyo)
}

func (x *chatHub) chatSession(t *testing.T, owner, kind string) string {
	t.Helper()
	s := Session{ID: proto.NewID(), OwnerSub: owner, Kind: kind, Model: "glm-5.3", Title: "Planning", State: "idle"}
	if kind == KindCode {
		s.CWD, s.ProfileName, s.State = "/home/u/proj/shop", "subscription", proto.StateIdle
	}
	if err := x.store.CreateSession(s); err != nil {
		t.Fatal(err)
	}
	return s.ID
}

// addEvents appends events at the given times.
func (x *chatHub) addEvents(t *testing.T, sid string, at time.Time, raws ...string) {
	t.Helper()
	seq := x.store.MaxSeq(sid)
	for i, raw := range raws {
		if _, err := x.store.db.Exec(`INSERT INTO events(session_id,seq,ts,raw) VALUES(?,?,?,?)`, sid, seq+int64(i)+1,
			at.Add(time.Duration(i)*time.Second).UTC().Format(time.RFC3339Nano), raw); err != nil {
			t.Fatal(err)
		}
	}
}

func userEv(text string) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": text}}}})
	return string(b)
}

func asstEv(text string) string {
	b, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"id": proto.NewID(), "role": "assistant",
		"model": "zai-org/glm-5.3", "content": []any{map[string]any{"type": "text", "text": text}}}})
	return string(b)
}

func toolUseEv(id, name string, input any) string {
	b, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"id": proto.NewID(), "role": "assistant",
		"content": []any{map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}}}})
	return string(b)
}

func toolResultEv(id, text string, isErr bool) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user",
		"content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": text, "is_error": isErr}}}})
	return string(b)
}

const longAnswer = "PostgreSQL handles concurrent writes from several workers better than SQLite, and its JSON columns cover the catalogue. " +
	"I would keep SQLite for the local cache only. The migration takes about two days of work."

// digestAnswer is a model answer with a valid digest.
func digestAnswer(id, title string, decisions ...string) string {
	if decisions == nil {
		decisions = []string{}
	}
	b, _ := json.Marshal(map[string]any{"title": title, "summary": "Discussed " + title + ".", "decisions": decisions,
		"facts": []string{"The shop has 1200 products"}, "tasks": []string{"Order the server by 2026-12-01"},
		"people": []string{"Aiko Tanaka"}, "projects": []string{"shop"}})
	return chatStream(id, string(b))
}

func (x *chatHub) digestRecords(t *testing.T, sid string) []apiRec {
	t.Helper()
	var out struct {
		Digests []apiRec
		State   map[string]any
	}
	if st := x.getJSON(t, "/api/sessions/"+sid+"/digests", &out); st != 200 {
		t.Fatalf("digests %d", st)
	}
	return out.Digests
}

func usageKinds(t *testing.T, x *chatHub, sid string) []UsageRow {
	t.Helper()
	rows, err := x.store.UsageRows(sid)
	if err != nil {
		t.Fatal(err)
	}
	var out []UsageRow
	for _, r := range rows {
		if r.Kind == KindChatDigest {
			out = append(out, r)
		}
	}
	return out
}

func TestChatDigestPerDayIdempotentAndUpdate(t *testing.T) {
	x := newDigestHub(t, t.TempDir(), nil)
	d := x.h.digests
	sid := x.chatSession(t, "local", KindChat)
	// Two local days in Tokyo: 23:50 and 00:10 the next day are one conversation.
	x.addEvents(t, sid, day(2, 23, 40), userEv("Should the shop use PostgreSQL or SQLite?"), asstEv(longAnswer))
	x.addEvents(t, sid, day(1, 0, 10), userEv("OK, PostgreSQL then. Aiko will review it."), asstEv(longAnswer))
	x.script(digestAnswer("d1", "Shop database", "Use PostgreSQL for the shop"), digestAnswer("d2", "Shop database review"))
	now := day(1, 1, 0)
	d.runDue(now)
	if n := x.llm.count(); n != 2 {
		t.Fatalf("model calls %d, want one per day", n)
	}
	in := lastUserText(x.llm.req(0))
	if !strings.Contains(in, day(2, 0, 0).Format("2006-01-02")) || !strings.Contains(in, "Asia/Tokyo") ||
		!strings.Contains(in, "[23:40] user: Should the shop") || strings.Contains(in, "OK, PostgreSQL then") ||
		!strings.Contains(in, "continues on other days") {
		t.Errorf("first day's input: %s", in)
	}
	if sys, _ := x.llm.req(0)["system"].(string); sys != ChatDigestPrompt || x.llm.req(0)["model"] != "zai-org/glm-5.3-air" {
		t.Errorf("system/model %v %v", x.llm.req(0)["system"], x.llm.req(0)["model"])
	}
	recs := x.digestRecords(t, sid)
	if len(recs) != 2 {
		t.Fatalf("records %+v", recs)
	}
	for i, r := range recs {
		want := day(2-i, 0, 0).Format("2006-01-02")
		if r.Date != want || r.Type != "chat_digest" || r.SourceKind != "job" || r.SourceSessionID != sid || r.EditorKind != "job" || r.TZ != "Asia/Tokyo" {
			t.Errorf("record %d: %+v", i, r)
		}
	}
	// ts = the last message of that day.
	if recs[0].TS != day(2, 23, 40).Add(time.Second).UnixMilli() || recs[1].TS != day(1, 0, 10).Add(time.Second).UnixMilli() {
		t.Errorf("ts %d %d", recs[0].TS, recs[1].TS)
	}
	var data map[string]any
	json.Unmarshal(recs[0].Data, &data)
	if data["session_id"] != sid || data["title"] != "Shop database" || !strings.Contains(recs[0].Summary, "Shop database: Discussed") {
		t.Errorf("data %v summary %q", data, recs[0].Summary)
	}
	if ur := usageKinds(t, x, sid); len(ur) != 2 || ur[0].OwnerSub != "local" || ur[0].Model != "zai-org/glm-5.3" || ur[0].Cost <= 0 {
		t.Errorf("usage rows %+v", ur)
	}

	// A re-run finds nothing new.
	d.runDue(now.Add(time.Hour))
	if err := d.run(sid, now.Add(time.Hour), true); err != nil {
		t.Fatal(err)
	}
	if n := x.llm.count(); n != 2 {
		t.Fatalf("re-run called the model: %d", n)
	}
	// The same answers after a reset of the progress write no revision.
	x.store.db.Exec(`UPDATE chat_digest_state SET digested_seq=0 WHERE session_id=?`, sid)
	x.script(digestAnswer("d3", "Shop database", "Use PostgreSQL for the shop"), digestAnswer("d4", "Shop database review"))
	d.runDue(now.Add(2 * time.Hour))
	if got := x.digestRecords(t, sid); got[0].Rev != 1 || got[1].Rev != 1 {
		t.Errorf("an equal digest wrote a revision: %d %d", got[0].Rev, got[1].Rev)
	}

	// New activity on the second day updates that day's record only.
	x.addEvents(t, sid, now.Add(3*time.Hour), userEv("Aiko approved the PostgreSQL plan, and the budget is 300000 yen."), asstEv(longAnswer))
	x.script(digestAnswer("d5", "Shop database approved", "Use PostgreSQL for the shop"))
	d.runDue(now.Add(3*time.Hour + 31*time.Minute))
	if n := x.llm.count(); n != 5 {
		t.Fatalf("model calls %d", n)
	}
	if in := lastUserText(x.llm.req(4)); !strings.Contains(in, "OK, PostgreSQL then") || !strings.Contains(in, "300000 yen") {
		t.Errorf("the update must cover the whole day: %s", in)
	}
	got := x.digestRecords(t, sid)
	if len(got) != 2 || got[0].Rev != 1 || got[1].Rev != 2 || !strings.Contains(string(got[1].Data), "Shop database approved") {
		t.Errorf("after the update %+v", got)
	}
}

func TestChatDigestDueSelection(t *testing.T) {
	x := newDigestHub(t, t.TempDir(), nil)
	d := x.h.digests
	x.store.UpsertUser(User{Sub: "ny", Email: "ny@example.org"})
	x.store.SetUserTimezone("ny", "America/New_York")
	a := x.chatSession(t, "local", KindChat)
	b := x.chatSession(t, "ny", KindChat)
	// Both active until 02:55 Tokyo time, i.e. not idle at 03:01 Tokyo.
	last := day(0, 2, 55)
	x.addEvents(t, a, last, userEv("Should the shop use PostgreSQL or SQLite for the orders?"), asstEv(longAnswer))
	x.addEvents(t, b, last, userEv("Should the shop use PostgreSQL or SQLite for the orders?"), asstEv(longAnswer))
	// c is active until 02:55 New York time.
	nyLoc := d.zone("ny")
	n := time.Now().In(nyLoc)
	nyLast := time.Date(n.Year(), n.Month(), n.Day()-1, 2, 55, 0, 0, nyLoc)
	c3 := x.chatSession(t, "ny", KindChat)
	x.addEvents(t, c3, nyLast, userEv("a question asked late at night in New York about the shop"), asstEv(longAnswer))
	cands := func() map[string]digestCandidate {
		cs, err := d.candidates("")
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]digestCandidate{}
		for _, c := range cs {
			m[c.SessionID] = c
		}
		return m
	}
	cs := cands()
	if len(cs) != 3 {
		t.Fatalf("candidates %v", cs)
	}
	if d.due(cs[a], last.Add(4*time.Minute)) {
		t.Error("due before idle and before the daily time")
	}
	if !d.due(cs[a], last.Add(31*time.Minute)) {
		t.Error("not due after 30 idle minutes")
	}
	// 03:01 Tokyo is the daily time for Tokyo, not for New York (13:01 the day before).
	at := day(0, 3, 1)
	if !d.due(cs[a], at) {
		t.Error("tokyo: not due at its daily time")
	}
	if d.due(cs[b], at) {
		t.Error("new york: due at Tokyo's daily time")
	}
	if d.due(cs[c3], nyLast.Add(4*time.Minute)) || !d.due(cs[c3], nyLast.Add(6*time.Minute)) {
		t.Error("new york: not due exactly from its daily time")
	}
	// A try after the slot counts: no second daily run before the next slot.
	st := cs[a].State
	st.LastTry = at.UnixMilli()
	c := cs[a]
	c.State = st
	if d.due(c, at.Add(time.Minute)) {
		t.Error("due twice for one daily slot")
	}
	// next_try holds a session back.
	st.LastTry, st.NextTry = 0, at.Add(time.Hour).UnixMilli()
	if d.due(c, at.Add(2*time.Minute)) {
		t.Error("due before next_try")
	}

	// Restart safety: progress and failures are in the database. Fail a, then reopen.
	dir := x.dir
	x.script(chatStream("bad1", "not json"), chatStream("bad2", "still not json"))
	if err := d.run(a, last.Add(31*time.Minute), false); err == nil {
		t.Fatal("an invalid answer passed")
	}
	x.h.Close()
	x.store.Close()
	y := newDigestHub(t, dir, nil)
	y.h.digests.now = func() time.Time { return last.Add(32 * time.Minute) }
	ys, err := y.h.digests.candidates("local")
	if err != nil || len(ys) != 1 || ys[0].State.Attempts != 1 || ys[0].State.NextTry != last.Add(41*time.Minute).UnixMilli() {
		t.Fatalf("after restart %+v %v", ys, err)
	}
	// b and c3 are left out from here on.
	y.store.db.Exec(`UPDATE sessions SET kind='digest' WHERE id IN (?,?)`, b, c3)
	y.h.digests.runDue(last.Add(35 * time.Minute))
	if y.llm.count() != 0 {
		t.Error("the backoff did not survive the restart")
	}
	y.script(digestAnswer("ok1", "Shop database"))
	y.h.digests.runDue(last.Add(42 * time.Minute))
	if y.llm.count() != 1 || len(y.digestRecords(t, a)) != 1 {
		t.Errorf("after the backoff: calls %d", y.llm.count())
	}
}

func TestChatDigestBaselineOnStart(t *testing.T) {
	dir := t.TempDir()
	x := newDigestHub(t, dir, func(c *Config) { c.Records.Digest.Model = "" })
	if x.h.digests != nil {
		t.Fatal("digests on without a model")
	}
	if st := x.do(t, "POST", "/api/sessions/"+x.chatSession(t, "local", KindChat)+"/digest", nil, nil); st != 404 {
		t.Errorf("POST digest while off %d", st)
	}
	var status digestStatus
	x.getJSON(t, "/api/records/digest-status", &status)
	if status.Enabled {
		t.Error("status says enabled")
	}
	old := x.chatSession(t, "local", KindChat)
	x.addEvents(t, old, time.Now().AddDate(0, 0, -10), userEv("an old conversation that is long enough to pass the skip rule, really"), asstEv(longAnswer))
	recent := x.chatSession(t, "local", KindChat)
	x.addEvents(t, recent, time.Now().Add(-2*time.Hour), userEv("a recent conversation that is long enough to pass the skip rule"), asstEv(longAnswer))
	x.h.Close()
	x.store.Close()
	y := newDigestHub(t, dir, nil)
	cs, _ := y.h.digests.candidates("local")
	if len(cs) != 1 || cs[0].SessionID != recent {
		t.Fatalf("after turning digests on, candidates %+v (the old session must be baselined)", cs)
	}
}

func TestChatDigestProtectedEdit(t *testing.T) {
	x := newDigestHub(t, t.TempDir(), nil)
	d := x.h.digests
	sid := x.chatSession(t, "local", KindChat)
	at := day(1, 10, 0)
	x.addEvents(t, sid, at, userEv("Should the shop use PostgreSQL or SQLite?"), asstEv(longAnswer))
	x.script(digestAnswer("d1", "Shop database"))
	d.runDue(at.Add(time.Hour))
	recs := x.digestRecords(t, sid)
	if len(recs) != 1 {
		t.Fatalf("records %+v", recs)
	}
	if st := x.do(t, "PATCH", "/api/records/"+jsonNum(recs[0].ID), map[string]any{"data": map[string]any{"title": "My own title"}}, nil); st != 200 {
		t.Fatalf("patch %d", st)
	}
	x.addEvents(t, sid, at.Add(2*time.Hour), userEv("One more thing about the database: use version 17."), asstEv(longAnswer))
	d.runDue(at.Add(3 * time.Hour))
	if n := x.llm.count(); n != 1 {
		t.Errorf("the model was called for a protected day: %d", n)
	}
	got := x.digestRecords(t, sid)
	if len(got) != 1 || !strings.Contains(string(got[0].Data), "My own title") || got[0].EditorKind != "user" {
		t.Errorf("the person's edit was overwritten: %+v", got)
	}
	if cs, _ := d.candidates("local"); len(cs) != 0 {
		t.Errorf("a protected day stays pending: %+v", cs)
	}
	// A deleted digest stays deleted.
	x.do(t, "DELETE", "/api/records/"+jsonNum(recs[0].ID), nil, nil)
	x.addEvents(t, sid, at.Add(4*time.Hour), userEv("And the backups go to the NAS every night at 02:00."), asstEv(longAnswer))
	d.runDue(at.Add(5 * time.Hour))
	var rec apiRec
	x.getJSON(t, "/api/records/"+jsonNum(recs[0].ID), &rec)
	if x.llm.count() != 1 || rec.DeletedAt == 0 {
		t.Errorf("a deleted digest came back: %+v", rec)
	}
}

func jsonNum(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestChatDigestRepairFailureBackoff(t *testing.T) {
	x := newDigestHub(t, t.TempDir(), func(c *Config) { c.Records.Digest.MaxAttempts = 2 })
	d := x.h.digests
	a := x.chatSession(t, "local", KindChat)
	at := day(1, 10, 0)
	x.addEvents(t, a, at, userEv("Should the shop use PostgreSQL or SQLite?"), asstEv(longAnswer))
	// Invalid first, then repaired.
	x.script(chatStream("r1", `Here you go: {"title": "Shop", "summary": "x"}`), digestAnswer("r2", "Shop database"))
	d.runDue(at.Add(time.Hour))
	if x.llm.count() != 2 {
		t.Fatalf("calls %d", x.llm.count())
	}
	rep := lastUserText(x.llm.req(1))
	if !strings.Contains(rep, "not valid") || !strings.Contains(rep, "decisions: missing") {
		t.Errorf("repair message %s", rep)
	}
	if msgs := x.llm.req(1)["messages"].([]any); len(msgs) != 3 {
		t.Errorf("repair conversation %d messages", len(msgs))
	}
	if len(x.digestRecords(t, a)) != 1 || len(usageKinds(t, x, a)) != 2 {
		t.Error("the repaired digest or its usage is missing")
	}

	// Invalid twice: a failure with backoff, then giving up.
	b := x.chatSession(t, "local", KindChat)
	x.addEvents(t, b, at, userEv("What should I cook tonight with leftover rice and eggs?"), asstEv(longAnswer))
	t1 := at.Add(time.Hour)
	d.runDue(t1) // the default fake answer is not JSON, twice
	st := d.state(b, "local")
	if st.Attempts != 1 || !strings.Contains(st.LastError, "invalid answer after a repair attempt") || st.NextTry != t1.Add(10*time.Minute).UnixMilli() {
		t.Fatalf("after the first failure %+v", st)
	}
	if x.llm.count() != 4 {
		t.Fatalf("calls %d", x.llm.count())
	}
	rows, _ := x.store.AuditFor("local", 50)
	if !strings.Contains(auditActions(rows), "chat_digest_failed") {
		t.Errorf("audit %s", auditActions(rows))
	}
	d.runDue(t1.Add(5 * time.Minute))
	if x.llm.count() != 4 {
		t.Error("retried inside the backoff")
	}
	d.runDue(t1.Add(11 * time.Minute))
	st = d.state(b, "local")
	if x.llm.count() != 6 || st.Attempts != 2 || st.NextTry != t1.Add(11*time.Minute+30*time.Minute).UnixMilli() {
		t.Fatalf("second attempt: calls %d %+v", x.llm.count(), st)
	}
	rows, _ = x.store.AuditFor("local", 50)
	if !strings.Contains(auditActions(rows), "chat_digest_gave_up") {
		t.Errorf("audit %s", auditActions(rows))
	}
	d.runDue(t1.Add(48 * time.Hour))
	if x.llm.count() != 6 {
		t.Error("retried after giving up")
	}
	var status digestStatus
	x.getJSON(t, "/api/records/digest-status", &status)
	if status.LastError == "" || status.LastErrorSession != b || len(status.Failed) != 1 || !status.Failed[0].GaveUp || status.Pending != 1 {
		t.Errorf("status %+v", status)
	}
	// New activity brings it back.
	x.addEvents(t, b, t1.Add(49*time.Hour), userEv("I made fried rice in the end."))
	x.script(digestAnswer("ok", "Cooking"), digestAnswer("ok2", "Cooking"))
	d.runDue(t1.Add(50 * time.Hour))
	if st := d.state(b, "local"); st.Attempts != 0 || st.LastError != "" || x.llm.count() < 7 {
		t.Errorf("after new activity %+v calls %d", st, x.llm.count())
	}
}

func TestChatDigestBudget(t *testing.T) {
	limit := 1.0
	x := newDigestHub(t, t.TempDir(), func(c *Config) { c.Budgets.DefaultMonthly = &limit })
	d := x.h.digests
	sid := x.chatSession(t, "local", KindChat)
	at := day(1, 10, 0)
	x.addEvents(t, sid, at, userEv("Should the shop use PostgreSQL or SQLite?"), asstEv(longAnswer))
	x.store.RecordUsage(UsageRow{SessionID: "other", Kind: KindChat, OwnerSub: "local", Model: "zai-org/glm-5.3", MessageID: "spent",
		Input: 10_000_000}, Rates{Input: 0.6})
	now := at.Add(time.Hour)
	d.runDue(now)
	if x.llm.count() != 0 {
		t.Fatal("called the model over the budget")
	}
	st := d.state(sid, "local")
	next := nextSlot(now, tokyo, [2]int{3, 0})
	if !strings.Contains(st.LastError, "monthly budget reached") || st.NextTry != next.UnixMilli() || st.Attempts != 0 || st.LastNote != "budget" {
		t.Errorf("state %+v, want next try %v", st, next)
	}
	if st := x.do(t, "POST", "/api/sessions/"+sid+"/digest", nil, nil); st != 402 {
		t.Errorf("POST digest over budget %d", st)
	}
}

func TestChatDigestSkipRuleAndExclusions(t *testing.T) {
	x := newDigestHub(t, t.TempDir(), nil)
	d := x.h.digests
	at := day(1, 10, 0)
	hi := x.chatSession(t, "local", KindChat)
	x.addEvents(t, hi, at, userEv("hi"), asstEv("Hello! How can I help?"))
	dg := x.chatSession(t, "local", KindDigest)
	x.addEvents(t, dg, at, userEv(strings.Repeat("inbox records ", 50)), asstEv(longAnswer))
	con := Session{ID: proto.NewID(), OwnerSub: "local", Kind: KindChat, Model: "glm-5.3", Concierge: true}
	x.store.CreateSession(con)
	x.addEvents(t, con.ID, at, userEv(strings.Repeat("start a session ", 50)), asstEv(longAnswer))
	d.runDue(at.Add(time.Hour))
	if x.llm.count() != 0 {
		t.Fatalf("model calls %d", x.llm.count())
	}
	if cs, _ := d.candidates("local"); len(cs) != 0 {
		t.Errorf("candidates %+v", cs)
	}
	if st := d.state(hi, "local"); !strings.Contains(st.LastNote, "skipped") || len(x.digestRecords(t, hi)) != 0 {
		t.Errorf("skip %+v", st)
	}
	for _, id := range []string{dg, con.ID} {
		if st := x.do(t, "POST", "/api/sessions/"+id+"/digest", nil, nil); st != 400 {
			t.Errorf("POST digest of an excluded session %d", st)
		}
	}

	// Code sessions: tool names with outcomes, no tool inputs, secrets redacted.
	code := x.chatSession(t, "local", KindCode)
	x.addEvents(t, code, at, userEv("Fix the failing test; the API key is sk-abcdefghijklmnopqrstuvwx."),
		toolUseEv("t1", "Bash", map[string]any{"command": "cat /etc/secret-config"}), toolResultEv("t1", "ok output that is secret too", false),
		toolUseEv("t2", "Bash", map[string]any{"command": "go test ./..."}), toolResultEv("t2", "exit status 1\nmore lines", true),
		toolUseEv("t3", "Read", map[string]any{"file_path": "/x"}), toolResultEv("t3", "file", false),
		asstEv("The test failed because the fixture was stale; I regenerated it and the suite passes now. "+longAnswer))
	x.script(digestAnswer("c1", "Failing test"))
	d.runDue(at.Add(time.Hour))
	if x.llm.count() != 1 {
		t.Fatalf("code session calls %d", x.llm.count())
	}
	in := lastUserText(x.llm.req(0))
	for _, bad := range []string{"secret-config", "ok output", "sk-abcdefghij", "go test ./..."} {
		if strings.Contains(in, bad) {
			t.Errorf("input contains %q: %s", bad, in)
		}
	}
	if !strings.Contains(in, `tools: Bash ×2, Read (1 failed: Bash: exit status 1)`) || !strings.Contains(in, `project \"shop\"`) || !strings.Contains(in, "[redacted]") {
		t.Errorf("code input %s", in)
	}

	// include_code_sessions = false leaves them out.
	y := newDigestHub(t, t.TempDir(), func(c *Config) { off := false; c.Records.Digest.IncludeCodeSessions = &off })
	c2 := y.chatSession(t, "local", KindCode)
	y.addEvents(t, c2, at, userEv(strings.Repeat("a long code request ", 20)), asstEv(longAnswer))
	if cs, _ := y.h.digests.candidates("local"); len(cs) != 0 {
		t.Errorf("code session listed: %+v", cs)
	}
	if st := y.do(t, "POST", "/api/sessions/"+c2+"/digest", nil, nil); st != 400 {
		t.Errorf("POST digest of a code session %d", st)
	}
}

func TestChatDigestRoutesAndIsolation(t *testing.T) {
	x := newDigestHub(t, t.TempDir(), nil)
	d := x.h.digests
	at := time.Now().Add(-5 * time.Minute) // not idle yet
	sid := x.chatSession(t, "local", KindChat)
	x.addEvents(t, sid, at, userEv("Should the shop use PostgreSQL or SQLite?"), asstEv(longAnswer))
	var status digestStatus
	x.getJSON(t, "/api/records/digest-status", &status)
	if !status.Enabled || status.Pending != 1 || status.Model != "digester" {
		t.Errorf("status %+v", status)
	}
	// Another user sees nothing of it.
	other := x.loginAs(t, "bob", false)
	var bobMe struct{ CSRF string }
	apiDo(t, other, x.srv.URL, "", "GET", "/api/me", nil, &bobMe)
	var bobStatus digestStatus
	if st := apiDo(t, other, x.srv.URL, bobMe.CSRF, "GET", "/api/records/digest-status", nil, &bobStatus); st != 200 || bobStatus.Pending != 0 {
		t.Errorf("bob status %d %+v", st, bobStatus)
	}
	for _, m := range []string{"GET /digests", "POST /digest"} {
		method, path, _ := strings.Cut(m, " ")
		if st := apiDo(t, other, x.srv.URL, bobMe.CSRF, method, "/api/sessions/"+sid+path, nil, nil); st != 404 {
			t.Errorf("bob %s %d", m, st)
		}
	}
	// Digest now.
	x.script(digestAnswer("n1", "Shop database", "Use PostgreSQL for the shop"))
	var out map[string]any
	if st := x.do(t, "POST", "/api/sessions/"+sid+"/digest", nil, &out); st != 202 || out["queued"] != true {
		t.Fatalf("POST digest %d %v", st, out)
	}
	waitFor(t, func() bool { return len(x.digestRecords(t, sid)) == 1 && !d.isRunning(sid) })
	var res struct {
		Digests []apiRec
		State   map[string]any
	}
	x.getJSON(t, "/api/sessions/"+sid+"/digests", &res)
	if res.State["pending"] != false || res.State["eligible"] != true || res.State["last_error"] != "" {
		t.Errorf("state %v", res.State)
	}
	x.getJSON(t, "/api/records/digest-status", &status)
	if status.Pending != 0 || status.LastRun == 0 || status.LastOK == 0 || status.LastError != "" {
		t.Errorf("status after %+v", status)
	}
	if st := x.do(t, "POST", "/api/sessions/"+sid+"/digest", nil, &out); st != 200 || out["queued"] != false {
		t.Errorf("POST digest with nothing new %d %v", st, out)
	}
	// Bob's records do not include it.
	bobTools := records.ChatTools{Store: x.h.records, Owner: "bob", TZ: "UTC"}
	r, err := bobTools.Run(context.Background(), toolname.RecordQuery, json.RawMessage(`{"type":"chat_digest","q":"PostgreSQL"}`))
	if err != nil || strings.Contains(r.Text, "PostgreSQL") {
		t.Errorf("bob's record_query %v %s", err, r.Text)
	}
}

// record_query's q covers the digest's summary, decisions, facts and tasks.
func TestChatDigestRecordQuerySearch(t *testing.T) {
	x := newDigestHub(t, t.TempDir(), nil)
	sid := x.chatSession(t, "local", KindChat)
	at := day(3, 10, 0)
	x.addEvents(t, sid, at, userEv("Should the shop use PostgreSQL or SQLite?"), asstEv(longAnswer))
	ans, _ := json.Marshal(map[string]any{"title": "Shop backend", "summary": "Compared databases for the Kaminari shop.",
		"decisions": []string{"Use PostgreSQL 17 for the shop backend because of concurrent writes"},
		"facts":     []string{"The catalogue has 1200 products"}, "tasks": []string{"Order the Hetzner server by 2026-12-01"},
		"people": []string{}, "projects": []string{"Kaminari"}})
	x.script(chatStream("s1", string(ans)))
	x.h.digests.runDue(at.Add(time.Hour))
	tools := records.ChatTools{Store: x.h.records, Owner: "local", TZ: "Asia/Tokyo"}
	from, to := day(7, 0, 0).Format("2006-01-02"), day(0, 0, 0).Format("2006-01-02")
	for _, q := range []string{"Kaminari", "PostgreSQL", "concurrent writes", "1200 products", "Hetzner"} {
		in, _ := json.Marshal(map[string]any{"type": "chat_digest", "q": q, "from": from, "to": to})
		r, err := tools.Run(context.Background(), toolname.RecordQuery, in)
		if err != nil || !strings.Contains(r.Text, `"type":"chat_digest"`) || !strings.Contains(r.Text, "Shop backend") {
			t.Errorf("q=%q: %v %s", q, err, r.Text)
		}
	}
	r, _ := tools.Run(context.Background(), toolname.RecordQuery, json.RawMessage(`{"type":"chat_digest","q":"MongoDB"}`))
	if strings.Contains(r.Text, "Shop backend") {
		t.Errorf("q=MongoDB matched: %s", r.Text)
	}
	for _, df := range hubToolDefs {
		if df.Name == toolname.RecordQuery && !strings.Contains(df.Description, "chat_digest") {
			t.Errorf("record_query does not mention digests: %s", df.Description)
		}
	}
}

func TestChatDigestInputAndContract(t *testing.T) {
	p := newDayPart("2026-11-22")
	base := time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC)
	for i := range 200 {
		p.add(digestEvent{Seq: int64(2*i + 1), TS: base.Add(time.Duration(i) * time.Minute), Raw: []byte(userEv(strings.Repeat("word ", 40)))}, 0)
		p.add(digestEvent{Seq: int64(2*i + 2), TS: base.Add(time.Duration(i) * time.Minute), Raw: []byte(asstEv(strings.Repeat("answer ", 40)))}, 0)
	}
	if p.UserMsgs != 200 || !p.HasNew {
		t.Fatalf("counts %d %v", p.UserMsgs, p.HasNew)
	}
	tr := p.transcript(tokyo, 9000)
	if len(tr) > 9000 || !strings.Contains(tr, "lines (") || !strings.Contains(tr, "omitted to fit the input limit") ||
		!strings.HasPrefix(tr, "[10:00] user:") || !strings.Contains(tr, "[13:19] assistant:") {
		t.Errorf("transcript (%d bytes): %.300s … %.300s", len(tr), tr, tr[len(tr)-300:])
	}
	if s := clipMiddle(strings.Repeat("あ", 3000), 4000); len(s) > 4000 || !strings.Contains(s, "bytes cut") {
		t.Errorf("clip %d", len(s))
	}
	if got := redactSecrets("token: abcdefgh12345 and ghp_abcdefghijklmnopqrstuvwxyz0123"); strings.Contains(got, "abcdefgh12345") || strings.Contains(got, "ghp_") {
		t.Errorf("redact %q", got)
	}
	for text, want := range map[string]string{
		"```json\n" + `{"title":"T","summary":"S","decisions":[],"facts":[" f ","f",""],"tasks":[],"people":[],"projects":[]}` + "\n```": "",
		`{"title":"T","summary":"S","decisions":null,"facts":[],"tasks":[],"people":[],"projects":[]}`:                                   "decisions: expected a list",
		`{"title":"","summary":"S","decisions":[],"facts":[],"tasks":[],"people":[],"projects":[],"mood":"x"}`:                           `title: must not be empty; unknown key "mood"`,
		`no json here`: "no JSON object",
		`{"title":"T","summary":"S","decisions":[1],"facts":[],"tasks":[],"people":[],"projects":[]}`: "decisions: expected a list",
	} {
		out, err := parseDigestOutput(text)
		switch {
		case want == "" && (err != nil || len(out.Facts) != 1 || out.Facts[0] != "f"):
			t.Errorf("%q: %v %+v", text, err, out)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}
	// The record data validates against the built-in type.
	out, _ := parseDigestOutput(`{"title":"T","summary":"S","decisions":["d"],"facts":[],"tasks":[],"people":[],"projects":[]}`)
	if _, err := records.Builtin("chat_digest").ValidateData(out.recordData("sess")); err != nil {
		t.Errorf("record data: %v", err)
	}
	if strings.Contains(string(out.recordData("sess")), "verified") {
		t.Error("an answer without verified facts writes the key")
	}
}

// A digest marks what the conversation verified, with its evidence; an answer without
// the key (or a record from before it) stays valid.
func TestChatDigestVerified(t *testing.T) {
	text := `{"title":"T","summary":"S","decisions":[],"facts":["the ring hangs on chip 6"],` +
		`"verified":[{"statement":"6 of 20 runs hung","evidence":"run.log"},{"statement":"6 of 20 runs hung","evidence":"again"}],` +
		`"tasks":[],"people":[],"projects":[]}`
	out, err := parseDigestOutput(text)
	if err != nil || len(out.Verified) != 1 || out.Verified[0].Evidence != "run.log" || len(out.Facts) != 1 {
		t.Fatalf("%v %+v", err, out)
	}
	data := out.recordData("sess")
	if _, err := records.Builtin("chat_digest").ValidateData(data); err != nil || !strings.Contains(string(data), `"verified":[{"statement":"6 of 20 runs hung","evidence":"run.log"}]`) {
		t.Errorf("record data %s: %v", data, err)
	}
	if _, err := parseDigestOutput(strings.Replace(text, `"evidence":"run.log"`, `"evidence":""`, 1)); err == nil || !strings.Contains(err.Error(), "needs its evidence") {
		t.Errorf("verified without evidence: %v", err)
	}
	if !strings.Contains(prompts.ChatDigest, `"verified": [{"statement": string, "evidence": string}]`) ||
		!strings.Contains(chatDigestRepair(errors.New("x")), "facts, verified, tasks") {
		t.Error("the prompt or the repair message does not name verified")
	}
}

func TestChatDigestConfig(t *testing.T) {
	for body, want := range map[string]string{
		"[records.digest]\nmodel = \"glm\"\nidle = \"45m\"\ndaily_at = \"04:30\"\nmax_input_tokens = 8000\ninclude_code_sessions = false\nmin_user_messages = 2\nmin_bytes = 100\nbackfill_days = 0\nmax_attempts = 3\n": "",
		"[records.digest]\nidle = \"10s\"\n":       "idle",
		"[records.digest]\ndaily_at = \"25:00\"\n": "daily_at",
		"[records.digest]\nmodel = \"a b\"\n":      "model",
		"[records.digest]\ncolour = 1\n":           "unknown keys",
	} {
		p := t.TempDir() + "/hub.toml"
		os.WriteFile(p, []byte("base_url = \"https://mado.example\"\n"+body), 0o600)
		c, err := LoadConfig(p)
		switch {
		case want == "" && err != nil:
			t.Errorf("%q: %v", body, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%q: %v, want %q", body, err, want)
		case want == "":
			g := c.Records.Digest
			if g.idle != 45*time.Minute || g.dailyAt != [2]int{4, 30} || *g.IncludeCodeSessions || *g.BackfillDays != 0 || g.MaxAttempts != 3 || !g.on() {
				t.Errorf("parsed %+v", g)
			}
		}
	}
	// A model that is not a chat model stops the hub from starting.
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := &Config{BaseURL: "http://127.0.0.1", Records: RecordsConfig{Digest: RecordsDigestConfig{Model: "nope"}}}
	if _, err := New(cfg, store, &Secrets{}, Options{LocalLogin: true}); err == nil || !strings.Contains(err.Error(), "[records.digest] model") {
		t.Errorf("unknown model: %v", err)
	}
}
