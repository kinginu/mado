package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fakeBrowser is a DevTools endpoint: /json/version and a WebSocket that answers a
// few scripted methods.
type fakeBrowser struct {
	srv   *httptest.Server
	mu    sync.Mutex
	conns []*websocket.Conn
}

func newFakeBrowser(t *testing.T) *fakeBrowser {
	t.Helper()
	fb := &fakeBrowser{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /json/version", func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "localhost" {
			http.Error(w, "host", http.StatusForbidden)
			return
		}
		fmt.Fprintf(w, `{"Browser":"Fake/1","webSocketDebuggerUrl":"ws://localhost/devtools/browser/abc"}`)
	})
	mux.HandleFunc("GET /devtools/browser/abc", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.SetReadLimit(16 << 20)
		fb.mu.Lock()
		fb.conns = append(fb.conns, c)
		fb.mu.Unlock()
		fb.serve(c)
	})
	mux.HandleFunc("GET /devtools/browser/hang", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(3 * time.Second)
	})
	fb.srv = httptest.NewServer(mux)
	t.Cleanup(fb.srv.Close)
	return fb
}

func (fb *fakeBrowser) dial(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", strings.TrimPrefix(fb.srv.URL, "http://"))
}

// dropAll closes the server side of every connection.
func (fb *fakeBrowser) dropAll() {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	for _, c := range fb.conns {
		c.CloseNow()
	}
}

func (fb *fakeBrowser) serve(c *websocket.Conn) {
	ctx := context.Background()
	var wmu sync.Mutex
	send := func(v any) {
		b, _ := json.Marshal(v)
		wmu.Lock()
		defer wmu.Unlock()
		_ = c.Write(ctx, websocket.MessageText, b)
	}
	for {
		_, b, err := c.Read(ctx)
		if err != nil {
			return
		}
		var m message
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		go func() {
			var p map[string]any
			_ = json.Unmarshal(m.Params, &p)
			switch m.Method {
			case "Echo":
				send(map[string]any{"id": m.ID, "sessionId": m.SessionID, "result": p})
			case "Slow":
				time.Sleep(300 * time.Millisecond)
				send(map[string]any{"id": m.ID, "result": map[string]any{}})
			case "Fail":
				send(map[string]any{"id": m.ID, "error": map[string]any{"code": -32000, "message": "nope"}})
			case "Flood":
				n := int(p["n"].(float64))
				for i := 0; i < n; i++ {
					send(map[string]any{"method": "Test.event", "sessionId": "S9", "params": map[string]any{"i": i}})
				}
				send(map[string]any{"id": m.ID, "result": map[string]any{}})
			case "Big":
				send(map[string]any{"id": m.ID, "result": map[string]any{"data": strings.Repeat("x", int(p["n"].(float64)))}})
			case "Target.attachToTarget":
				send(map[string]any{"id": m.ID, "result": map[string]any{"sessionId": "S-" + p["targetId"].(string)}})
			case "Target.getTargets":
				send(map[string]any{"id": m.ID, "result": map[string]any{"targetInfos": []map[string]any{{"targetId": "T1",
					"type": "page", "url": "about:blank"}}}})
			case "AutoAttach":
				send(map[string]any{"method": "Target.attachedToTarget", "params": map[string]any{"sessionId": "AUTO",
					"targetInfo": map[string]any{"targetId": "T7", "type": "page"}}})
				send(map[string]any{"id": m.ID, "result": map[string]any{}})
			case "Detach":
				send(map[string]any{"method": "Target.detachedFromTarget", "params": map[string]any{"sessionId": "AUTO"}})
				send(map[string]any{"id": m.ID, "result": map[string]any{}})
			default:
				send(map[string]any{"id": m.ID, "error": map[string]any{"code": -32601, "message": "unknown " + m.Method}})
			}
		}()
	}
}

