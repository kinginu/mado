package browser_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	browserimage "github.com/kinginu/mado/deploy/browser"
	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/egress"
	"github.com/kinginu/mado/internal/browser/testsite"
	"github.com/kinginu/mado/internal/proto"
)

// The runtime against real Docker (DESIGN §36.19). Skipped without Docker or the
// image; MADO_BROWSER_IMAGE names a locally built image, MADO_BROWSER_BUILD=1 also
// builds it from the embedded context first.

func testImage() string {
	if v := os.Getenv("MADO_BROWSER_IMAGE"); v != "" {
		return v
	}
	return browserimage.DefaultImage
}

// rebindResolver answers a public-looking name with loopback and passes the rest on.
type rebindResolver struct{}

func (rebindResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	if strings.TrimSuffix(host, ".") == "rebind.mado-test.example" {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	return net.DefaultResolver.LookupNetIP(ctx, network, host)
}

func docker(t *testing.T, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	return strings.TrimSpace(string(b)), err
}

func TestRuntimeImageBuild(t *testing.T) {
	if os.Getenv("MADO_BROWSER_BUILD") != "1" {
		t.Skip("set MADO_BROWSER_BUILD=1 (and MADO_BROWSER_IMAGE) to build the image")
	}
	browsertest.RequireDocker(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	var out strings.Builder
	v, err := browser.BuildImage(ctx, "docker", testImage(), "", false, &out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if err := browser.CheckImage(ctx, "docker", testImage()); err != nil {
		t.Fatal(err)
	}
	t.Logf("built %s with chromium %s", testImage(), v)
}

// trap listens on every host interface and counts connections that reach it.
type trap struct {
	ln net.Listener
	n  atomic.Int64
}

func newTrap(t *testing.T) *trap {
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	tr := &trap{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			tr.n.Add(1)
			c.Close()
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return tr
}

func (tr *trap) port() int { return tr.ln.Addr().(*net.TCPAddr).Port }

type evLog struct {
	mu sync.Mutex
	ev []browser.RuntimeEvent
}

func (l *evLog) add(e browser.RuntimeEvent) { l.mu.Lock(); l.ev = append(l.ev, e); l.mu.Unlock() }
func (l *evLog) find(kind string, user browser.UserKey) *browser.RuntimeEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.ev) - 1; i >= 0; i-- {
		if l.ev[i].Kind == kind && l.ev[i].User == user {
			e := l.ev[i]
			return &e
		}
	}
	return nil
}

func memUsage(t *testing.T, name string) string {
	o, _ := docker(t, "stats", "--no-stream", "--format", "{{.MemUsage}}", name)
	return o
}

func TestRuntimeDockerIntegration(t *testing.T) {
	image := testImage()
	browsertest.RequireDocker(t, image)
	t.Setenv(egress.TestEnv, "1")
	ctx := context.Background()

	site := testsite.Start()
	defer site.Close()
	siteAddr := strings.TrimPrefix(site.URL, "http://")
	_, sp, _ := net.SplitHostPort(siteAddr)
	var sitePort int
	fmt.Sscan(sp, &sitePort)
	tr := newTrap(t)

	base := os.TempDir()
	prefix := "mado-it-" // MADO_BROWSER_PREFIX overrides the container name prefix
	if v := os.Getenv("MADO_BROWSER_PREFIX"); v != "" {
		prefix = v
	}
	os.MkdirAll(base, 0o700)
	dir, err := os.MkdirTemp(base, "mado-it-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	// an orphan of this state dir from an "earlier run" is removed at start
	orphan := prefix + "orphan"
	docker(t, "rm", "-f", orphan)
	if o, err := docker(t, "run", "-d", "--name", orphan, "--network", "none", "--label", browser.LabelState+"="+browser.StateLabel(dir),
		"--entrypoint", "sleep", image, "300"); err != nil {
		t.Fatalf("orphan: %v %s", err, o)
	}

	rt, err := browser.NewDockerRuntime(browser.RuntimeConfig{Image: image, StateDir: dir, ContainerPrefix: prefix,
		IdleTimeout: time.Hour, Resolver: rebindResolver{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		rt.Close()
		out, _ := docker(t, "ps", "-a", "--filter", "label="+browser.LabelState+"="+browser.StateLabel(dir), "--format", "{{.Names}}")
		if out != "" {
			t.Errorf("containers left after Close: %s", out)
			docker(t, append([]string{"rm", "-f"}, strings.Fields(out)...)...)
		}
	})
	if _, err := docker(t, "inspect", orphan); err == nil {
		docker(t, "rm", "-f", orphan)
		t.Fatal("the orphan container survived the runtime's start")
	}
	evs := &evLog{}
	rt.(interface {
		SetEventHandler(func(browser.RuntimeEvent))
	}).SetEventHandler(evs.add)

	u1, u2 := browser.UserKey("0123456789abcdef"), browser.UserKey("fedcba9876543210")
	rules := egress.Rules{Config: egress.Config{Ports: []int{80, 443, sitePort, tr.port()}, TestAllow: []string{siteAddr}},
		HubHosts: []string{"hub.mado-test.example"}}

	t0 := time.Now()
	ep, err := rt.Start(ctx, u1, rules)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("cold start (empty profile): %v", time.Since(t0))
	name1 := prefix + string(u1)
	tb := openTab(t, ctx, ep, false)

	t.Run("version headful sandboxed", func(t *testing.T) {
		var v struct{ Product, UserAgent, ProtocolVersion string }
		if err := tb.d.Call(ctx, "", "Browser.getVersion", nil, &v); err != nil {
			t.Fatal(err)
		}
		t.Logf("Browser.getVersion: %s / %s", v.Product, v.UserAgent)
		if !strings.HasPrefix(v.Product, "Chrome/") || strings.Contains(v.UserAgent, "Headless") {
			t.Fatalf("not a headful Chromium: %+v", v)
		}
		if e := tb.navigate(t, ctx, "chrome://sandbox"); e != "" {
			t.Fatal(e)
		}
		s := tb.eval(t, ctx, deepText)
		for _, want := range []string{"Namespace", "Seccomp-BPF sandbox Yes", "You are adequately sandboxed"} {
			if !strings.Contains(s, want) {
				t.Errorf("chrome://sandbox lacks %q: %s", want, s)
			}
		}
		var shot struct{ Data string }
		if err := tb.d.Call(ctx, tb.sid, "Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": 50}, &shot); err != nil || len(shot.Data) < 100 {
			t.Fatalf("screenshot on the virtual display: %v", err)
		}
	})

	t.Run("flags and policies", func(t *testing.T) {
		tb.navigate(t, ctx, "chrome://version")
		s := tb.eval(t, ctx, deepText)
		for _, f := range []string{"--user-data-dir=/profile", "--remote-debugging-port=9222", "--no-first-run", "--no-default-browser-check",
			"--proxy-server=http://127.0.0.1:3128", "--proxy-bypass-list=<-loopback>", "--disable-quic",
			"--webrtc-ip-handling-policy=disable_non_proxied_udp", "--disable-background-networking", "--lang=ja-JP,en-US", "--window-size=1280,800"} {
			if !strings.Contains(s, f) {
				t.Errorf("chrome://version command line lacks %s", f)
			}
		}
		tb.navigate(t, ctx, "chrome://policy")
		time.Sleep(500 * time.Millisecond)
		s = tb.eval(t, ctx, deepText)
		var pol map[string]any
		raw, _ := browserimage.Context.ReadFile("policies.json")
		json.Unmarshal(raw, &pol)
		for name := range pol {
			i := strings.Index(s, " "+name+" ")
			if i < 0 {
				t.Errorf("policy %s not listed", name)
				continue
			}
			row := s[i:min(len(s), i+400)]
			if !strings.Contains(row, "Mandatory OK") && !strings.Contains(row, "Mandatory Deprecated") {
				t.Errorf("policy %s not active: %s", name, row[:min(len(row), 200)])
			}
			if strings.Contains(row, "Mandatory Deprecated") {
				t.Logf("policy %s is deprecated in this Chromium (still applied)", name)
			}
		}
		// every command-line flag is known: chrome://policy lists the ones it parsed
		if !strings.Contains(s, "webrtc-ip-handling-policy") || !strings.Contains(s, "proxy-bypass-list") {
			t.Errorf("flags not reported as recognised")
		}
		if strings.Contains(s, "Unknown policy") {
			t.Errorf("an unknown policy: %s", s)
		}
	})

	t.Run("public site", func(t *testing.T) {
		if e := tb.navigate(t, ctx, "https://example.com/"); e != "" {
			t.Skipf("example.com unreachable from this host (%s)", e)
		}
		if title := tb.eval(t, ctx, "document.title"); title != "Example Domain" {
			t.Fatalf("title %q", title)
		}
		found := false
		for _, d := range rt.Destinations(u1, 100) {
			if d.Host == "example.com" && d.Port == 443 && d.Outcome == egress.OutcomeOK {
				found = true
			}
		}
		if !found {
			t.Fatalf("example.com not in the destination log: %+v", rt.Destinations(u1, 20))
		}
	})

	t.Run("test site with and without test_allow", func(t *testing.T) {
		if e := tb.navigate(t, ctx, site.URL+"/shop"); e != "" {
			t.Fatal(e)
		}
		if title := tb.eval(t, ctx, "document.title"); !strings.Contains(strings.ToLower(title), "shop") {
			t.Fatalf("test site title %q", title)
		}
		t.Setenv(egress.TestEnv, "")
		tb.navigate(t, ctx, site.URL+"/account")
		if body := tb.eval(t, ctx, "document.body.innerText"); !strings.Contains(body, "private_address") {
			t.Fatalf("test site reachable without MADO_BROWSER_TEST: %q", body)
		}
		t.Setenv(egress.TestEnv, "1")
		norules := rules
		norules.Config.TestAllow = nil
		rt.SetRules(u1, norules)
		tb.navigate(t, ctx, site.URL+"/account")
		if body := tb.eval(t, ctx, "document.body.innerText"); !strings.Contains(body, "private_address") {
			t.Fatalf("test site reachable without test_allow: %q", body)
		}
		rt.SetRules(u1, rules)
	})

	t.Run("private destinations refused", func(t *testing.T) {
		p := tr.port()
		targets := []string{
			fmt.Sprintf("http://127.0.0.1:%d/", p),
			fmt.Sprintf("https://127.0.0.1:%d/", p),
			fmt.Sprintf("http://localhost:%d/", p),
			fmt.Sprintf("http://[::1]:%d/", p),
			fmt.Sprintf("http://172.17.0.1:%d/", p),
			fmt.Sprintf("http://100.100.100.100:%d/", p),
			"http://169.254.169.254/latest/meta-data/",
			fmt.Sprintf("http://2130706433:%d/", p),
			fmt.Sprintf("http://rebind.mado-test.example:%d/", p),
			fmt.Sprintf("https://rebind.mado-test.example:%d/", p),
			"https://hub.mado-test.example/",
			"http://127.0.0.1:9222/json/version", // the container's own DevTools port: proxied, so refused
		}
		for _, u := range targets {
			e := tb.navigate(t, ctx, u)
			body := tb.eval(t, ctx, "document.body ? document.body.innerText : ''")
			if e == "" && !strings.Contains(body, "refused") {
				t.Errorf("%s: loaded %q", u, body)
			}
		}
		if n := tr.n.Load(); n != 0 {
			t.Fatalf("%d connections reached the host listener", n)
		}
		outcomes := map[string]string{} // the newest outcome per host:port
		for _, d := range rt.Destinations(u1, 200) {
			if k := fmt.Sprintf("%s:%d", d.Host, d.Port); outcomes[k] == "" {
				outcomes[k] = d.Outcome
			}
		}
		at := func(h string) string { return fmt.Sprintf("%s:%d", h, p) }
		for host, want := range map[string]string{at("127.0.0.1"): egress.ReasonPrivate, at("localhost"): egress.ReasonPrivate,
			at("::1"): egress.ReasonPrivate, at("172.17.0.1"): egress.ReasonPrivate, at("100.100.100.100"): egress.ReasonPrivate,
			"169.254.169.254:80": egress.ReasonPrivate, at("rebind.mado-test.example"): egress.ReasonPrivate,
			"hub.mado-test.example:443": egress.ReasonHub, "127.0.0.1:9222": egress.ReasonPort} {
			if outcomes[host] != want {
				t.Errorf("%s: outcome %q, want %q", host, outcomes[host], want)
			}
		}
		if ev := evs.find(browser.RtBlocked, u1); ev == nil || ev.Blocked == nil {
			t.Error("no blocked event")
		}
	})

	t.Run("no network inside the container", func(t *testing.T) {
		for _, c := range []string{
			"UDP-SENDTO:1.1.1.1:53", // a STUN or QUIC packet would go like this
			"UDP-SENDTO:172.17.0.1:53",
			"UDP-SENDTO:[2606:4700:4700::1111]:443",
			"TCP:1.1.1.1:443,connect-timeout=3",
			fmt.Sprintf("TCP:172.17.0.1:%d,connect-timeout=3", tr.port()),
			fmt.Sprintf("TCP:127.0.0.1:%d,connect-timeout=3", tr.port()),
		} {
			out, err := docker(t, "exec", name1, "sh", "-c", "echo probe | socat -T2 -u - "+c)
			if err == nil {
				t.Errorf("%v succeeded inside the container: %s", c, out)
			} else if !strings.Contains(out, "unreachable") && !strings.Contains(out, "not permitted") && !strings.Contains(out, "Address family") {
				t.Logf("%v: %s", c, out)
			}
		}
		ifs, _ := docker(t, "exec", name1, "cat", "/proc/net/dev")
		for _, l := range strings.Split(ifs, "\n")[2:] {
			if f := strings.Fields(l); len(f) > 0 && f[0] != "lo:" {
				t.Errorf("interface %s in the container", f[0])
			}
		}
		if tr.n.Load() != 0 {
			t.Fatal("a connection reached the host")
		}
	})

	t.Run("read-only root", func(t *testing.T) {
		for _, p := range []string{"/etc/x", "/usr/x", "/x", "/uploads/x", "/home/x"} {
			if out, err := docker(t, "exec", name1, "touch", p); err == nil {
				t.Errorf("wrote %s: %s", p, out)
			}
		}
		for _, p := range []string{"/tmp/x", "/dev/shm/x", "/profile/x", "/downloads/x"} {
			if out, err := docker(t, "exec", name1, "touch", p); err != nil {
				t.Errorf("could not write %s: %s", p, out)
			}
		}
		os.Remove(filepath.Join(dir, "profiles", string(u1), "x"))
		os.Remove(filepath.Join(dir, "downloads", string(u1), "x"))
	})

	t.Run("limits", func(t *testing.T) {
		out, err := docker(t, "inspect", "--format",
			"{{.HostConfig.Memory}} {{.HostConfig.MemorySwap}} {{.HostConfig.NanoCpus}} {{.HostConfig.PidsLimit}} {{.HostConfig.ShmSize}} "+
				"{{.HostConfig.ReadonlyRootfs}} {{.HostConfig.NetworkMode}} {{.HostConfig.CapDrop}} {{.HostConfig.Privileged}} "+
				"{{.HostConfig.PublishAllPorts}} {{len .HostConfig.PortBindings}} {{.Config.User}} {{json .HostConfig.SecurityOpt}}", name1)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("inspect: %.200s", out)
		want := fmt.Sprintf("2147483648 2147483648 2000000000 4096 1073741824 true none [ALL] false false 0 %d:%d", os.Getuid(), os.Getgid())
		if !strings.HasPrefix(out, want) || !strings.Contains(out, "no-new-privileges") || !strings.Contains(out, "seccomp") {
			t.Fatalf("inspect %q, want prefix %q", out, want)
		}
		tmp, _ := docker(t, "exec", name1, "sh", "-c", "df -k /tmp /dev/shm | tail -2")
		t.Logf("tmpfs: %s", tmp)
	})

	t.Run("sockets closed to other users", func(t *testing.T) {
		run := filepath.Join(dir, "run", string(u1))
		st, _ := os.Stat(run)
		if st.Mode().Perm() != 0o700 {
			t.Fatalf("run dir %v", st.Mode())
		}
		cdpSock, _ := filepath.Glob(filepath.Join(run, "cdp-*.sock"))
		if len(cdpSock) != 1 || len(filepath.Base(cdpSock[0])) != len("cdp-.sock")+32 {
			t.Fatalf("DevTools socket %v: one, with a 128-bit name", cdpSock)
		}
		socks := []string{filepath.Base(cdpSock[0]), "proxy.sock"}
		for _, s := range socks {
			st, err := os.Stat(filepath.Join(run, s))
			if err != nil || st.Mode().Perm()&0o077 != 0 {
				t.Fatalf("%s: %v %v", s, st.Mode(), err)
			}
		}
		// another uid on the same host (nobody) cannot reach either socket
		for _, s := range socks {
			out, err := docker(t, "run", "--rm", "--name", prefix+"other", "--network", "none", "--user", "65534:65534",
				"--mount", "type=bind,src="+filepath.Join(dir, "run")+",dst=/r,readonly", "--entrypoint", "socat", image,
				"-u", "OPEN:/dev/null", "UNIX-CONNECT:/r/"+string(u1)+"/"+s)
			if err == nil || !strings.Contains(out, "Permission denied") {
				t.Errorf("uid 65534 on %s: %v %s", s, err, out)
			}
		}
	})

	t.Run("five tabs memory", func(t *testing.T) {
		t.Logf("memory idle (one tab): %s", memUsage(t, name1))
		for i := range 5 {
			tt := openTab(t, ctx, ep, true)
			if i%2 == 0 {
				tt.navigate(t, ctx, "https://example.com/")
			} else {
				tt.navigate(t, ctx, site.URL+"/shop")
			}
		}
		time.Sleep(2 * time.Second)
		t.Logf("memory with five more tabs: %s", memUsage(t, name1))
	})

	t.Run("persistence and clear_profile", func(t *testing.T) {
		tb.navigate(t, ctx, site.URL+"/")
		tb.eval(t, ctx, `document.cookie = "mado_rt=kept; Max-Age=86400; path=/"`)
		if c := tb.eval(t, ctx, "document.cookie"); !strings.Contains(c, "mado_rt=kept") {
			t.Fatalf("cookie not set: %q", c)
		}
		if err := rt.Stop(ctx, u1, false); err != nil {
			t.Fatal(err)
		}
		if _, err := docker(t, "inspect", name1); err == nil {
			t.Fatal("container still there after Stop")
		}
		t1 := time.Now()
		ep2, err := rt.Start(ctx, u1, rules)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("warm start (existing profile): %v", time.Since(t1))
		tb2 := openTab(t, ctx, ep2, false)
		tb2.navigate(t, ctx, site.URL+"/")
		if c := tb2.eval(t, ctx, "document.cookie"); !strings.Contains(c, "mado_rt=kept") {
			t.Fatalf("cookie lost over stop/start: %q", c)
		}
		if err := rt.Stop(ctx, u1, true); err != nil {
			t.Fatal(err)
		}
		ep3, err := rt.Start(ctx, u1, rules)
		if err != nil {
			t.Fatal(err)
		}
		tb3 := openTab(t, ctx, ep3, false)
		tb3.navigate(t, ctx, site.URL+"/")
		if c := tb3.eval(t, ctx, "document.cookie"); strings.Contains(c, "mado_rt") {
			t.Fatalf("cookie survived clear_profile: %q", c)
		}
		tb3.eval(t, ctx, `document.cookie = "mado_rt=u1; Max-Age=86400; path=/"`)
		ep = ep3
	})

	t.Run("two users isolated", func(t *testing.T) {
		epB, err := rt.Start(ctx, u2, rules)
		if err != nil {
			t.Fatal(err)
		}
		tbB := openTab(t, ctx, epB, false)
		tbB.navigate(t, ctx, site.URL+"/")
		if c := tbB.eval(t, ctx, "document.cookie"); strings.Contains(c, "mado_rt") {
			t.Fatalf("user 2 sees user 1's cookie: %q", c)
		}
		tbB.navigate(t, ctx, "http://rebind.mado-test.example:443/")
		d1, d2 := rt.Destinations(u1, 500), rt.Destinations(u2, 500)
		if len(d2) == 0 {
			t.Fatal("no log for user 2")
		}
		for _, d := range d1 {
			if d.Time.After(time.Now().Add(-2*time.Second)) && d.Host == "rebind.mado-test.example" && d.Port == 443 && d.Addr == "" {
				t.Fatal("user 2's request in user 1's log")
			}
		}
		if epB.WSPath == ep.WSPath || epB.DownloadsDir == ep.DownloadsDir {
			t.Fatal("shared endpoint")
		}
		names, _ := docker(t, "ps", "--filter", "label="+browser.LabelState+"="+browser.StateLabel(dir), "--format", "{{.Names}}")
		if got := strings.Fields(names); len(got) != 2 {
			t.Fatalf("containers %v", got)
		}
		rt.Stop(ctx, u2, false)
	})

	t.Run("crash recovery", func(t *testing.T) {
		kill := `for p in /proc/[0-9]*; do c=$(tr '\0' ' ' < $p/cmdline 2>/dev/null); case "$c" in "/usr/lib/chromium/chromium --user-data-dir"*) kill -9 ${p#/proc/};; esac; done`
		if out, err := docker(t, "exec", name1, "bash", "-c", kill); err != nil {
			t.Logf("kill: %v %s", err, out)
		}
		deadline := time.Now().Add(60 * time.Second)
		for evs.find(browser.RtRestarted, u1) == nil && time.Now().Before(deadline) {
			time.Sleep(200 * time.Millisecond)
		}
		ev := evs.find(browser.RtRestarted, u1)
		if ev == nil || evs.find(browser.RtCrashed, u1) == nil {
			t.Fatal("no crash and restart")
		}
		tbR := openTab(t, ctx, ev.Endpoint, false)
		tbR.navigate(t, ctx, site.URL+"/")
		if c := tbR.eval(t, ctx, "document.cookie"); !strings.Contains(c, "mado_rt=u1") {
			t.Logf("cookie after a hard kill: %q (Chromium had not flushed it yet)", c)
		}
		if st, _ := rt.Status(ctx, u1); st.State != proto.BrowserRunning {
			t.Fatalf("state %q", st.State)
		}
		ep = ev.Endpoint
	})

	t.Run("idle stop and resume", func(t *testing.T) {
		dir2, _ := os.MkdirTemp(base, "mado-it-idle-")
		defer os.RemoveAll(dir2)
		rt2, err := browser.NewDockerRuntime(browser.RuntimeConfig{Image: image, StateDir: dir2, ContainerPrefix: prefix + "idle-",
			IdleTimeout: 3 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		defer rt2.Close()
		ev2 := &evLog{}
		rt2.(interface {
			SetEventHandler(func(browser.RuntimeEvent))
		}).SetEventHandler(ev2.add)
		if _, err := rt2.Start(ctx, u2, egress.Rules{}); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(30 * time.Second)
		for ev2.find(browser.RtIdleStop, u2) == nil && time.Now().Before(deadline) {
			time.Sleep(200 * time.Millisecond)
		}
		if st, _ := rt2.Status(ctx, u2); st.State != proto.BrowserStopped || ev2.find(browser.RtIdleStop, u2) == nil {
			t.Fatalf("not stopped when idle: %q", st.State)
		}
		if _, err := docker(t, "inspect", prefix+"idle-"+string(u2)); err == nil {
			t.Fatal("idle container still there")
		}
		if _, err := rt2.Start(ctx, u2, egress.Rules{}); err != nil {
			t.Fatalf("resume: %v", err)
		}
	})

	t.Run("relay", func(t *testing.T) {
		rl, err := browser.StartDevToolsRelay(ctx, ep.Dial)
		if err != nil {
			t.Fatal(err)
		}
		defer rl.Close()
		d, err := browser.DialRawDevTools(ctx, func(ctx context.Context) (net.Conn, error) {
			var dd net.Dialer
			return dd.DialContext(ctx, "tcp", rl.Addr())
		}, "/"+strings.TrimPrefix(rl.URL(ep.WSPath), "ws://"+rl.Addr()+"/"))
		if err != nil {
			t.Fatalf("through the relay: %v", err)
		}
		var v struct{ Product string }
		if err := d.Call(ctx, "", "Browser.getVersion", nil, &v); err != nil || v.Product == "" {
			t.Fatalf("getVersion through the relay: %v", err)
		}
		d.Close()
	})

	if testing.Verbose() {
		names := []string{}
		for _, e := range rt.Destinations(u1, 30) {
			names = append(names, fmt.Sprintf("%s:%d=%s", e.Host, e.Port, e.Outcome))
		}
		slices.Sort(names)
		t.Logf("destinations: %v", slices.Compact(names))
	}
}
