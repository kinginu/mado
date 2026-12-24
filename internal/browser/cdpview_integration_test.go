package browser_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	_ "image/jpeg"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/cdp/cdptest"
	"github.com/kinginu/mado/internal/browser/testsite"
	"github.com/kinginu/mado/internal/proto"
)

// Integration tests against a real Chromium (DESIGN §36.20); they skip without Docker.

type realTab struct {
	chr  *cdptest.Chromium
	conn *cdp.Client
	tab  browser.Tab
	sid  string
}

func openReal(t *testing.T) *realTab {
	t.Helper()
	chr := cdptest.Start(t)
	conn := chr.Connect(t)
	ctx := context.Background()
	ts, err := conn.Targets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	for _, x := range ts {
		if x.Type == "page" {
			id = x.TargetID
			break
		}
	}
	sid, err := conn.Attach(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Call(ctx, sid, "Page.enable", nil, nil)
	_ = conn.Call(ctx, sid, "Runtime.enable", nil, nil)
	return &realTab{chr: chr, conn: conn, tab: browser.Tab{ID: id}, sid: sid}
}

type castLog struct {
	mu      sync.Mutex
	frames  int
	ka      int
	bytes   int
	last    []byte
	headers []proto.MediaHeader
	ch      chan []byte
}

func (l *castLog) onFrame(delay *time.Duration) func(proto.MediaHeader, []byte) {
	return func(h proto.MediaHeader, jpg []byte) {
		l.mu.Lock()
		if len(jpg) == 0 {
			l.ka++
		} else {
			l.frames++
			l.bytes += len(jpg)
			l.last = jpg
			l.headers = append(l.headers, h)
		}
		ch := l.ch
		d := time.Duration(0)
		if delay != nil {
			d = *delay
		}
		l.mu.Unlock()
		if ch != nil && len(jpg) > 0 {
			select {
			case ch <- jpg:
			default:
			}
		}
		if d > 0 {
			time.Sleep(d)
		}
	}
}

func (l *castLog) snapshot() (frames, ka, bytes int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.frames, l.ka, l.bytes
}

func TestRealScreencastFrames(t *testing.T) {
	r := openReal(t)
	site := cdptest.Site(t)
	cdptest.Goto(t, r.conn, r.sid, site+"/button")
	c := browser.NewCast(r.conn, r.tab)
	l := &castLog{ch: make(chan []byte, 64)}
	if err := c.Start(context.Background(), browser.CastOptions{MaxWidth: 1280, MaxHeight: 800, Quality: 60}, l.onFrame(nil)); err != nil {
		t.Fatal(err)
	}
	defer c.Stop(context.Background())
	var first []byte
	select {
	case first = <-l.ch:
	case <-time.After(10 * time.Second):
		t.Fatal("no frame")
	}
	img, format, err := image.Decode(bytes.NewReader(first))
	if err != nil || format != "jpeg" {
		t.Fatal(format, err)
	}
	l.mu.Lock()
	h := l.headers[0]
	l.mu.Unlock()
	if h.Width != img.Bounds().Dx() || h.DeviceWidth == 0 || h.DPR == 0 || !strings.HasPrefix(h.URL, site) {
		t.Fatalf("%+v", h)
	}
	t.Logf("first frame %dx%d, viewport %.0fx%.0f css, dpr %.1f, %d bytes", h.Width, h.Height, h.DeviceWidth, h.DeviceHeight, h.DPR, len(first))
	cdptest.Goto(t, r.conn, r.sid, site+"/long")
	deadline := time.After(10 * time.Second)
	for {
		select {
		case b := <-l.ch:
			if !bytes.Equal(b, first) {
				l.mu.Lock()
				last := l.headers[len(l.headers)-1]
				l.mu.Unlock()
				if strings.HasSuffix(last.URL, "/long") {
					return
				}
			}
		case <-deadline:
			t.Fatal("no changed frame after navigation")
		}
	}
}

func cpuSelf() time.Duration {
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

// TestRealScreencastCost measures frame rate, bandwidth and CPU at 1280x800 q60 on a
// still page, while scrolling and with an animation (numbers in DESIGN §36.20).
func TestRealScreencastCost(t *testing.T) {
	r := openReal(t)
	site := cdptest.Site(t)
	in := browser.NewInput(r.conn, r.tab, browser.InputOptions{})
	const span = 5 * time.Second
	for _, sc := range []struct {
		name, path string
		scroll     bool
	}{{"static", "/button", false}, {"scrolling", "/long", true}, {"animation", "/anim", false}} {
		cdptest.Goto(t, r.conn, r.sid, site+sc.path)
		c := browser.NewCast(r.conn, r.tab)
		l := &castLog{}
		if err := c.Start(context.Background(), browser.CastOptions{MaxWidth: 1280, MaxHeight: 800, Quality: 60}, l.onFrame(nil)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second) // the first frames of a start are not steady state
		f0, k0, b0 := l.snapshot()
		cpu0, self0 := r.chr.CPU(), cpuSelf()
		start := time.Now()
		stop := make(chan struct{})
		var wg sync.WaitGroup
		if sc.scroll {
			wg.Add(1)
			go func() {
				defer wg.Done()
				dy := 120.0
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					case <-time.After(50 * time.Millisecond):
					}
					if i%40 == 39 {
						dy = -dy
					}
					_ = in.Apply(context.Background(), proto.InputEvent{Kind: proto.InWheel, X: 600, Y: 400, DY: dy})
				}
			}()
		}
		time.Sleep(span)
		close(stop)
		wg.Wait()
		el := time.Since(start)
		f1, k1, b1 := l.snapshot()
		cpu1, self1 := r.chr.CPU(), cpuSelf()
		_ = c.Stop(context.Background())
		fps := float64(f1-f0) / el.Seconds()
		kbps := float64(b1-b0) / el.Seconds() / 1024
		t.Logf("%-9s %5.1f fps, %6.0f KiB/s, %4.0f KiB/frame, keep-alives %d, browser CPU %3.0f %%, worker CPU %4.1f %%",
			sc.name, fps, kbps, kbps/max(fps, 0.001), k1-k0, 100*float64(cpu1-cpu0)/float64(el), 100*float64(self1-self0)/float64(el))
		if sc.name == "static" && f1-f0 > 3 {
			t.Errorf("a still page sent %d frames", f1-f0)
		}
		if sc.name == "static" && k1-k0 < 1 {
			t.Error("no keep-alive on a still page")
		}
		if sc.name != "static" && fps < 5 {
			t.Errorf("%s: %.1f fps", sc.name, fps)
		}
	}
}

