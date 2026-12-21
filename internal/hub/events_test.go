package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
)

// Event jobs (docs/events.md) against a hub with a fake worker: the card when the text
// is not approved, the start on the approved text, exactly once per (name, time).

func runbookHTML(text string) string {
	return `<article data-type="note"><header><h1>Runbook</h1></header>
<section id="summary" data-role="summary"><h2>概要</h2><p>Scheduled checks.</p></section>
<section id="nightly" data-role="part"><h2>Nightly check</h2><p>` + text + `</p></section>
<section id="sources" data-role="sources"><h2>出典</h2><ul><li>none.</li></ul></section></article>`
}

type evx struct {
	*m31
	item int64
	job  *EventJob
	page int64 // the runbook's version, for the next save
}

func eventHub(t *testing.T) *evx {
	t.Helper()
	x := &evx{m31: workHub(t), page: 1}
	x.h.cfg.Events.KeyRef = "ev"
	x.h.secrets.Keys["ev"] = "event-token"
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "runbook", "path": "Projects/alpha/runbook", "html": runbookHTML("Check the ring.")}, nil, 201)
	x.item = x.workItem(t, "issue", "Nightly check")
	x.job = &EventJob{Name: "nightly", Event: "timer.hour.03", Owner: "local", Page: "runbook", Section: "nightly", Kind: "code", Item: x.item}
	if _, err := x.store.SetEventJob(x.job, "test"); err != nil {
		t.Fatal(err)
	}
	return x
}

func (x *evx) editRunbook(t *testing.T, text string) {
	t.Helper()
	x.mustDo(t, "PUT", "/api/kb/pages/runbook", map[string]any{"html": runbookHTML(text), "version": x.page}, nil, 200)
	x.page++
}

func emitRaw(base, tok, name, at string) (int, *EmitResult) {
	body, _ := json.Marshal(map[string]string{"name": name, "at": at})
	req, _ := http.NewRequest("POST", base+"/api/events/emit", bytes.NewReader(body))
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()
	var res EmitResult
	json.NewDecoder(resp.Body).Decode(&res)
	return resp.StatusCode, &res
}

func (x *evx) emit(t *testing.T, name, at string) *EmitResult {
	t.Helper()
	st, res := emitRaw(x.srv.URL, "event-token", name, at)
	if st != 200 {
		t.Fatalf("emit %s %s: %d", name, at, st)
	}
	return res
}

// emitStarting emits while answering the worker's start_session; the first message is returned.
func (x *evx) emitStarting(t *testing.T, name, at string) (*EmitResult, *proto.UserMessage) {
	t.Helper()
	done := make(chan *EmitResult, 1)
	go func() { _, r := emitRaw(x.srv.URL, "event-token", name, at); done <- r }()
	return x.ackStart(t, done)
}

func (x *evx) ackStart(t *testing.T, done chan *EmitResult) (*EmitResult, *proto.UserMessage) {
	t.Helper()
	sf := x.fw.next(proto.TStartSession).(*proto.StartSession)
	x.fw.send(&proto.Ack{Ref: sf.ID, OK: true})
	um := x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if um.SessionID != sf.SessionID {
		t.Fatalf("first message of another session %+v", um)
	}
	return <-done, um
}

func (x *evx) setState(sid, state string) {
	x.h.store.UpdateSessionState(x.mID, &proto.SessionState{SessionID: sid, State: state})
}

