package browsertest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/egress"
	"github.com/kinginu/mado/internal/proto"
)

func TestFakes(t *testing.T) {
	ctx := context.Background()
	r := NewRuntime()
	if _, err := r.Start(ctx, "k", egress.Rules{Deny: []string{"x.com"}}); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.Status(ctx, "k"); st.State != proto.BrowserRunning {
		t.Fatal(st)
	}
	r.Stop(ctx, "k", true)
	if st, _ := r.Status(ctx, "k"); st.State != proto.BrowserStopped || len(r.Cleared) != 1 {
		t.Fatal(st)
	}

	c := NewCDP()
	c.Handle("Runtime.evaluate", func(string, json.RawMessage) (any, error) {
		return map[string]any{"result": map[string]any{"value": 2}}, nil
	})
	var out struct{ Result struct{ Value int } }
	if err := c.Call(ctx, "S", "Runtime.evaluate", map[string]any{"expression": "1+1"}, &out); err != nil || out.Result.Value != 2 {
		t.Fatal(out, err)
	}
	got := ""
	cancel := c.Subscribe("Page.loadEventFired", func(sid string, _ json.RawMessage) { got = sid })
	c.Emit("Page.loadEventFired", "S1", map[string]any{})
	cancel()
	c.Emit("Page.loadEventFired", "S2", map[string]any{})
	if got != "S1" {
		t.Fatal(got)
	}
	if sid, err := c.Attach(ctx, "T1"); err != nil || sid == "" {
		t.Fatal(sid, err)
	}
	c.Close()
	if err := c.Call(ctx, "", "Browser.getVersion", nil, nil); err == nil {
		t.Fatal("call after close")
	}

	p := &Page{URL: "https://shop.example/cart", Title: "Cart", Text: "hello world",
		Elements: []browser.Target{{Ref: "e1", Role: "button", Name: "Place order"}}}
	snap, _ := p.Snapshotter().Snapshot(ctx, browser.SnapshotOptions{})
	if snap.Refs != 1 {
		t.Fatal(snap)
	}
	tg, err := p.Snapshotter().Resolve(ctx, "e1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Snapshotter().Resolve(ctx, "e9"); err != browser.ErrStaleRef {
		t.Fatal(err)
	}
	info, _ := p.Actor().Click(ctx, tg)
	if info.Host != "shop.example" || p.Actions()[0] != "click e1" {
		t.Fatal(info, p.Actions())
	}
	rd, _ := p.Actor().Read(ctx, 0, 5)
	if rd.Text != "hello" || rd.NextOffset != 5 {
		t.Fatal(rd)
	}
	t.Log("docker:", DockerReady(""))
}
