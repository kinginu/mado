package hub

import (
	"net/url"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/proto"
)

// The schedules page's API (docs/events.md): a job added from the form is approved for
// the text it showed, a changed text or a job that cannot start is refused, and nobody
// sees or touches another user's jobs.

type previewView struct {
	Text    string `json:"text"`
	Version int64  `json:"version"`
	Hash    string `json:"hash"`
	Bytes   int    `json:"bytes"`
	Limit   int    `json:"limit"`
}

type jobsList struct {
	Jobs     []eventJobView `json:"jobs"`
	EventsOn bool           `json:"events_on"`
}

func (x *evx) preview(t *testing.T, page, section string) previewView {
	t.Helper()
	var p previewView
	if st := x.getJSON(t, "/api/events/preview?page="+url.QueryEscape(page)+"&section="+url.QueryEscape(section), &p); st != 200 {
		t.Fatalf("preview %s#%s: %d", page, section, st)
	}
	return p
}

func (x *evx) jobs(t *testing.T) map[string]eventJobView {
	t.Helper()
	var l jobsList
	x.getJSON(t, "/api/events/jobs", &l)
	out := map[string]eventJobView{}
	for _, j := range l.Jobs {
		out[j.Name] = j
	}
	return out
}

func (x *evx) eventAudit(t *testing.T) map[string][]string {
	t.Helper()
	rows, _ := x.store.AuditAll(200)
	out := map[string][]string{}
	for _, a := range rows {
		if strings.HasPrefix(a.Action, "event_job") {
			out[a.Action] = append(out[a.Action], a.User+" "+a.Detail)
		}
	}
	return out
}

func anyPrefix(xs []string, p string) bool {
	for _, x := range xs {
		if strings.HasPrefix(x, p) {
			return true
		}
	}
	return false
}

func dailyJob(item int64, p previewView) map[string]any {
	return map[string]any{"name": "daily", "event": "timer.hour.05", "page": "runbook", "section": "nightly", "kind": "code",
		"item": item, "version": p.Version, "hash": p.Hash}
}

