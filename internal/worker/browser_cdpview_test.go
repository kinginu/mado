package worker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/media"
	"github.com/kinginu/mado/internal/proto"
)

// The cdp-view track's worker wiring over the fake CDP (DESIGN §36.20).

// cvHub is a fake hub connection that keeps text frames and binary messages apart.
type cvHub struct {
	frames chan proto.Frame
	raw    chan []byte // the JSON of every text frame
	media  chan []byte
}

func cvDaemon(t *testing.T) (*Daemon, *cvHub) {
	t.Helper()
	h := &cvHub{frames: make(chan proto.Frame, 256), raw: make(chan []byte, 256), media: make(chan []byte, 256)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.SetReadLimit(16 << 20)
		for {
			typ, b, err := c.Read(context.Background())
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				h.media <- b
				continue
			}
			if f, err := proto.Decode(b); err == nil {
				h.raw <- b
				h.frames <- f
			}
		}
	}))
	t.Cleanup(srv.Close)
	c, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	return &Daemon{log: slog.Default(), hub: c}, h
}

// event waits for the next browser_event of kind.
func (h *cvHub) event(t *testing.T, kind string) (*proto.BrowserEvent, []byte) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case f := <-h.frames:
			raw := <-h.raw
			if ev, ok := f.(*proto.BrowserEvent); ok && ev.Kind == kind {
				return ev, raw
			}
		case <-deadline:
			t.Fatalf("no %s event", kind)
		}
	}
}

const cvBSID = "0b5c9a4e-1111-4222-8333-444455556666"

type cvRig struct {
	d    *Daemon
	hub  *cvHub
	m    *browserManager
	in   *browserInstance
	f    *browsertest.CDP
	dir  string
	stop context.CancelFunc
}

func newCVRig(t *testing.T, control string) *cvRig {
	t.Helper()
	d, hub := cvDaemon(t)
	m := newBrowserManager(d, BrowserConfig{Enabled: true, Users: []string{"alice"}, DownloadMaxMB: 1}, browsertest.NewRuntime(), d.log)
	m.media = media.NewSender(d.writeMedia, d.log)
	ctx, cancel := context.WithCancel(context.Background())
	go m.media.Run(ctx)
	in := m.instance("alice")
	in.bsid, in.control, in.state = cvBSID, control, proto.BrowserRunning
	f := browsertest.NewCDP()
	f.Handle("Page.getLayoutMetrics", func(string, json.RawMessage) (any, error) {
		return map[string]any{"cssLayoutViewport": map[string]any{"clientWidth": 1280, "clientHeight": 800}}, nil
	})
	f.Handle("Target.createTarget", func(string, json.RawMessage) (any, error) {
		return map[string]any{"targetId": "T1"}, nil
	})
	dir := t.TempDir()
	if err := m.attachConn(ctx, in, browser.Endpoint{DownloadsDir: dir}, f); err != nil {
		t.Fatal(err)
	}
	r := &cvRig{d: d, hub: hub, m: m, in: in, f: f, dir: dir, stop: cancel}
	t.Cleanup(func() { m.detach(in); cancel() })
	return r
}

func (r *cvRig) params(method string) []map[string]any {
	var out []map[string]any
	for _, k := range r.f.Recorded() {
		if k.Method == method {
			var m map[string]any
			_ = json.Unmarshal(k.Params, &m)
			out = append(out, m)
		}
	}
	return out
}

