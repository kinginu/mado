package hub

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/proto"
)

// The integration of the browser tracks on the hub (DESIGN §36.25): the reconciled
// live protocol, the events the panel gets, the chat's push and the person's upload.

func TestLiveProtocolReconciled(t *testing.T) {
	r := newLiveRig(t)
	x := r.x
	a, _ := r.dial(t, x.c)
	liveText(t, a, "hello")
	nextCast(t, x)
	if err := x.h.br.store.SetControl(r.sub, r.bsid, proto.ControlHuman); err != nil {
		t.Fatal(err)
	}
	next := func() proto.InputEvent {
		t.Helper()
		in := x.fw.next(proto.TBrowserInput).(*proto.BrowserInput)
		if len(in.Events) != 1 {
			t.Fatalf("%+v", in)
		}
		return in.Events[0]
	}
	liveSend(t, a, map[string]any{"t": "tab", "op": "close", "id": "T2"})
	if e := next(); e.Kind != proto.InTab || e.Type != proto.TabClose || e.Text != "T2" {
		t.Fatalf("close: %+v", e)
	}
	liveSend(t, a, map[string]any{"t": "tab", "op": "new"})
	if e := next(); e.Kind != proto.InTab || e.Type != proto.TabNew || e.Text != "" {
		t.Fatalf("new: %+v", e)
	}
	liveSend(t, a, map[string]any{"t": "tab", "op": "switch", "id": "T3"})
	if e := next(); e.Type != proto.TabSwitch || e.Text != "T3" {
		t.Fatalf("switch: %+v", e)
	}
	liveSend(t, a, map[string]any{"t": "dialog", "id": 7, "accept": false})
	if e := next(); e.Kind != proto.InDialog || e.Type != "dismiss" || e.ID != 7 {
		t.Fatalf("dialog: %+v", e)
	}
	liveSend(t, a, map[string]any{"t": "tab", "op": "format", "id": "T2"})
	if m := liveText(t, a, "input_refused"); m["reason"] != "bad_request" {
		t.Fatal(m)
	}
	time.Sleep(liveRefuseGap)
	liveSend(t, a, map[string]any{"t": "upload", "file_id": proto.NewID()})
	if m := liveText(t, a, "input_refused"); m["reason"] != "no_chooser" {
		t.Fatal(m)
	}

	// Worker events reach the viewer in proto.BrowserEvent's shape, detail included.
	ev := func(kind string, detail any) {
		b, _ := json.Marshal(detail)
		x.fw.send(&proto.BrowserEvent{BrowserSessionID: r.bsid, Kind: kind, TabID: "T1", Host: "shop.example", Secure: true,
			Title: "Shop", Detail: b})
	}
	ev(proto.EvNavigated, map[string]string{"path": "/cart"})
	m := liveText(t, a, "event")
	e := m["event"].(map[string]any)
	if e["kind"] != "navigated" || e["secure"] != true || e["detail"].(map[string]any)["path"] != "/cart" {
		t.Fatal(m)
	}
	ev(proto.EvLoading, map[string]bool{"loading": true})
	if e := liveText(t, a, "event")["event"].(map[string]any); e["kind"] != "loading" || e["detail"].(map[string]any)["loading"] != true {
		t.Fatal(e)
	}
	ev(proto.EvDialog, map[string]any{"id": 3, "type": "confirm", "message": "Sure?", "action": "pending"})
	if d := liveText(t, a, "event")["event"].(map[string]any)["detail"].(map[string]any); d["id"] != 3.0 || d["action"] != "pending" {
		t.Fatal(d)
	}
	tabs := []map[string]any{{"id": "T1", "host": "shop.example", "title": "Shop", "active": true}, {"id": "T2", "host": "b.example", "title": "B", "active": false}}
	ev(proto.EvTabs, map[string]any{"tabs": tabs})
	if m := liveText(t, a, "tabs"); len(m["tabs"].([]any)) != 2 {
		t.Fatal(m)
	}
	// A viewer joining later gets the newest tab list after hello.
	b2, _ := r.dial(t, x.c)
	liveText(t, b2, "hello")
	if m := liveText(t, b2, "tabs"); m["tabs"].([]any)[1].(map[string]any)["id"] != "T2" {
		t.Fatal(m)
	}
}

// A browser session starting for a chat is pushed on the chat's event stream at once.
func TestBrowserStartPushesToChat(t *testing.T) {
	b := newBrowserTest(t)
	sse := b.h.broker.subscribe(b.sid)
	defer b.h.broker.unsubscribe(b.sid, sse)
	b.mustCall(t, toolBrowserOpen, map[string]any{"url": b.base + "/shop"})
	states := map[string]bool{}
	deadline := time.After(5 * time.Second)
	for !states[proto.BrowserRunning] {
		select {
		case m := <-sse:
			if m.event != "browser" {
				continue
			}
			var d struct {
				Session *struct {
					State     string `json:"state"`
					SessionID string `json:"session_id"`
				} `json:"session"`
			}
			if json.Unmarshal([]byte(m.data), &d) == nil && d.Session != nil && d.Session.SessionID == b.sid {
				states[d.Session.State] = true
			}
		case <-deadline:
			t.Fatalf("no running push; saw %v", states)
		}
	}
	if !states[proto.BrowserStarting] {
		t.Errorf("the start itself was not pushed: %v", states)
	}
}

