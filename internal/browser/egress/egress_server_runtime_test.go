package egress

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeResolver answers from a script per name and counts lookups; answers[i] is the
// i-th answer for a name (the last one repeats), so a rebinding name changes.
type fakeResolver struct {
	mu      sync.Mutex
	answers map[string][][]netip.Addr
	calls   map[string]int
	asked   []string // the names as the proxy asked for them
}

func (f *fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.asked = append(f.asked, host)
	host = strings.TrimSuffix(host, ".")
	a := f.answers[host]
	i := f.calls[host]
	f.calls[host]++
	if len(a) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return a[min(i, len(a)-1)], nil
}

func (f *fakeResolver) count(host string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[host]
}

// upstream is a local HTTP server that records every TCP connection it accepts.
type upstream struct {
	ln    net.Listener
	conns atomic.Int64
	last  atomic.Value // the last request's headers
}

func startUpstream(t *testing.T) *upstream {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	u := &upstream{ln: ln}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.last.Store(r.Header.Clone())
		if r.URL.Path == "/echo" {
			b, _ := io.ReadAll(r.Body)
			w.Write(b)
			return
		}
		w.Header().Set("Keep-Alive", "timeout=5")
		fmt.Fprintf(w, "hello %s %s", r.Method, r.Host)
	}), ConnState: func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			u.conns.Add(1)
		}
	}}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return u
}

func (u *upstream) port() int { return u.ln.Addr().(*net.TCPAddr).Port }

// startProxy serves p on a Unix socket and returns its path.
func startProxy(t *testing.T, p *Proxy) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "proxy.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go p.Serve(ctx, ln)
	t.Cleanup(func() { cancel(); p.Close() })
	return sock
}

func dialProxy(t *testing.T, sock string) net.Conn {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(10 * time.Second))
	return c
}

// connect sends CONNECT and returns the status code and the reader.
func connect(t *testing.T, c net.Conn, authority string) (int, *bufio.Reader) {
	t.Helper()
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Basic c2VjcmV0\r\n\r\n", authority, authority)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"})
	if err != nil {
		t.Fatalf("CONNECT %s: %v", authority, err)
	}
	return resp.StatusCode, br
}

func testRules(u *upstream) Rules {
	return Rules{Config: Config{Ports: []int{80, 443, u.port()}, TestAllow: []string{fmt.Sprintf("127.0.0.1:%d", u.port())}}}
}

func TestServerConnectTestAllow(t *testing.T) {
	t.Setenv(TestEnv, "1")
	u := startUpstream(t)
	logPath := filepath.Join(t.TempDir(), "dest.jsonl")
	p := New(testRules(u), &fakeResolver{}, logPath)
	sock := startProxy(t, p)
	c := dialProxy(t, sock)
	code, br := connect(t, c, fmt.Sprintf("127.0.0.1:%d", u.port()))
	if code != 200 {
		t.Fatalf("CONNECT status %d", code)
	}
	fmt.Fprintf(c, "GET /secret/path?token=abc HTTP/1.1\r\nHost: site.test\r\nConnection: close\r\n\r\n")
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if string(b) != "hello GET site.test" {
		t.Fatalf("body %q", b)
	}
	c.Close()
	waitFor(t, func() bool { r := p.Recent(10); return len(r) == 1 && r[0].Bytes > 0 })
	e := p.Recent(1)[0]
	if e.Outcome != OutcomeTestAllowed || e.Host != "127.0.0.1" || e.Bytes == 0 || e.Addr != "127.0.0.1" {
		t.Fatalf("log entry %+v", e)
	}
	raw, _ := os.ReadFile(logPath)
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "token") {
		t.Fatalf("the log has a path or query: %s", raw)
	}
	var fe LogEntry
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &fe); err != nil || fe.Outcome != OutcomeTestAllowed {
		t.Fatalf("log file %q: %v", raw, err)
	}
	if st, _ := os.Stat(logPath); st.Mode().Perm() != 0o600 {
		t.Fatalf("log mode %v", st.Mode())
	}
}

