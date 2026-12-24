// Package cdptest starts a development-only Chromium for the cdp-view track's
// integration tests. It is a stand-in for the runtime track's Runtime and image
// (deploy/browser) and is to be replaced by them at integration: a stock Debian
// image with chromium and Xvfb, headful on a virtual display, its DevTools port on
// the host's loopback (host networking, so the test sites on 127.0.0.1 are
// reachable), downloads and uploads bind-mounted at /downloads and /uploads.
package cdptest

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser/cdp"
)

// Image is the development image; Prefix names its containers (MADO_BROWSER_PREFIX
// replaces it).
const (
	Image  = "mado-muse-cdp-chromium:dev"
	Prefix = "mado-muse-cdp-"
)

const dockerfile = `# Development-only stand-in for the browser image (cdp-view track tests).
FROM debian:stable-slim
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      chromium xvfb fonts-noto-cjk fonts-ipafont procps ca-certificates \
    && rm -rf /var/lib/apt/lists/*
COPY entry.sh /entry.sh
ENTRYPOINT ["/bin/sh", "/entry.sh"]
`

const entry = `#!/bin/sh
# $1 = DevTools port on 127.0.0.1; headful on Xvfb.
PORT=${1:-9222}
D=$((90 + PORT % 900))
Xvfb :$D -screen 0 1280x800x24 -nolisten tcp >/dev/null 2>&1 &
export DISPLAY=:$D
sleep 0.5
exec chromium --no-sandbox --user-data-dir=/tmp/profile --remote-debugging-port="$PORT" \
  --remote-debugging-address=127.0.0.1 --no-first-run --no-default-browser-check \
  --disable-background-networking --disable-features=MediaRouter --lang=ja-JP,en-US \
  --window-size=1280,800 --window-position=0,0 --disable-dev-shm-usage about:blank
`

// Chromium is one running container.
type Chromium struct {
	Name      string
	Port      int
	Downloads string // host directory mounted at /downloads
	Uploads   string // host directory mounted at /uploads (read-only)
}

var buildOnce sync.Once
var buildErr error

func docker(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// ready skips the test without Docker and builds the image when it is missing.
func ready(t testing.TB) {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("cdp integration: docker not found")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := docker(ctx, "version", "--format", "{{.Server.Version}}"); err != nil {
		t.Skip("cdp integration: docker daemon not reachable")
	}
	if os.Getenv("MADO_CDP_SKIP") != "" {
		t.Skip("cdp integration: MADO_CDP_SKIP set")
	}
	buildOnce.Do(func() {
		if _, err := docker(context.Background(), "image", "inspect", Image); err == nil {
			return
		}
		dir, err := os.MkdirTemp("", "mado-muse-cdp-image-")
		if err != nil {
			buildErr = err
			return
		}
		defer os.RemoveAll(dir)
		_ = os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "entry.sh"), []byte(entry), 0o755)
		bctx, bcancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer bcancel()
		if out, err := docker(bctx, "build", "-t", Image, dir); err != nil {
			buildErr = fmt.Errorf("%v: %s", err, out)
		}
	})
	if buildErr != nil {
		t.Skip("cdp integration: image build failed: " + buildErr.Error())
	}
}

func freePort(t testing.TB) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// Start runs a Chromium for the test and removes it at the end.
func Start(t testing.TB) *Chromium {
	t.Helper()
	ready(t)
	c := &Chromium{Port: freePort(t), Downloads: t.TempDir(), Uploads: t.TempDir()}
	prefix := Prefix
	if v := os.Getenv("MADO_BROWSER_PREFIX"); v != "" { // like the other helpers
		prefix = v + "cdp-"
	}
	c.Name = prefix + strconv.Itoa(os.Getpid()) + "-" + strconv.Itoa(c.Port)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	uid := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	out, err := docker(ctx, "run", "-d", "--rm", "--name", c.Name, "--network", "host", "--user", uid, "-e", "HOME=/tmp",
		"--shm-size", "1g", "--cpus", "2", "--memory", "2g", "-v", c.Downloads+":/downloads", "-v", c.Uploads+":/uploads:ro",
		Image, strconv.Itoa(c.Port))
	if err != nil {
		t.Fatalf("docker run: %v: %s", err, out)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = docker(ctx, "rm", "-f", c.Name)
	})
	deadline := time.Now().Add(30 * time.Second)
	for {
		pctx, pcancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := cdp.BrowserPath(pctx, c.Dial)
		pcancel()
		if err == nil {
			return c
		}
		if time.Now().After(deadline) {
			logs, _ := docker(context.Background(), "logs", c.Name)
			t.Fatalf("chromium did not come up: %v\n%s", err, logs)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// Dial is the cdp.Dialer of the DevTools port.
func (c *Chromium) Dial(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(c.Port))
}

// Connect opens a cdp connection.
func (c *Chromium) Connect(t testing.TB) *cdp.Client {
	t.Helper()
	conn, err := cdp.DialOptions(context.Background(), c.Dial, "", cdp.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// CPU is the container's CPU time so far (cgroup v2 cpu.stat).
func (c *Chromium) CPU() time.Duration {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := docker(ctx, "exec", c.Name, "cat", "/sys/fs/cgroup/cpu.stat")
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(l, "usage_usec "); ok {
			n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			return time.Duration(n) * time.Microsecond
		}
	}
	return 0
}

// Exec runs a command in the container.
func (c *Chromium) Exec(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var b bytes.Buffer
	cmd := exec.CommandContext(ctx, "docker", append([]string{"exec", c.Name}, args...)...)
	cmd.Stdout, cmd.Stderr = &b, &b
	err := cmd.Run()
	return b.String(), err
}
