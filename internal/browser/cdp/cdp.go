// Package cdp is the worker's minimal Chrome DevTools Protocol client (DESIGN §36.4,
// §36.20): JSON-RPC over one WebSocket (github.com/coder/websocket, already a
// dependency), flattened target sessions, typed only where mado needs it.
package cdp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// ErrNotImplemented is kept for callers written against the stub.
var ErrNotImplemented = errors.New("cdp: not implemented yet")

// ErrClosed is returned by calls on a closed connection.
var ErrClosed = errors.New("cdp: connection closed")

// Error is a protocol error answer ({"error":{"code","message"}}).
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return "cdp: " + e.Message }

// TargetInfo is Target.TargetInfo, trimmed.
type TargetInfo struct {
	TargetID string `json:"targetId"`
	Type     string `json:"type"` // "page", "iframe", "worker", …
	Title    string `json:"title"`
	URL      string `json:"url"`
	Attached bool   `json:"attached"`
	OpenerID string `json:"openerId,omitempty"`
}

// Conn is one browser-level DevTools connection. SessionID "" addresses the browser
// target; a page is addressed by the session id of Attach (flatten mode).
type Conn interface {
	// Call sends method with params and decodes the result into result (nil = drop it).
	// Without a deadline on ctx the call is bounded by Options.CallTimeout.
	Call(ctx context.Context, sessionID, method string, params, result any) error
	// Subscribe calls fn for every event named method, from any session, in order; the
	// returned func unsubscribes. fn runs on a goroutine of the subscription, never on
	// the reader: a subscriber whose queue is full loses events (Dropped counts them).
	Subscribe(method string, fn func(sessionID string, params json.RawMessage)) (cancel func())
	// Targets lists the browser's targets (Target.getTargets).
	Targets(ctx context.Context) ([]TargetInfo, error)
	// Attach attaches to a target with flatten = true and returns its session id. It is
	// idempotent: a target already attached (also by auto-attach) returns its session.
	Attach(ctx context.Context, targetID string) (sessionID string, err error)
	// Done is closed when the connection ends; Err says why.
	Done() <-chan struct{}
	Err() error
	Close() error
}

// Dialer opens the transport: the worker dials the instance's Unix socket
// (DESIGN §36.3), tests a loopback listener.
type Dialer func(ctx context.Context) (net.Conn, error)

// Options tune a connection; zero values take the defaults below.
type Options struct {
	// HandshakeTimeout bounds the HTTP upgrade (default 10 s).
	HandshakeTimeout time.Duration
	// CallTimeout bounds a call whose context has no deadline (default 30 s).
	CallTimeout time.Duration
	// ReadLimit caps one incoming message (default 64 MiB: a full-page screenshot in
	// base64 is the largest answer; screencast frames are a few hundred KiB).
	ReadLimit int64
	// WriteLimit caps one outgoing message (default 8 MiB: DOM.setFileInputFiles paths
	// and Input.insertText are the large ones).
	WriteLimit int
	// QueueDepth is a subscriber's queue (default 256 events); SubscribeQueue sets
	// another depth per subscription (the screencast uses 2).
	QueueDepth int
}

func (o *Options) defaults() {
	if o.HandshakeTimeout <= 0 {
		o.HandshakeTimeout = 10 * time.Second
	}
	if o.CallTimeout <= 0 {
		o.CallTimeout = 30 * time.Second
	}
	if o.ReadLimit <= 0 {
		o.ReadLimit = 64 << 20
	}
	if o.WriteLimit <= 0 {
		o.WriteLimit = 8 << 20
	}
	if o.QueueDepth <= 0 {
		o.QueueDepth = 256
	}
}

// writeTimeout bounds one outgoing message; the caller's context does not reach the
// socket, since a cancelled write closes a coder/websocket connection.
const writeTimeout = 10 * time.Second

// Dial connects to the browser endpoint wsPath ("/devtools/browser/<id>") over dial.
// An empty wsPath is read from /json/version first (BrowserPath).
func Dial(ctx context.Context, dial Dialer, wsPath string) (Conn, error) {
	return DialOptions(ctx, dial, wsPath, Options{})
}

