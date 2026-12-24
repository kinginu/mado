package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	brw "github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/media"
	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/proto"
)

// M33 foundation (DESIGN §36): the session option, the browser provider's gating,
// the stubbed routes and the media path worker -> hub -> live viewer.

func (x *m31) me(t *testing.T) (sub, email string) {
	t.Helper()
	var me struct{ Sub, Email string }
	x.getJSON(t, "/api/me", &me)
	return me.Sub, me.Email
}

// browserWorker says hello again with the browser capability and lists user.
func (x *m31) browserWorker(t *testing.T, user string) {
	t.Helper()
	x.fw.send(&proto.Hello{Machine: "box", Projects: []string{"/proj/a"}, Capabilities: append(slices.Clone(allCaps), proto.CapBrowser)})
	x.fw.send(&proto.BrowserStatus{Users: []proto.BrowserUser{{User: user, State: proto.BrowserStopped}}})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sub, _ := x.me(t)
		if x.h.browserTargetFor(sub) != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("browser worker not seen")
}

func TestBrowserOptionAndProvider(t *testing.T) {
	x := newM31(t, allCaps)
	sub, _ := x.me(t)
	var out map[string]any
	if st := x.do(t, "POST", "/api/sessions", map[string]any{"kind": "chat", "backend": "light",
		"browser": map[string]any{"on": true, "allow": []string{"localhost"}}}, &out); st != 400 {
		t.Fatalf("bad allowlist: %d %v", st, out)
	}
	if st := x.do(t, "POST", "/api/sessions", map[string]any{"kind": "chat", "backend": "light",
		"browser": map[string]any{"on": true, "allow": []string{"Shop.Example", "shop.example"}}}, &out); st != 201 {
		t.Fatalf("create %d %v", st, out)
	}
	id := out["id"].(string)
	var got struct {
		Session struct {
			Browser      *SessionBrowser `json:"browser"`
			BrowserReady bool            `json:"browser_ready"`
		} `json:"session"`
	}
	x.getJSON(t, "/api/sessions/"+id, &got)
	view := got.Session
	if view.Browser == nil || !view.Browser.On || len(view.Browser.Allow) != 1 || view.Browser.Allow[0] != "shop.example" || view.BrowserReady {
		t.Fatalf("%+v", view)
	}
	s, _ := x.store.Session(id)
	hasBrowser := func() bool { return slices.Contains(x.h.toolsFor(x.h.sessionToolCtx(s)).Names(), toolBrowserOpen) }
	if hasBrowser() {
		t.Fatal("offered without a browser worker")
	}
	x.browserWorker(t, sub)
	if !hasBrowser() {
		t.Fatal("not offered with the browser on and a worker online")
	}
	x.store.SetSessionScope(id, Scope{Mode: ScopeUnrecorded})
	if hasBrowser() {
		t.Fatal("offered to an unrecorded chat")
	}
	x.store.SetSessionScope(id, Scope{Mode: ScopeNormal})
	o := x.h.toolsFor(x.h.sessionToolCtx(s))
	if err := proto.ValidateToolDefs(o.ToolDefs()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(chat.ClaudeSystemFor(o.Names()), chat.BrowserLine) || strings.Contains(chat.ClaudeSystemFor(nil), chat.BrowserLine) {
		t.Fatal("the browser prompt line")
	}
	if o.MaxToolRounds() != brw.DefaultLimits.MaxToolRounds {
		t.Fatal(o.MaxToolRounds())
	}
	if !slices.IsSortedFunc(browserToolDefs, func(a, b messages.Tool) int { return strings.Compare(a.Name, b.Name) }) {
		t.Fatal("browser definitions not sorted")
	}
	a, _ := json.Marshal(o.ToolDefs())
	b, _ := json.Marshal(x.h.toolsFor(x.h.sessionToolCtx(s)).ToolDefs())
	if !bytes.Equal(a, b) {
		t.Fatal("definitions not byte-stable")
	}
	// This fake worker never answers browser_start: the call gives up with its context.
	sctx, scancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	res, err := o.Run(sctx, toolBrowserOpen, json.RawMessage(`{"url":"https://example.com"}`))
	scancel()
	if err == nil || !strings.Contains(err.Error(), "could not start") {
		t.Fatal(res, err)
	}
	if st := x.do(t, "PATCH", "/api/sessions/"+id, map[string]any{"browser": map[string]any{"on": false}}, &out); st != 200 {
		t.Fatalf("patch %d %v", st, out)
	}
	if hasBrowser() {
		t.Fatal("offered after switching off")
	}
	// Another owner's entry does not serve this owner.
	x.fw.send(&proto.BrowserStatus{Users: []proto.BrowserUser{{User: "someone@else.example", State: proto.BrowserStopped}}})
	time.Sleep(100 * time.Millisecond)
	if x.h.browserTargetFor(sub) != nil {
		t.Fatal("target for an unlisted user")
	}
	// Stubbed routes answer 501, and the settings shell route exists.
	if st := x.getJSON(t, "/api/browser", nil); st != http.StatusOK { // the runtime track's route
		t.Fatal(st)
	}
	if st := x.getJSON(t, "/api/sessions/"+id+"/browser", nil); st != http.StatusOK {
		t.Fatal(st)
	}
	if st := x.getJSON(t, "/browser", nil); st != 200 {
		t.Fatal(st)
	}
	if st := x.do(t, "DELETE", "/api/sessions/"+id, nil, nil); st != 204 && st != 200 {
		t.Fatal(st)
	}
}

// A 100 KB frame travels worker -> hub -> viewer intact and in order; a viewer that
// does not read loses frames and holds up neither the other viewer nor the worker's
// control frames.
func TestBrowserMediaPath(t *testing.T) {
	x := newM31(t, allCaps)
	sub, _ := x.me(t)
	x.browserWorker(t, sub)
	var out map[string]any
	if st := x.do(t, "POST", "/api/sessions", map[string]any{"kind": "chat", "backend": "light", "browser": map[string]any{"on": true}}, &out); st != 201 {
		t.Fatal(st, out)
	}
	sid := out["id"].(string)
	bsid := proto.NewID()
	if _, err := x.h.br.store.CreateSession(brw.Session{ID: bsid, OwnerSub: sub, SessionID: sid, MachineID: x.mID, State: proto.BrowserRunning}); err != nil {
		t.Fatal(err)
	}

	liveURL := "ws" + strings.TrimPrefix(x.srv.URL, "http") + "/api/browser/sessions/" + bsid + "/live"
	dial := func(origin string, c *http.Client) (*websocket.Conn, int) {
		hd := http.Header{}
		if origin != "" {
			hd.Set("Origin", origin)
		}
		conn, resp, err := websocket.Dial(context.Background(), liveURL, &websocket.DialOptions{HTTPClient: c, HTTPHeader: hd})
		if err != nil {
			if resp != nil {
				return nil, resp.StatusCode
			}
			t.Fatal(err)
		}
		conn.SetReadLimit(8 << 20)
		return conn, 101
	}
	if _, st := dial(x.srv.URL, http.DefaultClient); st != 401 {
		t.Fatalf("no cookie: %d", st)
	}
	if _, st := dial("https://evil.example", x.c); st != 403 {
		t.Fatalf("bad origin: %d", st)
	}
	fast, _ := dial(x.srv.URL, x.c)
	defer fast.CloseNow()
	slow, _ := dial(x.srv.URL, x.c)
	defer slow.CloseNow()
	for _, c := range []*websocket.Conn{fast, slow} {
		typ, b, err := c.Read(context.Background())
		if err != nil || typ != websocket.MessageText || !strings.Contains(string(b), `"t":"state"`) {
			t.Fatalf("first message %v %s %v", typ, b, err)
		}
	}
	waitViewers := func(n int) {
		deadline := time.Now().Add(5 * time.Second)
		for x.h.br.fan.Viewers(bsid) != n && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if x.h.br.fan.Viewers(bsid) != n {
			t.Fatal("viewers", x.h.br.fan.Viewers(bsid))
		}
	}
	waitViewers(2)

	// The worker side: the real sender over the fake worker's connection.
	sender := media.NewSender(media.ConnWriter(func() *websocket.Conn { return x.fw.c }), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go sender.Run(ctx)
	payload := make([]byte, 100<<10)
	for i := range payload {
		payload[i] = byte(i * 7)
	}
	const frames = 150 // more than the loopback socket buffers hold for the slow viewer
	got := make(chan int64, frames)
	go func() {
		for {
			typ, b, err := fast.Read(context.Background())
			if err != nil {
				return
			}
			if typ != websocket.MessageBinary {
				continue
			}
			_, h, p, err := proto.DecodeMedia(b)
			if err != nil || h.BrowserSessionID != bsid || !bytes.Equal(p, payload) {
				t.Errorf("frame damaged: %v", err)
			}
			got <- h.Seq
		}
	}()
	// The fast viewer keeps up (the next frame waits for it), so under load it is the
	// slow viewer alone that falls behind.
	for i := int64(1); i <= frames; i++ {
		done := make(chan struct{})
		sender.Offer(proto.MediaHeader{BrowserSessionID: bsid, Seq: i, Width: 1280, Height: 800}, payload, func() { close(done) })
		<-done // the screencast acks after the write, as the real one does
		select {
		case s := <-got:
			if s != i {
				t.Fatalf("fast viewer got frame %d for %d", s, i)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("fast viewer got %d of %d frames", i-1, frames)
		}
	}
	// A control frame right after the flood is handled at once.
	x.fw.send(&proto.BrowserStatus{Users: []proto.BrowserUser{{User: sub, State: proto.BrowserRunning, BrowserSessionID: bsid}}})
	deadline := time.Now().Add(2 * time.Second)
	for {
		if t := x.h.browserTargetFor(sub); t != nil && t.state == proto.BrowserRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("control frame held up behind media")
		}
		time.Sleep(10 * time.Millisecond)
	}
	last := int64(frames)
	// The slow viewer kept only the newest few.
	n := 0
	for {
		rctx, rcancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		typ, b, err := slow.Read(rctx)
		rcancel()
		if err != nil {
			break
		}
		if typ == websocket.MessageBinary {
			_, h, _, _ := proto.DecodeMedia(b)
			n++
			last = h.Seq
		}
	}
	if n == 0 || n >= frames || last != frames {
		t.Fatalf("slow viewer got %d frames, last %d", n, last)
	}
	// A frame naming a session of another machine is dropped.
	other := proto.NewID()
	x.h.br.store.CreateSession(brw.Session{ID: other, OwnerSub: "someone", SessionID: "s", MachineID: "elsewhere"})
	sub2, cancel2 := x.h.br.fan.Subscribe(other, 1)
	defer cancel2()
	msg, _ := proto.EncodeMedia(proto.MediaFrame, proto.MediaHeader{BrowserSessionID: other, Seq: 1}, []byte("x"))
	x.fw.c.Write(context.Background(), websocket.MessageBinary, msg)
	select {
	case <-sub2.C:
		t.Fatal("media for another machine's session delivered")
	case <-time.After(200 * time.Millisecond):
	}
}

// A worker's [browser] users entry names a hub user by sub, or by e-mail only when the
// IdP verified that e-mail at the user's last login.
func TestBrowserTargetEmailNeedsVerification(t *testing.T) {
	x := newM31(t, allCaps)
	x.fw.send(&proto.Hello{Machine: "box", Projects: []string{"/proj/a"}, Capabilities: append(slices.Clone(allCaps), proto.CapBrowser)})
	x.fw.send(&proto.BrowserStatus{Users: []proto.BrowserUser{{User: "Mallory@Example.org", State: proto.BrowserStopped}, {User: "sub-v", State: proto.BrowserStopped}}})
	time.Sleep(100 * time.Millisecond)
	x.store.UpsertUser(User{Sub: "sub-u", Email: "mallory@example.org"})
	if x.h.browserTargetFor("sub-u") != nil {
		t.Fatal("matched by an unverified e-mail")
	}
	x.store.UpsertUser(User{Sub: "sub-u", Email: "mallory@example.org", EmailVerified: true})
	if tg := x.h.browserTargetFor("sub-u"); tg == nil || tg.user != "Mallory@Example.org" {
		t.Fatalf("verified e-mail: %+v", tg)
	}
	x.store.UpsertUser(User{Sub: "sub-v"})
	if x.h.browserTargetFor("sub-v") == nil {
		t.Fatal("the sub no longer matches")
	}
}

// Which machines may serve a browser: enabled = true needs machine (a name or a list);
// unpinned, a second enrolled machine stops the hub using any browser.
func TestBrowserMachinePinned(t *testing.T) {
	for _, c := range []struct {
		body string
		ok   bool
		want []string
	}{
		{"[browser]\nenabled = true\n", false, nil},
		{"[browser]\nenabled = true\nmachine = \"box\"\n", true, []string{"box"}},
		{"[browser]\nenabled = true\nmachine = [\"box\", \"vm\"]\n", true, []string{"box", "vm"}},
		{"[browser]\nenabled = true\nmachine = [\"box\", 3]\n", false, nil},
		{"[browser]\nmachine = \"\"\n", true, nil},
		{"", true, nil},
	} {
		p := filepath.Join(t.TempDir(), "hub.toml")
		os.WriteFile(p, []byte("base_url = \"https://mado.example\"\n"+c.body), 0o600)
		cfg, err := LoadConfig(p)
		if (err == nil) != c.ok || err == nil && !slices.Equal([]string(cfg.Browser.Machine), c.want) {
			t.Errorf("%q: %v %v", c.body, err, cfg)
		}
	}
	x := newM31(t, allCaps)
	sub, _ := x.me(t)
	x.browserWorker(t, sub)
	if err := x.store.SetMachineToken("intruder", "tok-intruder"); err != nil {
		t.Fatal(err)
	}
	if x.h.browserTargetFor(sub) != nil {
		t.Fatal("unpinned with two enrolled machines")
	}
	x.h.cfg.Browser.Machine = machineNames{"other", "box"}
	if x.h.browserTargetFor(sub) == nil {
		t.Fatal("the pinned machine is not used")
	}
	x.h.cfg.Browser.Machine = machineNames{"intruder"}
	if x.h.browserTargetFor(sub) != nil {
		t.Fatal("a machine not named serves the browser")
	}
}
