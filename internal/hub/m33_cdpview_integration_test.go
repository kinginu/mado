package hub

import (
	"bytes"
	"context"
	"image"
	_ "image/jpeg"
	"sort"
	"testing"
	"time"

	"github.com/coder/websocket"

	brw "github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/cdp/cdptest"
	"github.com/kinginu/mado/internal/browser/media"
	"github.com/kinginu/mado/internal/proto"
)

// The full relay against a real Chromium (skipped without Docker): the worker side
// (a stand-in made of the real Cast, Input and media.Sender on the fake worker's
// connection) -> the hub's fan-out -> a live WebSocket client, and the client's
// input back to the page. It measures input-to-frame latency on loopback.
func TestLiveRelayRealBrowser(t *testing.T) {
	r := newLiveRig(t)
	x := r.x
	chr := cdptest.Start(t)
	conn := chr.Connect(t)
	ctx := context.Background()
	ts, _ := conn.Targets(ctx)
	var tab brw.Tab
	for _, tg := range ts {
		if tg.Type == "page" {
			tab = brw.Tab{ID: tg.TargetID}
			break
		}
	}
	sid, err := conn.Attach(ctx, tab.ID)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Call(ctx, sid, "Runtime.enable", nil, nil)
	site := cdptest.Site(t)
	cdptest.Goto(t, conn, sid, site+"/button")

	// The worker side.
	sender := media.NewSender(media.ConnWriter(func() *websocket.Conn { return x.fw.c }), nil)
	wctx, wcancel := context.WithCancel(ctx)
	defer wcancel()
	go sender.Run(wctx)
	cast := brw.NewCast(conn, tab)
	in := brw.NewInput(conn, tab, brw.InputOptions{})
	go func() {
		for {
			select {
			case <-wctx.Done():
				return
			case f := <-x.fw.ch:
				switch m := f.(type) {
				case *proto.BrowserCast:
					if !m.On {
						_ = cast.Stop(ctx)
						continue
					}
					running := cast.Running()
					_ = cast.Start(ctx, brw.CastOptions{MaxWidth: m.MaxWidth, MaxHeight: m.MaxHeight, Quality: m.Quality},
						func(h proto.MediaHeader, jpg []byte) {
							h.BrowserSessionID = m.BrowserSessionID
							done := make(chan struct{})
							sender.Offer(h, jpg, func() { close(done) })
							<-done
						})
					if running {
						go cast.Refresh()
					}
				case *proto.BrowserInput:
					for _, ev := range m.Events {
						_ = in.Apply(ctx, ev)
					}
				}
			}
		}
	}()
	defer cast.Stop(ctx)

	v, _ := r.dial(t, x.c)
	liveText(t, v, "hello")
	liveSend(t, v, map[string]any{"t": "hello", "w": 1280, "h": 800, "dpr": 1})
	type msg struct {
		at  time.Time
		h   proto.MediaHeader
		jpg []byte
	}
	frames := make(chan msg, 256)
	texts := make(chan []byte, 64)
	go func() {
		for {
			typ, b, err := v.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageText {
				texts <- b
				continue
			}
			_, h, p, err := proto.DecodeMedia(b)
			if err == nil {
				frames <- msg{time.Now(), h, append([]byte(nil), p...)}
			}
		}
	}()
	var first msg
	for first.jpg == nil {
		select {
		case m := <-frames:
			if len(m.jpg) > 0 {
				first = m
			}
		case <-time.After(10 * time.Second):
			t.Fatal("no frame through the hub")
		}
	}
	if _, f, err := image.Decode(bytes.NewReader(first.jpg)); err != nil || f != "jpeg" || first.h.BrowserSessionID != r.bsid {
		t.Fatal(f, err, first.h)
	}
	// The person takes control; input goes up the same socket.
	if err := x.h.br.store.SetControl(r.sub, r.bsid, proto.ControlHuman); err != nil {
		t.Fatal(err)
	}
	bx, by := cdptest.Center(t, conn, sid, "#b")
	quiet := func() {
		for {
			select {
			case <-frames:
			case <-time.After(250 * time.Millisecond):
				return
			}
		}
	}
	const clicks = 50
	var lat []time.Duration
	for i := 0; i < clicks; i++ {
		quiet()
		start := time.Now()
		liveSend(t, v, map[string]any{"t": "input", "events": []map[string]any{
			{"k": "pointer", "type": "down", "x": bx, "y": by, "button": "left", "buttons": 1, "click_count": 1},
			{"k": "pointer", "type": "up", "x": bx, "y": by, "button": "left", "click_count": 1}}})
		for {
			select {
			case m := <-frames:
				if len(m.jpg) == 0 {
					continue
				}
				lat = append(lat, m.at.Sub(start))
			case <-time.After(5 * time.Second):
				t.Fatalf("click %d: no changed frame", i)
			}
			break
		}
	}
	cdptest.WaitFor(t, conn, sid, `clicks === 50`, 5*time.Second)
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	t.Logf("input to changed frame over %d clicks on loopback: median %v, p95 %v, min %v, max %v", len(lat),
		lat[len(lat)/2].Round(100*time.Microsecond), lat[len(lat)*95/100].Round(100*time.Microsecond),
		lat[0].Round(100*time.Microsecond), lat[len(lat)-1].Round(100*time.Microsecond))
	// Japanese text from the client reaches a field.
	cdptest.Goto(t, conn, sid, site+"/fields")
	fx, fy := cdptest.Center(t, conn, sid, "#react")
	liveSend(t, v, map[string]any{"t": "input", "events": []map[string]any{
		{"k": "pointer", "type": "down", "x": fx, "y": fy, "button": "left", "buttons": 1, "click_count": 1},
		{"k": "pointer", "type": "up", "x": fx, "y": fy, "button": "left", "click_count": 1},
		{"k": "text", "text": "予約を確定する"}}})
	cdptest.WaitFor(t, conn, sid, `st.react === '予約を確定する'`, 5*time.Second)
	// A viewer who is not the owner is refused.
	if _, st := r.dial(t, x.loginAs(t, "intruder", false)); st != 404 {
		t.Fatalf("non-owner: %d", st)
	}
	// The cast stops when the last viewer leaves.
	v.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(5 * time.Second)
	for cast.Running() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if cast.Running() {
		t.Fatal("cast still running without viewers")
	}
}
