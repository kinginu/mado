package worker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/testsite"
	"github.com/kinginu/mado/internal/proto"
)

func siteManager(t *testing.T) (*browserManager, *browserInstance, *testsite.Servers, string) {
	t.Helper()
	site := testsite.Start()
	t.Cleanup(site.Close)
	base := strings.Replace(site.URL, "127.0.0.1", "localhost", 1)
	sb := browsertest.NewSiteBrowser(base)
	m, in := actionManager(t, sb.Snapshotter(), sb.Actor(), fakeDownloads{})
	return m, in, site, base
}

func (m *browserManager) isRunning(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running[id] != nil
}

func runAction(m *browserManager, in *browserInstance, id, action string, args any) <-chan *proto.BrowserResult {
	b, _ := json.Marshal(args)
	ch := make(chan *proto.BrowserResult, 1)
	go func() {
		ch <- m.action(context.Background(), in, &proto.BrowserAction{RequestID: id, User: "alice", BrowserSessionID: "b1", Action: action, Args: b})
	}()
	return ch
}

func answer(t *testing.T, ch <-chan *proto.BrowserResult) *proto.BrowserResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("the action did not return")
		return nil
	}
}

// A cancel that arrives before the dispatch drops the action: the site never sees it.
func TestBrowserCancelBeforeDispatch(t *testing.T) {
	m, in, site, base := siteManager(t)
	if r := doAction(m, in, "open", map[string]string{"url": base + "/shop/checkout"}); !r.OK {
		t.Fatalf("open: %+v", r)
	}
	gated, release := make(chan struct{}), make(chan struct{})
	m.gateFn = func(context.Context, *browserInstance, browser.Action, *browser.Target, browser.PageContext, *proto.BrowserApproved, string) *proto.BrowserResult {
		close(gated)
		<-release
		return nil // cleared, but the asker gave up meanwhile
	}
	ch := runAction(m, in, "r-click", "click", map[string]string{"ref": "e2"})
	<-gated
	m.cancelAction("r-click")
	close(release)
	if r := answer(t, ch); r.OK || r.Code != proto.BrowserCancelled {
		t.Fatalf("%+v", r)
	}
	if n := len(site.Site.Orders()); n != 0 {
		t.Fatalf("%d orders after a cancelled click", n)
	}
	// Another request's cancel, or one after the end, does nothing.
	m.gateFn = nil
	m.cancelAction("r-click")
	permissiveGate(m)
	if r := doAction(m, in, "snapshot", map[string]any{}); !r.OK {
		t.Fatalf("%+v", r)
	}
}

// A cancel during a wait ends it at once with the real outcome, not a timeout.
func TestBrowserCancelDuringWait(t *testing.T) {
	m, in, _, base := siteManager(t)
	permissiveGate(m)
	if r := doAction(m, in, "open", map[string]string{"url": base + "/shop"}); !r.OK {
		t.Fatalf("open: %+v", r)
	}
	start := time.Now()
	ch := runAction(m, in, "r-wait", "wait", map[string]int{"ms": 8000})
	waitUntil(t, "the wait running", 5*time.Second, func() bool { return m.isRunning("r-wait") })
	m.cancelAction("r-wait")
	r := answer(t, ch)
	if r.OK || r.Code != proto.BrowserCancelled || time.Since(start) > 4*time.Second {
		t.Fatalf("%+v after %v", r, time.Since(start))
	}
}