func TestServerRefusesPrivateWithoutTestEnv(t *testing.T) {
	t.Setenv(TestEnv, "")
	u := startUpstream(t)
	var blocked []LogEntry
	var mu sync.Mutex
	p := New(testRules(u), &fakeResolver{answers: map[string][][]netip.Addr{
		"intranet.example": {addrs("127.0.0.1")},
	}}, "")
	p.OnBlocked = func(e LogEntry) { mu.Lock(); blocked = append(blocked, e); mu.Unlock() }
	sock := startProxy(t, p)
	for _, target := range []string{
		fmt.Sprintf("127.0.0.1:%d", u.port()),
		fmt.Sprintf("2130706433:%d", u.port()),
		fmt.Sprintf("0x7f.1:%d", u.port()),
		fmt.Sprintf("[::ffff:127.0.0.1]:%d", u.port()),
		fmt.Sprintf("localhost.:%d", u.port()),
		fmt.Sprintf("intranet.example:%d", u.port()),
		"169.254.169.254:80",
		"100.100.100.100:443",
		"172.17.0.1:443",
	} {
		c := dialProxy(t, sock)
		if code, _ := connect(t, c, target); code == 200 {
			t.Errorf("CONNECT %s allowed", target)
		}
	}
	if n := u.conns.Load(); n != 0 {
		t.Fatalf("the upstream saw %d connections", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(blocked) < 8 {
		t.Fatalf("OnBlocked saw %d refusals: %+v", len(blocked), blocked)
	}
	for _, e := range blocked {
		if e.Outcome != ReasonPrivate && e.Outcome != ReasonDNS {
			t.Errorf("refusal %+v", e)
		}
	}
}

func TestServerRebindingDialsVettedAddress(t *testing.T) {
	u := startUpstream(t)
	res := &fakeResolver{answers: map[string][][]netip.Addr{
		"rebind.example": {addrs("93.184.215.14"), addrs("127.0.0.1")},
	}}
	p := New(Rules{Config: Config{Ports: []int{443}}}, res, "")
	var dialed []string
	var mu sync.Mutex
	p.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, addr)
		mu.Unlock()
		var d net.Dialer
		return d.DialContext(ctx, "tcp", u.ln.Addr().String()) // stands in for the public host
	}
	sock := startProxy(t, p)
	for range 3 {
		c := dialProxy(t, sock)
		if code, _ := connect(t, c, "rebind.example:443"); code != 200 && res.count("rebind.example") == 1 {
			t.Fatalf("first CONNECT %d", code)
		}
		c.Close()
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dialed) != 1 || dialed[0] != "93.184.215.14:443" {
		t.Fatalf("dialed %v; want only the vetted public address once", dialed)
	}
	if n := res.count("rebind.example"); n != 3 {
		t.Fatalf("lookups %d; want one per request", n)
	}
}

func TestServerMixedAnswersRefused(t *testing.T) {
	res := &fakeResolver{answers: map[string][][]netip.Addr{"mixed.example": {addrs("93.184.215.14", "10.0.0.7")}}}
	p := New(Rules{}, res, "")
	var dials atomic.Int64
	p.Dial = func(context.Context, string, string) (net.Conn, error) { dials.Add(1); return nil, fmt.Errorf("no") }
	sock := startProxy(t, p)
	c := dialProxy(t, sock)
	if code, _ := connect(t, c, "mixed.example:443"); code != 403 {
		t.Fatalf("status %d", code)
	}
	if dials.Load() != 0 {
		t.Fatal("dialed a refused destination")
	}
	if e := p.Recent(1); len(e) != 1 || e[0].Outcome != ReasonPrivate || e[0].Addr != "10.0.0.7" {
		t.Fatalf("log %+v", e)
	}
}

func TestServerPlainHTTP(t *testing.T) {
	t.Setenv(TestEnv, "1")
	u := startUpstream(t)
	p := New(testRules(u), &fakeResolver{}, "")
	sock := startProxy(t, p)
	c := dialProxy(t, sock)
	br := bufio.NewReader(c)
	// two requests on one client connection; hop-by-hop and proxy headers stripped
	for i := range 2 {
		fmt.Fprintf(c, "GET http://127.0.0.1:%d/x?q=1 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nProxy-Authorization: Basic c2VjcmV0\r\n"+
			"Proxy-Connection: keep-alive\r\nConnection: X-Drop\r\nX-Drop: 1\r\nX-Keep: 1\r\n\r\n", u.port(), u.port())
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		b, _ := io.ReadAll(resp.Body)
		if !strings.HasPrefix(string(b), "hello GET 127.0.0.1") || resp.Header.Get("Keep-Alive") != "" {
			t.Fatalf("response %q %v", b, resp.Header)
		}
		h := u.last.Load().(http.Header)
		if h.Get("Proxy-Authorization") != "" || h.Get("X-Drop") != "" || h.Get("Proxy-Connection") != "" || h.Get("X-Keep") != "1" {
			t.Fatalf("forwarded headers %v", h)
		}
	}
	// a body goes through
	body := strings.Repeat("a", 100000)
	fmt.Fprintf(c, "POST http://127.0.0.1:%d/echo HTTP/1.1\r\nHost: x\r\nContent-Length: %d\r\n\r\n%s", u.port(), len(body), body)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(resp.Body); len(b) != len(body) {
		t.Fatalf("echo %d bytes", len(b))
	}
}

