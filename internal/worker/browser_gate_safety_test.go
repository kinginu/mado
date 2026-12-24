package worker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/testsite"
	"github.com/kinginu/mado/internal/proto"
)

// The safety-tools track's worker tests (DESIGN §36.22): the gate between a frame and
// the Actor, over the scripted site browser.

type payAlways struct{}

func (payAlways) Classify(browser.Action, *browser.Target, browser.PageContext) browser.Verdict {
	return browser.Verdict{Class: browser.ClassPayment, Reason: browser.ReasonPaymentWords}
}

// gatedInstance is alice's instance attached to browser session "b1" on the site.
func gatedInstance(t *testing.T, d *Daemon, site *testsite.Servers) (*browserManager, *browserInstance, *browsertest.SiteBrowser) {
	t.Helper()
	m := newBrowserManager(d, BrowserConfig{Enabled: true, Users: []string{"alice"}}, browsertest.NewRuntime(), d.log)
	d.browser = m
	sb := browsertest.NewSiteBrowser(site.URL)
	in := m.instance("alice")
	in.mu.Lock()
	in.bsid, in.state, in.control = "b1", proto.BrowserRunning, proto.ControlAgent
	in.tab = browser.Tab{ID: "T1"}
	in.act, in.snap = sb.Actor(), sb.Snapshotter()
	in.mu.Unlock()
	return m, in, sb
}

// refAction is the reference dispatch the actions track implements: resolve, gate,
// then act. The tests use it to show what the gate lets through.
func refAction(ctx context.Context, m *browserManager, in *browserInstance, sb *browsertest.SiteBrowser, kind browser.ActionKind,
	ref, text string, approved *proto.BrowserApproved) *proto.BrowserResult {
	var tg *browser.Target
	if ref != "" {
		x, err := in.snap.Resolve(ctx, ref)
		if err != nil {
			return result("r", proto.BrowserStaleRef)
		}
		tg = &x
	}
	if r := m.gate(ctx, in, browser.Action{Kind: kind, Text: text}, tg, sb.Page(), approved, "r"); r != nil {
		return r
	}
	var err error
	switch kind {
	case browser.ActClick:
		_, err = in.act.Click(ctx, *tg)
	case browser.ActFill:
		_, err = in.act.Fill(ctx, *tg, text)
	case browser.ActType:
		_, err = in.act.Type(ctx, *tg, text)
	}
	if err != nil {
		return result("r", proto.BrowserInternal)
	}
	return result("r", proto.BrowserOK)
}

func TestBrowserGateNoBypassAndApproval(t *testing.T) {
	site := testsite.Start()
	defer site.Close()
	d, got := browserDaemon(t)
	m, in, sb := gatedInstance(t, d, site)
	ctx := context.Background()
	m.cls = payAlways{} // every mutating action is a payment

	// Every frame route ends without touching the actor.
	for i, a := range []string{"click", "fill", "type", "press", "select", "upload", "open", "back", "scroll", "tabs"} {
		args, _ := json.Marshal(map[string]any{"ref": "e1", "text": "x", "key": "Enter", "values": []string{"a"}, "url": site.URL + "/", "op": "new", "file_id": "f"})
		d.browserFrame(ctx, &proto.BrowserAction{RequestID: "q" + a, User: "alice", BrowserSessionID: "b1", Action: a, Args: args})
		if r := nextResult(t, got); r.OK && len(sb.Actions()) > 0 {
			t.Fatalf("%d %s: reached the actor without an approval: %v", i, a, sb.Actions())
		}
	}
	if n := len(sb.Actions()); n != 0 {
		t.Fatalf("actor called: %v", sb.Actions())
	}

	// The reference dispatch on the checkout: needs approval, with the crop.
	m.cls = browser.NewClassifier()
	in.act.Open(ctx, site.URL+"/shop/checkout")
	r := refAction(ctx, m, in, sb, browser.ActClick, "e2", "", nil)
	if r.Code != proto.BrowserNeedsApproval || r.Pending == nil || r.Pending.Class != "payment" || r.Pending.Amount != testsite.CheckoutTotal ||
		len(r.Pending.Crop) == 0 || r.Pending.Label != "Place order" {
		t.Fatalf("%+v %+v", r, r.Pending)
	}
	if len(site.Site.Orders()) != 0 {
		t.Fatal("ordered without approval")
	}
	fp := r.Pending.Fingerprint
	// Approved while paused: runs exactly once.
	m.control(ctx, in, &proto.BrowserControl{Control: proto.ControlPaused})
	if r := refAction(ctx, m, in, sb, browser.ActClick, "e2", "", nil); r.Code != proto.BrowserPaused {
		t.Fatal(r)
	}
	if r := refAction(ctx, m, in, sb, browser.ActClick, "e2", "", &proto.BrowserApproved{ApprovalID: "a1", Fingerprint: fp}); r.Code != proto.BrowserOK {
		t.Fatalf("%+v", r)
	}
	if o := site.Site.Orders(); len(o) != 1 || o[0] != testsite.CheckoutTotal {
		t.Fatalf("orders %v", o)
	}
	// Back on the checkout (a new document): the old approval and fingerprint do nothing.
	in.act.Open(ctx, site.URL+"/shop/checkout")
	if r := refAction(ctx, m, in, sb, browser.ActClick, "e2", "", &proto.BrowserApproved{ApprovalID: "a1", Fingerprint: fp}); r.Code != proto.BrowserNavigated {
		t.Fatalf("%+v", r)
	}
	if r := refAction(ctx, m, in, sb, browser.ActClick, "e2", "", &proto.BrowserApproved{ApprovalID: "a2", Fingerprint: fp}); r.Code != proto.BrowserNavigated {
		t.Fatalf("%+v", r)
	}
	if len(site.Site.Orders()) != 1 {
		t.Fatal("second order")
	}
	// The owner takes control: refused, nothing queues.
	m.control(ctx, in, &proto.BrowserControl{Control: proto.ControlHuman})
	if r := refAction(ctx, m, in, sb, browser.ActClick, "e1", "", nil); r.Code != proto.BrowserOwnerControl {
		t.Fatal(r)
	}
	// Secret fields on the card form and the login.
	m.control(ctx, in, &proto.BrowserControl{Control: proto.ControlAgent})
	in.act.Open(ctx, site.URL+"/pay")
	for _, ref := range []string{"e2", "e4"} {
		if r := refAction(ctx, m, in, sb, browser.ActFill, ref, "4111111111111111", nil); r.Code != proto.BrowserSecretField {
			t.Fatalf("%s %+v", ref, r)
		}
	}
	in.act.Open(ctx, site.URL+"/login/password")
	if r := refAction(ctx, m, in, sb, browser.ActType, "e1", testsite.Password, nil); r.Code != proto.BrowserSecretField {
		t.Fatal(r)
	}
	if len(site.Site.Logins()) != 0 {
		t.Fatal("signed in")
	}
}

