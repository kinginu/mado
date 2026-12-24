package browser

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/kinginu/mado/internal/browser/egress"
	"github.com/kinginu/mado/internal/proto"
)

// fakeEngine runs "containers" as a fake DevTools server on the run directory's
// cdp.sock; Browser.close over its WebSocket or Stop/Remove ends one.
type fakeEngine struct {
	mu       sync.Mutex
	running  map[string]*fakeContainer
	runs     int
	maxAlive map[string]int
	orphans  []string
	specs    []containerSpec
	runErr   error
}

type fakeContainer struct {
	spec   containerSpec
	srv    *http.Server
	done   chan struct{}
	code   int
	once   sync.Once
	closed atomic.Bool
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{running: map[string]*fakeContainer{}, maxAlive: map[string]int{}}
}

func (c *fakeContainer) exit(code int) {
	c.once.Do(func() {
		c.code = code
		c.srv.Close()
		close(c.done)
	})
}

func (f *fakeEngine) Run(_ context.Context, s containerSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.runErr != nil {
		return f.runErr
	}
	if c := f.running[s.Name]; c != nil && !isClosed(c.done) {
		return errors.New("Conflict. The container name is already in use")
	}
	var run, name string
	for _, m := range s.Mounts {
		if m.Dst == "/run/mado" {
			run = m.Src
		}
	}
	for _, e := range s.Env {
		if v, ok := strings.CutPrefix(e, "MADO_CDP_SOCK="); ok {
			name = v
		}
	}
	if name == "" || strings.Contains(name, "/") {
		return errors.New("no MADO_CDP_SOCK")
	}
	ln, err := net.Listen("unix", filepath.Join(run, name))
	if err != nil {
		return err
	}
	f.runs++
	id := f.runs
	c := &fakeContainer{spec: s, done: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"Browser":"Chrome/1.0","webSocketDebuggerUrl":"ws://localhost/devtools/browser/fake-%d"}`, id)
	})
	mux.HandleFunc("/devtools/browser/", func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		for {
			_, b, err := ws.Read(r.Context())
			if err != nil {
				return
			}
			if strings.Contains(string(b), `"Browser.close"`) {
				go c.exit(0)
			}
			ws.Write(r.Context(), websocket.MessageText, []byte(`{"id":1,"result":{}}`))
		}
	})
	c.srv = &http.Server{Handler: mux}
	go c.srv.Serve(ln)
	f.running[s.Name] = c
	f.specs = append(f.specs, s)
	alive := 0
	for _, x := range f.running {
		if !isClosed(x.done) && x.spec.Labels[LabelInstance] == s.Labels[LabelInstance] {
			alive++
		}
	}
	f.maxAlive[s.Labels[LabelInstance]] = max(f.maxAlive[s.Labels[LabelInstance]], alive)
	return nil
}

func (f *fakeEngine) get(name string) *fakeContainer {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running[name]
}

func (f *fakeEngine) Wait(ctx context.Context, name string) (int, error) {
	c := f.get(name)
	if c == nil {
		return -1, errors.New("no such container")
	}
	<-c.done
	return c.code, nil
}

func (f *fakeEngine) Stop(_ context.Context, name string, _ time.Duration) error {
	if c := f.get(name); c != nil {
		c.exit(143)
	}
	return nil
}

func (f *fakeEngine) Remove(_ context.Context, name string) error {
	f.mu.Lock()
	c := f.running[name]
	delete(f.running, name)
	f.orphans = slices.DeleteFunc(f.orphans, func(s string) bool { return s == name })
	f.mu.Unlock()
	if c != nil {
		c.exit(137)
	}
	return nil
}

func (f *fakeEngine) Logs(context.Context, string, int) string { return "fake log\nERROR: fake crash" }

func (f *fakeEngine) List(_ context.Context, labels map[string]string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.orphans...), nil
}

func (f *fakeEngine) Rootless(context.Context) bool { return false }

func (f *fakeEngine) kill(name string) {
	if c := f.get(name); c != nil {
		c.exit(137)
	}
}

func (f *fakeEngine) runCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs
}

const k1, k2 = UserKey("0123456789abcdef"), UserKey("fedcba9876543210")

type events struct {
	mu   sync.Mutex
	list []RuntimeEvent
}

func (e *events) add(ev RuntimeEvent) { e.mu.Lock(); e.list = append(e.list, ev); e.mu.Unlock() }
func (e *events) kinds() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, ev := range e.list {
		out = append(out, ev.Kind)
	}
	return out
}

func (e *events) last(kind string) RuntimeEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := len(e.list) - 1; i >= 0; i-- {
		if e.list[i].Kind == kind {
			return e.list[i]
		}
	}
	return RuntimeEvent{}
}

func newTestRuntime(t *testing.T, eng *fakeEngine, mod func(*RuntimeConfig)) (*dockerRuntime, *events) {
	t.Helper()
	dir, err := os.MkdirTemp("", "mado-rt-") // short: Unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	cfg := RuntimeConfig{StateDir: filepath.Join(dir, "s"), Image: "img", IdleTimeout: time.Hour, StartTimeout: 5 * time.Second}
	if mod != nil {
		mod(&cfg)
	}
	r, err := newDockerRuntime(cfg, eng)
	if err != nil {
		t.Fatal(err)
	}
	ev := &events{}
	r.SetEventHandler(ev.add)
	t.Cleanup(func() { r.Close() })
	return r, ev
}

func waitUntil(t *testing.T, what string, f func() bool) {
	t.Helper()
	for range 200 {
		if f() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestDockerRunArgs(t *testing.T) {
	a := dockerRunArgs(containerSpec{Name: "mado-browser-x", Image: "mado-browser:1", User: "1000:1000", Memory: "2g",
		CPUs: "2", ShmSize: "1g", TmpSize: "512m", Pids: 512, ReadOnly: true, Seccomp: "/s/seccomp.json",
		Labels: map[string]string{LabelInstance: "x", LabelState: "y"},
		Mounts: []mount{{Src: "/s/profiles/x", Dst: "/profile"}, {Src: "/s/uploads/x", Dst: "/uploads", RO: true}},
		Args:   []string{"--no-sandbox"}})
	s := strings.Join(a, " ")
	for _, want := range []string{"run --detach --name mado-browser-x", "--network none", "--user 1000:1000", "--cap-drop ALL",
		"--security-opt no-new-privileges", "--pids-limit 512", "--memory 2g --memory-swap 2g", "--cpus 2", "--shm-size 1g",
		"--tmpfs /tmp:rw,nosuid,nodev,size=512m,mode=1777", "--read-only", "--security-opt seccomp=/s/seccomp.json",
		"--label org.mado.browser.instance=x", "--label org.mado.browser.state=y",
		"--mount type=bind,src=/s/profiles/x,dst=/profile", "--mount type=bind,src=/s/uploads/x,dst=/uploads,readonly",
		"mado-browser:1 --no-sandbox"} {
		if !strings.Contains(s, want) {
			t.Errorf("argv lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "-p ") || strings.Contains(s, "--publish") || strings.Contains(s, "--privileged") {
		t.Fatalf("argv publishes or privileges: %s", s)
	}
}

func TestRuntimeStartStopStatus(t *testing.T) {
	eng := newFakeEngine()
	r, _ := newTestRuntime(t, eng, nil)
	ctx := context.Background()
	if st, _ := r.Status(ctx, k1); st.State != proto.BrowserStopped {
		t.Fatalf("initial state %q", st.State)
	}
	ep, err := r.Start(ctx, k1, egress.Rules{})
	if err != nil {
		t.Fatal(err)
	}
	if ep.WSPath != "/devtools/browser/fake-1" || ep.Dial == nil || ep.DownloadsDir != r.dir("downloads", k1) {
		t.Fatalf("endpoint %+v", ep)
	}
	if v, err := ReadDevToolsVersion(ctx, ep.Dial); err != nil || v.Browser != "Chrome/1.0" {
		t.Fatalf("version %+v %v", v, err)
	}
	for _, d := range []string{"profiles", "downloads", "quarantine", "uploads", "run", "control"} {
		st, err := os.Stat(r.dir(d, k1))
		if err != nil || st.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", d, st.Mode(), err)
		}
	}
	if st, err := os.Stat(filepath.Join(r.RunDir(k1), "proxy.sock")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("proxy.sock: %v", err)
	}
	spec := eng.specs[0]
	if spec.User != fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()) || !spec.ReadOnly || spec.Seccomp == "" || spec.Name != "mado-browser-"+string(k1) {
		t.Fatalf("spec %+v", spec)
	}
	if st, _ := r.Status(ctx, k1); st.State != proto.BrowserRunning || st.LastUsed.IsZero() {
		t.Fatalf("state %+v", st)
	}
	// a second start returns the running instance and only replaces the rules
	ep2, err := r.Start(ctx, k1, egress.Rules{Deny: []string{"example.com"}})
	if err != nil || ep2.WSPath != ep.WSPath || eng.runCount() != 1 {
		t.Fatalf("restart: %v %+v runs %d", err, ep2, eng.runCount())
	}
	os.WriteFile(filepath.Join(r.dir("profiles", k1), "Cookies"), []byte("c"), 0o600)
	if err := r.Stop(ctx, k1, false); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.Status(ctx, k1); st.State != proto.BrowserStopped {
		t.Fatalf("after stop %q", st.State)
	}
	if _, err := os.Stat(filepath.Join(r.dir("profiles", k1), "Cookies")); err != nil {
		t.Fatal("stop lost the profile")
	}
	if eng.get(r.name(k1)) != nil {
		t.Fatal("container not removed")
	}
	// resume with the same profile, then clear it
	if _, err := r.Start(ctx, k1, egress.Rules{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Stop(ctx, k1, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.dir("profiles", k1), "Cookies")); !os.IsNotExist(err) {
		t.Fatal("clear kept the profile")
	}
	if st, err := os.Stat(r.dir("profiles", k1)); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatal("clear did not recreate an empty profile directory")
	}
}

func TestRuntimeConcurrentStartsOneContainer(t *testing.T) {
	eng := newFakeEngine()
	r, _ := newTestRuntime(t, eng, nil)
	var wg sync.WaitGroup
	paths := make([]string, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ep, err := r.Start(context.Background(), k1, egress.Rules{})
			if err != nil {
				t.Error(err)
			}
			paths[i] = ep.WSPath
		}()
	}
	// stops interleaved with starts never leave two containers for one user
	for range 3 {
		wg.Add(1)
		go func() { defer wg.Done(); r.Stop(context.Background(), k1, false) }()
	}
	wg.Wait()
	if eng.maxAlive[string(k1)] != 1 {
		t.Fatalf("%d containers alive at once", eng.maxAlive[string(k1)])
	}
}

func TestRuntimeIdleStopAndResume(t *testing.T) {
	eng := newFakeEngine()
	r, ev := newTestRuntime(t, eng, func(c *RuntimeConfig) { c.IdleTimeout = 300 * time.Millisecond })
	ctx := context.Background()
	if _, err := r.Start(ctx, k1, egress.Rules{}); err != nil {
		t.Fatal(err)
	}
	// touching keeps it alive
	for range 6 {
		time.Sleep(100 * time.Millisecond)
		r.Touch(k1)
	}
	if st, _ := r.Status(ctx, k1); st.State != proto.BrowserRunning {
		t.Fatalf("stopped although touched: %q", st.State)
	}
	waitUntil(t, "idle stop", func() bool { st, _ := r.Status(ctx, k1); return st.State == proto.BrowserStopped })
	waitUntil(t, "idle event", func() bool { return slices.Contains(ev.kinds(), RtIdleStop) })
	if _, err := r.Start(ctx, k1, egress.Rules{}); err != nil || eng.runCount() != 2 {
		t.Fatalf("resume: %v runs %d", err, eng.runCount())
	}
}

func TestRuntimeCrashRestart(t *testing.T) {
	old := crashBackoff
	crashBackoff = 20 * time.Millisecond
	t.Cleanup(func() { crashBackoff = old })
	eng := newFakeEngine()
	r, ev := newTestRuntime(t, eng, nil)
	ctx := context.Background()
	ep, err := r.Start(ctx, k1, egress.Rules{Deny: []string{"example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	eng.kill(r.name(k1))
	waitUntil(t, "restart", func() bool { return slices.Contains(ev.kinds(), RtRestarted) })
	if k := ev.kinds(); k[0] != RtCrashed {
		t.Fatalf("events %v", k)
	}
	st, _ := r.Status(ctx, k1)
	if st.State != proto.BrowserRunning {
		t.Fatalf("state %q", st.State)
	}
	ev.mu.Lock()
	ep2 := ev.list[len(ev.list)-1].Endpoint
	ev.mu.Unlock()
	if ep2.WSPath == ep.WSPath || ep2.WSPath == "" {
		t.Fatalf("restart endpoint %+v", ep2)
	}
	// the rules survive the restart
	in, _ := r.get(k1)
	if in.proxy.Rules().Deny[0] != "example.com" {
		t.Fatal("rules lost")
	}
	// repeated crashes end in state error
	for i := 0; i < crashLimit+1; i++ {
		n := eng.runCount()
		eng.kill(r.name(k1))
		waitUntil(t, "next state", func() bool {
			st, _ := r.Status(ctx, k1)
			return st.State == proto.BrowserError || eng.runCount() > n && st.State == proto.BrowserRunning
		})
	}
	waitUntil(t, "failed", func() bool { return slices.Contains(ev.kinds(), RtFailed) })
	if st, _ := r.Status(ctx, k1); st.State != proto.BrowserError || st.Error == "" {
		t.Fatalf("state %+v", st)
	}
	// a start from the worker resets the crash count
	if _, err := r.Start(ctx, k1, egress.Rules{}); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeStopDuringBackoffDoesNotRestart(t *testing.T) {
	old := crashBackoff
	crashBackoff = 300 * time.Millisecond
	t.Cleanup(func() { crashBackoff = old })
	eng := newFakeEngine()
	r, ev := newTestRuntime(t, eng, nil)
	ctx := context.Background()
	if _, err := r.Start(ctx, k1, egress.Rules{}); err != nil {
		t.Fatal(err)
	}
	eng.kill(r.name(k1))
	waitUntil(t, "crash", func() bool { return slices.Contains(ev.kinds(), RtCrashed) })
	if err := r.Stop(ctx, k1, false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(600 * time.Millisecond)
	if eng.runCount() != 1 || slices.Contains(ev.kinds(), RtRestarted) {
		t.Fatalf("restarted after a stop: runs %d events %v", eng.runCount(), ev.kinds())
	}
}

func TestRuntimeTwoUsersIsolated(t *testing.T) {
	eng := newFakeEngine()
	r, _ := newTestRuntime(t, eng, nil)
	ctx := context.Background()
	e1, err1 := r.Start(ctx, k1, egress.Rules{Deny: []string{"a.example"}})
	e2, err2 := r.Start(ctx, k2, egress.Rules{Deny: []string{"b.example"}})
	if err1 != nil || err2 != nil || e1.WSPath == e2.WSPath || e1.DownloadsDir == e2.DownloadsDir {
		t.Fatalf("%v %v %+v %+v", err1, err2, e1, e2)
	}
	if r.RunDir(k1) == r.RunDir(k2) {
		t.Fatal("shared run dir")
	}
	// each proxy logs on its own
	for _, k := range []UserKey{k1, k2} {
		c, err := net.Dial("unix", filepath.Join(r.RunDir(k), "proxy.sock"))
		if err != nil {
			t.Fatal(err)
		}
		host := map[UserKey]string{k1: "a.example", k2: "b.example"}[k]
		fmt.Fprintf(c, "CONNECT %s:443 HTTP/1.1\r\nHost: x\r\n\r\n", host)
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil || resp.StatusCode != 403 {
			t.Fatalf("%v %v", resp, err)
		}
		c.Close()
	}
	d1, d2 := r.Destinations(k1, 10), r.Destinations(k2, 10)
	if len(d1) != 1 || len(d2) != 1 || d1[0].Host != "a.example" || d2[0].Host != "b.example" {
		t.Fatalf("logs %+v %+v", d1, d2)
	}
	r.Stop(ctx, k1, true)
	if st, _ := r.Status(ctx, k2); st.State != proto.BrowserRunning {
		t.Fatal("stopping one user stopped the other")
	}
	// the stopped user's log is read from its file
	if d := r.Destinations(k1, 10); len(d) != 1 || d[0].Host != "a.example" {
		t.Fatalf("file log %+v", d)
	}
}

func TestRuntimeOrphansAndClose(t *testing.T) {
	eng := newFakeEngine()
	eng.orphans = []string{"mado-browser-old1", "mado-browser-old2"}
	r, _ := newTestRuntime(t, eng, nil)
	if len(eng.orphans) != 0 {
		t.Fatalf("orphans left: %v", eng.orphans)
	}
	ctx := context.Background()
	r.Start(ctx, k1, egress.Rules{})
	r.Start(ctx, k2, egress.Rules{})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	eng.mu.Lock()
	n := len(eng.running)
	eng.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d containers after Close", n)
	}
	if _, err := r.Start(ctx, k1, egress.Rules{}); err == nil {
		t.Fatal("start after Close")
	}
}

func TestRuntimeStartFailure(t *testing.T) {
	eng := newFakeEngine()
	eng.runErr = errors.New("docker run: image not found")
	r, ev := newTestRuntime(t, eng, nil)
	if _, err := r.Start(context.Background(), k1, egress.Rules{}); err == nil {
		t.Fatal("start succeeded")
	}
	st, _ := r.Status(context.Background(), k1)
	if st.State != proto.BrowserError || !strings.Contains(st.Error, "image not found") {
		t.Fatalf("state %+v", st)
	}
	if _, err := os.Stat(filepath.Join(r.RunDir(k1), "proxy.sock")); err == nil {
		// the listener is closed; the file may stay, but nothing answers
		if c, err := net.Dial("unix", filepath.Join(r.RunDir(k1), "proxy.sock")); err == nil {
			c.Close()
			t.Fatal("the proxy still listens after a failed start")
		}
	}
	if len(ev.kinds()) != 0 {
		t.Fatalf("events %v", ev.kinds())
	}
	if _, err := r.Start(context.Background(), UserKey("../../etc"), egress.Rules{}); err == nil {
		t.Fatal("a bad key was accepted")
	}
}

func TestDevToolsRelay(t *testing.T) {
	eng := newFakeEngine()
	r, _ := newTestRuntime(t, eng, nil)
	ctx := context.Background()
	ep, err := r.Start(ctx, k1, egress.Rules{})
	if err != nil {
		t.Fatal(err)
	}
	rl, err := StartDevToolsRelay(ctx, ep.Dial)
	if err != nil {
		t.Fatal(err)
	}
	defer rl.Close()
	if !strings.HasPrefix(rl.Addr(), "127.0.0.1:") {
		t.Fatalf("relay on %s", rl.Addr())
	}
	// the right URL works
	c, _, err := websocket.Dial(ctx, rl.URL(ep.WSPath), nil)
	if err != nil {
		t.Fatalf("relay dial: %v", err)
	}
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"id":1,"method":"Browser.getVersion"}`)); err != nil {
		t.Fatal(err)
	}
	if _, b, err := c.Read(ctx); err != nil || !strings.Contains(string(b), `"id":1`) {
		t.Fatalf("relay read %q %v", b, err)
	}
	c.CloseNow()
	base := "http://" + rl.Addr()
	for _, u := range []string{
		base + ep.WSPath, // no token
		base + "/" + strings.Repeat("0", 32) + ep.WSPath,  // a wrong token
		base + rl.URL(ep.WSPath)[len("ws://"+rl.Addr()):], // the right path without an upgrade
		base + rl.URL("/json/version")[len("ws://"+rl.Addr()):],
	} {
		resp, err := http.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 && resp.StatusCode != 403 {
			t.Errorf("%s: %d", u, resp.StatusCode)
		}
	}
	if _, _, err := websocket.Dial(ctx, "ws://"+rl.Addr()+ep.WSPath, nil); err == nil {
		t.Fatal("upgrade without the token accepted")
	}
	rl.Close()
	if _, err := net.Dial("tcp", rl.Addr()); err == nil {
		t.Fatal("relay still listening after Close")
	}
}

