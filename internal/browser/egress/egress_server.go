package egress

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Timeouts and caps of the server; variables so tests can shorten them.
var (
	headerTimeout  = 30 * time.Second // reading one request's head
	resolveTimeout = 5 * time.Second
	dialTimeout    = 10 * time.Second
	maxHeaderBytes = int64(64 << 10)
	refuseDelay    = 2 * time.Second
)

// methods are the plain-HTTP methods the proxy carries (CONNECT is handled apart).
var methods = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true,
	"DELETE": true, "OPTIONS": true}

// hopHeaders are removed in both directions (RFC 9110 §7.6.1), plus the proxy's own.
var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
	"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

// Proxy is the egress server of one instance.
type Proxy struct {
	res   Resolver
	rules atomic.Pointer[Rules]
	log   *destLog

	// OnBlocked is called for each refused destination (the worker sends
	// browser_event blocked). Set before Serve; it must not block.
	OnBlocked func(LogEntry)
	// Dial opens the upstream connection to a vetted address:port (tests count dials).
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)

	mu      sync.Mutex
	closed  bool
	lns     map[net.Listener]struct{}
	conns   map[net.Conn]struct{}
	clients int
	perHost map[string]int
	// slots are the upstream connections (egress_slots.go); priority the hosts that
	// go before others at the cap.
	slots    map[*slot]struct{}
	priority map[string]bool
	evicted  atomic.Int64
	wg       sync.WaitGroup

	hub   hubAddrs
	stopc chan struct{}

	// Rates a page cannot exceed: new client connections, requests, refusals.
	connRate, reqRate, refuseRate *rateBucket
}

// New builds a proxy; res nil = net.DefaultResolver, logPath "" = memory only.
func New(r Rules, res Resolver, logPath string) *Proxy {
	if res == nil {
		res = net.DefaultResolver
	}
	d := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	p := &Proxy{res: res, log: newDestLog(logPath), Dial: d.DialContext,
		lns: map[net.Listener]struct{}{}, conns: map[net.Conn]struct{}{}, perHost: map[string]int{}, stopc: make(chan struct{})}
	cfg := r.Config.WithDefaults()
	p.connRate = newRateBucket(float64(cfg.ConnRate), float64(4*cfg.ConnRate))
	p.reqRate = newRateBucket(float64(cfg.RequestRate), float64(4*cfg.RequestRate))
	p.refuseRate = newRateBucket(10, 50)
	p.SetRules(r)
	go p.refreshLoop()
	return p
}

// refreshLoop looks the hub's names up again every hubRefresh until Close.
func (p *Proxy) refreshLoop() {
	t := time.NewTicker(hubRefresh)
	defer t.Stop()
	for {
		select {
		case <-p.stopc:
			return
		case <-t.C:
			p.hub.refresh(p)
		}
	}
}

var _ Server = (*Proxy)(nil)

// SetRules replaces the rules for new connections.
func (p *Proxy) SetRules(r Rules) {
	r.Config = r.Config.WithDefaults()
	p.rules.Store(&r)
	p.hub.set(p, append(append([]string{}, r.HubHosts...), r.Config.DenyHosts...))
}

// Rules returns the rules in force.
func (p *Proxy) Rules() Rules { return *p.rules.Load() }

// Recent returns the newest log entries, newest first.
func (p *Proxy) Recent(n int) []LogEntry { return p.log.recent(n) }

// Serve accepts on ln until ctx ends or Close.
func (p *Proxy) Serve(ctx context.Context, ln net.Listener) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		ln.Close()
		return net.ErrClosed
	}
	p.lns[ln] = struct{}{}
	p.mu.Unlock()
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			p.mu.Lock()
			delete(p.lns, ln)
			p.mu.Unlock()
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		if !p.track(c, true) {
			c.Close()
			continue
		}
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			defer p.untrack(c, true)
			if !p.connRate.wait(ctx, 2*time.Second) {
				return // over conn_rate: closed before a byte is read
			}
			p.handle(ctx, c)
		}()
	}
}

// Close stops the listeners and every connection.
func (p *Proxy) Close() error {
	p.mu.Lock()
	if !p.closed {
		close(p.stopc)
	}
	p.closed = true
	for ln := range p.lns {
		ln.Close()
	}
	for c := range p.conns {
		c.Close()
	}
	p.mu.Unlock()
	p.wg.Wait()
	return p.log.close()
}

