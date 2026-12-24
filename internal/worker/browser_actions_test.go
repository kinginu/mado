package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/axtree/axtest"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/egress"
	"github.com/kinginu/mado/internal/proto"
)

// permissiveGate lets every action run (the real gate is the safety-tools track's).
func permissiveGate(m *browserManager) *[]browser.Action {
	var seen []browser.Action
	m.gateFn = func(_ context.Context, _ *browserInstance, a browser.Action, _ *browser.Target,
		_ browser.PageContext, _ *proto.BrowserApproved, _ string) *proto.BrowserResult {
		seen = append(seen, a)
		return nil
	}
	return &seen
}

func actionManager(t *testing.T, snap browser.Snapshotter, act browser.Actor, dl browser.Downloads) (*browserManager, *browserInstance) {
	t.Helper()
	m := newBrowserManager(nil, BrowserConfig{Enabled: true, Users: []string{"alice"}}, browsertest.NewRuntime(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	in := m.instance("alice")
	in.mu.Lock()
	in.bsid, in.snap, in.act, in.dl = "b1", snap, act, dl
	in.mu.Unlock()
	return m, in
}

func doAction(m *browserManager, in *browserInstance, action string, args any) *proto.BrowserResult {
	b, _ := json.Marshal(args)
	return m.action(context.Background(), in, &proto.BrowserAction{RequestID: "r", User: "alice", BrowserSessionID: "b1", Action: action, Args: b})
}

// fakeDownloads answers the chooser as told.
type fakeDownloads struct {
	browser.Downloads
	chooser *browser.FileChooser
}

func (f fakeDownloads) Chooser(context.Context) (*browser.FileChooser, error) { return f.chooser, nil }
func (f fakeDownloads) List(context.Context) ([]browser.Download, error) {
	return []browser.Download{{ID: "d1", Name: "report.pdf", State: "done"}}, nil
}

func TestBrowserActionsWithFakesActions(t *testing.T) {
	pg := &browsertest.Page{URL: "http://shop.test/checkout?session=abc", Title: "Checkout", Text: "Order total ¥3,980",
		Elements: []browser.Target{{Ref: "e1", Role: "button", Name: "Place order"}, {Ref: "e2", Role: "textbox", Name: "Address"}}}
	m, in := actionManager(t, pg.Snapshotter(), pg.Actor(), fakeDownloads{})

	// The real gate holds a payment back for approval; reads still run.
	if r := doAction(m, in, "click", map[string]string{"ref": "e1"}); r.OK || r.Code != proto.BrowserNeedsApproval ||
		r.Pending == nil || r.Pending.Class != string(browser.ClassPayment) {
		t.Fatalf("real gate: %+v", r)
	}
	if len(pg.Actions()) != 0 {
		t.Fatalf("ran without approval: %v", pg.Actions())
	}
	r := doAction(m, in, "snapshot", map[string]any{})
	var ar browser.ActionResult
	if !r.OK || json.Unmarshal(r.Data, &ar) != nil || !strings.Contains(ar.Text, `button "Place order" [ref=e1]`) {
		t.Fatalf("snapshot: %+v %s", r, r.Data)
	}
	if r := doAction(m, in, "read", map[string]int{"offset": 6}); !r.OK || !strings.Contains(string(r.Data), "total ¥3,980") {
		t.Fatalf("read: %+v %s", r, r.Data)
	}

	seen := permissiveGate(m)
	if r := doAction(m, in, "click", map[string]string{"ref": "e1"}); !r.OK {
		t.Fatalf("click: %+v", r)
	}
	if r := doAction(m, in, "fill", map[string]string{"ref": "e2", "text": "1-2-3 Tokyo"}); !r.OK {
		t.Fatalf("fill: %+v", r)
	}
	if got := strings.Join(pg.Actions(), ","); got != "click e1,fill e2 11" {
		t.Fatalf("done: %s", got)
	}
	if len(*seen) != 2 || (*seen)[1].Text != "1-2-3 Tokyo" {
		t.Fatalf("the gate did not see the actions: %+v", *seen)
	}
	for _, c := range []struct {
		action string
		args   any
		code   string
	}{
		{"click", map[string]string{"ref": "e9"}, proto.BrowserStaleRef},
		{"click", map[string]string{"ref": "--help"}, proto.BrowserBadRequest},
		{"click", map[string]string{}, proto.BrowserBadRequest},
		{"fill", map[string]string{"ref": "e2", "text": strings.Repeat("x", 4001)}, proto.BrowserBadRequest},
		{"wait", map[string]int{"ms": 20000}, proto.BrowserBadRequest},
		{"tabs", map[string]string{"op": "explode"}, proto.BrowserBadRequest},
		{"teleport", map[string]string{}, proto.BrowserBadRequest},
		{"upload", map[string]string{"file_id": "f1"}, proto.BrowserNoChooser},
		{"download", map[string]string{"id": "nope"}, proto.BrowserBadRequest},
	} {
		if r := doAction(m, in, c.action, c.args); r.Code != c.code || r.OK {
			t.Errorf("%s %v: %+v", c.action, c.args, r)
		}
	}
	if r := doAction(m, in, "download", map[string]string{}); !r.OK || !strings.Contains(string(r.Data), "report.pdf") {
		t.Fatalf("downloads: %+v", r)
	}
	if r := m.action(context.Background(), in, &proto.BrowserAction{RequestID: "r", Action: "click", Args: json.RawMessage(`{"ref":`)}); r.Code != proto.BrowserBadRequest {
		t.Fatalf("bad json: %+v", r)
	}
	// Without the attached parts the instance is not running.
	_, in2 := actionManager(t, nil, nil, nil)
	if r := doAction(m, in2, "snapshot", nil); r.Code != proto.BrowserNotRunning {
		t.Fatalf("detached: %+v", r)
	}
}

// TestBrowserActionsRealBrowserActions drives the shipped provider through the
// worker's handler against a development Chromium (a stand-in for the Runtime).
func TestBrowserActionsRealBrowserActions(t *testing.T) {
	addr := axtest.Chromium(t)
	sites := axtest.StartSites(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ws, err := axtest.BrowserWSURL(ctx, addr)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := axtest.DialURL(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	tid, err := conn.NewPage(ctx, "about:blank")
	if err != nil {
		t.Fatal(err)
	}
	tab := browser.Tab{ID: tid}
	browser.ConfigureProvider(conn, tid, browser.ProviderOptions{HandleDialogs: true})
	m, in := actionManager(t, browser.NewSnapshotter(conn, tab, ""), browser.NewActor(conn, tab, ""), fakeDownloads{})

	data := func(r *proto.BrowserResult) browser.ActionResult {
		t.Helper()
		var ar browser.ActionResult
		if err := json.Unmarshal(r.Data, &ar); err != nil {
			t.Fatalf("%+v: %v", r, err)
		}
		return ar
	}
	refIn := func(text, role, name string) string {
		t.Helper()
		for _, l := range strings.Split(text, "\n") {
			if i := strings.Index(l, role+` "`+name+`" [ref=`); i >= 0 {
				j := strings.Index(l, "[ref=") + 5
				return l[j : j+strings.IndexByte(l[j:], ']')]
			}
		}
		t.Fatalf("no %s %q in\n%s", role, name, text)
		return ""
	}
	snapRef := func(role, name string) string {
		t.Helper()
		r := doAction(m, in, "snapshot", map[string]any{})
		if !r.OK {
			t.Fatalf("snapshot: %+v", r)
		}
		return refIn(data(r).Text, role, name)
	}

	// Under the real gate with the navigation rule on, an open of a site not sanctioned
	// for the chat waits for the owner.
	in.mu.Lock()
	in.policy.AskNewSites = true
	in.mu.Unlock()
	if r := doAction(m, in, "open", map[string]string{"url": sites.URL + "/shop"}); r.OK || r.Code != proto.BrowserNeedsApproval {
		t.Fatalf("strict open: %+v", r)
	}
	in.mu.Lock()
	in.policy.AskNewSites = false
	in.mu.Unlock()
	permissiveGate(m)
	r := doAction(m, in, "open", map[string]string{"url": sites.URL + "/shop?utm=x"})
	if !r.OK || r.Host == "" || strings.Contains(string(r.Data), "utm") || strings.Contains(string(r.Data), `"url"`) {
		t.Fatalf("open: %+v %s", r, r.Data)
	}
	r = doAction(m, in, "click", map[string]string{"ref": snapRef("button", "Add to cart")})
	if ar := data(r); !r.OK || !ar.Changed || ar.Page.Path != "/shop/cart" {
		t.Fatalf("add: %+v %s", r, r.Data)
	}
	r = doAction(m, in, "click", map[string]string{"ref": snapRef("link", "Checkout")})
	if !r.OK || data(r).Page.Path != "/shop/checkout" {
		t.Fatalf("checkout: %+v", r)
	}
	// The consequential click: the gate sees the resolved target and refuses it.
	place := snapRef("button", "Place order")
	var seenTarget *browser.Target
	m.gateFn = func(_ context.Context, _ *browserInstance, a browser.Action, tg *browser.Target,
		p browser.PageContext, _ *proto.BrowserApproved, id string) *proto.BrowserResult {
		seenTarget = tg
		if p.Host == "" || p.DocumentID == "" {
			t.Errorf("page context: %+v", p)
		}
		return result(id, proto.BrowserNeedsApproval)
	}
	if r := doAction(m, in, "click", map[string]string{"ref": place}); r.Code != proto.BrowserNeedsApproval {
		t.Fatalf("gate: %+v", r)
	}
	if seenTarget == nil || seenTarget.Name != "Place order" || len(seenTarget.Prices) == 0 || seenTarget.Prices[0] != "¥3,980" || seenTarget.Fingerprint == "" {
		t.Fatalf("target: %+v", seenTarget)
	}
	if len(sites.Site.Orders()) != 0 {
		t.Fatal("ordered without approval")
	}
	permissiveGate(m)
	// Secret fields, covered elements, stale refs and waits through the handler.
	doAction(m, in, "open", map[string]string{"url": sites.URL + "/pay"})
	if r := doAction(m, in, "fill", map[string]string{"ref": snapRef("textbox", "Card number"), "text": "4242424242424242"}); r.Code != proto.BrowserSecretField {
		t.Fatalf("card: %+v", r)
	}
	doAction(m, in, "open", map[string]string{"url": sites.URL + "/x/covered"})
	r = doAction(m, in, "click", map[string]string{"ref": snapRef("button", "Buy now")})
	if r.Code != proto.BrowserBadRequest || !strings.Contains(data(r).Text, "Accept cookies") || strings.Contains(r.Message, "Accept") {
		t.Fatalf("covered: %+v %s", r, r.Data)
	}
	old := snapRef("button", "Buy now")
	doAction(m, in, "open", map[string]string{"url": sites.URL + "/shop"})
	if r := doAction(m, in, "click", map[string]string{"ref": old}); r.Code != proto.BrowserStaleRef {
		t.Fatalf("stale: %+v", r)
	}
	if r := doAction(m, in, "wait", map[string]any{"text": "Green tea"}); !r.OK {
		t.Fatalf("wait: %+v", r)
	}
	if r := doAction(m, in, "screenshot", map[string]any{}); !r.OK || len(r.Image) == 0 {
		t.Fatalf("screenshot: %+v", r.Code)
	}
	if r := doAction(m, in, "tabs", map[string]any{"op": "list"}); !r.OK || !strings.Contains(string(r.Data), `"active":true`) {
		t.Fatalf("tabs: %+v %s", r, r.Data)
	}
	if r := doAction(m, in, "read", map[string]any{}); !r.OK || !strings.Contains(data(r).Text, "Green tea 100 g") {
		t.Fatalf("read: %+v", r)
	}
	// The upload form without a pending chooser.
	doAction(m, in, "open", map[string]string{"url": sites.URL + "/upload"})
	if r := doAction(m, in, "upload", map[string]string{"file_id": "f1"}); r.Code != proto.BrowserNoChooser {
		t.Fatalf("upload: %+v", r)
	}
	if len(sites.Site.Uploads()) != 0 {
		t.Fatal("uploaded")
	}
}

// An http page the proxy refused loads its refusal text; browser_open says refused.
func TestBrowserOpenReportsProxyRefusal(t *testing.T) {
	pg := &browsertest.Page{URL: "about:blank"}
	rt := browsertest.NewRuntime()
	m := newBrowserManager(nil, BrowserConfig{Enabled: true, Users: []string{"alice"}}, rt, slog.New(slog.NewTextHandler(io.Discard, nil)))
	in := m.instance("alice")
	in.mu.Lock()
	in.bsid, in.snap, in.act, in.dl = "b1", pg.Snapshotter(), pg.Actor(), fakeDownloads{}
	in.mu.Unlock()
	permissiveGate(m)
	later := time.Now().Add(time.Hour)
	rt.Dests = []egress.LogEntry{
		{Time: time.Now().Add(-time.Hour), Host: "10.0.0.1", Port: 80, Outcome: egress.ReasonPrivate}, // before the action
		{Time: later, Host: "example.com", Port: 80, Outcome: egress.OutcomeOK},
		{Time: later, Host: "192.168.1.1", Port: 80, Outcome: egress.ReasonPrivate},
		{Time: later, Host: "127.0.0.1", Port: 8080, Outcome: egress.ReasonPort},
	}
	for _, c := range []struct {
		url    string
		refuse string
	}{{"http://192.168.1.1/", "private_address"}, {"http://2130706433:8080/x", "port"}, {"http://10.0.0.1/", ""},
		{"http://example.com/", ""}, {"http://192.168.1.1:8080/", ""}} {
		r := doAction(m, in, "open", map[string]string{"url": c.url})
		if c.refuse == "" {
			if !r.OK {
				t.Errorf("%s: %+v", c.url, r)
			}
			continue
		}
		if r.OK || r.Code != proto.BrowserRefused || !strings.Contains(r.Message, c.refuse) {
			t.Errorf("%s: want refused (%s), got %+v", c.url, c.refuse, r)
		}
	}
}

// errContext is a snapshotter whose page context cannot be read.
type errContext struct{ browser.Snapshotter }

func (errContext) PageContext(context.Context) (browser.PageContext, error) {
	return browser.PageContext{}, errors.New("no page")
}

// Without the page's context a mutating action is refused, not judged on the target.
func TestActionRefusedWithoutPageContext(t *testing.T) {
	pg := &browsertest.Page{URL: "http://shop.test/checkout", Title: "Checkout",
		Elements: []browser.Target{{Ref: "e1", Role: "button", Name: "Continue"}}}
	m, in := actionManager(t, errContext{pg.Snapshotter()}, pg.Actor(), fakeDownloads{})
	m.gateFn = nil
	if r := doAction(m, in, "click", map[string]string{"ref": "e1"}); r.OK {
		t.Fatalf("ran without a page context: %+v", r)
	}
}
