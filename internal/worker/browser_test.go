package worker

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/proto"
)

// browserDaemon is a Daemon with only a hub connection, whose frames arrive on the
// returned channel.
func browserDaemon(t *testing.T) (*Daemon, chan proto.Frame) {
	t.Helper()
	got := make(chan proto.Frame, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		for {
			_, b, err := c.Read(context.Background())
			if err != nil {
				return
			}
			if f, err := proto.Decode(b); err == nil {
				got <- f
			}
		}
	}))
	t.Cleanup(srv.Close)
	c, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	return &Daemon{log: slog.Default(), hub: c}, got
}

func nextResult(t *testing.T, ch chan proto.Frame) *proto.BrowserResult {
	t.Helper()
	select {
	case f := <-ch:
		if r, ok := f.(*proto.BrowserResult); ok {
			return r
		}
		t.Fatalf("got %T", f)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout")
	}
	return nil
}

func TestBrowserFramesRouted(t *testing.T) {
	d, got := browserDaemon(t)
	ctx := context.Background()
	d.browserFrame(ctx, &proto.BrowserStart{RequestID: "r1", User: "alice"})
	if r := nextResult(t, got); r.RequestID != "r1" || r.Code != proto.BrowserNotConfigured {
		t.Fatal(r)
	}
	d.browser = newBrowserManager(d, BrowserConfig{Enabled: true, Users: []string{"alice"}}, browsertest.NewRuntime(), d.log)
	d.browser.dial = fakeDial
	d.browserFrame(ctx, &proto.BrowserAction{RequestID: "r2", User: "bob", Action: "click"})
	if r := nextResult(t, got); r.Code != proto.BrowserNotConfigured {
		t.Fatal(r)
	}
	d.browserFrame(ctx, &proto.BrowserAction{RequestID: "r3", User: "alice", BrowserSessionID: "b", Action: "click"})
	if r := nextResult(t, got); r.Code != proto.BrowserNotRunning {
		t.Fatal(r)
	}
	d.browserFrame(ctx, &proto.BrowserQuery{RequestID: "r4", User: "alice", Kind: "nonsense"})
	if r := nextResult(t, got); r.Code != proto.BrowserBadRequest {
		t.Fatal(r)
	}
	// A start (the fake runtime) answers ok and is followed by browser_status.
	d.browserFrame(ctx, &proto.BrowserStart{RequestID: "r5", User: "alice", BrowserSessionID: "b"})
	if r := nextResult(t, got); r.Code != proto.BrowserOK {
		t.Fatal(r)
	}
	select {
	case f := <-got:
		st, ok := f.(*proto.BrowserStatus)
		if !ok || len(st.Users) != 1 || st.Users[0].User != "alice" || st.Users[0].State != proto.BrowserRunning {
			t.Fatalf("%#v", f)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no status")
	}
	if k := UserKeyOf("alice"); len(k) != 16 || k == UserKeyOf("bob") {
		t.Fatal(k)
	}
}