// track registers a connection; client connections are capped at 4 × max_conns.
func (p *Proxy) track(c net.Conn, client bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	if client {
		if p.clients >= hardSlots(p.rules.Load().Config)+64 {
			return false
		}
		p.clients++
	}
	p.conns[c] = struct{}{}
	return true
}

func (p *Proxy) untrack(c net.Conn, client bool) {
	c.Close()
	p.mu.Lock()
	delete(p.conns, c)
	if client {
		p.clients--
	}
	p.mu.Unlock()
}

// limitedReader lets n bytes through while n >= 0 and everything while n < 0, so a
// request head cannot grow without bound but a body streams.
type limitedReader struct {
	r io.Reader
	n int64
}

func (l *limitedReader) Read(b []byte) (int, error) {
	if l.n < 0 {
		return l.r.Read(b)
	}
	if l.n == 0 {
		return 0, errors.New("egress: request head too large")
	}
	if int64(len(b)) > l.n {
		b = b[:l.n]
	}
	n, err := l.r.Read(b)
	l.n -= int64(n)
	return n, err
}

// handle serves one client connection: CONNECT tunnels it; plain requests repeat
// while the client keeps the connection alive.
func (p *Proxy) handle(ctx context.Context, c net.Conn) {
	lr := &limitedReader{r: c}
	br := bufio.NewReaderSize(lr, 16<<10)
	for first := true; ; first = false {
		lr.n = maxHeaderBytes
		wait := headerTimeout
		if !first {
			wait = p.rules.Load().Config.IdleTimeout
		}
		c.SetReadDeadline(time.Now().Add(wait))
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		c.SetReadDeadline(time.Time{})
		lr.n = -1
		if !p.reqRate.wait(ctx, 5*time.Second) {
			p.refused(c, capHost(req.Host), 0, "", ReasonLimit)
			return
		}
		if req.Method == http.MethodConnect {
			p.connect(ctx, c, br, req)
			return
		}
		if !p.forward(ctx, c, req) {
			return
		}
	}
}