func TestServerMethodsAndSchemes(t *testing.T) {
	t.Setenv(TestEnv, "1")
	u := startUpstream(t)
	p := New(testRules(u), &fakeResolver{}, "")
	sock := startProxy(t, p)
	for _, line := range []string{
		fmt.Sprintf("TRACE http://127.0.0.1:%d/ HTTP/1.1", u.port()),
		"GET https://example.com/ HTTP/1.1",
		"GET ftp://example.com/ HTTP/1.1",
		"GET /relative HTTP/1.1",
		fmt.Sprintf("GET http://user:pw@127.0.0.1:%d/ HTTP/1.1", u.port()),
		fmt.Sprintf("GET http://127.0.0.1:%d/ HTTP/1.1", 22),
	} {
		c := dialProxy(t, sock)
		fmt.Fprintf(c, "%s\r\nHost: example.com\r\n\r\n", line)
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		if resp.StatusCode < 400 || resp.Header.Get("X-Mado-Refused") == "" {
			t.Errorf("%s: status %d", line, resp.StatusCode)
		}
	}
	if u.conns.Load() != 0 {
		t.Fatal("a refused request reached the upstream")
	}
}

func TestServerLimitsAndIdle(t *testing.T) {
	t.Setenv(TestEnv, "1")
	u := startUpstream(t)
	r := testRules(u)
	r.Config.MaxConns, r.Config.IdleTimeout = 1, 300*time.Millisecond
	p := New(r, &fakeResolver{}, "")
	sock := startProxy(t, p)
	target := fmt.Sprintf("127.0.0.1:%d", u.port())
	c1 := dialProxy(t, sock)
	if code, _ := connect(t, c1, target); code != 200 {
		t.Fatalf("first %d", code)
	}
	c2 := dialProxy(t, sock)
	if code, _ := connect(t, c2, target); code != 503 {
		t.Fatalf("second over max_conns: %d", code)
	}
	// the idle tunnel is closed by the proxy
	c1.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := c1.Read(make([]byte, 1)); err == nil {
		t.Fatal("idle tunnel still open")
	}
	waitFor(t, func() bool {
		c3 := dialProxy(t, sock)
		code, _ := connect(t, c3, target)
		return code == 200
	})
	if e := p.Recent(0); len(e) < 2 {
		t.Fatalf("log %+v", e)
	}
}

func TestServerSetRules(t *testing.T) {
	res := &fakeResolver{answers: map[string][][]netip.Addr{"example.com": {addrs("93.184.215.14")}}}
	p := New(Rules{}, res, "")
	p.Dial = func(context.Context, string, string) (net.Conn, error) { return nil, fmt.Errorf("offline") }
	sock := startProxy(t, p)
	p.SetRules(Rules{Deny: []string{"example.com"}})
	c := dialProxy(t, sock)
	if code, _ := connect(t, c, "example.com:443"); code != 403 {
		t.Fatalf("status %d", code)
	}
	if res.count("example.com") != 0 {
		t.Fatal("a denied name was looked up")
	}
	if e := p.Recent(1); e[0].Outcome != ReasonDenied {
		t.Fatalf("%+v", e)
	}
}

func TestLogRotationAndRecent(t *testing.T) {
	old := logRotate
	logRotate = 400
	t.Cleanup(func() { logRotate = old })
	path := filepath.Join(t.TempDir(), "k.jsonl")
	l := newDestLog(path)
	for i := range 2000 {
		l.add(LogEntry{Time: time.Unix(int64(i), 0), Host: fmt.Sprintf("h%d.example", i), Port: 443, Outcome: "ok"})
	}
	l.close()
	r := l.recent(3)
	if len(r) != 3 || r[0].Host != "h1999.example" || r[2].Host != "h1997.example" {
		t.Fatalf("recent %+v", r)
	}
	if len(l.recent(0)) != ringSize {
		t.Fatal("ring not bounded")
	}
	a, _ := os.Stat(path)
	b, _ := os.Stat(path + ".1")
	if a == nil || b == nil || a.Size() > 400 || b.Size() > 400 {
		t.Fatalf("rotation: %v %v", a, b)
	}
	if _, err := os.Stat(path + ".2"); err == nil {
		t.Fatal("a third file")
	}
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	for range 100 {
		if f() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("condition not met")
}