func TestBrowserGateAbortsWaitAndCaps(t *testing.T) {
	site := testsite.Start()
	defer site.Close()
	d, _ := browserDaemon(t)
	m, in, sb := gatedInstance(t, d, site)
	ctx := context.Background()
	wctx, done := m.waitContext(ctx, in)
	defer done()
	go func() {
		time.Sleep(50 * time.Millisecond)
		m.control(ctx, in, &proto.BrowserControl{Control: proto.ControlHuman})
	}()
	if _, err := in.act.Wait(wctx, browser.WaitSpec{Millis: 5000}); err == nil {
		t.Fatal("the wait was not aborted by the takeover")
	}
	// A wait started while not in agent is cancelled at once.
	w2, done2 := m.waitContext(ctx, in)
	defer done2()
	if w2.Err() == nil {
		t.Fatal("wait in human")
	}
	// The hub's per-session limit reaches the gate through the start policy.
	m.control(ctx, in, &proto.BrowserControl{Control: proto.ControlAgent})
	in.mu.Lock()
	in.policy.MaxActions = 2
	in.mu.Unlock()
	for i := 0; i < 2; i++ {
		if r := m.gate(ctx, in, browser.Action{Kind: browser.ActRead}, nil, sb.Page(), nil, "r"); r != nil {
			t.Fatal(r)
		}
	}
	if r := m.gate(ctx, in, browser.Action{Kind: browser.ActRead}, nil, sb.Page(), nil, "r"); r == nil || r.Code != proto.BrowserLimit {
		t.Fatal(r)
	}
}

// Only the person's own navigation (a click or Enter just before it) sanctions a site
// while they have control; a page's own redirect then adds nothing.
func TestPersonNavigationSanctions(t *testing.T) {
	m := &browserManager{}
	in := &browserInstance{control: proto.ControlHuman}
	in.policy.AskNewSites = true
	if m.stopNavigation(in, "https://redirect.example/x", "GET") || len(in.policy.Sites) != 0 {
		t.Fatalf("a page-initiated navigation: stopped or sanctioned %v", in.policy.Sites)
	}
	in.personAt = time.Now()
	if m.stopNavigation(in, "https://chosen.example/", "GET") || len(in.policy.Sites) != 1 || in.policy.Sites[0] != "chosen.example" {
		t.Fatalf("the person's navigation: %v", in.policy.Sites)
	}
	in.mu.Lock()
	in.control = proto.ControlAgent
	in.mu.Unlock()
	if !m.stopNavigation(in, "https://other.example/", "GET") {
		t.Fatal("an unsanctioned navigation in agent control ran")
	}
}
