package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/egress"
	"github.com/kinginu/mado/internal/browser/testsite"
	"github.com/kinginu/mado/internal/proto"
)

// The manager over the real Docker runtime and image (skipped without Docker): start,
// attach, actions through the gate, dialogs, tab moves by the person and the model,
// idle stop and shutdown.

// realHub drains the fake hub connection and keeps the browser events.
type realHub struct {
	mu     sync.Mutex
	events []*proto.BrowserEvent
}

func drainHub(h *cvHub) *realHub {
	r := &realHub{}
	go func() {
		for {
			select {
			case f := <-h.frames:
				<-h.raw
				if ev, ok := f.(*proto.BrowserEvent); ok {
					r.mu.Lock()
					r.events = append(r.events, ev)
					r.mu.Unlock()
				}
			case <-h.media:
			}
		}
	}()
	return r
}

func (r *realHub) has(kind, detail string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ev := range r.events {
		if ev.Kind == kind && strings.Contains(string(ev.Detail), detail) {
			return true
		}
	}
	return false
}

// realManager is alice's manager over a real runtime that reaches the test site.
func realManager(t *testing.T, site *testsite.Servers, idle time.Duration, extra ...string) (*browserManager, *browserInstance, *realHub) {
	t.Helper()
	t.Setenv(egress.TestEnv, "1")
	rt, _ := browsertest.NewDockerRuntime(t, idle)
	d, hub := cvDaemon(t)
	cfg := BrowserConfig{Enabled: true, Users: []string{"alice"}}
	cfg.browserDefaults(t.TempDir())
	rules := browsertest.SiteRules(append([]string{site.URL, site.OtherURL}, extra...)...)
	cfg.Proxy.Ports, cfg.Proxy.TestAllow = rules.Config.Ports, rules.Config.TestAllow
	m := newBrowserManager(d, cfg, rt, d.log)
	m.media = nil
	d.browser = m
	t.Cleanup(m.close)
	rh := drainHub(hub)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if r := m.start(ctx, &proto.BrowserStart{RequestID: "r1", User: "alice", BrowserSessionID: cvBSID, Control: proto.ControlAgent}); !r.OK {
		t.Fatalf("start: %+v", r)
	}
	return m, m.instance("alice"), rh
}

var snapRefRE = regexp.MustCompile(`\[ref=(e[0-9]+)\]`)

func realRef(t *testing.T, m *browserManager, in *browserInstance, role, name string) string {
	t.Helper()
	r := doAction(m, in, "snapshot", map[string]any{})
	if !r.OK {
		t.Fatalf("snapshot: %+v", r)
	}
	var ar browser.ActionResult
	_ = json.Unmarshal(r.Data, &ar)
	for _, l := range strings.Split(ar.Text, "\n") {
		if strings.Contains(l, role+` "`+name+`"`) {
			if x := snapRefRE.FindStringSubmatch(l); x != nil {
				return x[1]
			}
		}
	}
	t.Fatalf("no %s %q in\n%s", role, name, ar.Text)
	return ""
}

func readText(t *testing.T, m *browserManager, in *browserInstance) string {
	t.Helper()
	r := doAction(m, in, "read", map[string]any{})
	if !r.OK {
		t.Fatalf("read: %+v", r)
	}
	var ar browser.ActionResult
	_ = json.Unmarshal(r.Data, &ar)
	return ar.Text
}

func waitUntil(t *testing.T, what string, d time.Duration, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(d); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
	}
}