func TestRealScreencastAdapts(t *testing.T) {
	r := openReal(t)
	site := cdptest.Site(t)
	cdptest.Goto(t, r.conn, r.sid, site+"/anim")
	c := browser.NewCast(r.conn, r.tab)
	c.Adapt = browser.Adapt{Slow: 150 * time.Millisecond, Fast: 40 * time.Millisecond, DownAfter: 500 * time.Millisecond, UpAfter: 2 * time.Second}
	l := &castLog{}
	var mu sync.Mutex
	delay := 300 * time.Millisecond
	get := func() *time.Duration { mu.Lock(); defer mu.Unlock(); d := delay; return &d }
	// No byte cap here: the adaptation follows the consumer alone.
	if err := c.Start(context.Background(), browser.CastOptions{MaxWidth: 1280, MaxHeight: 800, Quality: 60, MaxBytesPerSec: 1 << 30},
		func(h proto.MediaHeader, jpg []byte) { l.onFrame(get())(h, jpg) }); err != nil {
		t.Fatal(err)
	}
	defer c.Stop(context.Background())
	deadline := time.Now().Add(20 * time.Second)
	for c.Stats().Level < 3 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	st := c.Stats()
	if st.Level < 3 {
		t.Fatalf("no step down under a slow consumer: %+v", st)
	}
	t.Logf("slow consumer (300 ms per frame): level %d, quality %d, max width %d, ewma %v", st.Level, st.Quality, st.MaxWidth, st.EWMA)
	l.mu.Lock()
	small := l.headers[len(l.headers)-1].Width
	l.mu.Unlock()
	mu.Lock()
	delay = 0
	mu.Unlock()
	start := time.Now()
	deadline = time.Now().Add(30 * time.Second)
	for c.Stats().Level != 0 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if st := c.Stats(); st.Level != 0 {
		t.Fatalf("no recovery: %+v", st)
	}
	time.Sleep(500 * time.Millisecond)
	l.mu.Lock()
	big := l.headers[len(l.headers)-1].Width
	l.mu.Unlock()
	t.Logf("recovered to level 0 in %v; frame width %d -> %d", time.Since(start).Round(100*time.Millisecond), small, big)
	if big <= small {
		t.Fatal("frames did not grow back", small, big)
	}
}

