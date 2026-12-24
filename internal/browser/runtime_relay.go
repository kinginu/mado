package browser

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/browser/cdp"
)

// devtoolsPathRE is what the relay forwards: a browser or page WebSocket path.
var devtoolsPathRE = regexp.MustCompile(`^/devtools/(browser|page)/[A-Za-z0-9-]{1,64}$`)

// DevToolsRelay exposes one instance's DevTools endpoint on 127.0.0.1 for tools that
// need TCP (agent-browser, DESIGN §36.4). It accepts only WebSocket upgrades to
// /<token>/devtools/{browser,page}/<id>, where token is 128 random bits, and forwards
// them over the instance's Unix socket. Close it when the instance detaches; it also
// closes when ctx ends.
type DevToolsRelay struct {
	ln    net.Listener
	token string
	dial  cdp.Dialer

	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
	wg     sync.WaitGroup
}

// StartDevToolsRelay listens on a random loopback port and relays to dial.
func StartDevToolsRelay(ctx context.Context, dial cdp.Dialer) (*DevToolsRelay, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	r := &DevToolsRelay{ln: ln, token: hex.EncodeToString(b[:]), dial: dial, conns: map[net.Conn]struct{}{}}
	r.wg.Add(1)
	go r.serve()
	context.AfterFunc(ctx, func() { r.Close() })
	return r, nil
}

// Addr is the listener's host:port.
func (r *DevToolsRelay) Addr() string { return r.ln.Addr().String() }

// URL is the ws:// URL a client dials for path ("/devtools/page/<id>" or the
// browser's "/devtools/browser/<id>").
func (r *DevToolsRelay) URL(path string) string { return "ws://" + r.Addr() + "/" + r.token + path }

// Close stops the listener and every relayed connection.
func (r *DevToolsRelay) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	r.ln.Close()
	for c := range r.conns {
		c.Close()
	}
	r.mu.Unlock()
	r.wg.Wait()
	return nil
}

func (r *DevToolsRelay) track(c net.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || len(r.conns) >= 64 {
		return false
	}
	r.conns[c] = struct{}{}
	return true
}

func (r *DevToolsRelay) untrack(c net.Conn) {
	c.Close()
	r.mu.Lock()
	delete(r.conns, c)
	r.mu.Unlock()
}

func (r *DevToolsRelay) serve() {
	defer r.wg.Done()
	for {
		c, err := r.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if !r.track(c) {
			c.Close()
			continue
		}
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			defer r.untrack(c)
			r.relay(c)
		}()
	}
}

// relay checks one request and splices it to the instance.
func (r *DevToolsRelay) relay(c net.Conn) {
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReaderSize(io.LimitReader(c, 64<<10), 8<<10)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	c.SetReadDeadline(time.Time{})
	prefix := "/" + r.token
	path := req.URL.Path
	if len(path) < len(prefix) || subtle.ConstantTimeCompare([]byte(path[:len(prefix)]), []byte(prefix)) != 1 {
		io.WriteString(c, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		return
	}
	rest := path[len(prefix):]
	if req.Method != http.MethodGet || !devtoolsPathRE.MatchString(rest) || req.URL.RawQuery != "" ||
		!strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
		io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	up, err := r.dial(ctx)
	cancel()
	if err != nil {
		io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		return
	}
	if !r.track(up) {
		up.Close()
		return
	}
	defer r.untrack(up)
	req.URL.Path, req.URL.RawPath, req.RequestURI = rest, "", ""
	req.Host = devtoolsHost
	req.Header.Del("Origin") // the token stands in for Chromium's origin check
	if err := req.Write(up); err != nil {
		return
	}
	// The client's later bytes: whatever bufio already read, then the raw connection.
	var from io.Reader = c
	if n := br.Buffered(); n > 0 {
		b, _ := br.Peek(n)
		from = io.MultiReader(strings.NewReader(string(b)), c)
	}
	done := make(chan struct{}, 2)
	go func() { io.Copy(up, from); up.Close(); done <- struct{}{} }()
	go func() { io.Copy(c, up); c.Close(); done <- struct{}{} }()
	<-done
	<-done
}