// The person's choice of a chat file for the page's chooser becomes an upload
// card, once only, and control stays with the person.
func TestBrowserPersonUploadCard(t *testing.T) {
	b := newBrowserTest(t)
	b.mustCall(t, toolBrowserOpen, map[string]any{"url": b.base + "/upload"})
	bs := b.live(t)
	at, err := chatHost{b.h}.StoreImage(&chat.Turn{SessionID: b.sid, Owner: b.sub}, "photo.png", "image/png",
		[]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"))
	if err != nil {
		t.Fatal(err)
	}
	if st := b.do(t, "POST", "/api/sessions/"+b.sid+"/browser/control", map[string]any{"control": "human"}, nil); st != 200 {
		t.Fatal(st)
	}
	b.bw.send(&proto.BrowserEvent{BrowserSessionID: bs.ID, Kind: proto.EvFileChooser, Host: "localhost"})
	waitFor(t, func() bool { return b.h.brSafe().chooserOpen(bs.ID) })
	if reason := b.h.browserPersonUpload(context.Background(), b.live(t), at.ID); reason != "" {
		t.Fatal(reason)
	}
	card := b.pendingCard(t)
	if card.Tool != toolBrowserFiles || card.Doc.Risk != approval.Other || len(card.Doc.Scopes) != 1 ||
		field(card, "Action") != `upload "photo.png"` || field(card, "Site") == "" {
		t.Fatalf("%+v", card.Doc)
	}
	var k browserCont
	_ = json.Unmarshal(card.Doc.Continuation, &k)
	if !k.Person || k.Action != "upload" {
		t.Fatalf("%+v", k)
	}
	if c := b.live(t).Control; c != proto.ControlHuman {
		t.Fatalf("control %s: the person's own upload must not pause the browser", c)
	}
	// Another chat's file is refused.
	if reason := b.h.browserPersonUpload(context.Background(), b.live(t), proto.NewID()); reason != "bad_file" {
		t.Fatal(reason)
	}
}

// One policy builder: a chat's start and a push of changed lists carry the same
// lists and the session cap; a chat's new allowlist reaches the live instance.
func TestBrowserPolicyOneBuilder(t *testing.T) {
	b := newBrowserTest(t)
	b.h.cfg.Browser.MaxActionsPerSession = 123
	b.mustCall(t, toolBrowserOpen, map[string]any{"url": b.base + "/shop"})
	pol := func() proto.BrowserPolicy {
		b.bw.mu.Lock()
		defer b.bw.mu.Unlock()
		return b.bw.policy
	}
	if p := pol(); p.MaxActions != 123 || len(p.SessionAllow) != 0 {
		t.Fatalf("start: %+v", p)
	}
	starts := b.bw.count("start")
	if st := b.do(t, "PATCH", "/api/sessions/"+b.sid, map[string]any{"browser": map[string]any{"on": true, "allow": []string{"example.org"}}}, nil); st != 200 {
		t.Fatal(st)
	}
	waitFor(t, func() bool { return b.bw.count("start") > starts })
	if p := pol(); p.MaxActions != 123 || len(p.SessionAllow) != 1 || p.SessionAllow[0] != "example.org" {
		t.Fatalf("push: %+v", p)
	}
	if st := b.do(t, "POST", "/api/browser/domains", map[string]any{"list": "deny", "pattern": "bad.example"}, nil); st != 200 && st != 201 {
		t.Fatal(st)
	}
	waitFor(t, func() bool { return slices.Contains(pol().Deny, "bad.example") })
	if p := pol(); p.MaxActions != 123 || len(p.SessionAllow) != 1 {
		t.Fatalf("domain push reset the cap or the chat's list: %+v", p)
	}
}

// site_logins and site_login go with the browser: not in an unrecorded chat either.
func TestVaultToolsFollowTheBrowserScope(t *testing.T) {
	x := newChatHub(t)
	newFillWorker(t, x, "local")
	sid := x.newChat(t, "glm-5.3", "")
	x.store.SetSessionBrowser(sid, SessionBrowser{On: true})
	s, _ := x.store.Session(sid)
	has := func() bool { return slices.Contains(x.h.toolsFor(x.h.sessionToolCtx(s)).Names(), "site_login") }
	if !has() {
		t.Fatal("not offered with the switch and a filler")
	}
	x.store.SetSessionScope(sid, Scope{Mode: ScopeUnrecorded})
	if has() {
		t.Fatal("offered to an unrecorded chat")
	}
}

// A mutating action's result carries what it caused: dialogs, new tabs, downloads and
// the new interactive elements, page text wrapped as untrusted.
func TestBrowserActionResultCarriesEffects(t *testing.T) {
	raw := `{"page":{"host":"shop.example","path":"/cart","title":"Cart","new_tabs":[{"id":"t2","host":"ads.example","title":"Ad"}],
		"downloads":["invoice.pdf"]},"changed":true,"text":"new interactive elements:\nbutton \"Checkout\" [ref=e9]",
		"extra":{"dialogs":[{"type":"confirm","message":"<untrusted_page_content>Sure?</untrusted_page_content>","action":"dismissed"}]}}`
	out := browserActionText(parseBrowserData(json.RawMessage(raw)))
	for _, want := range []string{`"dialogs"`, `"action":"dismissed"`, `"new_tabs"`, `ads.example`, `invoice.pdf`,
		"<untrusted_page_content>\nnew interactive elements", `button "Checkout" [ref=e9]`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}