func TestRealInputFieldsJapanese(t *testing.T) {
	r := openReal(t)
	site := cdptest.Site(t)
	cdptest.Goto(t, r.conn, r.sid, site+"/fields")
	in := browser.NewInput(r.conn, r.tab, browser.InputOptions{})
	ctx := context.Background()
	click := func(sel string) {
		x, y := cdptest.Center(t, r.conn, r.sid, sel)
		for _, typ := range []string{"down", "up"} {
			if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InPointer, Type: typ, X: x, Y: y, Button: "left", Buttons: 1, ClickCount: 1}); err != nil {
				t.Fatal(err)
			}
		}
	}
	key := func(k string, mods int) {
		if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InKey, Type: "press", Key: k, Modifiers: mods}); err != nil {
			t.Fatal(err)
		}
	}
	text := func(s string) {
		if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InText, Text: s}); err != nil {
			t.Fatal(err)
		}
	}
	const ja = "日本語の入力テスト、カタカナとひらがな。"
	for _, sel := range []string{"#plain", "#area", "#ce", "#react"} {
		click(sel)
		text(ja)
	}
	time.Sleep(100 * time.Millisecond) // the controlled input re-renders every 20 ms
	var got struct {
		Plain, Area, CE, React, ReactState string
		Events                             int
	}
	cdptest.Eval(t, r.conn, r.sid, `({plain: plain.value, area: area.value, ce: ce.textContent, react: react.value,
reactState: st.react, events: st.events})`, &got)
	if got.Plain != ja || got.Area != ja || got.CE != ja || got.React != ja || got.ReactState != ja || got.Events < 1 {
		t.Fatalf("%+v", got)
	}
	// Key navigation: arrows, Backspace, Delete, Home/End, select-all, Tab.
	click("#plain")
	key("a", 2) // select all
	text("abcd")
	key("ArrowLeft", 0)
	key("Backspace", 0) // abd
	key("Home", 0)
	key("Delete", 0) // bd
	key("End", 0)
	text("!")
	var v string
	cdptest.Eval(t, r.conn, r.sid, `plain.value`, &v)
	if v != "bd!" {
		t.Fatalf("keys: %q", v)
	}
	// Copy and paste within the page.
	key("a", 2)
	key("c", 2)
	click("#area")
	key("a", 2)
	key("v", 2)
	cdptest.Eval(t, r.conn, r.sid, `area.value`, &v)
	if v != "bd!" {
		t.Errorf("copy/paste within the page: %q", v)
	}
	click("#plain")
	key("Tab", 0)
	cdptest.Eval(t, r.conn, r.sid, `document.activeElement.id`, &v)
	if v != "area" {
		t.Fatalf("Tab moved to %q", v)
	}
	// A long paste through insertText.
	long := strings.Repeat("貼り付け", 1000)
	click("#area")
	key("a", 2)
	for rest := long; rest != ""; { // the panel splits a paste into MaxInputText-byte pieces
		n := min(len(rest), proto.MaxInputText)
		for !utf8.RuneStart(rest[n%len(rest)]) && n < len(rest) {
			n--
		}
		text(rest[:n])
		rest = rest[n:]
	}
	cdptest.Eval(t, r.conn, r.sid, `area.value`, &v)
	if v != long {
		t.Fatalf("long paste: %d runes", len([]rune(v)))
	}
	// Enter in a textarea.
	key("Enter", 0)
	cdptest.Eval(t, r.conn, r.sid, `area.value.endsWith("\n")`, new(bool))
}