func TestViewAttachEventsNeverCarryTheQuery(t *testing.T) {
	r := newCVRig(t, proto.ControlAgent)
	ms := r.f.Methods()
	for _, want := range []string{"Target.setDiscoverTargets", "Target.setAutoAttach", "Browser.setPermission", "Page.enable",
		"Fetch.enable", "Network.enable", "Runtime.addBinding", "Page.addScriptToEvaluateOnNewDocument",
		"Browser.setDownloadBehavior", "Page.setInterceptFileChooserDialog"} {
		found := false
		for _, m := range ms {
			found = found || m == want
		}
		if !found {
			t.Error("not called:", want)
		}
	}
	denied := map[string]bool{}
	for _, p := range r.params("Browser.setPermission") {
		if p["setting"] == "denied" {
			denied[p["permission"].(map[string]any)["name"].(string)] = true
		}
	}
	for _, p := range []string{"geolocation", "notifications", "camera", "microphone", "clipboard-read"} {
		if !denied[p] {
			t.Error("not denied:", p)
		}
	}
	if aa := r.params("Target.setAutoAttach"); aa[0]["flatten"] != true {
		t.Fatal(aa)
	}
	if r.in.tab.ID != "T1" || r.in.cast == nil || r.in.input == nil || r.in.dl == nil {
		t.Fatal("parts not set")
	}
	r.f.Emit("Page.frameNavigated", "S-T1", map[string]any{"frame": map[string]any{"id": "T1",
		"url": "https://shop.example/cart/view?token=SECRET#frag"}})
	ev, raw := r.hub.event(t, proto.EvNavigated)
	if ev.Host != "shop.example" || !ev.Secure || ev.BrowserSessionID != cvBSID || string(ev.Detail) != `{"path":"/cart/view"}` {
		t.Fatalf("%+v %s", ev, ev.Detail)
	}
	if strings.Contains(string(raw), "SECRET") || strings.Contains(string(raw), "frag") {
		t.Fatal("query in a frame:", string(raw))
	}
	// Loading busy/idle of the pinned tab.
	r.f.Emit("Page.frameStartedLoading", "S-T1", map[string]any{"frameId": "T1"})
	if ev, _ := r.hub.event(t, proto.EvLoading); string(ev.Detail) != `{"loading":true}` {
		t.Fatal(string(ev.Detail))
	}
	// New and closed tabs; closing the pinned tab pins another.
	r.f.AddTarget(cdpTarget("T2", "https://other.example/x?y=1"))
	r.f.Emit("Target.targetCreated", "", map[string]any{"targetInfo": map[string]any{"targetId": "T2", "type": "page",
		"url": "https://other.example/x?y=1", "title": "Other"}})
	if ev, raw := r.hub.event(t, proto.EvTabOpened); ev.TabID != "t2" || ev.Host != "other.example" || strings.Contains(string(raw), "y=1") {
		t.Fatal(ev)
	}
	r.f.Emit("Target.targetDestroyed", "", map[string]any{"targetId": "T1"})
	if ev, _ := r.hub.event(t, proto.EvTabClosed); ev.TabID != "t1" {
		t.Fatal(ev)
	}
	deadline := time.Now().Add(3 * time.Second)
	for r.in.viewOf().pinnedID() != "T2" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if r.in.viewOf().pinnedID() != "T2" {
		t.Fatal("not re-pinned")
	}
	// A crash of a page.
	r.f.Emit("Target.targetCrashed", "", map[string]any{"targetId": "T2", "status": "killed"})
	if ev, _ := r.hub.event(t, proto.EvCrashed); ev.TabID != "t2" {
		t.Fatal(ev)
	}
	// A permission attempt, HTTP auth (cancelled, never filled), a certificate error.
	r.f.Emit("Runtime.bindingCalled", "S-T2", map[string]any{"name": permBinding, "payload": "geolocation"})
	if ev, _ := r.hub.event(t, proto.EvBlocked); !strings.Contains(string(ev.Detail), `"permission":"geolocation"`) {
		t.Fatal(string(ev.Detail))
	}
	r.f.Emit("Fetch.authRequired", "S-T2", map[string]any{"requestId": "R1", "request": map[string]any{"url": "https://intra.example/"},
		"authChallenge": map[string]any{"source": "Server", "realm": "staff", "scheme": "basic"}})
	if ev, _ := r.hub.event(t, proto.EvDialog); ev.Host != "intra.example" || !strings.Contains(string(ev.Detail), `"http_auth"`) {
		t.Fatal(ev)
	}
	if a := r.params("Fetch.continueWithAuth"); len(a) != 1 || a[0]["authChallengeResponse"].(map[string]any)["response"] != "CancelAuth" {
		t.Fatal(a)
	}
	r.f.Emit("Network.requestWillBeSent", "S-T2", map[string]any{"requestId": "N1", "type": "Document", "request": map[string]any{"url": "https://expired.example/"}})
	r.f.Emit("Network.loadingFailed", "S-T2", map[string]any{"requestId": "N1", "type": "Document", "errorText": "net::ERR_CERT_DATE_INVALID"})
	if ev, _ := r.hub.event(t, proto.EvBlocked); ev.Host != "expired.example" || !strings.Contains(string(ev.Detail), "certificate") {
		t.Fatal(ev)
	}
	if len(r.params("Security.setIgnoreCertificateErrors")) != 0 {
		t.Fatal("certificate errors bypassed")
	}
}