func (x *evx) reload(t *testing.T) *EventJob {
	t.Helper()
	j, err := x.store.EventJob(x.job.Name)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func one(t *testing.T, res *EmitResult, outcome string) EventLogRow {
	t.Helper()
	if res == nil || len(res.Results) != 1 || res.Results[0].Outcome != outcome {
		t.Fatalf("want one %s row: %+v", outcome, res)
	}
	return res.Results[0]
}

func (x *evx) pendingCards(t *testing.T) []*toolApproval {
	as, err := x.store.toolApprovals(`tool=? AND state=?`, eventJobTool, apPending)
	if err != nil {
		t.Fatal(err)
	}
	return as
}

// An unapproved job raises one card for its text; approving it records the version and
// starts with the card's text even when the page moved on; the approved text then starts at
// once; a running session skips the fire; a changed section asks again.
func TestEventJobApprovalFlow(t *testing.T) {
	x := eventHub(t)
	r1 := one(t, x.emit(t, "timer.hour.03", "2026-12-10T03:00:00+09:00"), EventAwaiting)
	if r1.ApprovalID == "" || r1.SessionID != "" {
		t.Fatalf("card row %+v", r1)
	}
	var view map[string]any
	x.getJSON(t, "/api/approvals/"+r1.ApprovalID, &view)
	d := view["detail"].(map[string]any)
	text, _ := d["text"].(string)
	if view["session_id"] != "" || !strings.Contains(text, "Check the ring.") || !strings.Contains(asJSON(d["fields"]), "runbook#nightly v=1") ||
		!strings.Contains(asJSON(d["fields"]), "nightly (revision 1)") {
		t.Fatalf("card %v", view)
	}
	var list struct{ Approvals []map[string]any }
	x.getJSON(t, "/api/approvals", &list)
	if len(list.Approvals) != 1 || list.Approvals[0]["id"] != r1.ApprovalID {
		t.Fatalf("pending list %v", list)
	}
	// A second event while the card waits points at the same card.
	r2 := one(t, x.emit(t, "timer.hour.03", "2026-12-11T03:00:00+09:00"), EventAwaiting)
	if r2.ApprovalID != r1.ApprovalID || len(x.pendingCards(t)) != 1 {
		t.Fatalf("second card: %+v, %d pending", r2, len(x.pendingCards(t)))
	}
	// The page changes after the card; the approval runs exactly what the card showed.
	x.editRunbook(t, "Check the ring and the fans.")
	done := make(chan map[string]any, 1)
	go func() {
		var out map[string]any
		x.do(t, "POST", "/api/approvals/"+r1.ApprovalID, map[string]any{"decision": "approve"}, &out)
		done <- out
	}()
	sf := x.fw.next(proto.TStartSession).(*proto.StartSession)
	x.fw.send(&proto.Ack{Ref: sf.ID, OK: true})
	<-done
	um := x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if um.Text != text {
		t.Fatalf("first message %q, the card showed %q", um.Text, text)
	}
	waitFor(t, func() bool { a, _ := x.store.ToolApproval(r1.ApprovalID); return a.State == apDone })
	j := x.reload(t)
	if j.ApprovedVersion != 1 || j.ApprovedHash != briefHash(text) || j.LastSession != sf.SessionID {
		t.Fatalf("job after approval %+v", j)
	}
	rows, _ := x.store.EventLog("", 10)
	if len(rows) != 2 || rows[0].Outcome != EventStarted || rows[1].Outcome != EventStarted || rows[0].SessionID != sf.SessionID ||
		!strings.Contains(rows[0].Detail, "approved v=1 on card") {
		t.Fatalf("log after approval %+v", rows)
	}
	att := x.h.sessionAttempt("local", sf.SessionID)
	if att == nil || dataOf(att)["started_by"] != "event:nightly" || x.store.SessionProject(sf.SessionID) != "alpha" {
		t.Fatalf("attempt %+v", att)
	}
	// The section moved on (v=2): a new card with the new text, no start.
	x.setState(sf.SessionID, proto.StateIdle)
	r3 := one(t, x.emit(t, "timer.hour.03", "2026-12-12T03:00:00+09:00"), EventAwaiting)
	if r3.ApprovalID == r1.ApprovalID || !strings.Contains(r3.Detail, "v=2") {
		t.Fatalf("moved section %+v", r3)
	}
	var v3 map[string]any
	x.getJSON(t, "/api/approvals/"+r3.ApprovalID, &v3)
	text3 := v3["detail"].(map[string]any)["text"].(string)
	if !strings.Contains(text3, "and the fans") {
		t.Fatalf("card text %q", text3)
	}
	// Approved through the store as the card would; the text now starts at once.
	if ok, _ := x.store.approveEventJob(j.ID, j.Rev, 2, briefHash(text3)); !ok {
		t.Fatal("approve")
	}
	res, um4 := x.emitStarting(t, "timer.hour.03", "2026-12-13T03:00:00+09:00")
	r4 := one(t, res, EventStarted)
	if um4.Text != text3 || r4.SessionID != um4.SessionID || r4.Detail != "approved v=2" {
		t.Fatalf("direct start %+v %q", r4, um4.Text)
	}
	// While that session runs, the next fire skips.
	x.setState(r4.SessionID, proto.StateRunning)
	r5 := one(t, x.emit(t, "timer.hour.03", "2026-12-14T03:00:00+09:00"), EventSkipped)
	if r5.SessionID != r4.SessionID || !strings.Contains(r5.Detail, "running") {
		t.Fatalf("skip %+v", r5)
	}
	// A pending card that is rejected marks its rows.
	x.setState(r4.SessionID, proto.StateIdle)
	x.editRunbook(t, "Check everything.")
	r6 := one(t, x.emit(t, "timer.hour.03", "2026-12-15T03:00:00+09:00"), EventAwaiting)
	x.mustDo(t, "POST", "/api/approvals/"+r6.ApprovalID, map[string]any{"decision": "reject", "reason": "not yet"}, nil, 200)
	rows, _ = x.store.EventLog("", 1)
	if rows[0].Outcome != EventRejected || rows[0].Detail != "not yet" {
		t.Fatalf("rejected row %+v", rows[0])
	}
}

// Changing a job unapproves it and voids its card; every change is audited.
func TestEventJobChangeUnapproves(t *testing.T) {
	x := eventHub(t)
	r1 := one(t, x.emit(t, "timer.hour.03", "2026-12-10T03:00:00Z"), EventAwaiting)
	if ok, _ := x.store.approveEventJob(x.job.ID, 1, 1, "h"); !ok {
		t.Fatal("approve")
	}
	j := x.reload(t)
	if changed, _ := x.store.SetEventJob(j, "test"); changed {
		t.Fatal("an unchanged job changed")
	}
	if j.ApprovedVersion != 1 {
		t.Fatalf("unchanged job lost its approval %+v", j)
	}
	j.Profile = "r"
	if changed, err := x.store.SetEventJob(j, "test"); err != nil || !changed || j.Rev != 2 || j.ApprovedVersion != 0 || j.ApprovedHash != "" {
		t.Fatalf("changed job %+v %v", j, err)
	}
	// The card of revision 1 no longer approves anything.
	x.mustDo(t, "POST", "/api/approvals/"+r1.ApprovalID, map[string]any{"decision": "approve"}, nil, 200)
	waitFor(t, func() bool { a, _ := x.store.ToolApproval(r1.ApprovalID); return a.State == apFailed })
	rows, _ := x.store.EventLog("", 1)
	if rows[0].Outcome != EventFailed || !strings.Contains(rows[0].Detail, "job changed") || x.reload(t).ApprovedVersion != 0 {
		t.Fatalf("stale card %+v", rows[0])
	}
	audit, _ := x.store.AuditAll(50)
	var acts []string
	for _, a := range audit {
		if strings.HasPrefix(a.Action, "event_job") {
			acts = append(acts, a.Action)
		}
		// A card has no session, so its audit detail starts with the approval id.
		if strings.HasPrefix(a.Action, "approval_") && !strings.HasPrefix(a.Detail, r1.ApprovalID+" "+eventJobTool+" ") {
			t.Fatalf("%s detail %q", a.Action, a.Detail)
		}
	}
	if strings.Join(acts, ",") != "event_job_change,event_job_create" {
		t.Fatalf("audit %v", acts)
	}
	if ok, _ := x.store.RemoveEventJob("nightly", "test"); !ok {
		t.Fatal("remove")
	}
	one(t, x.emit(t, "timer.hour.03", "2026-12-11T03:00:00Z"), EventNoJob)
}

// The same (name, time) fires once: a repeat, another spelling of the instant and a
// concurrent request start nothing and add no rows.
func TestEventEmitOnce(t *testing.T) {
	x := eventHub(t)
	x.job.Folder = "Notes/cron"
	if _, err := x.store.SetEventJob(x.job, "test"); err != nil {
		t.Fatal(err)
	}
	brief, ver, err := x.h.jobBrief(context.Background(), x.job)
	if err != nil {
		t.Fatal(err)
	}
	x.store.approveEventJob(x.job.ID, x.job.Rev, ver, briefHash(brief))
	// Two requests at once: one start.
	done := make(chan *EmitResult, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, r := emitRaw(x.srv.URL, "event-token", "timer.hour.03", "2026-12-10T03:00:00+09:00")
			done <- r
		}()
	}
	sf := x.fw.next(proto.TStartSession).(*proto.StartSession)
	x.fw.send(&proto.Ack{Ref: sf.ID, OK: true})
	wg.Wait()
	a, b := <-done, <-done
	if a.Duplicate == b.Duplicate {
		t.Fatalf("both or neither duplicate: %+v %+v", a, b)
	}
	first := a
	if a.Duplicate {
		first = b
	}
	r := one(t, first, EventStarted)
	if r.SessionID != sf.SessionID {
		t.Fatalf("started %+v", r)
	}
	// The job's folder is the session's home; it is not a project folder, so no project.
	if home := x.store.SessionHome(sf.SessionID); home != "Notes/cron" || x.store.SessionProject(sf.SessionID) != "" {
		t.Fatalf("home %q project %q", home, x.store.SessionProject(sf.SessionID))
	}
	x.setState(sf.SessionID, proto.StateIdle)
	for _, at := range []string{"2026-12-10T03:00:00+09:00", "2026-12-09T18:00:00Z", "2026-12-09T19:00:00+01:00", "2026-12-09T18:00:00.000Z"} {
		res := x.emit(t, "timer.hour.03", at)
		if !res.Duplicate || !res.Done || res.At != "2026-12-09T18:00:00Z" || len(res.Results) != 1 || res.Results[0].SessionID != sf.SessionID {
			t.Fatalf("repeat %s: %+v", at, res)
		}
	}
	select {
	case f := <-x.fw.ch:
		if proto.HeaderOf(f).T == proto.TStartSession {
			t.Fatal("a repeat started a session")
		}
	case <-time.After(200 * time.Millisecond):
	}
	if rows, _ := x.store.EventLog("", 50); len(rows) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	// Another event name at the same time is another pair.
	one(t, x.emit(t, "timer.hour.04", "2026-12-10T03:00:00+09:00"), EventNoJob)
}

