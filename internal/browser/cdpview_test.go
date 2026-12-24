package browser_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/proto"
)

// Unit tests of the cdp-view parts over the fake CDP (DESIGN §36.20).

func testJPEG(t testing.TB, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

type browserstCalls struct{ *browsertest.CDP }

// params are the decoded parameters of every call of method, in order.
func (c browserstCalls) params(t testing.TB, method string) []map[string]any {
	var out []map[string]any
	for _, k := range c.CDP.Recorded() {
		if k.Method == method {
			var m map[string]any
			_ = json.Unmarshal(k.Params, &m)
			out = append(out, m)
		}
	}
	return out
}

func (c browserstCalls) snapshot() []browsertest.Call { return c.CDP.Recorded() }

func cdpTarget(id string) cdp.TargetInfo {
	return cdp.TargetInfo{TargetID: id, Type: "page", URL: "about:blank"}
}

func newFake() (*browsertest.CDP, *browserstCalls) {
	f := browsertest.NewCDP()
	f.Handle("Runtime.evaluate", func(string, json.RawMessage) (any, error) {
		return map[string]any{"result": map[string]any{"value": map[string]any{"url": "https://example.org/a?q=1#f", "dpr": 2}}}, nil
	})
	f.Handle("Page.getLayoutMetrics", func(string, json.RawMessage) (any, error) {
		return map[string]any{"cssLayoutViewport": map[string]any{"clientWidth": 1280, "clientHeight": 800}}, nil
	})
	return f, &browserstCalls{f}
}

func frameParams(jpg []byte, sessionID int) map[string]any {
	return map[string]any{"data": base64.StdEncoding.EncodeToString(jpg), "sessionId": sessionID,
		"metadata": map[string]any{"deviceWidth": 1280, "deviceHeight": 800, "pageScaleFactor": 1, "offsetTop": 0,
			"scrollOffsetX": 0, "scrollOffsetY": 120}}
}

func TestCastFramesAckAfterDelivery(t *testing.T) {
	f, calls := newFake()
	c := browser.NewCast(f, browser.Tab{ID: "T1"})
	type got struct {
		h   proto.MediaHeader
		jpg []byte
	}
	frames := make(chan got, 10)
	release := make(chan struct{})
	err := c.Start(context.Background(), browser.CastOptions{MaxWidth: 1280, MaxHeight: 800, Quality: 60},
		func(h proto.MediaHeader, jpg []byte) {
			frames <- got{h, jpg}
			<-release
		})
	if err != nil {
		t.Fatal(err)
	}
	st := calls.params(t, "Page.startScreencast")
	// A cast starts small (a slow link) and steps up while the link keeps up.
	if len(st) != 1 || st[0]["format"] != "jpeg" || st[0]["quality"].(float64) != 40 || st[0]["maxWidth"].(float64) != 640 {
		t.Fatal(st)
	}
	jpg := testJPEG(t, 640, 400)
	done := make(chan struct{})
	go func() { f.Emit("Page.screencastFrame", "S-T1", frameParams(jpg, 41)); close(done) }()
	g := <-frames
	if n := len(calls.params(t, "Page.screencastFrameAck")); n != 0 {
		t.Fatal("acked before the sender took the frame")
	}
	close(release)
	<-done
	acks := calls.params(t, "Page.screencastFrameAck")
	if len(acks) != 1 || acks[0]["sessionId"].(float64) != 41 {
		t.Fatal(acks)
	}
	h := g.h
	if h.Seq != 1 || h.Width != 640 || h.Height != 400 || h.DeviceWidth != 1280 || h.DeviceHeight != 800 || h.ScrollY != 120 ||
		h.DPR != 2 || h.URL != "https://example.org/a?q=1#f" || !bytes.Equal(g.jpg, jpg) {
		t.Fatalf("%+v", h)
	}
	// Another tab's frame is acked and dropped.
	f.Emit("Page.screencastFrame", "S-T9", frameParams(jpg, 42))
	if len(frames) != 0 || len(calls.params(t, "Page.screencastFrameAck")) != 2 {
		t.Fatal("foreign frame delivered")
	}
	// Refresh resends the newest frame; Stop ends it.
	go c.Refresh()
	if g := <-frames; g.h.Seq != 1 || !bytes.Equal(g.jpg, jpg) {
		t.Fatal("refresh", g.h)
	}
	if err := c.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.Emit("Page.screencastFrame", "S-T1", frameParams(jpg, 43))
	if len(frames) != 0 {
		t.Fatal("frame after stop")
	}
}

func TestCastKeepAliveMaskAndTab(t *testing.T) {
	f, calls := newFake()
	c := browser.NewCast(f, browser.Tab{ID: "T1"})
	c.KeepAlive = 80 * time.Millisecond
	var mu sync.Mutex
	var got []proto.MediaHeader
	var sizes []int
	_ = c.Start(context.Background(), browser.CastOptions{}, func(h proto.MediaHeader, jpg []byte) {
		mu.Lock()
		got, sizes = append(got, h), append(sizes, len(jpg))
		mu.Unlock()
	})
	jpg := testJPEG(t, 320, 200)
	f.Emit("Page.screencastFrame", "S-T1", frameParams(jpg, 1))
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	if len(got) < 2 || sizes[1] != 0 || got[1].Seq != got[0].Seq || got[1].Width != 320 {
		t.Fatalf("no keep-alive: %v %v", sizes, got)
	}
	mu.Unlock()
	c.SetMask(browser.MaskBlank)
	f.Emit("Page.screencastFrame", "S-T1", frameParams(jpg, 2))
	mu.Lock()
	last := len(got) - 1
	for got[last].Seq != 2 {
		last--
	}
	if sizes[last] == len(jpg) || got[last].Width != 16 {
		t.Fatal("not masked", got[last])
	}
	mu.Unlock()
	c.SetMask(browser.MaskNone)
	// The cast follows another tab.
	f.AddTarget(cdpTarget("T2"))
	if err := c.SetTab(context.Background(), browser.Tab{ID: "T2"}); err != nil {
		t.Fatal(err)
	}
	st := calls.snapshot()
	if k := st[len(st)-1]; k.Method != "Page.startScreencast" || k.SessionID != "S-T2" {
		t.Fatal(k)
	}
	f.Emit("Page.screencastFrame", "S-T1", frameParams(jpg, 3))
	f.Emit("Page.screencastFrame", "S-T2", frameParams(jpg, 4))
	mu.Lock()
	n := 0
	for i, h := range got {
		if h.Seq == 3 && sizes[i] > 0 {
			n++
		}
	}
	mu.Unlock()
	if n != 1 {
		t.Fatal("frames after the switch", n)
	}
	_ = c.Stop(context.Background())
}

func TestCastAdaptsAndRecovers(t *testing.T) {
	f, calls := newFake()
	c := browser.NewCast(f, browser.Tab{ID: "T1"})
	c.Adapt = browser.Adapt{Slow: 20 * time.Millisecond, Fast: 5 * time.Millisecond, DownAfter: 0, UpAfter: 50 * time.Millisecond}
	var delay time.Duration
	_ = c.Start(context.Background(), browser.CastOptions{Quality: 60, MaxWidth: 1280, MaxHeight: 800},
		func(proto.MediaHeader, []byte) { time.Sleep(delay) })
	jpg := testJPEG(t, 64, 40)
	delay = 40 * time.Millisecond
	for i := 0; i < 12; i++ {
		f.Emit("Page.screencastFrame", "S-T1", frameParams(jpg, i))
	}
	st := c.Stats()
	if st.Level == 0 || st.Quality >= 60 {
		t.Fatalf("no step down: %+v", st)
	}
	low := st.Level
	starts := calls.params(t, "Page.startScreencast")
	if q := starts[len(starts)-1]["quality"].(float64); q >= 60 {
		t.Fatal("restart kept the quality", q)
	}
	delay = 0
	deadline := time.Now().Add(5 * time.Second)
	for c.Stats().Level != 0 && time.Now().Before(deadline) {
		f.Emit("Page.screencastFrame", "S-T1", frameParams(jpg, 99))
		time.Sleep(10 * time.Millisecond)
	}
	if st := c.Stats(); st.Level != 0 || st.Quality != 60 || st.MaxWidth != 1280 {
		t.Fatalf("no recovery from %d: %+v", low, st)
	}
	_ = c.Stop(context.Background())
}

func TestModelCaptureMask(t *testing.T) {
	var m browser.ModelCapture
	if ok, _ := m.Masked(); ok {
		t.Fatal()
	}
	r1 := m.Mask("credential")
	r2 := m.Mask("credential")
	r1()
	r1()
	if ok, why := m.Masked(); !ok || why != "credential" {
		t.Fatal("released early")
	}
	r2()
	if ok, _ := m.Masked(); ok {
		t.Fatal("still masked")
	}
}

func lastMouse(t *testing.T, calls *browserstCalls) []map[string]any {
	return calls.params(t, "Input.dispatchMouseEvent")
}

func TestInputPointerKeysTextAndControl(t *testing.T) {
	f, calls := newFake()
	control := proto.ControlAgent
	var mu sync.Mutex
	in := browser.NewInput(f, browser.Tab{ID: "T1"}, browser.InputOptions{Control: func() string {
		mu.Lock()
		defer mu.Unlock()
		return control
	}})
	ctx := context.Background()
	var r *browser.InputRefused
	if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InPointer, Type: "down", X: 10, Y: 10}); !errors.As(err, &r) || r.Reason != "agent" {
		t.Fatal(err)
	}
	mu.Lock()
	control = proto.ControlPaused
	mu.Unlock()
	if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InText, Text: "x"}); !errors.As(err, &r) || r.Reason != "paused" {
		t.Fatal(err)
	}
	if len(calls.params(t, "Input.insertText")) != 0 {
		t.Fatal("applied while paused")
	}
	mu.Lock()
	control = proto.ControlHuman
	mu.Unlock()
	for _, ev := range []proto.InputEvent{
		{Kind: proto.InPointer, Type: "move", X: 100, Y: 50},
		{Kind: proto.InPointer, Type: "down", X: 100, Y: 50, Button: "left", Buttons: 1, ClickCount: 1},
		{Kind: proto.InPointer, Type: "up", X: 100, Y: 50, Button: "left", ClickCount: 1},
		{Kind: proto.InWheel, X: 100, Y: 50, DY: 240},
	} {
		if err := in.Apply(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	ms := lastMouse(t, calls)
	if len(ms) != 4 || ms[0]["type"] != "mouseMoved" || ms[0]["button"] != "none" || ms[1]["type"] != "mousePressed" ||
		ms[1]["button"] != "left" || ms[1]["clickCount"].(float64) != 1 || ms[2]["type"] != "mouseReleased" ||
		ms[3]["type"] != "mouseWheel" || ms[3]["deltaY"].(float64) != 240 {
		t.Fatal(ms)
	}
	if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InPointer, Type: "down", X: 1281.5, Y: 10}); !errors.As(err, &r) ||
		r.Reason != "bad_coordinates" {
		t.Fatal(err)
	}
	if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InPointer, Type: "down", X: -3, Y: 10}); !errors.As(err, &r) {
		t.Fatal(err)
	}
	// Keys: Enter types "\r"; Ctrl+A is a shortcut without text; Shift+a types "A".
	for _, ev := range []proto.InputEvent{
		{Kind: proto.InKey, Type: "press", Key: "Enter"},
		{Kind: proto.InKey, Type: "press", Key: "a", Modifiers: 2},
		{Kind: proto.InKey, Type: "down", Key: "a", Modifiers: 8},
		{Kind: proto.InKey, Type: "press", Key: "ArrowLeft"},
		{Kind: proto.InKey, Type: "press", Key: "F5"},
	} {
		if err := in.Apply(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	ks := calls.params(t, "Input.dispatchKeyEvent")
	want := []struct {
		typ, key, code, text string
		vk                   float64
	}{
		{"keyDown", "Enter", "Enter", "\r", 13}, {"keyUp", "Enter", "Enter", "", 13},
		{"rawKeyDown", "a", "KeyA", "", 65}, {"keyUp", "a", "KeyA", "", 65},
		{"keyDown", "A", "KeyA", "A", 65},
		{"rawKeyDown", "ArrowLeft", "ArrowLeft", "", 37}, {"keyUp", "ArrowLeft", "ArrowLeft", "", 37},
		{"rawKeyDown", "F5", "F5", "", 116}, {"keyUp", "F5", "F5", "", 116},
	}
	if len(ks) != len(want) {
		t.Fatal(ks)
	}
	for i, w := range want {
		k := ks[i]
		text, _ := k["text"].(string)
		if k["type"] != w.typ || k["key"] != w.key || k["code"] != w.code || text != w.text || k["windowsVirtualKeyCode"].(float64) != w.vk {
			t.Fatalf("%d: %v", i, k)
		}
	}
	if ks[2]["modifiers"].(float64) != 2 {
		t.Fatal(ks[2])
	}
	if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InKey, Key: "Unknown"}); !errors.As(err, &r) || r.Reason != "bad_event" {
		t.Fatal(err)
	}
	if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InText, Text: "こんにちは、世界"}); err != nil {
		t.Fatal(err)
	}
	if tx := calls.params(t, "Input.insertText"); len(tx) != 1 || tx[0]["text"] != "こんにちは、世界" {
		t.Fatal(tx)
	}
	if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InText, Text: strings.Repeat("x", proto.MaxInputText+1)}); err == nil {
		t.Fatal("over-long text applied")
	}
}