func TestWiringRealRuntime(t *testing.T) {
	site := testsite.Start()
	defer site.Close()
	m, in, hub := realManager(t, site, time.Hour)
	ctx := context.Background()

	// A dialog the action caused, in its result.
	if r := doAction(m, in, "open", map[string]string{"url": site.URL + "/confirm"}); !r.OK {
		t.Fatalf("open: %+v", r)
	}
	r := doAction(m, in, "click", map[string]string{"ref": realRef(t, m, in, "button", "Ask")})
	if !r.OK || !strings.Contains(string(r.Data), `"dialogs":[{"type":"confirm"`) || !strings.Contains(string(r.Data), `"action":"dismissed"`) {
		t.Fatalf("dialog: %+v %s", r, r.Data)
	}
	var d struct {
		Extra struct {
			Dialogs []struct{ Message string } `json:"dialogs"`
		} `json:"extra"`
	}
	_ = json.Unmarshal(r.Data, &d)
	if msg := d.Extra.Dialogs[0].Message; !strings.HasPrefix(msg, browser.UntrustedOpen) || strings.Count(msg, browser.UntrustedOpen) != 1 {
		t.Fatalf("message %q", msg)
	}
	if txt := readText(t, m, in); !strings.Contains(txt, "no") {
		t.Fatalf("answer: %s", txt)
	}
	if !hub.has(proto.EvDialog, `"dismissed"`) {
		t.Fatal("no dialog event")
	}

	// The gate: a delete needs approval; the Actor refuses without the clearance.
	doAction(m, in, "open", map[string]string{"url": site.URL + "/account/settings"})
	del := realRef(t, m, in, "button", "Delete account")
	if r := doAction(m, in, "click", map[string]string{"ref": del}); r.Code != proto.BrowserNeedsApproval || r.Pending == nil {
		t.Fatalf("delete: %+v", r)
	}
	in.mu.Lock()
	snap, act := in.snap, in.act
	in.mu.Unlock()
	tg, err := snap.Resolve(ctx, del)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := act.Click(ctx, tg); !errors.Is(err, browser.ErrNotCleared) {
		t.Fatalf("uncleared click: %v", err)
	}
	if _, err := act.Open(ctx, site.URL+"/post"); !errors.Is(err, browser.ErrNotCleared) {
		t.Fatalf("uncleared open: %v", err)
	}
	if _, err := act.Tabs(ctx, browser.TabOp{Op: "new"}); !errors.Is(err, browser.ErrNotCleared) {
		t.Fatalf("uncleared tabs: %v", err)
	}
	if site.Site.Deleted() {
		t.Fatal("deleted without approval")
	}
	// A gate that refuses: the page sees nothing of fill or click.
	doAction(m, in, "open", map[string]string{"url": site.URL + "/post"})
	msg, send := realRef(t, m, in, "textbox", "Message"), realRef(t, m, in, "button", "Send")
	m.gateFn = func(_ context.Context, _ *browserInstance, _ browser.Action, _ *browser.Target, _ browser.PageContext,
		_ *proto.BrowserApproved, id string) *proto.BrowserResult {
		return result(id, proto.BrowserRefused)
	}
	for _, a := range []struct {
		action string
		args   map[string]string
	}{{"fill", map[string]string{"ref": msg, "text": "hello"}}, {"click", map[string]string{"ref": send}}, {"press", map[string]string{"ref": msg, "key": "Enter"}}} {
		if r := doAction(m, in, a.action, a.args); r.Code != proto.BrowserRefused {
			t.Fatalf("%s: %+v", a.action, r)
		}
	}
	m.gateFn = nil
	var value string
	v := in.viewOf()
	if err := cdp.Evaluate(ctx, v.conn, v.targetSession(v.pinnedID()), `document.querySelector('textarea').value`, &value); err != nil || value != "" {
		t.Fatalf("textarea %q %v", value, err)
	}
	if len(site.Site.Posts()) != 0 {
		t.Fatal("posted")
	}

	// The person opens a tab: the model's snapshot follows it.
	first := v.pinnedID()
	m.control(ctx, in, &proto.BrowserControl{Control: proto.ControlHuman})
	m.inputFrame(ctx, in, &proto.BrowserInput{Events: []proto.InputEvent{{Kind: proto.InTab, Type: proto.TabNew}}})
	waitUntil(t, "the new tab pinned", 10*time.Second, func() bool { return v.pinnedID() != first })
	second := v.pinnedID()
	if p := m.providerTarget(in); p != second {
		t.Fatalf("provider on %s, view on %s", p, second)
	}
	// The person closes it: the first tab is pinned again, the provider re-pinned.
	m.inputFrame(ctx, in, &proto.BrowserInput{Events: []proto.InputEvent{{Kind: proto.InTab, Type: proto.TabClose, Text: second}}})
	waitUntil(t, "the first tab pinned again", 10*time.Second, func() bool { return v.pinnedID() == first })
	m.control(ctx, in, &proto.BrowserControl{Control: proto.ControlAgent})
	if p := m.providerTarget(in); p != first {
		t.Fatalf("provider on %s after the close", p)
	}
	realRef(t, m, in, "button", "Send") // the provider reads the first tab again

	// The model opens a tab: the view, the tab and the filler follow (OnSwitch).
	if r := doAction(m, in, "tabs", map[string]string{"op": "new", "url": site.URL + "/shop"}); !r.OK {
		t.Fatalf("tabs new: %+v", r)
	}
	third := m.providerTarget(in)
	in.mu.Lock()
	tab, ft := in.tab.ID, in.filler.Tab.ID
	in.mu.Unlock()
	if third == first || v.pinnedID() != third || tab != third || ft != third {
		t.Fatalf("provider %s view %s tab %s filler %s", third, v.pinnedID(), tab, ft)
	}
	// The model closes its tab: the provider and the view agree on the next one.
	if r := doAction(m, in, "tabs", map[string]string{"op": "close"}); !r.OK {
		t.Fatalf("tabs close: %+v", r)
	}
	waitUntil(t, "the view follows the provider", 10*time.Second, func() bool {
		p := m.providerTarget(in)
		return p != third && v.pinnedID() == p
	})
	realRef(t, m, in, "button", "Send")

	// Shutdown: everything detached, the container gone.
	m.close()
	if in.viewOf() != nil || in.filler != nil || in.snap != nil {
		t.Fatal("still attached after shutdown")
	}
	prefix := os.Getenv("MADO_BROWSER_PREFIX")
	if prefix == "" {
		prefix = "mado-bt-"
	}
	out, err := exec.Command("docker", "ps", "-aq", "--filter", "name="+prefix, "--filter",
		"label="+browser.LabelInstance+"="+string(in.key)).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "" {
		t.Fatalf("containers left: %q %v", out, err)
	}
}

