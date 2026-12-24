package browser_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/egress"
)

// victimTree is a host directory outside every bind mount, with files the worker's
// uid may read; nothing in it may be read, written or deleted by the keeper.
type victimTree struct {
	dir  string
	want map[string]string
}

func newVictim(t *testing.T) *victimTree {
	t.Helper()
	base := filepath.Join(os.TempDir(), "mado-muse-h2")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, "victim-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	v := &victimTree{dir: dir, want: map[string]string{"secret.txt": "HOST SECRET credentials", "g-dirswap": "keep me", "g-big": "keep too", "g-rel2": "and me"}}
	for n, s := range v.want {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return v
}

func (v *victimTree) check(t *testing.T) {
	t.Helper()
	ents, _ := os.ReadDir(v.dir)
	if len(ents) != len(v.want) {
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Errorf("the victim directory changed: %v", names)
	}
	for n, s := range v.want {
		if b, err := os.ReadFile(filepath.Join(v.dir, n)); err != nil || string(b) != s {
			t.Errorf("victim %s: %q %v", n, b, err)
		}
	}
}

func dexec(t *testing.T, name, script string) {
	t.Helper()
	if out, err := docker(t, "exec", name, "sh", "-c", script); err != nil {
		t.Fatalf("docker exec %q: %v: %s", script, err, out)
	}
}

// A compromised browser (docker exec stands in for it) plants every kind of trap in
// /downloads and forges completed-download events: the worker reads nothing outside
// the tree, writes and deletes nothing outside it, and every such download fails.
func TestDownloadTrapsRealContainer(t *testing.T) {
	_, ep, key := browsertest.StartBrowser(t, egress.Rules{})
	prefix := "mado-bt-"
	if v := os.Getenv("MADO_BROWSER_PREFIX"); v != "" {
		prefix = v
	}
	name := prefix + string(key)
	if ep.QuarantineDir == "" || strings.HasPrefix(ep.QuarantineDir, ep.DownloadsDir+"/") {
		t.Fatalf("quarantine %q inside the container's tree %q", ep.QuarantineDir, ep.DownloadsDir)
	}
	v := newVictim(t)
	secret := filepath.Join(v.dir, "secret.txt")
	rel, _ := filepath.Rel(filepath.Join(ep.DownloadsDir, "b1"), secret)

	f, _ := newFake()
	k := browser.NewKeeper(f, browser.DownloadOptions{Dir: ep.DownloadsDir, Quarantine: ep.QuarantineDir, MaxBytes: 1 << 20})
	defer k.Close()
	ctx := context.Background()
	if err := k.Start(ctx, "b1", browser.Tab{ID: "T1"}); err != nil {
		t.Fatal(err)
	}
	// The planted sidecar is the hash of the secret: once trusted, Open served it.
	sum := sha256.Sum256([]byte(v.want["secret.txt"]))
	side := fmt.Sprintf(`{"id":"g-side","name":"a.txt","mime":"text/plain","size":%d,"sha256":"%s","state":"done"}`,
		len(v.want["secret.txt"]), hex.EncodeToString(sum[:]))
	dexec(t, name, fmt.Sprintf(`cd /downloads/b1 &&
		ln -s %[1]s g-abs && ln -s %[2]s g-rel && ln -s g-orig g-inner &&
		mkfifo g-fifo && mkdir g-dir && echo original > g-orig && ln g-orig g-hard &&
		ln -s %[1]s g-side && printf '%%s' '%[3]s' > g-side.json`, secret, rel, side))

	forge := func(guid string) browser.Download {
		f.Emit("Browser.downloadWillBegin", "", map[string]any{"guid": guid, "url": "https://evil.example/x", "suggestedFilename": "a.txt"})
		f.Emit("Browser.downloadProgress", "", map[string]any{"guid": guid, "totalBytes": 10, "receivedBytes": 10, "state": "completed"})
		list, _ := k.List(ctx)
		for _, d := range list {
			if d.ID == guid {
				return d
			}
		}
		t.Fatalf("%s not listed", guid)
		return browser.Download{}
	}
	for _, guid := range []string{"g-abs", "g-rel", "g-inner", "g-fifo", "g-dir", "g-hard", "g-missing"} {
		d := forge(guid)
		if d.State != browser.DownloadFailed || d.SHA256 != "" {
			t.Errorf("%s: %+v", guid, d)
		}
		if rc, _, err := k.Open(ctx, guid); err == nil {
			b, _ := io.ReadAll(rc)
			rc.Close()
			t.Errorf("%s opened: %q", guid, b)
		}
	}
	// A sidecar in the browser's tree is never read, at Start or later.
	k2 := browser.NewKeeper(f, browser.DownloadOptions{Dir: ep.DownloadsDir, Quarantine: ep.QuarantineDir, MaxBytes: 1 << 20})
	defer k2.Close()
	_ = k2.Start(ctx, "b1", browser.Tab{ID: "T1"})
	if rc, d, err := k2.Open(ctx, "g-side"); err == nil {
		b, _ := io.ReadAll(rc)
		rc.Close()
		t.Fatalf("the planted sidecar served %q (%+v)", b, d)
	}
	k2.Close()

	// The per-session directory replaced by a symlink to a host directory: the
	// completion, the refusal's removal and the sidecar all stay out of it.
	dexec(t, name, fmt.Sprintf(`rm -rf /downloads/b1 && ln -s %s /downloads/b1`, v.dir))
	if d := forge("g-dirswap"); d.State != browser.DownloadFailed {
		t.Errorf("dirswap: %+v", d)
	}
	f.Emit("Browser.downloadWillBegin", "", map[string]any{"guid": "g-big", "url": "https://evil.example/x"})
	f.Emit("Browser.downloadProgress", "", map[string]any{"guid": "g-big", "totalBytes": 1 << 30, "receivedBytes": 1, "state": "inProgress"})
	dexec(t, name, fmt.Sprintf(`rm -f /downloads/b1 && ln -s %s /downloads/b1`, filepath.Join("..", "..", "..", "..", "..", "..", v.dir)))
	if d := forge("g-rel2"); d.State != browser.DownloadFailed {
		t.Errorf("relative dirswap: %+v", d)
	}
	// A new Start replaces the link by a directory again; the target is untouched.
	if err := k.Start(ctx, "b1", browser.Tab{ID: "T1"}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(ep.DownloadsDir, "b1")); err != nil || !fi.IsDir() {
		t.Fatalf("b1 after Start: %v %v", fi, err)
	}
	v.check(t)

	// The quarantine holds nothing of the victim's.
	_ = filepath.WalkDir(ep.QuarantineDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "HOST SECRET") {
				t.Errorf("quarantine %s holds the secret", p)
			}
		}
		return nil
	})

	// A real file still works end to end, and the browser's copy is gone after.
	dexec(t, name, `printf 'plain text body' > /downloads/b1/g-ok`)
	d := forge("g-ok")
	rc, _, err := k.Open(ctx, "g-ok")
	if err != nil || d.State != browser.DownloadDone {
		t.Fatalf("a real download: %+v %v", d, err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "plain text body" {
		t.Fatalf("%q", b)
	}
	if _, err := os.Lstat(filepath.Join(ep.DownloadsDir, "b1", "g-ok")); !os.IsNotExist(err) {
		t.Fatal("the browser's copy was kept")
	}
	// The container changes nothing in quarantine: it cannot see it.
	dexec(t, name, `! ls /downloads/b1/g-ok 2>/dev/null`)
}

// A page (here docker exec) fills the profile past its cap and plants links to the
// host's root in it: the runtime counts no link target, stops the instance with the
// reason and refuses to start it until the profile is cleared.
func TestProfileQuotaRealContainer(t *testing.T) {
	browsertest.RequireDocker(t, browsertest.Image())
	dir, err := os.MkdirTemp("", "mado-bt-")
	if err != nil {
		t.Fatal(err)
	}
	prefix := "mado-bt-"
	if v := os.Getenv("MADO_BROWSER_PREFIX"); v != "" {
		prefix = v
	}
	rt, err := browser.NewDockerRuntime(browser.RuntimeConfig{Image: browsertest.Image(), StateDir: dir, ContainerPrefix: prefix,
		IdleTimeout: time.Hour, ProfileMaxMB: 600, DownloadsMaxMB: 50, QuotaEvery: 300 * time.Millisecond})
	if err != nil {
		os.RemoveAll(dir)
		t.Fatal(err)
	}
	t.Cleanup(func() { rt.Close(); os.RemoveAll(dir) })
	var mu sync.Mutex
	var quota []browser.RuntimeEvent
	rt.(interface {
		SetEventHandler(func(browser.RuntimeEvent))
	}).SetEventHandler(func(ev browser.RuntimeEvent) {
		if ev.Kind == browser.RtQuota {
			mu.Lock()
			quota = append(quota, ev)
			mu.Unlock()
		}
	})
	key := browser.UserKey("00000000000000a1")
	ctx := context.Background()
	if _, err := rt.Start(ctx, key, egress.Rules{}); err != nil {
		t.Fatal(err)
	}
	// Links to the host's root and a loop: under the cap as long as nothing is followed.
	dexec(t, prefix+string(key), `cd /profile && ln -s / root && ln -s /profile loop && mkdir -p a/b && ln -s ../.. a/b/up`)
	time.Sleep(time.Second)
	mu.Lock()
	n := len(quota)
	mu.Unlock()
	if n != 0 {
		t.Fatalf("links counted: %+v", quota)
	}
	dexec(t, prefix+string(key), `dd if=/dev/zero of=/profile/fill bs=1M count=700 status=none`)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n = len(quota)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if n == 0 {
		t.Fatal("no quota stop")
	}
	st, _ := rt.Status(ctx, key)
	if st.State != "error" || !strings.Contains(st.Error, "profile") {
		t.Fatalf("%+v", st)
	}
	if out, _ := docker(t, "ps", "-q", "--filter", "name="+prefix+string(key)); out != "" {
		t.Fatal("the container still runs")
	}
	if _, err := rt.Start(ctx, key, egress.Rules{}); !errors.Is(err, browser.ErrOverQuota) {
		t.Fatalf("start over the cap: %v", err)
	}
	if err := rt.Stop(ctx, key, true); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Start(ctx, key, egress.Rules{}); err != nil {
		t.Fatalf("after clearing: %v", err)
	}
}

// The container plants a link at the DevTools socket's name (to a socket of the
// worker's uid) and a stop marker in /run/mado: the worker dials neither and takes
// the exit that follows for a crash, not a stop.
func TestRunDirTrapsRealContainer(t *testing.T) {
	rt, ep, key := browsertest.StartBrowser(t, egress.Rules{})
	prefix := "mado-bt-"
	if v := os.Getenv("MADO_BROWSER_PREFIX"); v != "" {
		prefix = v
	}
	name := prefix + string(key)
	var mu sync.Mutex
	var kinds []string
	var restarted browser.Endpoint
	rt.(interface {
		SetEventHandler(func(browser.RuntimeEvent))
	}).SetEventHandler(func(ev browser.RuntimeEvent) {
		mu.Lock()
		kinds = append(kinds, ev.Kind)
		if ev.Kind == browser.RtRestarted {
			restarted = ev.Endpoint
		}
		mu.Unlock()
	})
	ctx := context.Background()
	if _, err := browser.ReadDevToolsVersion(ctx, ep.Dial); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(os.TempDir(), "mado-muse-h2")
	os.MkdirAll(dir, 0o700)
	decoy := filepath.Join(dir, fmt.Sprintf("decoy-%s.sock", key))
	ln, err := net.Listen("unix", decoy)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var hits atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			hits.Add(1)
			c.Close()
		}
	}()
	dexec(t, name, fmt.Sprintf(`cd /run/mado && for f in cdp-*.sock; do rm "$f" && ln -s %s "$f"; done && touch stop-requested`, decoy))
	if _, err := browser.ReadDevToolsVersion(ctx, ep.Dial); err == nil {
		t.Fatal("the worker dialed the planted link")
	}
	if hits.Load() != 0 {
		t.Fatal("the decoy socket was reached")
	}
	if out, err := docker(t, "kill", name); err != nil {
		t.Fatal(out)
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := slices.Contains(kinds, browser.RtRestarted) || slices.Contains(kinds, browser.RtStopped)
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(kinds, browser.RtStopped) || !slices.Contains(kinds, browser.RtCrashed) || restarted.Dial == nil {
		t.Fatalf("events %v: the planted marker was taken for a stop", kinds)
	}
	if _, err := browser.ReadDevToolsVersion(ctx, restarted.Dial); err != nil {
		t.Fatalf("after the restart: %v", err)
	}
}