func TestInputTouchMapsToMouse(t *testing.T) {
	f, calls := newFake()
	in := browser.NewInput(f, browser.Tab{ID: "T1"}, browser.InputOptions{})
	ctx := context.Background()
	tap := func(x, y float64) {
		for _, typ := range []string{"start", "end"} {
			if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InTouch, Type: typ, Points: []proto.TouchPoint{{X: x, Y: y}}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	tap(200, 300)
	ms := calls.params(t, "Input.dispatchMouseEvent")
	if len(ms) != 3 || ms[1]["type"] != "mousePressed" || ms[1]["x"].(float64) != 200 || ms[2]["type"] != "mouseReleased" ||
		ms[1]["clickCount"].(float64) != 1 {
		t.Fatal(ms)
	}
	tap(202, 301)
	ms = calls.params(t, "Input.dispatchMouseEvent")
	if ms[len(ms)-1]["clickCount"].(float64) != 2 {
		t.Fatal("no double tap", ms[len(ms)-1])
	}
	// A drag scrolls and does not click.
	n := len(calls.params(t, "Input.dispatchMouseEvent"))
	time.Sleep(400 * time.Millisecond)
	for _, ev := range []proto.InputEvent{
		{Kind: proto.InTouch, Type: "start", Points: []proto.TouchPoint{{X: 300, Y: 500}}},
		{Kind: proto.InTouch, Type: "move", Points: []proto.TouchPoint{{X: 300, Y: 450}}},
		{Kind: proto.InTouch, Type: "move", Points: []proto.TouchPoint{{X: 300, Y: 300}}},
		{Kind: proto.InTouch, Type: "end"},
	} {
		if err := in.Apply(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	ms = calls.params(t, "Input.dispatchMouseEvent")[n:]
	if len(ms) != 3 || ms[1]["type"] != "mouseWheel" || ms[1]["deltaY"].(float64) != 50 || ms[2]["deltaY"].(float64) != 150 {
		t.Fatal(ms)
	}
}

func TestInputRateLimit(t *testing.T) {
	f, _ := newFake()
	in := browser.NewInput(f, browser.Tab{ID: "T1"}, browser.InputOptions{Rate: 1, Burst: 3})
	ctx := context.Background()
	var r *browser.InputRefused
	for i := 0; i < 3; i++ {
		if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InText, Text: "a"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InPointer, Type: "move", X: 1, Y: 1}); err != nil {
		t.Fatal("a move over the rate is dropped quietly", err)
	}
	if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InText, Text: "a"}); !errors.As(err, &r) || r.Reason != "rate" {
		t.Fatal(err)
	}
}

func TestDownloadsQuarantine(t *testing.T) {
	f, calls := newFake()
	dir := t.TempDir()
	var mu sync.Mutex
	var events []browser.Download
	k := browser.NewKeeper(f, browser.DownloadOptions{Dir: dir, MaxBytes: 1000, OnEvent: func(d browser.Download) {
		mu.Lock()
		events = append(events, d)
		mu.Unlock()
	}})
	ctx := context.Background()
	bsid := "0b5c9a4e-1111-4222-8333-444455556666"
	if err := k.Start(ctx, bsid, browser.Tab{ID: "T1"}); err != nil {
		t.Fatal(err)
	}
	b := calls.params(t, "Browser.setDownloadBehavior")
	if len(b) != 1 || b[0]["behavior"] != "allowAndName" || b[0]["downloadPath"] != "/downloads/"+bsid || b[0]["eventsEnabled"] != true {
		t.Fatal(b)
	}
	if st, err := os.Stat(filepath.Join(dir, bsid)); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatal(err)
	}
	if len(calls.params(t, "Page.setInterceptFileChooserDialog")) != 1 {
		t.Fatal("chooser not intercepted")
	}
	// A PDF that completes.
	pdf := []byte("%PDF-1.4\n% report\n")
	_ = os.WriteFile(filepath.Join(dir, bsid, "g-1"), pdf, 0o600)
	f.Emit("Browser.downloadWillBegin", "", map[string]any{"guid": "g-1", "url": "https://shop.example/files/r.pdf?t=secret",
		"suggestedFilename": "../../etc/\u202ereport.pdf"})
	f.Emit("Browser.downloadProgress", "", map[string]any{"guid": "g-1", "totalBytes": len(pdf), "receivedBytes": len(pdf),
		"state": "completed"})
	list, _ := k.List(ctx)
	if len(list) != 1 || list[0].State != browser.DownloadDone || list[0].MIME != "application/pdf" || list[0].Size != int64(len(pdf)) ||
		list[0].Name != "_report.pdf" || list[0].Host != "shop.example" || list[0].SHA256 == "" || list[0].Executable {
		t.Fatalf("%+v", list)
	}
	rc, d, err := k.Open(ctx, "g-1")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, pdf) || d.ID != "g-1" {
		t.Fatal("content")
	}
	// Too large: cancelled, deleted, refused.
	_ = os.WriteFile(filepath.Join(dir, bsid, "g-2"), make([]byte, 10), 0o600)
	f.Emit("Browser.downloadWillBegin", "", map[string]any{"guid": "g-2", "url": "https://x.example/big", "suggestedFilename": "big.zip"})
	f.Emit("Browser.downloadProgress", "", map[string]any{"guid": "g-2", "totalBytes": 5000, "receivedBytes": 10, "state": "inProgress"})
	if c := calls.params(t, "Browser.cancelDownload"); len(c) != 1 || c[0]["guid"] != "g-2" {
		t.Fatal(c)
	}
	if _, err := os.Stat(filepath.Join(dir, bsid, "g-2")); !os.IsNotExist(err) {
		t.Fatal("refused file kept")
	}
	if _, _, err := k.Open(ctx, "g-2"); err == nil {
		t.Fatal("refused download opened")
	}
	// An executable by content although named .txt.
	_ = os.WriteFile(filepath.Join(dir, bsid, "g-3"), []byte("MZ\x90\x00 this is a PE"), 0o600)
	f.Emit("Browser.downloadWillBegin", "", map[string]any{"guid": "g-3", "url": "https://x.example/a", "suggestedFilename": "notes.txt"})
	f.Emit("Browser.downloadProgress", "", map[string]any{"guid": "g-3", "totalBytes": 18, "receivedBytes": 18, "state": "completed"})
	list, _ = k.List(ctx)
	var exe browser.Download
	for _, d := range list {
		if d.ID == "g-3" {
			exe = d
		}
	}
	if !exe.Executable || exe.MIME != "application/octet-stream" {
		t.Fatalf("%+v", exe)
	}
	mu.Lock()
	if len(events) < 5 {
		t.Fatal(len(events), events)
	}
	mu.Unlock()
	if _, _, err := k.Open(ctx, "../g-1"); err == nil {
		t.Fatal("path id accepted")
	}
	// A restarted keeper lists the sidecars.
	k2 := browser.NewKeeper(f, browser.DownloadOptions{Dir: dir, MaxBytes: 1000})
	_ = k2.Start(ctx, bsid, browser.Tab{ID: "T1"})
	if l2, _ := k2.List(ctx); len(l2) != 3 {
		t.Fatal(l2)
	}
	k.Close()
	k2.Close()
}