// DialOptions is Dial with options; the result is the concrete *Client.
func DialOptions(ctx context.Context, dial Dialer, wsPath string, opt Options) (*Client, error) {
	opt.defaults()
	hctx, cancel := context.WithTimeout(ctx, opt.HandshakeTimeout)
	defer cancel()
	if wsPath == "" {
		p, err := BrowserPath(hctx, dial)
		if err != nil {
			return nil, err
		}
		wsPath = p
	}
	if !strings.HasPrefix(wsPath, "/devtools/") {
		return nil, fmt.Errorf("cdp: unexpected endpoint path %q", wsPath)
	}
	ws, _, err := websocket.Dial(hctx, "ws://localhost"+wsPath, &websocket.DialOptions{
		HTTPClient: httpClient(dial),
	})
	if err != nil {
		return nil, fmt.Errorf("cdp: handshake: %w", err)
	}
	ws.SetReadLimit(opt.ReadLimit)
	life, stop := context.WithCancel(context.Background())
	c := &Client{ws: ws, opt: opt, life: life, stop: stop, done: make(chan struct{}),
		pending: map[int64]chan reply{}, subs: map[string]map[*sub]struct{}{}, sessions: map[string]string{}}
	go c.readLoop()
	return c, nil
}

// httpClient sends every request over dial; Chromium checks that Host is an IP or
// localhost (its DNS-rebinding guard), so the URLs use localhost.
func httpClient(dial Dialer) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
		DisableKeepAlives: true,
	}}
}