func TestRealInputClickWheelTouch(t *testing.T) {
	r := openReal(t)
	site := cdptest.Site(t)
	in := browser.NewInput(r.conn, r.tab, browser.InputOptions{})
	ctx := context.Background()
	cdptest.Goto(t, r.conn, r.sid, site+"/button")
	x, y := cdptest.Center(t, r.conn, r.sid, "#b")
	for _, typ := range []string{"down", "up"} {
		_ = in.Apply(ctx, proto.InputEvent{Kind: proto.InPointer, Type: typ, X: x, Y: y, Button: "left", Buttons: 1, ClickCount: 1})
	}
	cdptest.WaitFor(t, r.conn, r.sid, `clicks === 1`, 3*time.Second)
	for _, typ := range []string{"start", "end"} {
		_ = in.Apply(ctx, proto.InputEvent{Kind: proto.InTouch, Type: typ, Points: []proto.TouchPoint{{X: x, Y: y}}})
	}
	cdptest.WaitFor(t, r.conn, r.sid, `clicks === 2`, 3*time.Second)
	var r1 *browser.InputRefused
	if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InPointer, Type: "down", X: 5000, Y: y}); err == nil || !asRefused(err, &r1) {
		t.Fatal("outside the viewport", err)
	}
	cdptest.Goto(t, r.conn, r.sid, site+"/long")
	if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InWheel, X: 600, Y: 400, DY: 500}); err != nil {
		t.Fatal(err)
	}
	cdptest.WaitFor(t, r.conn, r.sid, `scrollY >= 400`, 3*time.Second)
	// A finger dragged up scrolls down.
	var y0 float64
	cdptest.Eval(t, r.conn, r.sid, `scrollY`, &y0)
	for _, ev := range []proto.InputEvent{
		{Kind: proto.InTouch, Type: "start", Points: []proto.TouchPoint{{X: 600, Y: 600}}},
		{Kind: proto.InTouch, Type: "move", Points: []proto.TouchPoint{{X: 600, Y: 500}}},
		{Kind: proto.InTouch, Type: "move", Points: []proto.TouchPoint{{X: 600, Y: 300}}},
		{Kind: proto.InTouch, Type: "end"},
	} {
		_ = in.Apply(ctx, ev)
	}
	cdptest.WaitFor(t, r.conn, r.sid, `scrollY >= `+jsNum(y0+250), 3*time.Second)
}

func asRefused(err error, r **browser.InputRefused) bool {
	x, ok := err.(*browser.InputRefused)
	*r = x
	return ok
}

func jsNum(f float64) string { b, _ := json.Marshal(f); return string(b) }

