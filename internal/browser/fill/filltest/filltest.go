// Package filltest holds test-only stand-ins for the runtime image and the CDP client: a
// development Chromium container (DevTools on loopback) and a minimal cdp.Conn.
package filltest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kinginu/mado/internal/browser/cdp"
)

// Image is the development Chromium image built from testdata/Dockerfile.
const Image = "mado-muse-fill-chromium:dev"

// Browser is one running development Chromium.
type Browser struct {
	Name string // the container
	Port int
	Conn *Conn
}

// Ready says why the integration tests cannot run ("" = they can): Docker and the image.
func Ready() string {
	if _, err := exec.LookPath("docker"); err != nil {
		return "docker not found"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, "docker", "version").Run(); err != nil {
		return "docker daemon not reachable"
	}
	if err := exec.CommandContext(ctx, "docker", "image", "inspect", Image).Run(); err != nil {
		_, file, _, _ := runtime.Caller(0)
		return "image " + Image + " missing: docker build -t " + Image + " " + filepath.Join(filepath.Dir(file), "..", "testdata")
	}
	return ""
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// Start runs a container (host network, DevTools bound to 127.0.0.1) and connects.
func Start() (*Browser, error) {
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	var rb [4]byte
	_, _ = rand.Read(rb[:])
	name := "mado-muse-fill-" + hex.EncodeToString(rb[:])
	out, err := exec.Command("docker", "run", "-d", "--rm", "--name", name, "--network", "host", "--shm-size", "512m",
		Image, fmt.Sprintf("--remote-debugging-port=%d", port), "about:blank").CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("docker run: %v: %s", err, out)
	}
	b := &Browser{Name: name, Port: port}
	deadline := time.Now().Add(30 * time.Second)
	var ws string
	for {
		ws, err = wsURL(port)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			b.Stop()
			return nil, fmt.Errorf("chromium did not answer: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	c, err := Dial(context.Background(), ws)
	if err != nil {
		b.Stop()
		return nil, err
	}
	b.Conn = c
	return b, nil
}

func wsURL(port int) (string, error) {
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/json/version", port))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var v struct {
		WS string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil || v.WS == "" {
		return "", errors.New("no webSocketDebuggerUrl")
	}
	return v.WS, nil
}

// Stop closes the connection and removes the container.
func (b *Browser) Stop() {
	if b.Conn != nil {
		b.Conn.Close()
	}
	_ = exec.Command("docker", "rm", "-f", b.Name).Run()
}

// Tab is a page target with an attached session.
type Tab struct {
	ID, Session string
	b           *Browser
}

// NewTab opens about:blank in a new target and attaches to it.
func (b *Browser) NewTab(t testing.TB) *Tab {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var r struct {
		TargetID string `json:"targetId"`
	}
	if err := b.Conn.Call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &r); err != nil {
		t.Fatal(err)
	}
	s, err := b.Conn.Attach(ctx, r.TargetID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"Page.enable", "Runtime.enable"} {
		if err := b.Conn.Call(ctx, s, m, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	tab := &Tab{ID: r.TargetID, Session: s, b: b}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = b.Conn.Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": tab.ID}, nil)
	})
	return tab
}

// Go navigates and waits until the document (and its frames) finished loading.
func (tab *Tab) Go(t testing.TB, url string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := tab.b.Conn.Call(ctx, tab.Session, "Page.navigate", map[string]any{"url": url}, nil); err != nil {
		t.Fatal(err)
	}
	tab.WaitLoaded(t)
}

// WaitLoaded waits for readyState complete on a document whose URL is not about:blank.
func (tab *Tab) WaitLoaded(t testing.TB) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	time.Sleep(100 * time.Millisecond)
	for {
		var v string
		err := tab.EvalErr(`document.readyState + " " + location.href`, &v)
		if err == nil && strings.HasPrefix(v, "complete ") && !strings.HasSuffix(v, "about:blank") {
			time.Sleep(150 * time.Millisecond) // frames settle, out-of-process frames attach
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("page did not load: %q %v", v, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Eval runs expr in the page's main world (as the page's own scripts would) and
// decodes the value.
func (tab *Tab) Eval(t testing.TB, expr string, out any) {
	t.Helper()
	if err := tab.EvalErr(expr, out); err != nil {
		t.Fatal(err)
	}
}

// EvalErr is Eval returning the error.
func (tab *Tab) EvalErr(expr string, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := tab.b.Conn.Call(ctx, tab.Session, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true}, &r); err != nil {
		return err
	}
	if r.ExceptionDetails != nil {
		return errors.New("page exception: " + r.ExceptionDetails.Text)
	}
	if out == nil || len(r.Result.Value) == 0 {
		return nil
	}
	return json.Unmarshal(r.Result.Value, out)
}

// --- the stand-in CDP client

// Conn is a minimal cdp.Conn over one browser WebSocket (flatten sessions).
type Conn struct {
	ws      *websocket.Conn
	wmu     sync.Mutex
	mu      sync.Mutex
	next    int64
	pending map[int64]chan reply
	subs    map[string]map[int]func(string, json.RawMessage)
	subID   int
	done    chan struct{}
	err     error
	// Sent records every message sent, for the tests' secret scans.
	Sent [][]byte
	// Received records every message received.
	Received [][]byte
	Record   bool
}

type reply struct {
	result json.RawMessage
	err    *cdp.Error
}

var _ cdp.Conn = (*Conn)(nil)

// Dial connects to a browser WebSocket URL.
func Dial(ctx context.Context, url string) (*Conn, error) {
	ws, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(256 << 20)
	c := &Conn{ws: ws, pending: map[int64]chan reply{}, subs: map[string]map[int]func(string, json.RawMessage){}, done: make(chan struct{})}
	go c.read()
	return c, nil
}

func (c *Conn) read() {
	for {
		_, b, err := c.ws.Read(context.Background())
		if err != nil {
			c.mu.Lock()
			c.err = err
			for _, ch := range c.pending {
				close(ch)
			}
			c.pending = map[int64]chan reply{}
			c.mu.Unlock()
			close(c.done)
			return
		}
		var m struct {
			ID        int64           `json:"id"`
			Result    json.RawMessage `json:"result"`
			Error     *cdp.Error      `json:"error"`
			Method    string          `json:"method"`
			Params    json.RawMessage `json:"params"`
			SessionID string          `json:"sessionId"`
		}
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		c.mu.Lock()
		if c.Record {
			c.Received = append(c.Received, b)
		}
		if m.Method != "" {
			var fns []func(string, json.RawMessage)
			for _, fn := range c.subs[m.Method] {
				fns = append(fns, fn)
			}
			c.mu.Unlock()
			for _, fn := range fns {
				fn(m.SessionID, m.Params)
			}
			continue
		}
		ch := c.pending[m.ID]
		delete(c.pending, m.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- reply{result: m.Result, err: m.Error}
		}
	}
}

// Call sends one command and waits for its answer.
func (c *Conn) Call(ctx context.Context, sessionID, method string, params, result any) error {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return cdp.ErrClosed
	}
	c.next++
	id := c.next
	ch := make(chan reply, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if sessionID != "" {
		msg["sessionId"] = sessionID
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.Record {
		c.Sent = append(c.Sent, b)
	}
	c.mu.Unlock()
	c.wmu.Lock()
	err = c.ws.Write(ctx, websocket.MessageText, b)
	c.wmu.Unlock()
	if err != nil {
		return err
	}
	select {
	case r, ok := <-ch:
		if !ok {
			return cdp.ErrClosed
		}
		if r.err != nil {
			return r.err
		}
		if result != nil && len(r.result) > 0 {
			return json.Unmarshal(r.result, result)
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return ctx.Err()
	}
}

// Subscribe registers fn for an event.
func (c *Conn) Subscribe(method string, fn func(string, json.RawMessage)) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.subs[method] == nil {
		c.subs[method] = map[int]func(string, json.RawMessage){}
	}
	c.subID++
	id := c.subID
	c.subs[method][id] = fn
	return func() { c.mu.Lock(); delete(c.subs[method], id); c.mu.Unlock() }
}

// Targets lists the targets.
func (c *Conn) Targets(ctx context.Context) ([]cdp.TargetInfo, error) {
	var r struct {
		TargetInfos []cdp.TargetInfo `json:"targetInfos"`
	}
	err := c.Call(ctx, "", "Target.getTargets", nil, &r)
	return r.TargetInfos, err
}

// Attach attaches with flatten = true.
func (c *Conn) Attach(ctx context.Context, targetID string) (string, error) {
	var r struct {
		SessionID string `json:"sessionId"`
	}
	err := c.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": targetID, "flatten": true}, &r)
	return r.SessionID, err
}

func (c *Conn) Done() <-chan struct{} { return c.done }

func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *Conn) Close() error { return c.ws.Close(websocket.StatusNormalClosure, "") }

// Traffic returns everything sent and received while Record was on.
func (c *Conn) Traffic() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []byte
	for _, b := range c.Sent {
		out = append(append(out, b...), '\n')
	}
	for _, b := range c.Received {
		out = append(append(out, b...), '\n')
	}
	return out
}