// Added from the form with the previewed version and hash, the job starts on the next
// fire without a card; a changed section needs approval again, and a fresh preview gives it.
func TestEventJobFormApproves(t *testing.T) {
	x := eventHub(t)
	p := x.preview(t, "runbook", "nightly")
	if !strings.Contains(p.Text, "Check the ring.") || p.Version != 1 || p.Hash != briefHash(p.Text) || p.Bytes != len(p.Text) || p.Limit != maxBrief {
		t.Fatalf("preview %+v", p)
	}
	stale := dailyJob(x.item, p)
	stale["hash"] = briefHash("something else")
	var refused map[string]any
	if st := x.do(t, "POST", "/api/events/jobs", stale, &refused); st != 409 || !strings.Contains(refused["error"].(string), "changed since the preview") {
		t.Fatalf("stale hash: %d %v", st, refused)
	}
	if _, err := x.store.EventJob("daily"); err == nil {
		t.Fatal("a refused job was stored")
	}
	var made struct{ Job eventJobView }
	x.mustDo(t, "POST", "/api/events/jobs", dailyJob(x.item, p), &made, 201)
	if made.Job.State != jobApproved || made.Job.ApprovedVersion != 1 || made.Job.Rev != 1 || made.Job.ItemTitle != "Nightly check" {
		t.Fatalf("made %+v", made.Job)
	}
	res, um := x.emitStarting(t, "timer.hour.05", "2026-12-10T05:00:00+09:00")
	r := one(t, res, EventStarted)
	if um.Text != p.Text || r.SessionID != um.SessionID || len(x.pendingCards(t)) != 0 {
		t.Fatalf("start %+v %q", r, um.Text)
	}
	l := x.jobs(t)
	if d := l["daily"]; d.State != jobApproved || d.Last == nil || d.Last.Outcome != EventStarted || d.Last.SessionID != r.SessionID {
		t.Fatalf("listed %+v", d)
	}
	if n := l["nightly"]; n.State != jobUnapproved || n.Last != nil {
		t.Fatalf("CLI job listed %+v", n)
	}
	a := x.eventAudit(t)
	if len(a["event_job_create"]) != 2 || !anyPrefix(a["event_job_create"], "local daily rev=1 event=timer.hour.05 owner=local") ||
		len(a["event_job_approve"]) != 1 || a["event_job_approve"][0] != "local daily rev=1 v=1 form" {
		t.Fatalf("audit %v", a)
	}
	// The section changes: the list says so and the next fire raises a card.
	x.setState(r.SessionID, proto.StateIdle)
	x.editRunbook(t, "Check the ring and the fans.")
	if d := x.jobs(t)["daily"]; d.State != jobChanged || d.Version != 2 || d.ApprovedVersion != 1 {
		t.Fatalf("changed %+v", d)
	}
	one(t, x.emit(t, "timer.hour.05", "2026-12-11T05:00:00+09:00"), EventAwaiting)
	if d := x.jobs(t)["daily"]; d.Last == nil || d.Last.Outcome != EventAwaiting || d.Last.ApprovalID == "" {
		t.Fatalf("last after card %+v", d.Last)
	}
	// The old preview is refused; a fresh one approves the same revision again.
	if st := x.do(t, "POST", "/api/events/jobs", dailyJob(x.item, p), nil); st != 409 {
		t.Fatalf("old preview: %d", st)
	}
	p2 := x.preview(t, "runbook", "nightly")
	x.mustDo(t, "POST", "/api/events/jobs", dailyJob(x.item, p2), &made, 200)
	if made.Job.State != jobApproved || made.Job.Rev != 1 || made.Job.ApprovedVersion != 2 {
		t.Fatalf("re-approved %+v", made.Job)
	}
	// A change of a field is a new revision, approved in the same write.
	ch := dailyJob(x.item, p2)
	ch["event"] = "timer.hour.06"
	x.mustDo(t, "POST", "/api/events/jobs", ch, &made, 200)
	if made.Job.State != jobApproved || made.Job.Rev != 2 || made.Job.Event != "timer.hour.06" {
		t.Fatalf("changed job %+v", made.Job)
	}
	a = x.eventAudit(t)
	if len(a["event_job_change"]) != 1 || len(a["event_job_approve"]) != 3 || !anyPrefix(a["event_job_approve"], "local daily rev=2 v=2 form") {
		t.Fatalf("audit %v", a)
	}
	// The same form again approves nothing new.
	x.mustDo(t, "POST", "/api/events/jobs", ch, nil, 200)
	if a := x.eventAudit(t); len(a["event_job_approve"]) != 3 || len(a["event_job_change"]) != 1 {
		t.Fatalf("repeat audit %v", a)
	}
}