// BrowserPath reads the browser target's WebSocket path from /json/version.
func BrowserPath(ctx context.Context, dial Dialer) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/json/version", nil)
	if err != nil {
		return "", err
	}
	resp, err := httpClient(dial).Do(req)
	if err != nil {
		return "", fmt.Errorf("cdp: /json/version: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("cdp: /json/version: %s", resp.Status)
	}
	var v struct {
		URL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(bufio.NewReader(io.LimitReader(resp.Body, 64<<10))).Decode(&v); err != nil {
		return "", fmt.Errorf("cdp: /json/version: %w", err)
	}
	u, err := url.Parse(v.URL)
	if err != nil || !strings.HasPrefix(u.Path, "/devtools/browser/") {
		return "", fmt.Errorf("cdp: /json/version: no browser endpoint")
	}
	return u.Path, nil
}

// Client is the Conn over one WebSocket.
type Client struct {
	ws   *websocket.Conn
	opt  Options
	life context.Context
	stop context.CancelFunc

	nextID atomic.Int64

	mu       sync.Mutex
	pending  map[int64]chan reply
	subs     map[string]map[*sub]struct{}
	sessions map[string]string // target id -> flat session id
	err      error
	done     chan struct{}
	closed   bool
	attachMu sync.Mutex

	// Dropped counts events that a full subscriber queue lost.
	Dropped atomic.Int64
}

var _ Conn = (*Client)(nil)

type reply struct {
	result json.RawMessage
	err    error
}

type message struct {
	ID        int64           `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *Error          `json:"error,omitempty"`
}

type event struct {
	sessionID string
	params    json.RawMessage
}

type sub struct {
	ch      chan event
	quit    chan struct{}
	dropped *atomic.Int64
}

func (c *Client) readLoop() {
	var err error
	for {
		var b []byte
		_, b, err = c.ws.Read(c.life)
		if err != nil {
			break
		}
		var m message
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		if m.ID != 0 {
			c.mu.Lock()
			ch := c.pending[m.ID]
			delete(c.pending, m.ID)
			c.mu.Unlock()
			if ch != nil {
				r := reply{result: m.Result}
				if m.Error != nil {
					r.err = m.Error
				}
				ch <- r
			}
			continue
		}
		if m.Method != "" {
			c.event(m)
		}
	}
	c.finish(err)
}

// event keeps the session table and queues the event for its subscribers; it never
// waits for one.
func (c *Client) event(m message) {
	switch m.Method {
	case "Target.attachedToTarget":
		var p struct {
			SessionID  string     `json:"sessionId"`
			TargetInfo TargetInfo `json:"targetInfo"`
		}
		if json.Unmarshal(m.Params, &p) == nil && p.SessionID != "" {
			c.mu.Lock()
			if c.sessions[p.TargetInfo.TargetID] == "" { // a second session never replaces the shared one
				c.sessions[p.TargetInfo.TargetID] = p.SessionID
			}
			c.mu.Unlock()
		}
	case "Target.detachedFromTarget":
		var p struct {
			SessionID string `json:"sessionId"`
			TargetID  string `json:"targetId"`
		}
		if json.Unmarshal(m.Params, &p) == nil {
			c.mu.Lock()
			for t, s := range c.sessions {
				// Only the detached session: another session of the target lives on.
				if s == p.SessionID || p.SessionID == "" && t == p.TargetID {
					delete(c.sessions, t)
				}
			}
			c.mu.Unlock()
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for s := range c.subs[m.Method] {
		select {
		case s.ch <- event{sessionID: m.SessionID, params: m.Params}:
		default:
			c.Dropped.Add(1)
			if s.dropped != nil {
				s.dropped.Add(1)
			}
		}
	}
}

func (c *Client) finish(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		if c.closed || err == nil {
			c.err = ErrClosed
		} else {
			c.err = fmt.Errorf("%w: %v", ErrClosed, err)
		}
	}
	for id, ch := range c.pending {
		ch <- reply{err: c.err}
		delete(c.pending, id)
	}
	for _, set := range c.subs {
		for s := range set {
			close(s.quit)
		}
	}
	c.subs = map[string]map[*sub]struct{}{}
	select {
	case <-c.done:
	default:
		close(c.done)
	}
}

// Call implements Conn.
func (c *Client) Call(ctx context.Context, sessionID, method string, params, result any) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.opt.CallTimeout)
		defer cancel()
	}
	raw, err := c.call(ctx, sessionID, method, params)
	if err != nil {
		return err
	}
	if result == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, result); err != nil {
		return fmt.Errorf("cdp: %s: %w", method, err)
	}
	return nil
}

func (c *Client) call(ctx context.Context, sessionID, method string, params any) (json.RawMessage, error) {
	m := message{ID: c.nextID.Add(1), Method: method, SessionID: sessionID}
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		m.Params = b
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if len(b) > c.opt.WriteLimit {
		return nil, fmt.Errorf("cdp: %s: message of %d bytes over the limit", method, len(b))
	}
	ch := make(chan reply, 1)
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return nil, err
	}
	c.pending[m.ID] = ch
	c.mu.Unlock()
	forget := func() {
		c.mu.Lock()
		delete(c.pending, m.ID)
		c.mu.Unlock()
	}
	wctx, cancel := context.WithTimeout(c.life, writeTimeout)
	err = c.ws.Write(wctx, websocket.MessageText, b)
	cancel()
	if err != nil {
		forget()
		return nil, c.errOr(err)
	}
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		return r.result, nil
	case <-ctx.Done():
		forget()
		return nil, fmt.Errorf("cdp: %s: %w", method, ctx.Err())
	}
}

func (c *Client) errOr(err error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	return err
}

// Subscribe implements Conn with the default queue depth.
func (c *Client) Subscribe(method string, fn func(string, json.RawMessage)) func() {
	return c.SubscribeQueue(method, c.opt.QueueDepth, nil, fn)
}

// SubscribeQueue subscribes with a queue of depth events; dropped (may be nil) counts
// what this subscriber lost. High-rate events (screencast frames) use a small depth.
func (c *Client) SubscribeQueue(method string, depth int, dropped *atomic.Int64, fn func(string, json.RawMessage)) func() {
	s := &sub{ch: make(chan event, max(depth, 1)), quit: make(chan struct{}), dropped: dropped}
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return func() {}
	}
	if c.subs[method] == nil {
		c.subs[method] = map[*sub]struct{}{}
	}
	c.subs[method][s] = struct{}{}
	c.mu.Unlock()
	go func() {
		for {
			select {
			case ev := <-s.ch:
				fn(ev.sessionID, ev.params)
			case <-s.quit:
				return
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			if set := c.subs[method]; set != nil {
				if _, ok := set[s]; ok {
					delete(set, s)
					close(s.quit)
				}
			}
			c.mu.Unlock()
		})
	}
}

// Targets implements Conn.
func (c *Client) Targets(ctx context.Context) ([]TargetInfo, error) {
	var r struct {
		TargetInfos []TargetInfo `json:"targetInfos"`
	}
	if err := c.Call(ctx, "", "Target.getTargets", nil, &r); err != nil {
		return nil, err
	}
	return r.TargetInfos, nil
}

// Attach implements Conn (flatten mode, idempotent per target).
func (c *Client) Attach(ctx context.Context, targetID string) (string, error) {
	c.attachMu.Lock()
	defer c.attachMu.Unlock()
	c.mu.Lock()
	s := c.sessions[targetID]
	c.mu.Unlock()
	if s != "" {
		return s, nil
	}
	var r struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": targetID, "flatten": true}, &r); err != nil {
		return "", err
	}
	c.mu.Lock()
	c.sessions[targetID] = r.SessionID
	c.mu.Unlock()
	return r.SessionID, nil
}

// SessionOf is the flat session of an attached target ("" when none).
func (c *Client) SessionOf(targetID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessions[targetID]
}

// Done implements Conn.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err implements Conn.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Close implements Conn: a normal closure, then the reader ends and every waiting
// call returns ErrClosed. Reconnecting is the caller's business.
func (c *Client) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	_ = c.ws.Close(websocket.StatusNormalClosure, "")
	c.stop()
	<-c.done
	return nil
}
