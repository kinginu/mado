package worker

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/shim"
	"github.com/kinginu/mado/internal/toolname"
)

// fakeHub accepts worker connections and hands each one to the test.
type fakeHubConn struct {
	c  *websocket.Conn
	in chan proto.Frame
}

func newFakeHub(t *testing.T) (string, chan *fakeHubConn) {
	conns := make(chan *fakeHubConn, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		fc := &fakeHubConn{c: c, in: make(chan proto.Frame, 64)}
		conns <- fc
		defer close(fc.in)
		for {
			_, b, err := c.Read(context.Background())
			if err != nil {
				return
			}
			if f, err := proto.Decode(b); err == nil {
				fc.in <- f
			}
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http"), conns
}

func (fc *fakeHubConn) toolCall(t *testing.T, id string) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case f := <-fc.in:
			if m, ok := f.(*proto.ToolCall); ok && m.CallID == id {
				return
			}
		case <-timeout:
			t.Fatalf("hub did not get tool call %s", id)
		}
	}
}

// A tool call forwarded to the hub is answered by the daemon as soon as that hub
// connection ends; calls answered before the drop are left alone.
func TestToolCallFailsWhenHubConnectionDrops(t *testing.T) {
	base := ""
	if fi, err := os.Stat("/tmp"); err == nil && fi.IsDir() {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, "mw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	url, conns := newFakeHub(t)
	sid := proto.NewID()
	ln, err := net.Listen("unix", shim.SockPath(dir, sid))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	d := &Daemon{cfg: &Config{HubURL: url, MachineName: "m", RuntimeDir: dir, SpoolDir: t.TempDir()},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)), tmux: Tmux{Bin: "/bin/false"},
		sessions: map[string]*session{}, starting: map[string]bool{}, calls: map[callKey]fwdCall{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan struct{}, 4)
	connect := func() *fakeHubConn {
		go func() { d.connectOnce(ctx); ended <- struct{}{} }()
		select {
		case fc := <-conns:
			return fc
		case <-time.After(5 * time.Second):
			t.Fatal("daemon did not connect")
			return nil
		}
	}

	hub := connect()
	c, err := ln.Accept() // discover attaches to the shim socket
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	sh := proto.NewLineConn(c)
	var hello proto.Local
	if sh.Read(&hello); hello.Role != "daemon" {
		t.Fatalf("hello %+v", hello)
	}
	results := make(chan proto.Local, 8)
	go func() {
		for {
			var m proto.Local
			if sh.Read(&m) != nil {
				return
			}
			if m.T == proto.LToolResult {
				results <- m
			}
		}
	}()
	result := func(what string) proto.Local {
		t.Helper()
		select {
		case m := <-results:
			return m
		case <-time.After(5 * time.Second):
			t.Fatalf("no tool result: %s", what)
			return proto.Local{}
		}
	}

	sh.Write(proto.Local{T: proto.LToolCall, CallID: "c1", ToolName: toolname.RecordAdd, Input: []byte(`{}`)})
	hub.toolCall(t, "c1")
	sh.Write(proto.Local{T: proto.LToolCall, CallID: "c2", ToolName: toolname.WebSearch, Input: []byte(`{}`)})
	hub.toolCall(t, "c2")
	b, _ := proto.Encode(&proto.ToolResult{SessionID: sid, CallID: "c2", Content: "ok"})
	if err := hub.c.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
	if m := result("c2"); m.CallID != "c2" || m.Text != "ok" || m.IsError {
		t.Fatalf("c2 %+v", m)
	}

	start := time.Now()
	hub.c.CloseNow()
	m := result("c1 after the drop")
	if m.CallID != "c1" || !m.IsError || m.Text != ErrHubLost || time.Since(start) > 5*time.Second {
		t.Fatalf("c1 %+v after %s", m, time.Since(start))
	}
	<-ended
	select {
	case m := <-results:
		t.Fatalf("unexpected result %+v", m)
	case <-time.After(300 * time.Millisecond):
	}

	// After a reconnect a late answer is passed on (the shim ignores it) and new calls work.
	hub = connect()
	b, _ = proto.Encode(&proto.ToolResult{SessionID: sid, CallID: "c1", Content: "late"})
	hub.c.Write(ctx, websocket.MessageText, b)
	if m := result("late c1"); m.Text != "late" {
		t.Fatalf("late %+v", m)
	}
	sh.Write(proto.Local{T: proto.LToolCall, CallID: "c3", ToolName: toolname.WebSearch, Input: []byte(`{}`)})
	hub.toolCall(t, "c3")
	d.callsMu.Lock()
	n := len(d.calls)
	d.callsMu.Unlock()
	if n != 1 {
		t.Fatalf("pending calls %d, want 1", n)
	}
	// The shim going away forgets its calls without answering anyone.
	c.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		d.callsMu.Lock()
		n = len(d.calls)
		d.callsMu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pending calls %d after the shim left", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-ended
}
