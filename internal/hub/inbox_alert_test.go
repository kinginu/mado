package hub

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/inbox"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/webpush"
)

const interestsText = "Round trips from Tokyo to Europe under 60,000 yen."

func interestsHTML(text string) string {
	return `<article data-type="note"><header><h1>Interests</h1></header>
<section id="summary" data-role="summary"><h2>概要</h2><p>What to push.</p></section>
<section id="travel" data-role="part"><h2>Travel deals</h2><p>` + text + `</p></section></article>`
}

type alertHub struct {
	*inboxHub
	push   *fakePush
	dev    device
	acctID string
}

// newAlertHub has a push account "deals" with an alert on interests#travel and no
// digest, the judge on the fake model, and one subscribed device.
func newAlertHub(t *testing.T, mutate func(*Config)) *alertHub {
	t.Helper()
	off := false
	x := newInboxHub(t, func(c *Config) {
		c.Inbox.Alert.Model = "glm-5.3"
		c.Inbox.Accounts = append(c.Inbox.Accounts, InboxAccountConfig{Name: "deals", Kind: "push", Owner: "local@localhost",
			KeyRef: "ingest", Alert: "interests#travel", Digest: &off})
		if mutate != nil {
			mutate(c)
		}
	})
	if x.h.inbox.alerts == nil {
		t.Fatal("alerts are off")
	}
	var acc struct{ Accounts []apiInboxAccount }
	x.getJSON(t, "/api/inbox/accounts", &acc) // resolves the owner's e-mail to the sub
	a := &alertHub{inboxHub: x, push: newFakePush(t), dev: newDevice()}
	for _, ac := range acc.Accounts {
		if ac.Name == "deals" {
			a.acctID = ac.ID
			if ac.Alert != "interests#travel" || ac.Digest {
				t.Fatalf("account view %+v", ac)
			}
		}
	}
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "interests", "path": "Notes/interests", "html": interestsHTML(interestsText)}, nil, 201)
	usePushService(x.chatHub, a.push)
	if st := x.do(t, "POST", "/api/push/subscriptions", a.dev.body(a.push.srv.URL+"/push/dev1"), nil); st != 201 {
		t.Fatalf("subscribe %d", st)
	}
	return a
}

func (a *alertHub) post(t *testing.T, body string) int64 {
	t.Helper()
	if st, out := a.ingest(t, "deals", ingestToken, body); st != 200 || out["items_added"] != float64(1) {
		t.Fatalf("ingest %d %v", st, out)
	}
	var id int64
	a.store.db.QueryRow(`SELECT MAX(id) FROM inbox_items WHERE account_id=?`, a.acctID).Scan(&id)
	return id
}

