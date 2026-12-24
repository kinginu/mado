package browser_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"net/url"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/egress"
)

// Every tab of the real image has the fixed viewport, and a screenshot and an
// approval crop are cut from that viewport (the window is taller than the X screen:
// its bottom rows must still be painted).
func TestRuntimeViewport(t *testing.T) {
	_, ep, _ := browsertest.StartBrowser(t, egress.Rules{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn, err := cdp.Dial(ctx, ep.Dial, ep.WSPath)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	page := "data:text/html," + url.PathEscape(`<body style="margin:0;background:#f00"><button id="b" style="position:fixed;left:600px;bottom:4px">Go</button>`)
	ts, err := conn.Targets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var first string
	for _, x := range ts {
		if x.Type == "page" {
			first = x.TargetID
			break
		}
	}
	second, err := cdp.CreateTarget(ctx, conn, "about:blank")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{first, second} {
		sid, err := conn.Attach(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := cdp.Navigate(ctx, conn, sid, page); err != nil {
			t.Fatal(err)
		}
		var v struct{ W, H int }
		if err := cdp.Evaluate(ctx, conn, sid, `({W: innerWidth, H: innerHeight})`, &v); err != nil {
			t.Fatal(err)
		}
		if v.W != browser.ViewportWidth || v.H != browser.ViewportHeight {
			t.Fatalf("tab %s viewport %dx%d", id, v.W, v.H)
		}
		lv, err := cdp.LayoutMetrics(ctx, conn, sid)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("layout viewport %+v", lv)
		var shot struct{ Data string }
		if err := conn.Call(ctx, sid, "Page.captureScreenshot", map[string]any{"format": "png"}, &shot); err != nil {
			t.Fatal(err)
		}
		b, _ := base64.StdEncoding.DecodeString(shot.Data)
		img, err := png.Decode(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		if s := img.Bounds().Size(); s != (image.Point{browser.ViewportWidth, browser.ViewportHeight}) {
			t.Fatalf("screenshot %v", s)
		}
		if r, g, _, _ := img.At(10, browser.ViewportHeight-2).RGBA(); r>>8 < 200 || g>>8 > 60 {
			t.Fatalf("the bottom row is not painted: %d %d", r>>8, g>>8)
		}
	}
	// The live view's screencast: the whole viewport, painted to the bottom.
	sid, _ := conn.Attach(ctx, second)
	frames := make(chan json.RawMessage, 4)
	unsub := conn.Subscribe("Page.screencastFrame", func(s string, p json.RawMessage) {
		if s == sid {
			select {
			case frames <- p:
			default:
			}
		}
	})
	defer unsub()
	if err := conn.Call(ctx, sid, "Page.startScreencast", map[string]any{"format": "jpeg", "quality": 90, "maxWidth": 1280, "maxHeight": 800}, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case raw := <-frames:
		var f struct {
			Data     string
			Metadata struct{ DeviceWidth, DeviceHeight float64 }
		}
		_ = json.Unmarshal(raw, &f)
		b, _ := base64.StdEncoding.DecodeString(f.Data)
		img, err := jpeg.Decode(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		if f.Metadata.DeviceWidth != browser.ViewportWidth || f.Metadata.DeviceHeight != browser.ViewportHeight ||
			img.Bounds().Dx() != browser.ViewportWidth || img.Bounds().Dy() != browser.ViewportHeight {
			t.Fatalf("screencast %+v %v", f.Metadata, img.Bounds())
		}
		if r, g, _, _ := img.At(10, browser.ViewportHeight-2).RGBA(); r>>8 < 200 || g>>8 > 60 {
			t.Fatalf("the screencast's bottom row is not painted: %d %d", r>>8, g>>8)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no screencast frame")
	}
	_ = conn.Call(ctx, sid, "Page.stopScreencast", nil, nil)

	// The approval crop of an element at the viewport's bottom edge.
	tab := browser.Tab{ID: second}
	browser.ConfigureProvider(conn, second, browser.ProviderOptions{})
	snap, act := browser.NewSnapshotter(conn, tab, ""), browser.NewActor(conn, tab, "")
	s, err := snap.Snapshot(ctx, browser.SnapshotOptions{InteractiveOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	tg, err := snap.Resolve(ctx, refOf(t, s.Text, "button", "Go"))
	if err != nil {
		t.Fatal(err)
	}
	if tg.Box.Y+tg.Box.H > browser.ViewportHeight || tg.Box.Y < browser.ViewportHeight-60 {
		t.Fatalf("box %+v", tg.Box)
	}
	crop, err := act.Crop(ctx, tg)
	if err != nil || len(crop) == 0 {
		t.Fatalf("crop: %v", err)
	}
}
