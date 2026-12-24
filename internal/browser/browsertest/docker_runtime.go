package browsertest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	browserimage "github.com/kinginu/mado/deploy/browser"
	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/egress"
)

// Image is the image integration tests run: MADO_BROWSER_IMAGE, else the default tag.
func Image() string {
	if v := os.Getenv("MADO_BROWSER_IMAGE"); v != "" {
		return v
	}
	return browserimage.DefaultImage
}

// StartBrowser starts a real browser instance for an integration test (added by the
// runtime track, DESIGN §36.19): it skips without Docker or the image, uses a fresh
// state directory and a random user key, and removes everything at cleanup. Dial the
// result with cdp.Dial(ctx, ep.Dial, ep.WSPath). A test site on loopback needs its
// address in rules.Config.TestAllow and t.Setenv("MADO_BROWSER_TEST", "1").
// MADO_BROWSER_PREFIX overrides the container name prefix (default mado-bt-).
func StartBrowser(t testing.TB, rules egress.Rules) (browser.Runtime, browser.Endpoint, browser.UserKey) {
	t.Helper()
	RequireDocker(t, Image())
	dir, err := os.MkdirTemp("", "mado-bt-") // short: Unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	prefix := "mado-bt-"
	if v := os.Getenv("MADO_BROWSER_PREFIX"); v != "" {
		prefix = v
	}
	rt, err := browser.NewDockerRuntime(browser.RuntimeConfig{Image: Image(), StateDir: dir, ContainerPrefix: prefix,
		IdleTimeout: time.Hour})
	if err != nil {
		os.RemoveAll(dir)
		t.Fatal(err)
	}
	t.Cleanup(func() { rt.Close(); os.RemoveAll(dir) })
	var b [8]byte
	rand.Read(b[:])
	key := browser.UserKey(hex.EncodeToString(b[:]))
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	ep, err := rt.Start(ctx, key, rules)
	if err != nil {
		t.Fatal(err)
	}
	return rt, ep, key
}

// NewDockerRuntime is a real runtime for a test that starts its instances itself (the
// worker's manager): skipped without Docker or the image, a fresh state directory,
// MADO_BROWSER_PREFIX as the container prefix, everything removed at cleanup.
func NewDockerRuntime(t testing.TB, idle time.Duration) (browser.Runtime, string) {
	t.Helper()
	RequireDocker(t, Image())
	dir, err := os.MkdirTemp("", "mado-bt-")
	if err != nil {
		t.Fatal(err)
	}
	prefix := "mado-bt-"
	if v := os.Getenv("MADO_BROWSER_PREFIX"); v != "" {
		prefix = v
	}
	if idle <= 0 {
		idle = time.Hour
	}
	rt, err := browser.NewDockerRuntime(browser.RuntimeConfig{Image: Image(), StateDir: dir, ContainerPrefix: prefix, IdleTimeout: idle})
	if err != nil {
		os.RemoveAll(dir)
		t.Fatal(err)
	}
	t.Cleanup(func() { rt.Close(); os.RemoveAll(dir) })
	return rt, dir
}

// SiteRules lets the instance reach test servers on loopback (their URLs); the
// caller also sets egress.TestEnv to "1".
func SiteRules(urls ...string) egress.Rules {
	r := egress.Rules{Config: egress.Config{Ports: []int{80, 443}}}
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil || u.Port() == "" {
			continue
		}
		p, _ := strconv.Atoi(u.Port())
		r.Config.Ports = append(r.Config.Ports, p)
		r.Config.TestAllow = append(r.Config.TestAllow, u.Host)
	}
	return r
}
