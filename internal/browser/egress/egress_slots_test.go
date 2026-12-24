package egress

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"
)

// farm is the shape a heavy page has: many public hosts, all dialed to one local
// echo server (the proxy's Dial is replaced), each name resolving to its own address.
type farm struct {
	res   *fakeResolver
	ln    net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func newFarm(t *testing.T, hosts int) *farm {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &farm{res: &fakeResolver{answers: map[string][][]netip.Addr{}}, ln: ln}
	for i := range hosts {
		f.res.answers[fmt.Sprintf("h%d.example", i)] = [][]netip.Addr{addrs(fmt.Sprintf("93.184.%d.%d", 200+i/250, 1+i%250))}
	}
	for _, n := range []string{"news.example", "first.example", "update.googleapis.com"} {
		f.res.answers[n] = [][]netip.Addr{addrs("93.184.199.1")}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conns = append(f.conns, c)
			f.mu.Unlock()
			go io.Copy(c, c)
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		f.mu.Lock()
		for _, c := range f.conns {
			c.Close()
		}
		f.mu.Unlock()
	})
	return f
}

func (f *farm) proxy(t *testing.T, r Rules) (*Proxy, string) {
	p := New(r, f.res, "")
	p.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", f.ln.Addr().String())
	}
	return p, startProxy(t, p)
}

// tunnel opens a CONNECT tunnel and moves one byte through it; it returns the status.
func tunnel(t *testing.T, sock, authority string) (int, net.Conn) {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", authority, authority)
	br := bufio.NewReader(c)
	code := 0
	if _, err := fmt.Fscanf(br, "HTTP/1.1 %d", &code); err != nil {
		return 0, c
	}
	for {
		l, err := br.ReadString('\n')
		if err != nil || l == "\r\n" {
			break
		}
	}
	if code == 200 {
		c.Write([]byte{'x'})
		b := make([]byte, 1)
		if _, err := io.ReadFull(br, b); err != nil {
			return 0, c
		}
	}
	c.SetDeadline(time.Time{})
	return code, c
}

// A heavy page (150 connections to 60 hosts within two seconds, idle afterwards)
// fits, and the next navigation to a new host works.
func TestSlotsHeavyPageThenNavigation(t *testing.T) {
	f := newFarm(t, 60)
	_, sock := f.proxy(t, Rules{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	refused := 0
	for i := range 150 {
		wg.Go(func() {
			if code, _ := tunnel(t, sock, fmt.Sprintf("h%d.example:443", i%60)); code != 200 {
				mu.Lock()
				refused++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if refused != 0 {
		t.Fatalf("%d of 150 refused", refused)
	}
	if code, _ := tunnel(t, sock, "news.example:443"); code != 200 {
		t.Fatalf("the next navigation: %d", code)
	}
}

// At the active cap idle tunnels make room, a priority host and Chromium's own
// background hosts still get through, and every slot stays under the hard bound.
func TestSlotsIdleEvictionPriorityAndBound(t *testing.T) {
	old := activeWindow
	activeWindow = 200 * time.Millisecond
	t.Cleanup(func() { activeWindow = old })
	f := newFarm(t, 60)
	p, sock := f.proxy(t, Rules{Config: Config{MaxConns: 8, ConnsPerHost: 3}})
	for i := range 8 {
		if code, _ := tunnel(t, sock, fmt.Sprintf("h%d.example:443", i)); code != 200 {
			t.Fatalf("tunnel %d: %d", i, code)
		}
	}
	if code, _ := tunnel(t, sock, "h20.example:443"); code != 503 {
		t.Fatalf("over the active cap: %d", code)
	}
	if e := p.Recent(1); e[0].Outcome != ReasonLimit {
		t.Fatalf("logged %+v", e)
	}
	if code, _ := tunnel(t, sock, "update.googleapis.com:443"); code != 200 {
		t.Fatalf("background host: %d", code)
	}
	p.SetPriority([]string{"first.example"})
	if code, _ := tunnel(t, sock, "first.example:443"); code != 200 {
		t.Fatalf("priority host at the cap: %d", code)
	}
	time.Sleep(300 * time.Millisecond) // everything idle now
	// Many more tunnels than the hard bound (4 x 8): the idlest are closed for them.
	for i := range 100 {
		code, _ := tunnel(t, sock, fmt.Sprintf("h%d.example:443", i%60))
		if code != 200 {
			time.Sleep(250 * time.Millisecond) // the active ones go idle
			if code, _ = tunnel(t, sock, fmt.Sprintf("h%d.example:443", i%60)); code != 200 {
				t.Fatalf("tunnel %d after idling: %d", i, code)
			}
		}
		if st := p.Stats(); st.Slots > hardSlots(p.Rules().Config) {
			t.Fatalf("%+v over the hard bound", st)
		}
	}
	if st := p.Stats(); st.Evicted == 0 {
		t.Fatalf("%+v: nothing evicted", st)
	}
}

// The worker's cost with 500 idle and 200 active tunnels (defaults).
func TestSlotsResourceUse(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	old := activeWindow
	activeWindow = 500 * time.Millisecond
	t.Cleanup(func() { activeWindow = old })
	f := newFarm(t, 60)
	p, sock := f.proxy(t, Rules{Config: Config{ConnsPerHost: 64, ConnRate: 1000, RequestRate: 1000}})
	fds := func() int { e, _ := os.ReadDir("/proc/self/fd"); return len(e) }
	heap := func() uint64 { runtime.GC(); var m runtime.MemStats; runtime.ReadMemStats(&m); return m.HeapInuse }
	fd0, h0 := fds(), heap()
	open := func(n int) {
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() {
				if code, _ := tunnel(t, sock, fmt.Sprintf("h%d.example:443", i%60)); code != 200 {
					t.Errorf("tunnel %d: %d (%+v)", i, code, p.Stats())
				}
			})
		}
		wg.Wait()
	}
	open(250)
	time.Sleep(600 * time.Millisecond)
	open(250)
	time.Sleep(600 * time.Millisecond) // 500 idle
	open(200)                          // 200 active
	st := p.Stats()
	// Each tunnel is four descriptors in this one process: the test's client end, the
	// proxy's two ends and the echo farm's end; the worker alone holds two.
	t.Logf("500 idle + 200 active tunnels: %+v; descriptors +%d in this process, %d of them the proxy's, heap +%d KiB",
		st, fds()-fd0, 2*st.Slots, (heap()-h0)>>10)
	if st.Slots != 700 || st.Active != 200 {
		t.Fatalf("%+v", st)
	}
}