func TestWiringRealIdleStop(t *testing.T) {
	site := testsite.Start()
	defer site.Close()
	m, in, hub := realManager(t, site, 3*time.Second)
	ctx := context.Background()
	running := func() bool {
		st, err := m.rt.Status(ctx, in.key)
		return err == nil && st.State == proto.BrowserRunning
	}
	// Driven by the model for twice the idle timeout.
	for i := 0; i < 6; i++ {
		if r := doAction(m, in, "snapshot", map[string]any{}); !r.OK {
			t.Fatalf("snapshot: %+v", r)
		}
		time.Sleep(time.Second)
	}
	if !running() {
		t.Fatal("stopped while the model drove it")
	}
	// Watched by the person (the cast lease renewed) for twice the timeout.
	for i := 0; i < 6; i++ {
		m.castFrame(ctx, in, &proto.BrowserCast{BrowserSessionID: cvBSID, On: true, Seq: int64(i + 1)})
		time.Sleep(time.Second)
	}
	if !running() {
		t.Fatal("stopped while the person watched")
	}
	// Abandoned: stopped, the session told, the instance detached.
	waitUntil(t, "the idle stop", 20*time.Second, func() bool { return hub.has(proto.EvStopped, "idle") })
	if in.viewOf() != nil || running() {
		t.Fatal("not stopped")
	}
	if hub.has(proto.EvCrashed, "") {
		t.Fatal("an idle stop reported as a crash")
	}
}