func cdpTarget(id, u string) cdp.TargetInfo {
	return cdp.TargetInfo{TargetID: id, Type: "page", URL: u}
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func TestViewDialogPolicy(t *testing.T) {
	r := newCVRig(t, proto.ControlAgent)
	open := func(typ string) {
		r.f.Emit("Page.javascriptDialogOpening", "S-T1", map[string]any{"url": "https://a.example/p?x=1", "message": "Sure?", "type": typ})
	}
	for _, c := range []struct {
		typ    string
		accept bool
	}{{"alert", true}, {"confirm", false}, {"prompt", false}, {"beforeunload", false}} {
		open(c.typ)
		ev, _ := r.hub.event(t, proto.EvDialog)
		var d DialogInfo
		_ = json.Unmarshal(ev.Detail, &d)
		h := r.params("Page.handleJavaScriptDialog")
		if d.Type != c.typ || h[len(h)-1]["accept"] != c.accept {
			t.Fatalf("%s: %+v %v", c.typ, d, h[len(h)-1])
		}
	}
	if ds := r.m.viewDialogsSince(r.in, time.Now().Add(-time.Minute)); len(ds) != 4 || ds[0].Message != "Sure?" || ds[1].Action != "dismissed" {
		t.Fatal(ds)
	}
	// With the person in control a prompt waits for the panel's answer.
	r.in.mu.Lock()
	r.in.control = proto.ControlHuman
	r.in.mu.Unlock()
	n := len(r.params("Page.handleJavaScriptDialog"))
	open("prompt")
	ev, _ := r.hub.event(t, proto.EvDialog)
	if !strings.Contains(string(ev.Detail), `"pending"`) || len(r.params("Page.handleJavaScriptDialog")) != n {
		t.Fatal(string(ev.Detail))
	}
	r.m.inputFrame(context.Background(), r.in, &proto.BrowserInput{Events: []proto.InputEvent{{Kind: proto.InDialog, Type: "accept", Text: "東京"}}})
	ev, _ = r.hub.event(t, proto.EvDialog)
	h := r.params("Page.handleJavaScriptDialog")
	if !strings.Contains(string(ev.Detail), `"accepted"`) || h[len(h)-1]["promptText"] != "東京" {
		t.Fatal(h)
	}
	// A pending confirm gets the default when control goes back to the model.
	open("confirm")
	r.hub.event(t, proto.EvDialog)
	r.in.mu.Lock()
	r.in.control = proto.ControlAgent
	r.in.mu.Unlock()
	ev, _ = r.hub.event(t, proto.EvDialog)
	h = r.params("Page.handleJavaScriptDialog")
	if !strings.Contains(string(ev.Detail), `"dismissed"`) || h[len(h)-1]["accept"] != false {
		t.Fatal(string(ev.Detail))
	}
}

func TestViewInputOrderAndControl(t *testing.T) {
	r := newCVRig(t, proto.ControlAgent)
	ctx := context.Background()
	text := func(s string, seq int64) *proto.BrowserInput {
		return &proto.BrowserInput{Seq: seq, Events: []proto.InputEvent{{Kind: proto.InText, Text: s}}}
	}
	r.m.inputFrame(ctx, r.in, text("no", 1000))
	time.Sleep(100 * time.Millisecond)
	if len(r.params("Input.insertText")) != 0 {
		t.Fatal("applied in agent")
	}
	r.in.mu.Lock()
	r.in.control, r.in.busy = proto.ControlHuman, "credential"
	r.in.mu.Unlock()
	r.m.inputFrame(ctx, r.in, text("no", 1001))
	time.Sleep(100 * time.Millisecond)
	if len(r.params("Input.insertText")) != 0 {
		t.Fatal("applied during a fill")
	}
	r.in.mu.Lock()
	r.in.busy = ""
	r.in.mu.Unlock()
	// Frames handled out of order are applied in order; a duplicate is ignored.
	r.m.inputFrame(ctx, r.in, text("c", 1004))
	r.m.inputFrame(ctx, r.in, text("b", 1003))
	r.m.inputFrame(ctx, r.in, text("a", 1002))
	r.m.inputFrame(ctx, r.in, text("a", 1002))
	deadline := time.Now().Add(3 * time.Second)
	for len(r.params("Input.insertText")) < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	var got []string
	for _, p := range r.params("Input.insertText") {
		got = append(got, p["text"].(string))
	}
	if strings.Join(got, "") != "abc" {
		t.Fatal(got)
	}
	// A gap is skipped after a short hold.
	r.m.inputFrame(ctx, r.in, text("e", 1006))
	time.Sleep(200 * time.Millisecond)
	if n := len(r.params("Input.insertText")); n != 4 {
		t.Fatal("gap held", n)
	}
	// The person's choice of tab.
	r.f.AddTarget(cdpTarget("T3", "https://third.example/"))
	r.m.inputFrame(ctx, r.in, &proto.BrowserInput{Seq: 1007, Events: []proto.InputEvent{{Kind: proto.InTab, Text: "T3"}}})
	deadline = time.Now().Add(3 * time.Second)
	for r.in.viewOf().pinnedID() != "T3" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if r.in.viewOf().pinnedID() != "T3" || len(r.params("Target.activateTarget")) != 1 {
		t.Fatal("tab not switched")
	}
}

func TestViewCastToSender(t *testing.T) {
	r := newCVRig(t, proto.ControlAgent)
	ctx := context.Background()
	r.m.castFrame(ctx, r.in, &proto.BrowserCast{On: true, MaxWidth: 800, MaxHeight: 500, Quality: 50, Seq: 10})
	st := r.params("Page.startScreencast")
	if len(st) != 1 || st[0]["maxWidth"].(float64) != 400 || st[0]["quality"].(float64) != 33 { // the starting level
		t.Fatal(st)
	}
	jpg := []byte("\xff\xd8\xff fake jpeg")
	go r.f.Emit("Page.screencastFrame", "S-T1", map[string]any{"data": b64(jpg), "sessionId": 5,
		"metadata": map[string]any{"deviceWidth": 1280, "deviceHeight": 800}})
	select {
	case b := <-r.hub.media:
		kind, h, p, err := proto.DecodeMedia(b)
		if err != nil || kind != proto.MediaFrame || h.BrowserSessionID != cvBSID || string(p) != string(jpg) || h.DeviceWidth != 1280 {
			t.Fatal(h, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no frame")
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(r.params("Page.screencastFrameAck")) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(r.params("Page.screencastFrameAck")) != 1 {
		t.Fatal("not acked after the write")
	}
	// An older frame of the hub is ignored; off stops.
	r.m.castFrame(ctx, r.in, &proto.BrowserCast{On: false, Seq: 9})
	if !r.in.cast.(*browser.Cast).Running() {
		t.Fatal("stale off applied")
	}
	r.m.castFrame(ctx, r.in, &proto.BrowserCast{On: false, Seq: 11})
	if r.in.cast.(*browser.Cast).Running() {
		t.Fatal("still running")
	}
}

func TestViewDownloadsQuery(t *testing.T) {
	r := newCVRig(t, proto.ControlAgent)
	ctx := context.Background()
	body := []byte(strings.Repeat("report line\n", 200))
	_ = os.WriteFile(filepath.Join(r.dir, cvBSID, "g-9"), body, 0o600)
	r.f.Emit("Browser.downloadWillBegin", "", map[string]any{"guid": "g-9", "url": "https://x.example/r.txt?k=1", "suggestedFilename": "r.txt"})
	if ev, raw := r.hub.event(t, proto.EvDownload); ev.Host != "x.example" || strings.Contains(string(raw), "k=1") {
		t.Fatal(ev)
	}
	r.f.Emit("Browser.downloadProgress", "", map[string]any{"guid": "g-9", "totalBytes": len(body), "receivedBytes": len(body), "state": "completed"})
	res := r.m.downloadsQuery(ctx, &proto.BrowserQuery{RequestID: "q1", User: "alice", Kind: proto.QueryDownloads})
	if !res.OK || !strings.Contains(string(res.Data), `"g-9"`) || !strings.Contains(string(res.Data), `"done"`) {
		t.Fatal(res, string(res.Data))
	}
	args, _ := json.Marshal(map[string]string{"id": "g-9"})
	res = r.m.downloadsQuery(ctx, &proto.BrowserQuery{RequestID: "q2", User: "alice", Kind: proto.QueryDownload, Args: args})
	if !res.OK {
		t.Fatal(res)
	}
	select {
	case b := <-r.hub.media:
		kind, h, p, _ := proto.DecodeMedia(b)
		if kind != proto.MediaBlob || h.RequestID != "q2" || !h.Last || string(p) != string(body) {
			t.Fatal(h)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no blob")
	}
	args, _ = json.Marshal(map[string]string{"id": "nope"})
	if res := r.m.downloadsQuery(ctx, &proto.BrowserQuery{RequestID: "q3", User: "alice", Kind: proto.QueryDownload, Args: args}); res.Code != proto.BrowserBadRequest {
		t.Fatal(res)
	}
	if res := r.m.downloadsQuery(ctx, &proto.BrowserQuery{RequestID: "q4", User: "alice", BrowserSessionID: "other", Kind: proto.QueryDownloads}); res.Code != proto.BrowserNotRunning {
		t.Fatal(res)
	}
}

func TestViewCaptureAndDetach(t *testing.T) {
	r := newCVRig(t, proto.ControlAgent)
	cap := r.m.viewCapture(r.in)
	release := cap.Mask("credential")
	if ok, _ := r.m.viewCapture(r.in).Masked(); !ok {
		t.Fatal()
	}
	release()
	r.m.detach(r.in)
	r.m.detach(r.in)
	if r.in.conn != nil || r.in.viewOf() != nil || r.m.viewCapture(r.in) != nil {
		t.Fatal("not detached")
	}
}

// After a reconnect the worker repeats the tab list: the hub keeps it in memory only.
func TestViewTabsResentOnReconnect(t *testing.T) {
	r := newCVRig(t, proto.ControlAgent)
	for len(r.hub.frames) > 0 {
		<-r.hub.frames
		<-r.hub.raw
	}
	r.m.sendTabs()
	ev, _ := r.hub.event(t, proto.EvTabs)
	if ev.BrowserSessionID != cvBSID || !strings.Contains(string(ev.Detail), `"id":"t1"`) {
		t.Fatalf("%+v %s", ev, ev.Detail)
	}
}