func TestRuntimeExternalStopIsNotACrash(t *testing.T) {
	eng := newFakeEngine()
	r, ev := newTestRuntime(t, eng, nil)
	ctx := context.Background()
	if _, err := r.Start(ctx, k1, egress.Rules{}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(r.ControlDir(k1), StopMarker), nil, 0o600)
	eng.kill(r.name(k1))
	waitUntil(t, "stopped event", func() bool { return slices.Contains(ev.kinds(), RtStopped) })
	time.Sleep(100 * time.Millisecond)
	if st, _ := r.Status(ctx, k1); st.State != proto.BrowserStopped || eng.runCount() != 1 || slices.Contains(ev.kinds(), RtCrashed) {
		t.Fatalf("state %q runs %d events %v", st.State, eng.runCount(), ev.kinds())
	}
	if fileExists(filepath.Join(r.ControlDir(k1), StopMarker)) {
		t.Fatal("marker left behind")
	}
}

// A profile over its cap stops the running instance with a reason, a start is then
// refused, and clearing the profile lets it start again.
func TestRuntimeQuota(t *testing.T) {
	eng := newFakeEngine()
	r, ev := newTestRuntime(t, eng, func(c *RuntimeConfig) {
		c.ProfileMaxMB, c.DownloadsMaxMB, c.QuotaEvery = 1, 1, 30*time.Millisecond
	})
	ctx := context.Background()
	if _, err := r.Start(ctx, k1, egress.Rules{}); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Create(filepath.Join(r.dir("profiles", k1), "Cookies"))
	f.Write(make([]byte, 2<<20))
	f.Close()
	waitUntil(t, "quota event", func() bool { return slices.Contains(ev.kinds(), RtQuota) })
	st, _ := r.Status(ctx, k1)
	if st.State != proto.BrowserError || !strings.Contains(st.Error, "profile") || st.ProfileMB < 2 {
		t.Fatalf("%+v", st)
	}
	if _, err := r.Start(ctx, k1, egress.Rules{}); !errors.Is(err, ErrOverQuota) {
		t.Fatalf("start over the cap: %v", err)
	}
	if err := r.Stop(ctx, k1, true); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Start(ctx, k1, egress.Rules{}); err != nil {
		t.Fatalf("after clearing: %v", err)
	}
	// Downloads count the quarantine too.
	os.WriteFile(filepath.Join(r.dir("quarantine", k1), "big"), make([]byte, 2<<20), 0o600)
	waitUntil(t, "second quota event", func() bool {
		n := 0
		for _, k := range ev.kinds() {
			if k == RtQuota {
				n++
			}
		}
		return n == 2
	})
	if e := ev.last(RtQuota).Error; !strings.Contains(e, "downloads") {
		t.Fatal(e)
	}
}

