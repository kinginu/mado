package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/cdp/cdptest"
	"github.com/kinginu/mado/internal/browser/media"
	"github.com/kinginu/mado/internal/browser/testsite"
	"github.com/kinginu/mado/internal/proto"
)

// attach and the page events against a real Chromium (skipped without Docker).

type realRig struct {
	*cvRig
	chr *cdptest.Chromium
	sid string
}

func newRealRig(t *testing.T, control string) *realRig {
	t.Helper()
	chr := cdptest.Start(t)
	d, hub := cvDaemon(t)
	m := newBrowserManager(d, BrowserConfig{Enabled: true, Users: []string{"alice"}, DownloadMaxMB: 1}, browsertest.NewRuntime(), d.log)
	m.media = media.NewSender(d.writeMedia, d.log)
	ctx, cancel := context.WithCancel(context.Background())
	go m.media.Run(ctx)
	in := m.instance("alice")
	in.bsid, in.control, in.state = cvBSID, control, proto.BrowserRunning
	// The stand-in for Runtime.Start's endpoint: the dialer only, the path from /json/version.
	if err := m.attach(ctx, in, browser.Endpoint{Dial: chr.Dial, DownloadsDir: chr.Downloads}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.detach(in); cancel() })
	v := in.viewOf()
	sid, _ := v.conn.Attach(ctx, v.pinnedID())
	return &realRig{cvRig: &cvRig{d: d, hub: hub, m: m, in: in, dir: chr.Downloads, stop: cancel}, chr: chr, sid: sid}
}

func (r *realRig) conn() cdp.Conn { return r.in.viewOf().conn }

func (r *realRig) setControl(c string) {
	r.in.mu.Lock()
	r.in.control = c
	r.in.mu.Unlock()
}

