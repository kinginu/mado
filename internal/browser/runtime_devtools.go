package browser

import (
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
	"time"

	"github.com/coder/websocket"
	"github.com/kinginu/mado/internal/browser/cdp"
)

// DevTools' HTTP endpoints accept only an IP or "localhost" as Host (Chromium's DNS
// rebinding guard), so every request over the Unix socket names localhost.
const devtoolsHost = "localhost"

// DevToolsVersion is /json/version of an instance.
type DevToolsVersion struct {
	Browser         string `json:"Browser"`
	ProtocolVersion string `json:"Protocol-Version"`
	UserAgent       string `json:"User-Agent"`
	V8Version       string `json:"V8-Version"`
	WebSocketURL    string `json:"webSocketDebuggerUrl"`
}

// WSPath is the browser target's WebSocket path ("/devtools/browser/<id>").
func (v DevToolsVersion) WSPath() string {
	u, err := url.Parse(v.WebSocketURL)
	if err != nil {
		return ""
	}
	return u.Path
}

// unixDialer dials the Unix socket at path.
func unixDialer(path string) cdp.Dialer {
	return func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}
}

// httpOver is an HTTP client whose every connection is dial.
func httpOver(dial cdp.Dialer) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
		DisableKeepAlives: true,
	}}
}

// ReadDevToolsVersion asks the instance behind dial for /json/version.
func ReadDevToolsVersion(ctx context.Context, dial cdp.Dialer) (DevToolsVersion, error) {
	var v DevToolsVersion
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+devtoolsHost+"/json/version", nil)
	if err != nil {
		return v, err
	}
	resp, err := httpOver(dial).Do(req)
	if err != nil {
		return v, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return v, fmt.Errorf("devtools: /json/version: %s", resp.Status)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&v)
	if err == nil && !strings.HasPrefix(v.WSPath(), "/devtools/browser/") {
		err = errors.New("devtools: no browser WebSocket path in /json/version")
	}
	return v, err
}

// RawDevTools is a minimal DevTools client for the runtime's own needs (closing the
// browser gracefully, `mado browser check`) and for tests; the worker's real client
// is cdp.Conn (cdp-view). Calls are serialised and events are dropped.
type RawDevTools struct {
	mu sync.Mutex
	c  *websocket.Conn
	id int64
}

// DialRawDevTools opens a DevTools WebSocket at path ("/devtools/browser/<id>" or a
// page's) over dial.
func DialRawDevTools(ctx context.Context, dial cdp.Dialer, path string) (*RawDevTools, error) {
	c, _, err := websocket.Dial(ctx, "ws://"+devtoolsHost+path, &websocket.DialOptions{HTTPClient: httpOver(dial)})
	if err != nil {
		return nil, err
	}
	c.SetReadLimit(64 << 20)
	return &RawDevTools{c: c}, nil
}

// Call sends method and decodes the result (nil = drop it); sessionID "" is the
// connection's own target.
func (d *RawDevTools) Call(ctx context.Context, sessionID, method string, params, result any) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.id++
	msg := map[string]any{"id": d.id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if sessionID != "" {
		msg["sessionId"] = sessionID
	}
	b, _ := json.Marshal(msg)
	if err := d.c.Write(ctx, websocket.MessageText, b); err != nil {
		return err
	}
	for {
		_, data, err := d.c.Read(ctx)
		if err != nil {
			return err
		}
		var r struct {
			ID     int64           `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *cdp.Error      `json:"error"`
		}
		if json.Unmarshal(data, &r) != nil || r.ID != d.id {
			continue // an event or a stale answer
		}
		if r.Error != nil {
			return r.Error
		}
		if result == nil {
			return nil
		}
		return json.Unmarshal(r.Result, result)
	}
}

// Close closes the WebSocket.
func (d *RawDevTools) Close() error { return d.c.Close(websocket.StatusNormalClosure, "") }

// closeBrowser asks the browser to exit cleanly (it writes its profile out).
func closeBrowser(ctx context.Context, ep Endpoint) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	d, err := DialRawDevTools(ctx, ep.Dial, ep.WSPath)
	if err != nil {
		return err
	}
	defer d.Close()
	_ = d.Call(ctx, "", "Browser.close", nil, nil) // the answer may be lost as the browser exits
	return nil
}