// The container writes the run directory: a stop marker planted there is not a
// stop, a marker that is a link is not trusted, and a link planted at the DevTools
// socket's name is never dialed.
func TestRuntimeRunDirTraps(t *testing.T) {
	old := crashBackoff
	crashBackoff = 20 * time.Millisecond
	t.Cleanup(func() { crashBackoff = old })
	eng := newFakeEngine()
	r, ev := newTestRuntime(t, eng, nil)
	ctx := context.Background()
	ep, err := r.Start(ctx, k1, egress.Rules{})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(r.RunDir(k1), StopMarker), nil, 0o600)
	target := filepath.Join(t.TempDir(), "real-marker")
	os.WriteFile(target, nil, 0o600)
	os.Symlink(target, filepath.Join(r.ControlDir(k1), StopMarker))
	eng.kill(r.name(k1))
	waitUntil(t, "crash", func() bool { return slices.Contains(ev.kinds(), RtCrashed) })
	if slices.Contains(ev.kinds(), RtStopped) || !fileExists(target) {
		t.Fatalf("events %v", ev.kinds())
	}
	waitUntil(t, "restart", func() bool { return slices.Contains(ev.kinds(), RtRestarted) })
	ep = ev.last(RtRestarted).Endpoint

	// A decoy socket of the worker's uid (the Docker socket, say) behind a link.
	decoy := filepath.Join(t.TempDir(), "decoy.sock")
	dl, err := net.Listen("unix", decoy)
	if err != nil {
		t.Fatal(err)
	}
	defer dl.Close()
	var hits atomic.Int64
	go func() {
		for {
			c, err := dl.Accept()
			if err != nil {
				return
			}
			hits.Add(1)
			c.Close()
		}
	}()
	run := r.RunDir(k1)
	ents, _ := os.ReadDir(run)
	swapped := 0
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "cdp-") {
			os.Remove(filepath.Join(run, e.Name()))
			os.Symlink(decoy, filepath.Join(run, e.Name()))
			swapped++
		}
	}
	if swapped != 1 {
		t.Fatalf("%d DevTools sockets in %v", swapped, ents)
	}
	if _, err := ReadDevToolsVersion(ctx, ep.Dial); err == nil {
		t.Fatal("dialed through a link")
	}
	if hits.Load() != 0 {
		t.Fatal("the decoy socket was reached")
	}
	// A regular file at the name is refused too.
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "cdp-") {
			os.Remove(filepath.Join(run, e.Name()))
			os.WriteFile(filepath.Join(run, e.Name()), nil, 0o600)
		}
	}
	if _, err := ReadDevToolsVersion(ctx, ep.Dial); err == nil {
		t.Fatal("dialed a regular file")
	}
}