func TestFileChooser(t *testing.T) {
	f, calls := newFake()
	var opened []browser.FileChooser
	k := browser.NewKeeper(f, browser.DownloadOptions{Dir: t.TempDir(), OnChooser: func(fc browser.FileChooser) { opened = append(opened, fc) }})
	ctx := context.Background()
	_ = k.Start(ctx, "b1", browser.Tab{ID: "T1"})
	if fc, _ := k.Chooser(ctx); fc != nil {
		t.Fatal(fc)
	}
	if err := k.SetFiles(ctx, []string{"/uploads/a"}); !errors.Is(err, browser.ErrNoChooser) {
		t.Fatal(err)
	}
	f.Emit("Page.fileChooserOpened", "S-T1", map[string]any{"frameId": "F", "mode": "selectSingle", "backendNodeId": 17})
	fc, _ := k.Chooser(ctx)
	if fc == nil || fc.Multiple || len(opened) != 1 {
		t.Fatal(fc)
	}
	for _, bad := range [][]string{{"/etc/passwd"}, {"/uploads/../etc/passwd"}, {"/uploads/a", "/uploads/b"}} {
		if err := k.SetFiles(ctx, bad); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	if err := k.SetFiles(ctx, []string{"/uploads/x/report.pdf"}); err != nil {
		t.Fatal(err)
	}
	if p := calls.params(t, "DOM.setFileInputFiles"); len(p) != 1 || p[0]["backendNodeId"].(float64) != 17 {
		t.Fatal(p)
	}
	if fc, _ := k.Chooser(ctx); fc != nil {
		t.Fatal("chooser still pending")
	}
}

func TestSanitizeAndSniff(t *testing.T) {
	for in, want := range map[string]string{"a/b/c.pdf": "c.pdf", `C:\x\y.exe`: "y.exe", "..": "download", ".bashrc": "bashrc",
		"a\x00b<c>.txt": "ab_c_.txt", "": "download", strings.Repeat("あ", 100): strings.Repeat("あ", 66)} {
		if got := browser.SanitizeName(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	if m := browser.SniffMIME("x.docx", []byte("PK\x03\x04")); !strings.Contains(m, "wordprocessingml") {
		t.Fatal(m)
	}
	if m := browser.SniffMIME("x.txt", []byte("#!/bin/sh\n")); m != "application/octet-stream" {
		t.Fatal(m)
	}
}