func dialFake(t *testing.T, fb *fakeBrowser, opt Options) *Client {
	t.Helper()
	c, err := DialOptions(context.Background(), fb.dial, "", opt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestCDPCallsAndErrors(t *testing.T) {
	fb := newFakeBrowser(t)
	if p, err := BrowserPath(context.Background(), fb.dial); err != nil || p != "/devtools/browser/abc" {
		t.Fatal(p, err)
	}
	c := dialFake(t, fb, Options{})
	var r struct {
		A int `json:"a"`
	}
	if err := c.Call(context.Background(), "S1", "Echo", map[string]int{"a": 7}, &r); err != nil || r.A != 7 {
		t.Fatal(r, err)
	}
	var pe *Error
	if err := c.Call(context.Background(), "", "Fail", nil, nil); !errors.As(err, &pe) || pe.Message != "nope" {
		t.Fatal(err)
	}
	// Concurrent calls each get their own answer.
	var wg sync.WaitGroup
	var bad atomic.Int64
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var r struct{ A int }
			if err := c.Call(context.Background(), "", "Echo", map[string]int{"a": i}, &r); err != nil || r.A != i {
				bad.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if bad.Load() != 0 {
		t.Fatal("mixed answers", bad.Load())
	}
	// A call's own deadline does not hurt the connection.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	err := c.Call(ctx, "", "Slow", nil, nil)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if err := c.Call(context.Background(), "", "Echo", nil, nil); err != nil {
		t.Fatal("after a timeout:", err)
	}
	// The per-call default timeout applies without a deadline.
	c2 := dialFake(t, fb, Options{CallTimeout: 50 * time.Millisecond})
	if err := c2.Call(context.Background(), "", "Slow", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestCDPEventsSlowSubscriberNeverBlocks(t *testing.T) {
	fb := newFakeBrowser(t)
	c := dialFake(t, fb, Options{QueueDepth: 4})
	var got []int
	var mu sync.Mutex
	all := make(chan struct{})
	cancelFast := c.SubscribeQueue("Test.event", 1000, nil, func(sid string, p json.RawMessage) {
		var v struct{ I int }
		_ = json.Unmarshal(p, &v)
		mu.Lock()
		got = append(got, v.I)
		if len(got) == 500 {
			close(all)
		}
		mu.Unlock()
		if sid != "S9" {
			t.Error("session", sid)
		}
	})
	defer cancelFast()
	var slowDropped atomic.Int64
	release := make(chan struct{})
	cancelSlow := c.SubscribeQueue("Test.event", 4, &slowDropped, func(string, json.RawMessage) { <-release })
	start := time.Now()
	if err := c.Call(context.Background(), "", "Flood", map[string]int{"n": 500}, nil); err != nil {
		t.Fatal(err)
	}
	// The flood's answer came although one subscriber never returned.
	if time.Since(start) > 3*time.Second {
		t.Fatal("reader blocked")
	}
	select {
	case <-all:
	case <-time.After(5 * time.Second):
		t.Fatal("fast subscriber missed events")
	}
	mu.Lock()
	for i, v := range got {
		if v != i {
			t.Fatalf("out of order at %d: %d", i, v)
		}
	}
	mu.Unlock()
	if slowDropped.Load() < 400 || c.Dropped.Load() < 400 {
		t.Fatal("drops not counted", slowDropped.Load(), c.Dropped.Load())
	}
	close(release)
	cancelSlow()
	cancelSlow()
}

func TestCDPAttachSessionsAndTargets(t *testing.T) {
	fb := newFakeBrowser(t)
	c := dialFake(t, fb, Options{})
	ts, err := c.Targets(context.Background())
	if err != nil || len(ts) != 1 || ts[0].TargetID != "T1" {
		t.Fatal(ts, err)
	}
	s1, err := c.Attach(context.Background(), "T1")
	s2, _ := c.Attach(context.Background(), "T1")
	if err != nil || s1 != "S-T1" || s2 != s1 {
		t.Fatal(s1, s2, err)
	}
	// Auto-attached targets are known without a call; a detach forgets them.
	if err := c.Call(context.Background(), "", "AutoAttach", nil, nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := c.Attach(context.Background(), "T7"); s != "AUTO" || c.SessionOf("T7") != "AUTO" {
		t.Fatal(s)
	}
	if err := c.Call(context.Background(), "", "Detach", nil, nil); err != nil {
		t.Fatal(err)
	}
	if c.SessionOf("T7") != "" {
		t.Fatal("not forgotten")
	}
}

func TestCDPCloseAndLoss(t *testing.T) {
	fb := newFakeBrowser(t)
	c := dialFake(t, fb, Options{})
	// A call in flight when the browser goes away fails with ErrClosed.
	errc := make(chan error, 1)
	go func() { errc <- c.Call(context.Background(), "", "Slow", nil, nil) }()
	time.Sleep(50 * time.Millisecond)
	fb.dropAll()
	select {
	case err := <-errc:
		if !errors.Is(err, ErrClosed) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pending call not failed")
	}
	<-c.Done()
	if !errors.Is(c.Err(), ErrClosed) {
		t.Fatal(c.Err())
	}
	if err := c.Call(context.Background(), "", "Echo", nil, nil); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	// A clean close.
	c2 := dialFake(t, fb, Options{})
	if err := c2.Close(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(c2.Call(context.Background(), "", "Echo", nil, nil), ErrClosed) {
		t.Fatal("call after close")
	}
	// The subscription of a closed connection is a no-op.
	c2.Subscribe("X", func(string, json.RawMessage) {})()
}

func TestCDPLimitsAndHandshake(t *testing.T) {
	fb := newFakeBrowser(t)
	// An answer over the read limit ends the connection instead of growing memory.
	c := dialFake(t, fb, Options{ReadLimit: 1 << 10})
	if err := c.Call(context.Background(), "", "Big", map[string]int{"n": 4 << 10}, nil); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	c2 := dialFake(t, fb, Options{WriteLimit: 1 << 10})
	if err := c2.Call(context.Background(), "", "Echo", map[string]string{"s": strings.Repeat("y", 2<<10)}, nil); err == nil ||
		errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	if err := c2.Call(context.Background(), "", "Echo", nil, nil); err != nil {
		t.Fatal("a refused write closed the connection:", err)
	}
	start := time.Now()
	_, err := DialOptions(context.Background(), fb.dial, "/devtools/browser/hang", Options{HandshakeTimeout: 200 * time.Millisecond})
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatal("handshake not bounded", err, time.Since(start))
	}
	if _, err := Dial(context.Background(), fb.dial, "/elsewhere"); err == nil {
		t.Fatal("bad path accepted")
	}
}