// What a compromised process in the container can still do with the namespace
// exception of the seccomp profile: user, PID and network namespaces (Chromium's
// sandbox) and nothing else; no netfilter, packet or raw sockets even inside them.
func TestSeccompSurfaceRealContainer(t *testing.T) {
	_, _, key := browsertest.StartBrowser(t, egress.Rules{})
	prefix := "mado-bt-"
	if v := os.Getenv("MADO_BROWSER_PREFIX"); v != "" {
		prefix = v
	}
	sock := `s() { socat -u OPEN:/dev/null "SOCKET-SENDTO:$1:$2:$3:x00000000000000000000000000000000"; };`
	for cmd, allowed := range map[string]bool{
		`unshare -Urn true`:                             true,
		`unshare -Urp --fork true`:                      true,
		`unshare -Urm true`:                             false,
		`unshare -Ur --uts true`:                        false,
		`unshare -Ur --ipc true`:                        false,
		`unshare -Ur --cgroup true`:                     false,
		`unshare -Ur --time true`:                       false,
		sock + `s 16 3 0`:                               true, // netlink route
		sock + `s 2 2 0`:                                true,
		sock + `s 16 3 12`:                              false, // netfilter
		`unshare -Urn bash -c '` + sock + `s 16 3 12'`:  false,
		`unshare -Urn bash -c '` + sock + `s 17 3 0'`:   false, // AF_PACKET
		`unshare -Urn bash -c '` + sock + `s 2 3 255'`:  false, // raw IPv4
		`unshare -Urn bash -c '` + sock + `s 10 3 255'`: false,
	} {
		_, err := docker(t, "exec", prefix+string(key), "bash", "-c", cmd)
		if (err == nil) != allowed {
			t.Errorf("%s: allowed %v, want %v", cmd, err == nil, allowed)
		}
	}
}