// A brief over the limit, a missing section, a missing item and a non-UTC-parsable time fail.
func TestEventJobFailures(t *testing.T) {
	x := eventHub(t)
	x.editRunbook(t, strings.Repeat("long text ", 450))
	if r := one(t, x.emit(t, "timer.hour.03", "2026-12-10T03:00:00Z"), EventFailed); !strings.Contains(r.Detail, "at most 4000") {
		t.Fatalf("long %+v", r)
	}
	x.job.Section = "missing"
	x.store.SetEventJob(x.job, "test")
	if r := one(t, x.emit(t, "timer.hour.03", "2026-12-11T03:00:00Z"), EventFailed); !strings.Contains(r.Detail, "no section missing") {
		t.Fatalf("section %+v", r)
	}
	x.editRunbook(t, "Short again.")
	x.job.Section, x.job.Item = "nightly", 99999
	x.store.SetEventJob(x.job, "test")
	if r := one(t, x.emit(t, "timer.hour.03", "2026-12-12T03:00:00Z"), EventFailed); !strings.Contains(r.Detail, "no work item 99999") {
		t.Fatalf("item %+v", r)
	}
	if len(x.pendingCards(t)) != 0 {
		t.Fatal("a failed job raised a card")
	}
	if st, _ := emitRaw(x.srv.URL, "event-token", "timer.hour.03", "tomorrow"); st != 400 {
		t.Fatalf("bad time: %d", st)
	}
	if st, _ := emitRaw(x.srv.URL, "event-token", "bad name", "2026-12-12T03:00:00Z"); st != 400 {
		t.Fatalf("bad name: %d", st)
	}
}

