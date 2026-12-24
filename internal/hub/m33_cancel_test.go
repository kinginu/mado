package hub

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
)

// stalled is the next frame the fake worker passed on, which must be of type T.
func stalled[T proto.Frame](t *testing.T, b *bt) T {
	t.Helper()
	select {
	case fr := <-b.bw.ch:
		m, ok := fr.(T)
		if !ok {
			t.Fatalf("frame %T", fr)
		}
		return m
	case <-time.After(5 * time.Second):
		var zero T
		t.Fatalf("no %T", zero)
		return zero
	}
}

func (b *bt) callCtx(ctx context.Context, name string, input any) (string, error) {
	s, _ := b.store.Session(b.sid)
	in, _ := json.Marshal(input)
	o := b.h.toolsFor(b.h.sessionToolCtx(s))
	r, err := approvalGate{h: b.h, sessionID: s.ID, owner: s.OwnerSub, inner: o}.Run(ctx, name, in)
	return r.Text, err
}

// The asker giving up sends browser_cancel for that request and returns the worker's
// own answer; a worker without the capability gets no frame.
func TestBrowserCancelReachesTheWorker(t *testing.T) {
	b := newBrowserTest(t)
	b.mustCall(t, toolBrowserOpen, map[string]any{"url": b.base + "/shop"})
	b.bw.mu.Lock()
	b.bw.stall = "wait"
	b.bw.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	type out struct {
		text string
		err  error
	}
	done := make(chan out, 1)
	go func() {
		text, err := b.callCtx(ctx, toolBrowserAct, map[string]any{"do": "wait", "ms": 1000})
		done <- out{text, err}
	}()
	act := stalled[*proto.BrowserAction](t, b)
	cancel()
	c := stalled[*proto.BrowserCancel](t, b)
	if c.RequestID != act.RequestID || c.BrowserSessionID != act.BrowserSessionID || c.User != act.User {
		t.Fatalf("cancel %+v for %+v", c, act)
	}
	b.bw.send(&proto.BrowserResult{RequestID: act.RequestID, Code: proto.BrowserCancelled, Message: "cancelled before it ran"})
	o := <-done
	if o.err == nil || !strings.Contains(o.err.Error(), "cancelled before it ran") {
		t.Fatalf("%q %v", o.text, o.err)
	}

	// An old worker: the call ends without a frame.
	b.h.mu.Lock()
	wc := b.h.workers[b.mID]
	wc.caps = slices.DeleteFunc(slices.Clone(wc.caps), func(c string) bool { return c == proto.CapBrowserCancel })
	b.h.mu.Unlock()
	ctx, cancel = context.WithCancel(context.Background())
	go func() {
		text, err := b.callCtx(ctx, toolBrowserAct, map[string]any{"do": "wait", "ms": 1000})
		done <- out{text, err}
	}()
	stalled[*proto.BrowserAction](t, b)
	cancel()
	<-done
	select {
	case fr := <-b.bw.ch:
		t.Fatalf("an old worker got %T", fr)
	case <-time.After(300 * time.Millisecond):
	}
}

// Interrupt rejects the chat's pending browser card: the browser is unpaused and an
// approval that arrives afterwards runs nothing.
func TestBrowserStopRejectsThePendingCard(t *testing.T) {
	b := newBrowserTest(t)
	b.mustCall(t, toolBrowserOpen, map[string]any{"url": b.base + "/shop/checkout"})
	if r, err := b.call(t, toolBrowserAct, map[string]any{"do": "click", "ref": "e2"}); err != nil || !strings.Contains(r.Text, "has NOT run") {
		t.Fatal(r, err)
	}
	a := b.pendingCard(t)
	if st := b.do(t, "POST", "/api/sessions/"+b.sid+"/interrupt", nil, nil); st != 200 {
		t.Fatal(st)
	}
	b.waitApproval(t, a.ID, apRejected)
	waitFor(t, func() bool { return b.live(t).Control == proto.ControlAgent })
	if st := b.do(t, "POST", "/api/approvals/"+a.ID, map[string]any{"decision": "approve"}, nil); st != 409 {
		t.Fatal("a late approval was accepted", st)
	}
	time.Sleep(200 * time.Millisecond)
	if n := len(b.site.Site.Orders()); n != 0 || b.bw.count("action click") != 1 {
		t.Fatalf("orders %d, clicks sent %d", n, b.bw.count("action click"))
	}
}

// Stop cancels a session's relayed tool call in progress (a Claude Code session's
// call through the mado MCP server).
func TestStopCancelsRelayedCalls(t *testing.T) {
	var c sessionCalls
	ctx, done := c.track(context.Background(), "s1")
	other, done2 := c.track(context.Background(), "s2")
	defer done2()
	if n := c.cancel("s1"); n != 1 || ctx.Err() != context.Canceled || other.Err() != nil {
		t.Fatal(n, ctx.Err(), other.Err())
	}
	done()
	if n := c.cancel("s1"); n != 0 {
		t.Fatal(n)
	}
}