func TestRealAttachEvents(t *testing.T) {
	r := newRealRig(t, proto.ControlAgent)
	site := cdptest.Site(t)
	ts := testsite.Start()
	defer ts.Close()
	cdptest.Goto(t, r.conn(), r.sid, site+"/fields?token=SECRET#frag")
	for {
		ev, raw := r.hub.event(t, proto.EvNavigated)
		if strings.Contains(string(raw), "SECRET") || strings.Contains(string(raw), "frag") {
			t.Fatal("query in an event:", string(raw))
		}
		if ev.Host == "127.0.0.1" && strings.Contains(string(ev.Detail), "/fields") {
			break
		}
	}
	// Dialogs in agent control: alert accepted, confirm and prompt dismissed.
	cdptest.Goto(t, r.conn(), r.sid, site+"/dialogs")
	var res struct {
		Alert   bool
		Confirm bool
		Prompt  *string
	}
	for _, b := range []int{0, 1, 2} {
		cdptest.Eval(t, r.conn(), r.sid, fmt.Sprintf(`document.querySelectorAll('button')[%d].click()`, b), nil)
	}
	cdptest.Eval(t, r.conn(), r.sid, `res`, &res)
	if !res.Alert || res.Confirm || res.Prompt != nil {
		t.Fatalf("%+v", res)
	}
	ds := r.m.viewDialogsSince(r.in, time.Now().Add(-time.Minute))
	if len(ds) != 3 || ds[0].Type != "alert" || ds[0].Action != "accepted" || ds[1].Message != "Delete it?" || ds[1].Action != "dismissed" {
		t.Fatalf("%+v", ds)
	}
	// In human control a confirm waits for the person.
	r.setControl(proto.ControlHuman)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = cdp.Evaluate(ctx, r.conn(), r.sid, `document.querySelectorAll('button')[1].click()`, nil)
	}()
	for {
		ev, _ := r.hub.event(t, proto.EvDialog)
		if strings.Contains(string(ev.Detail), `"pending"`) {
			break
		}
	}
	r.m.inputFrame(context.Background(), r.in, &proto.BrowserInput{Events: []proto.InputEvent{{Kind: proto.InDialog, Type: "accept"}}})
	cdptest.WaitFor(t, r.conn(), r.sid, `res.confirm === true`, 5*time.Second)
	r.setControl(proto.ControlAgent)
	// beforeunload is dismissed: the page stays.
	cdptest.Goto(t, r.conn(), r.sid, site+"/leave")
	in := r.in.viewOf().in
	r.setControl(proto.ControlHuman)
	x, y := cdptest.Center(t, r.conn(), r.sid, "#x") // a user gesture arms beforeunload
	for _, typ := range []string{"down", "up"} {
		_ = in.Apply(context.Background(), proto.InputEvent{Kind: proto.InPointer, Type: typ, X: x, Y: y, Button: "left", Buttons: 1, ClickCount: 1})
	}
	r.setControl(proto.ControlAgent)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = cdp.Navigate(ctx, r.conn(), r.sid, site+"/button")
	}()
	for {
		ev, _ := r.hub.event(t, proto.EvDialog)
		if strings.Contains(string(ev.Detail), `"beforeunload"`) {
			if !strings.Contains(string(ev.Detail), `"dismissed"`) {
				t.Fatal(string(ev.Detail))
			}
			break
		}
	}
	cdptest.Eval(t, r.conn(), r.sid, `location.pathname === '/leave' && removeEventListener('beforeunload', stay)`, nil)
	// A permission request is denied and reported.
	cdptest.Goto(t, r.conn(), r.sid, site+"/perm")
	cdptest.WaitFor(t, r.conn(), r.sid, `perm.startsWith('denied')`, 5*time.Second)
	if ev, _ := r.hub.event(t, proto.EvBlocked); !strings.Contains(string(ev.Detail), `"geolocation"`) {
		t.Fatal(string(ev.Detail))
	}
	// HTTP auth: cancelled, reported, never filled.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = cdp.Navigate(ctx, r.conn(), r.sid, site+"/auth")
	}()
	if ev, _ := r.hub.event(t, proto.EvDialog); !strings.Contains(string(ev.Detail), `"http_auth"`) || !strings.Contains(string(ev.Detail), `"staff"`) {
		t.Fatal(string(ev.Detail))
	}
	cdptest.WaitFor(t, r.conn(), r.sid, `document.body && document.body.innerText.includes('authentication required')`, 5*time.Second)
	// A certificate error is never bypassed.
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "secret page") }))
	defer tls.Close()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = cdp.Navigate(ctx, r.conn(), r.sid, tls.URL+"/")
	}()
	if ev, _ := r.hub.event(t, proto.EvBlocked); !strings.Contains(string(ev.Detail), "certificate") {
		t.Fatal(string(ev.Detail))
	}
	time.Sleep(500 * time.Millisecond)
	var body string
	cdptest.Eval(t, r.conn(), r.sid, `document.body ? document.body.innerText : ''`, &body)
	if strings.Contains(body, "secret page") {
		t.Fatal("certificate error bypassed")
	}
	// A new tab is reported; the pinned tab stays.
	cdptest.Goto(t, r.conn(), r.sid, ts.URL+"/newtab")
	pinned := r.in.viewOf().pinnedID()
	r.setControl(proto.ControlHuman) // a real click: a scripted one is a blocked pop-up
	lx, ly := cdptest.Center(t, r.conn(), r.sid, `a[target=_blank]`)
	for _, typ := range []string{"down", "up"} {
		_ = in.Apply(context.Background(), proto.InputEvent{Kind: proto.InPointer, Type: typ, X: lx, Y: ly, Button: "left", Buttons: 1, ClickCount: 1})
	}
	r.setControl(proto.ControlAgent)
	ev, _ := r.hub.event(t, proto.EvTabOpened)
	ids := r.in.viewOf().ids
	if ev.TabID == "" || ev.TabID == ids.ID(pinned) || r.in.viewOf().pinnedID() != pinned {
		t.Fatal(ev)
	}
	newTarget, _ := ids.Target(ev.TabID) // events name tabs by the short ids the model uses
	// The person picks the new tab; then it is closed and the cast's tab moves back.
	r.setControl(proto.ControlHuman)
	r.m.inputFrame(context.Background(), r.in, &proto.BrowserInput{Events: []proto.InputEvent{{Kind: proto.InTab, Text: ev.TabID}}})
	deadline := time.Now().Add(5 * time.Second)
	for r.in.viewOf().pinnedID() != newTarget && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if r.in.viewOf().pinnedID() != newTarget {
		t.Fatal("tab not switched")
	}
	_ = cdp.CloseTarget(context.Background(), r.conn(), newTarget)
	if c, _ := r.hub.event(t, proto.EvTabClosed); c.TabID != ev.TabID {
		t.Fatal(c)
	}
	deadline = time.Now().Add(5 * time.Second)
	repinned := func() bool { p := r.in.viewOf().pinnedID(); return p != newTarget && p != "" } // pinnedID is a target id
	for !repinned() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !repinned() {
		t.Fatal("no tab pinned after the close")
	}
	// A crash of the renderer.
	psid, err := r.conn().Attach(context.Background(), r.in.viewOf().pinnedID())
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = r.conn().Call(ctx, psid, "Page.crash", nil, nil)
	}()
	if ev, _ := r.hub.event(t, proto.EvCrashed); ev.TabID == "" {
		t.Fatal(ev)
	}
}

func TestRealAttachDownloadQuery(t *testing.T) {
	r := newRealRig(t, proto.ControlAgent)
	ts := testsite.Start()
	defer ts.Close()
	cdptest.Goto(t, r.conn(), r.sid, ts.URL+"/downloads")
	cdptest.Eval(t, r.conn(), r.sid, `document.querySelector('a[href$=".pdf"]').click()`, nil)
	for {
		ev, raw := r.hub.event(t, proto.EvDownload)
		var d browser.Download
		_ = json.Unmarshal(ev.Detail, &d)
		if strings.Contains(string(raw), "?") {
			t.Fatal(string(raw))
		}
		if d.State == browser.DownloadDone {
			args, _ := json.Marshal(map[string]string{"id": d.ID})
			res := r.m.downloadsQuery(context.Background(), &proto.BrowserQuery{RequestID: "q", User: "alice", Kind: proto.QueryDownload, Args: args})
			if !res.OK {
				t.Fatal(res)
			}
			b := <-r.hub.media
			_, h, p, _ := proto.DecodeMedia(b)
			if !h.Last || string(p) != string(testsite.PDF) {
				t.Fatal(h)
			}
			return
		}
	}
}