// The token of [events] key_ref is required; without the key the route is off.
func TestEventEmitAuth(t *testing.T) {
	x := eventHub(t)
	for _, tok := range []string{"", "wrong"} {
		if st, _ := emitRaw(x.srv.URL, tok, "timer.hour.03", "2026-12-10T03:00:00Z"); st != 401 {
			t.Fatalf("token %q: %d", tok, st)
		}
	}
	x.h.cfg.Events.KeyRef = ""
	if st, _ := emitRaw(x.srv.URL, "event-token", "timer.hour.03", "2026-12-10T03:00:00Z"); st != 404 {
		t.Fatalf("off: %d", st)
	}
	if rows, _ := x.store.EventLog("", 10); len(rows) != 0 {
		t.Fatalf("a refused emit logged %+v", rows)
	}
	x.h.cfg.Events.KeyRef = "nope"
	if err := x.h.setupEvents(); err == nil || !strings.Contains(err.Error(), "key_ref") {
		t.Fatalf("missing secret: %v", err)
	}
}

// The audit detail of an approval leads with its session, or with its id when it has none.
func TestApprovalAuditDetail(t *testing.T) {
	a := &toolApproval{ID: "ap1", SessionID: "s1", Tool: "fs_write", Scope: "session", Doc: approvalDoc{Risk: "write"}}
	if got := approvalAudit(a); got != "s1 ap1 fs_write write session" {
		t.Errorf("with a session %q", got)
	}
	a = &toolApproval{ID: "ap2", Tool: eventJobTool, Doc: approvalDoc{Risk: "other"}}
	if got := approvalAudit(a); got != "ap2 event_job other" {
		t.Errorf("without a session %q", got)
	}
}