func (a *alertHub) item(t *testing.T, id int64) *inbox.ItemRow {
	t.Helper()
	it, err := a.h.inbox.store.Item(a.sub, id)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

func (a *alertHub) waitVerdict(t *testing.T, id int64) *inbox.ItemRow {
	t.Helper()
	var it *inbox.ItemRow
	waitFor(t, func() bool { it = a.item(t, id); return it.Verdict != inbox.VerdictPending })
	return it
}

func (a *alertHub) scriptVerdict(match bool, dupOf int64, reason string) {
	a.llm.mu.Lock()
	a.llm.script = append(a.llm.script, toolStream(fmt.Sprintf("msg_a%d", len(a.llm.script)), "tu", toolname.AlertVerdict,
		map[string]any{"match": match, "duplicate_of": dupOf, "reason": reason}))
	a.llm.mu.Unlock()
}

func (a *alertHub) payload(t *testing.T, i int) map[string]string {
	t.Helper()
	a.push.mu.Lock()
	body := a.push.bodies[i]
	a.push.mu.Unlock()
	pt, err := webpush.Decrypt(a.dev.key, a.dev.auth, body)
	if err != nil {
		t.Fatal(err)
	}
	var p map[string]string
	if err := json.Unmarshal(pt, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInboxAlertFlow(t *testing.T) {
	a := newAlertHub(t, nil)
	post := "Tokyo to Paris round trip 39,800 yen on sale until Friday"
	// match: pushed with the post's own text and a same-origin link to the item.
	a.scriptVerdict(true, 0, "a cheap fare to Europe")
	first := a.post(t, `{"text":"`+post+`","author":"fares","url":"https://example.org/p/1"}`)
	if it := a.waitVerdict(t, first); it.Verdict != inbox.VerdictMatch || it.VerdictReason != "a cheap fare to Europe" {
		t.Fatalf("verdict %+v", it)
	}
	waitFor(t, func() bool { return a.push.count() == 1 })
	p := a.payload(t, 0)
	if p["title"] != "deals · @fares" || p["body"] != post || p["url"] != fmt.Sprintf("/inbox?item=%d", first) || p["tag"] != fmt.Sprintf("inbox-%d", first) {
		t.Fatalf("payload %v", p)
	}
	req := a.llm.req(0)
	if req["system"] != prompts.InboxAlert || !strings.Contains(string(mustJSON(req["tool_choice"])), toolname.AlertVerdict) {
		t.Fatalf("request system/tool_choice %v %v", req["system"], req["tool_choice"])
	}
	if tools := mustJSON(req["tools"]); strings.Count(string(tools), `"name"`) != 1 {
		t.Fatalf("tools %s", tools)
	}
	u := userPlain(req)
	if !strings.Contains(u, "<interests>\n") || !strings.Contains(u, interestsText+"\n</interests>") || !strings.Contains(u, "@fares (deals)") || !strings.Contains(u, post) ||
		!strings.Contains(u, "<notified>\n(none)") {
		t.Fatalf("user message %s", u)
	}
	var n int
	a.store.db.QueryRow(`SELECT COUNT(*) FROM usage WHERE kind=? AND owner_sub=?`, KindInboxAlert, a.sub).Scan(&n)
	if n != 1 {
		t.Fatalf("usage rows %d", n)
	}

	// no: recorded, nothing pushed.
	a.scriptVerdict(false, 0, "a hotel, not a fare")
	no := a.post(t, `{"text":"Hotel discount in Osaka","author":"fares"}`)
	if it := a.waitVerdict(t, no); it.Verdict != inbox.VerdictNo {
		t.Fatalf("no %+v", it)
	}

	// The same text again (another link): a repeat without a model call.
	calls := a.llm.count()
	rep := a.post(t, `{"text":"`+post+` https://t.example/x","author":"other"}`)
	if it := a.waitVerdict(t, rep); it.Verdict != inbox.VerdictDup || it.DupOf != first || it.State != inbox.StateRead {
		t.Fatalf("repeat %+v", it)
	}
	if a.llm.count() != calls || a.item(t, first).DupCount != 1 {
		t.Fatalf("repeat: calls %d→%d, count %d", calls, a.llm.count(), a.item(t, first).DupCount)
	}

	// A paraphrase the judge names as an earlier notification: counted, not pushed.
	a.scriptVerdict(true, first, "the same Paris fare")
	para := a.post(t, `{"text":"Paris from Tokyo for just 39800 JPY return!","author":"deals2"}`)
	if it := a.waitVerdict(t, para); it.Verdict != inbox.VerdictDup || it.DupOf != first {
		t.Fatalf("paraphrase %+v", it)
	}
	if u := userPlain(a.llm.req(a.llm.count() - 1)); !strings.Contains(u, fmt.Sprintf("[#%d]", first)) {
		t.Fatalf("earlier notification not offered: %s", u)
	}
	// An id the judge was not offered is ignored.
	a.scriptVerdict(false, 999999, "made up")
	odd := a.post(t, `{"text":"Train pass sale","author":"x"}`)
	if it := a.waitVerdict(t, odd); it.Verdict != inbox.VerdictNo {
		t.Fatalf("unoffered dup id %+v", it)
	}

	// Stale: older than max_age, never judged.
	calls = a.llm.count()
	old := a.post(t, `{"text":"Old fare to Rome","ts":"`+time.Now().Add(-10*time.Hour).UTC().Format(time.RFC3339)+`"}`)
	if it := a.waitVerdict(t, old); it.Verdict != inbox.VerdictStale || a.llm.count() != calls {
		t.Fatalf("stale %+v calls %d", it, a.llm.count()-calls)
	}

	// An upstream 402 leaves the item pending, pushes nothing, and the next round retries.
	a.llm.mu.Lock()
	a.llm.script = append(a.llm.script, "HTTP 402\n"+`{"type":"error","error":{"type":"invalid_request_error","message":"insufficient balance"}}`)
	a.llm.mu.Unlock()
	calls = a.llm.count()
	retry := a.post(t, `{"text":"Tokyo to Rome 45,000 yen","author":"fares"}`)
	waitFor(t, func() bool { return a.llm.count() == calls+1 })
	a.h.inbox.alerts.process(a.h.inbox.alerts.ctx, "nothing") // returns once the failed round has ended
	if it := a.item(t, retry); it.Verdict != inbox.VerdictPending {
		t.Fatalf("after 402 %+v", it)
	}
	a.scriptVerdict(true, 0, "a cheap fare")
	a.h.inbox.alerts.enqueue(a.acctID) // what the next poll or ingest does
	if it := a.waitVerdict(t, retry); it.Verdict != inbox.VerdictMatch {
		t.Fatalf("retry %+v", it)
	}
	waitFor(t, func() bool { return a.push.count() == 2 })
	if a.payload(t, 1)["body"] != "Tokyo to Rome 45,000 yen" {
		t.Fatalf("second push %v", a.payload(t, 1))
	}

	// The items API carries the verdict and the count; the matched filter lists matches.
	ms := a.items(t, "?state=all&verdict=match")
	if len(ms) != 2 || ms[1].ID != first || ms[1].DupCount != 2 || ms[1].Verdict != "match" {
		t.Fatalf("matched %+v", ms)
	}
	if st := a.do(t, "GET", "/api/inbox/items?verdict=maybe", nil, nil); st != 400 {
		t.Fatalf("bad verdict %d", st)
	}
	if a.push.count() != 2 {
		t.Fatalf("pushes %d", a.push.count())
	}
}

func TestInboxAlertBudgetAndNoModel(t *testing.T) {
	limit := 1.0
	a := newAlertHub(t, func(c *Config) { c.Budgets.DefaultMonthly = &limit })
	a.store.RecordUsage(UsageRow{SessionID: "other", Kind: KindChat, OwnerSub: a.sub, Model: "zai-org/glm-5.3", MessageID: "spent",
		Input: 10_000_000}, Rates{Input: 0.6})
	id := a.post(t, `{"text":"Tokyo to Paris 39,800 yen"}`)
	time.Sleep(200 * time.Millisecond)
	a.h.inbox.alerts.work.Lock()
	a.h.inbox.alerts.work.Unlock()
	if a.llm.count() != 0 || a.item(t, id).Verdict != inbox.VerdictPending || a.push.count() != 0 {
		t.Fatalf("over budget: calls %d item %+v", a.llm.count(), a.item(t, id))
	}

	// Without any model the alerts are off; items still wait, nothing is judged.
	x := newInboxHub(t, func(c *Config) {
		c.Inbox.Accounts = append(c.Inbox.Accounts, InboxAccountConfig{Name: "deals", Kind: "push", Owner: "local@localhost",
			KeyRef: "ingest", Alert: "interests#travel"})
	})
	if x.h.inbox.alerts != nil {
		t.Fatal("alerts on without a model")
	}
	if st, _ := x.ingest(t, "deals", ingestToken, `{"text":"x"}`); st != 200 {
		t.Fatal("ingest")
	}
}

// "Digest now" with a model choice reaches the job; a fallback says the model did not run.
// It takes the same newest-first, windowed path as a scheduled run and expires the rest.
func TestDigestNowModelAndWindow(t *testing.T) {
	x := newJobsHub(t, nil)
	if x.h.cfg.Inbox.Digest.Window != "72h" {
		t.Fatalf("default window %q", x.h.cfg.Inbox.Digest.Window)
	}
	core := joinWorker(t, x, &proto.Hello{Machine: "core", Capabilities: []string{proto.CapJobs}, Roots: []string{"/src"}, JobDir: "/j"})
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	if st, _ := x.ingest(t, "angel", ingestToken, `[{"text":"ancient post","ts":"`+at(100*time.Hour)+`"},{"text":"older post","ts":"`+
		at(2*time.Hour)+`"},{"text":"newest post","ts":"`+at(time.Minute)+`"}]`); st != 200 {
		t.Fatal("ingest")
	}
	for _, bad := range []string{"gpt-9", "--model"} {
		if st := x.do(t, "POST", "/api/inbox/digests", map[string]any{"model": bad}, nil); st != 400 {
			t.Fatalf("model %q: %d", bad, st)
		}
	}
	var list struct {
		MainModel string `json:"main_model"`
	}
	x.getJSON(t, "/api/inbox/digests", &list)
	if list.MainModel != "sonnet" {
		t.Fatalf("main_model %q", list.MainModel)
	}
	x.llm.mu.Lock()
	x.llm.script = []string{chatStream("msg_d", "## angel\n- posts")}
	x.llm.mu.Unlock()
	var started apiDigest
	if st := x.do(t, "POST", "/api/inbox/digests", map[string]any{"model": "haiku"}, &started); st != 202 || started.ItemCount != 2 {
		t.Fatalf("start %d %+v", st, started)
	}
	ss := core.next(proto.TStartSession).(*proto.StartSession)
	if ss.Job == nil || ss.Job.MainModel != "haiku" || ss.MainModel != "haiku" {
		t.Fatalf("job %+v", ss.Job)
	}
	core.send(&proto.Ack{Ref: ss.ID, OK: true})
	um := core.next(proto.TUserMessage).(*proto.UserMessage)
	in, iold := strings.Index(um.Text, "newest post"), strings.Index(um.Text, "older post")
	if in < 0 || iold < 0 || in > iold || strings.Contains(um.Text, "ancient post") {
		t.Fatalf("records not newest first within the window:\n%s", um.Text)
	}
	code := 2
	core.send(&proto.SessionState{SessionID: ss.SessionID, State: proto.StateExited, ExitCode: &code})
	d := waitDigestState(t, x, started.ID)
	if d.State != "done" || d.Executor != "chat" || !strings.Contains(d.Error, "the requested model haiku did not run") || d.Expired != 1 {
		t.Fatalf("digest %+v", d.Digest)
	}
	if exp := x.items(t, "?state=expired"); len(exp) != 1 || exp[0].Text != "ancient post" {
		t.Fatalf("expired %+v", exp)
	}

	// The chat executor takes no model choice.
	y := newInboxHub(t, nil)
	y.ingest(t, "angel", ingestToken, `{"text":"x"}`)
	if st := y.do(t, "POST", "/api/inbox/digests", map[string]any{"model": "haiku"}, nil); st != 400 {
		t.Fatalf("chat executor with a model %d", st)
	}
}

func TestInboxProposeSkipsOpenProposal(t *testing.T) {
	x := newInboxHub(t, nil)
	x.ingest(t, "angel", ingestToken, `[{"text":"Please review PR #42"},{"text":"other"}]`)
	its := x.items(t, "")
	ids := []int64{its[0].ID, its[1].ID}
	if _, err := x.h.saveInboxTask(x.sub, "Review", "", 1, ids); err != nil {
		t.Fatal(err)
	}
	if _, err := x.h.saveInboxTask(x.sub, "Review again", "", 2, []int64{ids[1], ids[0]}); err == nil || !strings.Contains(err.Error(), "already proposes") {
		t.Fatalf("second proposal: %v", err)
	}
	if _, err := x.h.saveInboxTask(x.sub, "Only one", "", 2, ids[:1]); err != nil {
		t.Fatalf("a subset is another task: %v", err)
	}
}

// userPlain is the plain text of the request's last user message.
func userPlain(req map[string]any) string {
	var bs []struct{ Text string }
	_ = json.Unmarshal([]byte(lastUserText(req)), &bs)
	var out []string
	for _, b := range bs {
		out = append(out, b.Text)
	}
	return strings.Join(out, "\n")
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