// A job that cannot start, a missing section or a bad field is refused with the reason;
// another user's job is neither listed, changed nor removed, and their log rows stay hidden.
func TestEventJobFormRefuses(t *testing.T) {
	x := eventHub(t)
	p := x.preview(t, "runbook", "nightly")
	var noProject struct{ ID int64 }
	x.mustDo(t, "POST", "/api/records", map[string]any{"type": "work", "data": map[string]any{"kind": "task", "title": "Loose", "status": "active"}}, &noProject, 201)
	for _, c := range []struct {
		edit func(map[string]any)
		want string
	}{
		{func(m map[string]any) { m["item"] = 99999 }, "no work item 99999"},
		{func(m map[string]any) { m["item"] = noProject.ID }, "needs machine and cwd"},
		{func(m map[string]any) { m["kind"] = "batch" }, `kind: "chat" or "code"`},
		{func(m map[string]any) { m["section"] = "missing" }, "no section missing"},
		{func(m map[string]any) { m["page"] = "nope" }, "no page nope"},
		{func(m map[string]any) { m["name"] = "bad name" }, "job \"bad name\""},
	} {
		body := dailyJob(x.item, p)
		c.edit(body)
		var out map[string]string
		if st := x.do(t, "POST", "/api/events/jobs", body, &out); st != 400 || !strings.Contains(out["error"], c.want) {
			t.Errorf("%v: %d %v", body, st, out)
		}
	}
	if st := x.getJSON(t, "/api/events/preview?page=runbook&section=missing", nil); st != 400 {
		t.Fatalf("preview of a missing section: %d", st)
	}
	x.editRunbook(t, strings.Repeat("long text ", 450))
	var long map[string]string
	if st := x.getJSON(t, "/api/events/preview?page=runbook&section=nightly", &long); st != 400 || !strings.Contains(long["error"], "at most 4000") {
		t.Fatalf("long preview: %d %v", st, long)
	}
	x.editRunbook(t, "Check the ring.")
	p = x.preview(t, "runbook", "nightly")

	// Another user's job and log row.
	theirs := &EventJob{Name: "theirs", Event: "timer.hour.05", Owner: "other", Page: "secret-page", Section: "s", Kind: "chat", Item: 7}
	if _, err := x.store.SetEventJob(theirs, "cli"); err != nil {
		t.Fatal(err)
	}
	x.store.addEventLog(0, "timer.hour.05", "2026-12-10T05:00:00Z", theirs, EventFailed, "their detail", "", "")
	one(t, x.emit(t, "timer.hour.07", "2026-12-10T07:00:00Z"), EventNoJob)
	one(t, x.emit(t, "timer.hour.03", "2026-12-10T03:00:00Z"), EventAwaiting)

	taken := dailyJob(x.item, p)
	taken["name"] = "theirs"
	var out map[string]string
	if st := x.do(t, "POST", "/api/events/jobs", taken, &out); st != 409 || strings.Contains(out["error"], "secret") || !strings.Contains(out["error"], "in use") {
		t.Fatalf("their name: %d %v", st, out)
	}
	if st := x.do(t, "DELETE", "/api/events/jobs/theirs", nil, nil); st != 404 {
		t.Fatalf("delete theirs: %d", st)
	}
	if j, err := x.store.EventJob("theirs"); err != nil || j.Owner != "other" || j.Page != "secret-page" {
		t.Fatalf("their job after the refusals %+v %v", j, err)
	}
	l := x.jobs(t)
	if _, ok := l["theirs"]; ok || len(l) != 1 {
		t.Fatalf("list %v", l)
	}
	var lg struct{ Rows []EventLogRow }
	x.getJSON(t, "/api/events/log?limit=10", &lg)
	if len(lg.Rows) != 1 || lg.Rows[0].Job != "nightly" || lg.Rows[0].Outcome != EventAwaiting {
		t.Fatalf("log %+v", lg.Rows)
	}

	// Removing one's own job; the emit route being off does not stop the page.
	x.mustDo(t, "DELETE", "/api/events/jobs/nightly", nil, nil, 200)
	if st := x.do(t, "DELETE", "/api/events/jobs/nightly", nil, nil); st != 404 {
		t.Fatalf("second delete: %d", st)
	}
	if a := x.eventAudit(t); len(a["event_job_remove"]) != 1 || !strings.HasPrefix(a["event_job_remove"][0], "local nightly ") {
		t.Fatalf("audit %v", a)
	}
	x.h.cfg.Events.KeyRef = ""
	var off jobsList
	x.getJSON(t, "/api/events/jobs", &off)
	if off.EventsOn || len(off.Jobs) != 0 {
		t.Fatalf("off %+v", off)
	}
	// The log keeps the removed job's rows for its owner.
	x.getJSON(t, "/api/events/log", &lg)
	if len(lg.Rows) != 1 {
		t.Fatalf("log after remove %+v", lg.Rows)
	}
}
