// Package axtest holds the actions track's integration-test helpers: a small
// cdp.Conn over a DevTools WebSocket (cdp.Dial belongs to the cdp-view track and is
// a stub on this branch), and a development-only Chromium container that stands in
// for the real Runtime. Nothing here is used in production.
package axtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/kinginu/mado/internal/browser/cdp"
)

// Conn is a minimal flatten-mode cdp.Conn over one browser WebSocket.
type Conn struct {
	ws      *websocket.Conn
	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan reply
	subs    map[string]map[int]func(string, json.RawMessage)
	nextSub int
	done    chan struct{}
	err     error
	wmu     sync.Mutex
}

type reply struct {
	Result json.RawMessage
	Err    *cdp.Error
}

type message struct {
	ID        int64           `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *cdp.Error      `json:"error,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
}

var _ cdp.Conn = (*Conn)(nil)

// DialURL connects to a browser endpoint ("ws://127.0.0.1:9333/devtools/browser/…").
func DialURL(ctx context.Context, wsURL string) (*Conn, error) {
	ws, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(256 << 20)
	c := &Conn{ws: ws, pending: map[int64]chan reply{}, subs: map[string]map[int]func(string, json.RawMessage){}, done: make(chan struct{})}
	go c.read()
	return c, nil
}

// BrowserWSURL reads webSocketDebuggerUrl from http://addr/json/version.
func BrowserWSURL(ctx context.Context, addr string) (string, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+addr+"/json/version", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var v struct {
		URL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		return "", err
	}
	if v.URL == "" {
		return "", errors.New("axtest: no webSocketDebuggerUrl")
	}
	return v.URL, nil
}

func (c *Conn) read() {
	defer close(c.done)
	for {
		_, b, err := c.ws.Read(context.Background())
		if err != nil {
			c.mu.Lock()
			c.err = err
			for id, ch := range c.pending {
				ch <- reply{Err: &cdp.Error{Code: -1, Message: "connection closed"}}
				delete(c.pending, id)
			}
			c.mu.Unlock()
			return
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
				ch <- reply{Result: m.Result, Err: m.Error}
			}
			continue
		}
		c.mu.Lock()
		var fns []func(string, json.RawMessage)
		for _, fn := range c.subs[m.Method] {
			fns = append(fns, fn)
		}
		c.mu.Unlock()
		for _, fn := range fns {
			fn(m.SessionID, m.Params)
		}
	}
}

func (c *Conn) Call(ctx context.Context, sessionID, method string, params, result any) error {
	if params == nil {
		params = struct{}{}
	}
	pb, err := json.Marshal(params)
	if err != nil {
		return err
	}
	ch := make(chan reply, 1)
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return cdp.ErrClosed
	}
	c.nextID++
	id := c.nextID
	c.pending[id] = ch
	c.mu.Unlock()
	b, _ := json.Marshal(message{ID: id, Method: method, Params: pb, SessionID: sessionID})
	c.wmu.Lock()
	err = c.ws.Write(ctx, websocket.MessageText, b)
	c.wmu.Unlock()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return err
	}
	select {
	case r := <-ch:
		if r.Err != nil {
			return r.Err
		}
		if result != nil && len(r.Result) > 0 {
			return json.Unmarshal(r.Result, result)
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return ctx.Err()
	case <-c.done:
		return cdp.ErrClosed
	}
}

func (c *Conn) Subscribe(method string, fn func(string, json.RawMessage)) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.subs[method] == nil {
		c.subs[method] = map[int]func(string, json.RawMessage){}
	}
	c.nextSub++
	id := c.nextSub
	c.subs[method][id] = fn
	return func() { c.mu.Lock(); delete(c.subs[method], id); c.mu.Unlock() }
}

func (c *Conn) Targets(ctx context.Context) ([]cdp.TargetInfo, error) {
	var r struct {
		TargetInfos []cdp.TargetInfo `json:"targetInfos"`
	}
	if err := c.Call(ctx, "", "Target.getTargets", nil, &r); err != nil {
		return nil, err
	}
	return r.TargetInfos, nil
}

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

func (c *Conn) Close() error {
	err := c.ws.Close(websocket.StatusNormalClosure, "")
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		c.ws.CloseNow()
	}
	return err
}

// NewPage creates a page target and returns its id.
func (c *Conn) NewPage(ctx context.Context, url string) (string, error) {
	var r struct {
		TargetID string `json:"targetId"`
	}
	if err := c.Call(ctx, "", "Target.createTarget", map[string]any{"url": url}, &r); err != nil {
		return "", fmt.Errorf("createTarget: %w", err)
	}
	return r.TargetID, nil
}