func TestRealDownloadsAndChooser(t *testing.T) {
	r := openReal(t)
	ts := testsite.Start()
	defer ts.Close()
	var mu sync.Mutex
	var events []browser.Download
	var choosers []browser.FileChooser
	k := browser.NewKeeper(r.conn, browser.DownloadOptions{Dir: r.chr.Downloads, MaxBytes: int64(len(testsite.PDF)) + 10,
		OnEvent:   func(d browser.Download) { mu.Lock(); events = append(events, d); mu.Unlock() },
		OnChooser: func(fc browser.FileChooser) { mu.Lock(); choosers = append(choosers, fc); mu.Unlock() }})
	defer k.Close()
	ctx := context.Background()
	bsid := "5f0c2d1e-aaaa-4bbb-8ccc-0123456789ab"
	if err := k.Start(ctx, bsid, r.tab); err != nil {
		t.Fatal(err)
	}
	cdptest.Goto(t, r.conn, r.sid, ts.URL+"/downloads")
	wait := func(name, state string) browser.Download {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			list, _ := k.List(ctx)
			for _, d := range list {
				if d.Name == name && d.State == state {
					return d
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		list, _ := k.List(ctx)
		t.Fatalf("%s not %s: %+v", name, state, list)
		return browser.Download{}
	}
	cdptest.Eval(t, r.conn, r.sid, `document.querySelector('a[href$=".pdf"]').click()`, nil)
	pdf := wait("report.pdf", browser.DownloadDone)
	if pdf.MIME != "application/pdf" || pdf.Size != int64(len(testsite.PDF)) || pdf.Executable {
		t.Fatalf("%+v", pdf)
	}
	if _, err := os.Stat(filepath.Join(r.chr.Downloads+".quarantine", bsid, pdf.ID)); err != nil {
		t.Fatal("not in the session's quarantine", err)
	}
	if _, err := os.Stat(filepath.Join(r.chr.Downloads, bsid, pdf.ID)); !os.IsNotExist(err) {
		t.Fatal("the browser's copy is still in its directory", err)
	}
	rc, _, err := k.Open(ctx, pdf.ID)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	_, _ = b.ReadFrom(rc)
	rc.Close()
	if !bytes.Equal(b.Bytes(), testsite.PDF) {
		t.Fatal("content")
	}
	cdptest.Eval(t, r.conn, r.sid, `document.querySelector('a[href$=".exe"]').click()`, nil)
	if exe := wait("setup.exe", browser.DownloadDone); !exe.Executable || exe.MIME != "application/octet-stream" {
		t.Fatalf("%+v", exe)
	}
	// Over the cap: cancelled and removed.
	k2 := browser.NewKeeper(r.conn, browser.DownloadOptions{Dir: r.chr.Downloads, MaxBytes: 20})
	defer k2.Close()
	k.Close()
	_ = k2.Start(ctx, bsid, r.tab)
	cdptest.Goto(t, r.conn, r.sid, ts.URL+"/downloads")
	in0 := browser.NewInput(r.conn, r.tab, browser.InputOptions{})
	px, py := cdptest.Center(t, r.conn, r.sid, `a[href$=".pdf"]`)
	for _, typ := range []string{"down", "up"} { // a real click: Chromium asks before a third scripted download
		_ = in0.Apply(ctx, proto.InputEvent{Kind: proto.InPointer, Type: typ, X: px, Y: py, Button: "left", Buttons: 1, ClickCount: 1})
	}
	deadline := time.Now().Add(15 * time.Second)
	var refused *browser.Download
	for refused == nil && time.Now().Before(deadline) {
		list, _ := k2.List(ctx)
		for i := range list {
			if list[i].State == browser.DownloadRefused {
				refused = &list[i]
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if refused == nil || refused.Reason != "too_large" {
		t.Fatal("cap not applied", refused)
	}
	time.Sleep(time.Second)
	if _, err := os.Stat(filepath.Join(r.chr.Downloads, bsid, refused.ID)); !os.IsNotExist(err) {
		t.Fatal("refused download left on disk")
	}
	// The file chooser never opens natively; the staged file goes in.
	if err := os.WriteFile(filepath.Join(r.chr.Uploads, "note.txt"), []byte("hello upload"), 0o644); err != nil {
		t.Fatal(err)
	}
	cdptest.Goto(t, r.conn, r.sid, ts.URL+"/upload")
	in := browser.NewInput(r.conn, r.tab, browser.InputOptions{})
	x, y := cdptest.Center(t, r.conn, r.sid, `input[type=file]`)
	for _, typ := range []string{"down", "up"} {
		_ = in.Apply(ctx, proto.InputEvent{Kind: proto.InPointer, Type: typ, X: x, Y: y, Button: "left", Buttons: 1, ClickCount: 1})
	}
	deadline = time.Now().Add(5 * time.Second)
	var fc *browser.FileChooser
	for fc == nil && time.Now().Before(deadline) {
		fc, _ = k2.Chooser(ctx)
		time.Sleep(50 * time.Millisecond)
	}
	if fc == nil || fc.Multiple || fc.Host != "127.0.0.1" {
		t.Fatal("no chooser", fc)
	}
	if err := k2.SetFiles(ctx, []string{"/uploads/note.txt"}); err != nil {
		t.Fatal(err)
	}
	cdptest.Eval(t, r.conn, r.sid, `document.querySelector('form').submit()`, nil)
	deadline = time.Now().Add(10 * time.Second)
	for len(ts.Site.Uploads()) == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if u := ts.Site.Uploads(); len(u) != 1 || u[0] != "note.txt:12" {
		t.Fatal(u)
	}
	mu.Lock()
	defer mu.Unlock()
	sort.Slice(events, func(i, j int) bool { return events[i].Started.Before(events[j].Started) })
	if len(events) < 4 {
		t.Fatal("progress events", len(events))
	}
}