// refuse answers a refused request and closes the exchange.
func refuse(c net.Conn, code int, reason string) {
	body := "mado egress: refused (" + reason + ")\n"
	if reason == ReasonLimit {
		body = "mado egress: busy (too many connections at once), try again\n"
	}
	fmt.Fprintf(c, "HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nX-Mado-Refused: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		code, http.StatusText(code), reason, len(body), body)
}

// vetted resolves and checks a destination. On success the caller holds a slot
// (release) and gets the decision; on failure the refusal is logged and answered.
func (p *Proxy) vetted(ctx context.Context, c net.Conn, rawHost string, port int, plain bool) (Decision, string, *slot, bool) {
	r := p.rules.Load()
	h, lit, reason := r.CheckName(rawHost, port)
	if h == "" {
		h = capHost(rawHost)
	}
	if reason != "" {
		p.refused(c, h, port, "", reason)
		return Decision{}, h, nil, false
	}
	var addrs []netip.Addr
	if !lit.IsValid() {
		rctx, cancel := context.WithTimeout(ctx, resolveTimeout)
		as, err := p.res.LookupNetIP(rctx, "ip", fqdn(h))
		cancel()
		if err != nil || len(as) == 0 {
			p.refused(c, h, port, "", ReasonDNS)
			return Decision{}, h, nil, false
		}
		addrs = as
	}
	d := r.Check(h, port, addrs)
	if !d.OK {
		addr := ""
		if len(addrs) > 0 {
			addr = firstNonPublic(addrs).String()
		} else if lit.IsValid() {
			addr = lit.String()
		}
		p.refused(c, h, port, addr, d.Reason)
		return Decision{}, h, nil, false
	}
	if p.hub.hit(ctx, d.Addrs) {
		p.refused(c, h, port, d.Addr.String(), ReasonHub)
		return Decision{}, h, nil, false
	}
	s, ok := p.acquire(h, r, plain)
	if !ok {
		p.refused(c, h, port, "", ReasonLimit)
		return Decision{}, h, nil, false
	}
	return d, h, s, true
}

func firstNonPublic(as []netip.Addr) netip.Addr {
	for _, a := range as {
		if !Public(a) {
			return a
		}
	}
	return as[0]
}

func capHost(s string) string {
	if len(s) > 253 {
		s = s[:253]
	}
	return strings.ToValidUTF8(s, "?")
}

// refused logs, reports and answers one refusal.
func (p *Proxy) refused(c net.Conn, host string, port int, addr, reason string) {
	e := LogEntry{Time: time.Now().UTC(), Host: host, Port: port, Addr: addr, Outcome: reason}
	p.log.add(e)
	if p.OnBlocked != nil && reason != ReasonDNS && reason != ReasonDial {
		p.OnBlocked(e)
	}
	// Beyond 10 refusals a second each one waits: a page looping over refused
	// destinations is slowed down, not answered as fast as it asks.
	if !p.refuseRate.wait(context.Background(), refuseDelay) {
		time.Sleep(refuseDelay)
	}
	code := http.StatusForbidden
	switch reason {
	case ReasonDNS, ReasonDial:
		code = http.StatusBadGateway
	case ReasonLimit:
		code = http.StatusServiceUnavailable
	case ReasonMethod:
		code = http.StatusMethodNotAllowed
	case ReasonBadHost:
		code = http.StatusBadRequest
	}
	refuse(c, code, reason)
}

// dialVetted dials the vetted addresses in order, never the name.
func (p *Proxy) dialVetted(ctx context.Context, d Decision, port int) (net.Conn, netip.Addr, error) {
	var last error
	for _, a := range d.Addrs {
		dctx, cancel := context.WithTimeout(ctx, dialTimeout)
		up, err := p.Dial(dctx, "tcp", netip.AddrPortFrom(a, uint16(port)).String())
		cancel()
		if err == nil {
			return up, a, nil
		}
		last = err
	}
	return nil, netip.Addr{}, last
}

func outcomeOf(d Decision) string {
	if d.Test {
		return OutcomeTestAllowed
	}
	return OutcomeOK
}

// connect serves CONNECT host:port: a byte tunnel to the vetted address.
func (p *Proxy) connect(ctx context.Context, c net.Conn, br *bufio.Reader, req *http.Request) {
	host, ps, err := net.SplitHostPort(req.RequestURI)
	port, perr := strconv.Atoi(ps)
	if err != nil || perr != nil {
		p.refused(c, capHost(req.RequestURI), 0, "", ReasonBadHost)
		return
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	d, h, s, ok := p.vetted(ctx, c, host, port, false)
	if !ok {
		return
	}
	defer s.release()
	start := time.Now().UTC()
	up, addr, err := p.dialVetted(ctx, d, port)
	if err != nil {
		p.refused(c, h, port, d.Addr.String(), ReasonDial)
		return
	}
	if !p.track(up, false) {
		up.Close()
		return
	}
	defer p.untrack(up, false)
	s.tunnel(c, up)
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	var in int64
	if n := br.Buffered(); n > 0 { // bytes the client sent after the head (a TLS hello)
		b, _ := br.Peek(n)
		m, err := up.Write(b)
		in += int64(m)
		if err != nil {
			return
		}
	}
	e := LogEntry{Time: start, Host: h, Port: port, Addr: addr.String(), Outcome: outcomeOf(d)}
	seq := p.log.open(e)
	e.Bytes = in + splice(ctx, c, up, p.rules.Load().Config.IdleTimeout, &s.last)
	p.log.done(seq, e)
}

// splice copies both ways until either side ends or the tunnel is idle; it returns
// the bytes moved.
func splice(ctx context.Context, a, b net.Conn, idle time.Duration, last *atomic.Int64) int64 {
	last.Store(time.Now().UnixNano())
	var total atomic.Int64
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		buf := make([]byte, 16<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				last.Store(time.Now().UnixNano())
				total.Add(int64(n))
				if _, werr := dst.Write(buf[:n]); werr != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		} else {
			dst.Close()
		}
		done <- struct{}{}
	}
	go cp(b, a)
	go cp(a, b)
	tick := time.NewTicker(min(idle/4+time.Millisecond, time.Second))
	defer tick.Stop()
	for ended := 0; ended < 2; {
		select {
		case <-done:
			ended++
		case <-tick.C:
			if time.Since(time.Unix(0, last.Load())) > idle {
				a.Close()
				b.Close()
			}
		case <-ctx.Done():
			a.Close()
			b.Close()
		}
	}
	a.Close()
	b.Close()
	return total.Load()
}

// countConn counts the bytes read and written and refreshes an idle deadline.
type countConn struct {
	net.Conn
	n    int64
	idle time.Duration
}

func (c *countConn) Read(b []byte) (int, error) {
	c.Conn.SetDeadline(time.Now().Add(c.idle))
	n, err := c.Conn.Read(b)
	c.n += int64(n)
	return n, err
}

func (c *countConn) Write(b []byte) (int, error) {
	c.Conn.SetDeadline(time.Now().Add(c.idle))
	n, err := c.Conn.Write(b)
	c.n += int64(n)
	return n, err
}

// stripHop removes the hop-by-hop headers and those Connection names.
func stripHop(h http.Header) {
	for _, v := range h.Values("Connection") {
		for _, f := range strings.Split(v, ",") {
			if f = strings.TrimSpace(f); f != "" {
				h.Del(f)
			}
		}
	}
	for _, k := range hopHeaders {
		h.Del(k)
	}
}

// forward serves one absolute-form http:// request on its own upstream connection;
// it reports whether the client connection may carry another request.
func (p *Proxy) forward(ctx context.Context, c net.Conn, req *http.Request) bool {
	if !methods[req.Method] {
		p.refused(c, capHost(req.URL.Hostname()), 0, "", ReasonMethod)
		return false
	}
	if req.URL.Scheme != "http" || req.URL.Host == "" || req.URL.Opaque != "" {
		p.refused(c, capHost(req.URL.Hostname()), 0, "", ReasonMethod)
		return false
	}
	if req.URL.User != nil {
		p.refused(c, capHost(req.URL.Hostname()), 0, "", ReasonBadHost)
		return false
	}
	port := 80
	if ps := req.URL.Port(); ps != "" {
		n, err := strconv.Atoi(ps)
		if err != nil {
			p.refused(c, capHost(req.URL.Hostname()), 0, "", ReasonBadHost)
			return false
		}
		port = n
	}
	host := req.URL.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	d, h, s, ok := p.vetted(ctx, c, host, port, true)
	if !ok {
		return false
	}
	defer s.release()
	start := time.Now().UTC()
	raw, addr, err := p.dialVetted(ctx, d, port)
	if err != nil {
		p.refused(c, h, port, d.Addr.String(), ReasonDial)
		return false
	}
	if !p.track(raw, false) {
		raw.Close()
		return false
	}
	defer p.untrack(raw, false)
	up := &countConn{Conn: raw, idle: p.rules.Load().Config.IdleTimeout}
	clientClose := req.Close
	out := req.Clone(ctx)
	out.RequestURI = ""
	// The proxy answers 100-continue itself and sends the body at once upstream.
	if strings.EqualFold(strings.TrimSpace(req.Header.Get("Expect")), "100-continue") {
		if _, err := io.WriteString(c, "HTTP/1.1 100 Continue\r\n\r\n"); err != nil {
			return false
		}
	}
	stripHop(out.Header)
	out.Header.Del("Proxy-Authorization")
	out.Header.Del("Expect")
	out.Close = true
	out.Host = req.Host
	if err := out.Write(up); err != nil {
		refuse(c, http.StatusBadGateway, ReasonDial)
		return false
	}
	ubr := bufio.NewReader(up)
	var resp *http.Response
	for range 8 { // interim 1xx answers are dropped; the client already got its 100
		resp, err = http.ReadResponse(ubr, out)
		if err != nil || resp.StatusCode >= 200 || resp.StatusCode == http.StatusSwitchingProtocols {
			break
		}
	}
	if err != nil || resp.StatusCode < 200 {
		refuse(c, http.StatusBadGateway, ReasonDial)
		return false
	}
	defer resp.Body.Close()
	stripHop(resp.Header)
	// A body that ends when the upstream closes can only end the same way here.
	resp.Close = clientClose || closeDelimited(resp)
	err = resp.Write(c)
	p.log.add(LogEntry{Time: start, Host: h, Port: port, Addr: addr.String(), Outcome: outcomeOf(d), Bytes: up.n})
	return err == nil && !resp.Close
}

// closeDelimited reports a response whose body has no length and no chunking.
func closeDelimited(resp *http.Response) bool {
	if resp.Request != nil && resp.Request.Method == http.MethodHead {
		return false
	}
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified {
		return false
	}
	return resp.ContentLength < 0 && !slices.Contains(resp.TransferEncoding, "chunked")
}
