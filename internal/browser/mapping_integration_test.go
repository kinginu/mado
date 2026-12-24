package browser_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/cdp/cdptest"
	"github.com/kinginu/mado/internal/proto"
)

// The live view's coordinate mapping against a real Chromium (DESIGN §36.25): the
// target is found by its colour in the screencast JPEG, mapped with
// MediaHeader.ViewportPoint (the Go mirror of ui/browser/geom.js pageOf), and clicked
// through the input sink; the page must report the click on that element. Several cast
// sizes, a small target and a scrolled page; skipped without Docker.
const mappingPage = `<!doctype html><title>Map</title><body style="margin:0;background:#fff">
<div style="height:4000px;position:relative">
<div id="red" style="position:absolute;left:40px;top:30px;width:60px;height:40px;background:#f00"></div>
<div id="green" style="position:absolute;left:1180px;top:580px;width:60px;height:40px;background:#0f0"></div>
<div id="blue" style="position:absolute;left:620px;top:300px;width:20px;height:20px;background:#00f"></div>
<div id="magenta" style="position:absolute;left:300px;top:1800px;width:40px;height:30px;background:#f0f"></div>
</div>
<script>window.clicks = []; document.addEventListener('click', e => clicks.push(e.target.id));</script>`

type colour struct {
	id      string
	r, g, b bool // which channels are high
}

// centre finds the bounding box of the pixels of a pure colour and returns its centre
// in image pixels.
func centre(img image.Image, c colour) (float64, float64, bool) {
	b := img.Bounds()
	minX, minY, maxX, maxY := b.Max.X, b.Max.Y, -1, -1
	hi := func(v uint32, want bool) bool {
		v >>= 8
		if want {
			return v > 180
		}
		return v < 80
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			if hi(r, c.r) && hi(g, c.g) && hi(bl, c.b) {
				minX, minY, maxX, maxY = min(minX, x), min(minY, y), max(maxX, x), max(maxY, y)
			}
		}
	}
	if maxX < 0 {
		return 0, 0, false
	}
	return float64(minX+maxX+1) / 2, float64(minY+maxY+1) / 2, true
}

func TestLiveMappingRealBrowser(t *testing.T) {
	rt := openReal(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, mappingPage)
	}))
	defer srv.Close()
	ctx := context.Background()
	cdptest.Goto(t, rt.conn, rt.sid, srv.URL+"/")
	in := browser.NewInput(rt.conn, rt.tab, browser.InputOptions{Control: func() string { return proto.ControlHuman }})
	cast := browser.NewCast(rt.conn, rt.tab)

	var mu sync.Mutex
	var last proto.MediaHeader
	var lastJPG []byte
	got := make(chan struct{}, 1)
	onFrame := func(h proto.MediaHeader, jpg []byte) {
		if len(jpg) == 0 {
			return
		}
		mu.Lock()
		last, lastJPG = h, jpg
		mu.Unlock()
		select {
		case got <- struct{}{}:
		default:
		}
	}
	frame := func(maxW int) (proto.MediaHeader, image.Image) {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			select {
			case <-got:
			case <-deadline:
				t.Fatalf("no frame at max width %d", maxW)
			}
			mu.Lock()
			h, jpg := last, lastJPG
			mu.Unlock()
			if h.Width > maxW {
				continue // a frame of the previous size
			}
			img, err := jpeg.Decode(bytes.NewReader(jpg))
			if err != nil {
				t.Fatal(err)
			}
			return h, img
		}
	}
	click := func(x, y float64) {
		t.Helper()
		for _, typ := range []string{"move", "down", "up"} {
			ev := proto.InputEvent{Kind: proto.InPointer, Type: typ, X: x, Y: y, Button: "left", Buttons: 1, ClickCount: 1}
			if typ == "move" {
				ev.Button, ev.Buttons = "", 0
			}
			if err := in.Apply(ctx, ev); err != nil {
				t.Fatalf("%s at %.1f,%.1f: %v", typ, x, y, err)
			}
		}
	}
	lastClick := func() string {
		var id string
		cdptest.Eval(t, rt.conn, rt.sid, `clicks.length ? clicks[clicks.length-1] : ""`, &id)
		return id
	}

	targets := []colour{{"red", true, false, false}, {"green", false, true, false}, {"blue", false, false, true}}
	for _, maxW := range []int{1280, 800, 480} {
		maxH := maxW * 800 / 1280
		_ = cast.Stop(ctx)
		if err := cast.Start(ctx, browser.CastOptions{MaxWidth: maxW, MaxHeight: maxH, Quality: 90}, onFrame); err != nil {
			t.Fatal(err)
		}
		h, img := frame(maxW)
		t.Logf("max %d: frame %dx%d, viewport %.0fx%.0f, ot %.0f, ps %.2f, scroll %.0f,%.0f", maxW, h.Width, h.Height,
			h.DeviceWidth, h.DeviceHeight, h.OffsetTop, h.PageScale, h.ScrollX, h.ScrollY)
		for _, c := range targets {
			ix, iy, ok := centre(img, c)
			if !ok {
				t.Fatalf("max %d: %s not in the frame", maxW, c.id)
			}
			x, y := h.ViewportPoint(ix, iy)
			click(x, y)
			if id := lastClick(); id != c.id {
				t.Errorf("max %d: image %.1f,%.1f -> page %.1f,%.1f clicked %q, want %q", maxW, ix, iy, x, y, id, c.id)
			}
		}
	}

	// A scrolled page: the scroll offsets travel in the header and must not enter.
	cdptest.Eval(t, rt.conn, rt.sid, `window.scrollTo(0, 1600), window.scrollY`, nil)
	time.Sleep(300 * time.Millisecond)
	_ = cast.Stop(ctx)
	if err := cast.Start(ctx, browser.CastOptions{MaxWidth: 800, MaxHeight: 500, Quality: 90}, onFrame); err != nil {
		t.Fatal(err)
	}
	var h proto.MediaHeader
	var img image.Image
	for i := 0; i < 20; i++ {
		if h, img = frame(800); h.ScrollY > 0 {
			break
		}
	}
	if h.ScrollY == 0 {
		t.Fatalf("the header never showed the scroll offset")
	}
	ix, iy, ok := centre(img, colour{"magenta", true, false, true})
	if !ok {
		t.Fatal("magenta not in the scrolled frame")
	}
	x, y := h.ViewportPoint(ix, iy)
	click(x, y)
	if id := lastClick(); id != "magenta" {
		t.Errorf("scrolled (sy %.0f): page %.1f,%.1f clicked %q, want magenta", h.ScrollY, x, y, id)
	}
	_ = cast.Stop(ctx)
}
