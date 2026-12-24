package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"time"

	browserimage "github.com/kinginu/mado/deploy/browser"
	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/egress"
)

// BrowserConfig is [browser] in worker.toml (DESIGN §36.3). Owned by the runtime
// track: defaults, validation and the readiness check live here.
type BrowserConfig struct {
	Enabled bool `toml:"enabled"`
	// Users are the mado users served here (the sub or the e-mail, as in the vault
	// file); each gets one instance with its own profile.
	Users []string `toml:"users"`
	// Image is the local image tag (default "mado-browser:1").
	Image string `toml:"image"`
	// Docker is the docker CLI (default docker on PATH).
	Docker string `toml:"docker"`
	// StateDir holds profiles/<key>, downloads/<key>, run/<key> and proxy logs
	// (default $XDG_STATE_HOME/mado/browser, 0700).
	StateDir string `toml:"state_dir"`
	// IdleTimeout stops an instance nobody used for this long (Go duration, default 15m).
	IdleTimeout string `toml:"idle_timeout"`
	// Container limits: docker --memory (default 2g, no swap), --cpus (2), --shm-size
	// (1g), --pids-limit (4096: socat forks one process per proxied connection) and the /tmp tmpfs (512m).
	Memory    string `toml:"memory"`
	CPUs      string `toml:"cpus"`
	ShmSize   string `toml:"shm_size"`
	PidsLimit int    `toml:"pids_limit"`
	TmpSize   string `toml:"tmp_size"`
	// Sandbox is "userns" (default: Chromium's own sandbox inside the container, which
	// needs unprivileged user namespaces on the host) or "off" (--no-sandbox: a
	// renderer exploit is then a browser exploit). "off" also needs
	// SandboxOffRiskAccepted, so that it is never set by accident.
	Sandbox                string `toml:"sandbox"`
	SandboxOffRiskAccepted bool   `toml:"sandbox_off_risk_accepted"`
	// Headless runs Chromium --headless=new instead of headful on Xvfb (default false:
	// sites treat a headless browser differently).
	Headless bool `toml:"headless"`
	// AgentBrowser is the pinned agent-browser binary (default <state_dir>/bin/agent-browser,
	// installed and checksummed by `mado browser install`). "" after defaults = the AX-tree fallback.
	AgentBrowser string `toml:"agent_browser"`
	// DownloadMaxMB caps one download (default 50).
	DownloadMaxMB int `toml:"download_max_mb"`
	// ProfileMaxMB caps a user's profile on disk (default 4096) and DownloadsTotalMB
	// their downloads, finished and in progress (default 500); an instance over a cap
	// is stopped and stays stopped until the profile is cleared.
	ProfileMaxMB     int `toml:"profile_max_mb"`
	DownloadsTotalMB int `toml:"downloads_total_mb"`
	// ContainerPrefix names the containers <prefix><user key> (default "mado-browser-");
	// two workers on one Docker host serving the same user need different prefixes.
	ContainerPrefix string `toml:"container_prefix"`
	// AllowCodingSessions lets this machine also run coding sessions and answer the
	// file viewer (default false: a browser machine is a dedicated role, because any
	// process of the worker's uid can reach the browsers; browser_dedicated.go).
	AllowCodingSessions bool `toml:"allow_coding_sessions"`
	// Proxy is [browser.proxy].
	Proxy BrowserProxyConfig `toml:"proxy"`

	keys map[string]browser.UserKey // the users' random instance keys (browser_keys.go)
}

// BrowserProxyConfig is [browser.proxy].
type BrowserProxyConfig struct {
	MaxConns     int      `toml:"max_conns"`      // active connections, default 256
	ConnsPerHost int      `toml:"conns_per_host"` // default 12
	IdleTimeout  string   `toml:"idle_timeout"`   // default 5m
	DenyHosts    []string `toml:"deny_hosts"`     // besides the hub's own name
	Ports        []int    `toml:"ports"`          // default [80, 443]
	ConnRate     int      `toml:"conn_rate"`      // new connections per second, default 50
	RequestRate  int      `toml:"request_rate"`   // requests per second, default 100
	// TestAllow: address:port pairs let through although not public; honoured only
	// with MADO_BROWSER_TEST=1 in the worker's environment (the local test sites).
	TestAllow []string `toml:"test_allow"`
}

// browserDefaults fills the defaults in; base is $XDG_STATE_HOME/mado.
func (b *BrowserConfig) browserDefaults(stateBase string) {
	if b.Image == "" {
		b.Image = browserimage.DefaultImage
	}
	if b.Docker == "" {
		b.Docker = "docker"
	}
	if b.StateDir == "" {
		b.StateDir = stateBase + "/browser"
	}
	if b.IdleTimeout == "" {
		b.IdleTimeout = "15m"
	}
	if b.DownloadMaxMB == 0 {
		b.DownloadMaxMB = 50
	}
	if b.ProfileMaxMB == 0 {
		b.ProfileMaxMB = 4096
	}
	if b.DownloadsTotalMB == 0 {
		b.DownloadsTotalMB = 500
	}
	for p, d := range map[*string]string{&b.Memory: "2g", &b.CPUs: "2", &b.ShmSize: "1g", &b.TmpSize: "512m",
		&b.Sandbox: "userns", &b.Proxy.IdleTimeout: "1m"} {
		if *p == "" {
			*p = d
		}
	}
	if b.PidsLimit == 0 {
		b.PidsLimit = 4096
	}
	if b.Proxy.MaxConns == 0 {
		b.Proxy.MaxConns = egress.Defaults.MaxConns
	}
	if b.Proxy.ConnsPerHost == 0 {
		b.Proxy.ConnsPerHost = egress.Defaults.ConnsPerHost
	}
	if len(b.Proxy.Ports) == 0 {
		b.Proxy.Ports = append([]int(nil), egress.Defaults.Ports...)
	}
}

var (
	sizeRE = regexp.MustCompile(`^[1-9][0-9]*[kmg]?$`)
	cpusRE = regexp.MustCompile(`^([0-9]+(\.[0-9]+)?)$`)
	// prefixRE is Docker's container name alphabet, at most 64 so the key still fits.
	prefixRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
)

// Validate is validate for `mado browser check`.
func (b *BrowserConfig) Validate() error { return b.validate() }

// validate checks the section; an error turns the feature off with a log line.
func (b *BrowserConfig) validate() error {
	if !b.Enabled {
		return nil
	}
	if len(b.Users) == 0 {
		return errors.New("[browser] users: list the mado users served here")
	}
	for _, u := range b.Users {
		if strings.TrimSpace(u) == "" || len(u) > 320 {
			return fmt.Errorf("[browser] users: bad entry %q", u)
		}
	}
	if d, err := time.ParseDuration(b.IdleTimeout); err != nil || d < time.Minute {
		return errors.New("[browser] idle_timeout: a duration of at least 1m")
	}
	for name, v := range map[string]string{"memory": b.Memory, "shm_size": b.ShmSize, "tmp_size": b.TmpSize} {
		if !sizeRE.MatchString(strings.ToLower(v)) {
			return fmt.Errorf("[browser] %s: a size such as 2g or 512m", name)
		}
	}
	if !cpusRE.MatchString(b.CPUs) || b.CPUs == "0" {
		return errors.New("[browser] cpus: a number such as 2 or 1.5")
	}
	if b.PidsLimit < 64 || b.PidsLimit > 100000 {
		return errors.New("[browser] pids_limit: 64..100000")
	}
	if b.Sandbox != "userns" && b.Sandbox != "off" {
		return errors.New(`[browser] sandbox: "userns" or "off"`)
	}
	if b.Sandbox == "off" && !b.SandboxOffRiskAccepted {
		return errors.New(`[browser] sandbox = "off" runs Chromium without its sandbox, so a page that exploits a renderer ` +
			`controls the whole browser; set sandbox_off_risk_accepted = true as well to run it that way`)
	}
	if b.ContainerPrefix != "" && !prefixRE.MatchString(b.ContainerPrefix) {
		return errors.New("[browser] container_prefix: letters, digits, '_', '.' and '-', starting with a letter or digit")
	}
	if b.DownloadMaxMB < 0 || b.DownloadMaxMB > 4096 {
		return errors.New("[browser] download_max_mb: 0..4096")
	}
	if b.ProfileMaxMB < 64 || b.ProfileMaxMB > 1<<20 {
		return errors.New("[browser] profile_max_mb: 64..1048576")
	}
	if b.DownloadsTotalMB < b.DownloadMaxMB || b.DownloadsTotalMB > 1<<20 {
		return errors.New("[browser] downloads_total_mb: download_max_mb..1048576")
	}
	p := b.Proxy
	if d, err := time.ParseDuration(p.IdleTimeout); err != nil || d < 10*time.Second {
		return errors.New("[browser.proxy] idle_timeout: a duration of at least 10s")
	}
	if p.MaxConns < 1 || p.MaxConns > 4096 || p.ConnsPerHost < 1 || p.ConnsPerHost > p.MaxConns {
		return errors.New("[browser.proxy] max_conns 1..4096, conns_per_host 1..max_conns")
	}
	if p.ConnRate < 0 || p.ConnRate > 10000 || p.RequestRate < 0 || p.RequestRate > 10000 {
		return errors.New("[browser.proxy] conn_rate, request_rate: 0..10000 per second (0 = the default)")
	}
	for _, port := range p.Ports {
		if port < 1 || port > 65535 {
			return fmt.Errorf("[browser.proxy] ports: %d is not a port", port)
		}
	}
	for _, h := range p.DenyHosts {
		if _, _, ok := egress.NormalizeHost(strings.TrimPrefix(h, "*.")); !ok {
			return fmt.Errorf("[browser.proxy] deny_hosts: bad host %q", h)
		}
	}
	for _, a := range p.TestAllow {
		if _, err := netip.ParseAddrPort(a); err != nil {
			return fmt.Errorf("[browser.proxy] test_allow: %q is not address:port", a)
		}
	}
	return nil
}

// RuntimeConfig is what the runtime gets.
func (b *BrowserConfig) RuntimeConfig() browser.RuntimeConfig {
	idle, _ := time.ParseDuration(b.IdleTimeout)
	pidle, _ := time.ParseDuration(b.Proxy.IdleTimeout)
	return browser.RuntimeConfig{Docker: b.Docker, Image: b.Image, StateDir: b.StateDir, IdleTimeout: idle,
		Memory: b.Memory, CPUs: b.CPUs, ShmSize: b.ShmSize, PidsLimit: b.PidsLimit, TmpSize: b.TmpSize,
		Sandbox: b.Sandbox, Headless: b.Headless, ContainerPrefix: b.ContainerPrefix,
		ProfileMaxMB: int64(b.ProfileMaxMB), DownloadsMaxMB: int64(b.DownloadsTotalMB),
		Proxy: egress.Config{MaxConns: b.Proxy.MaxConns, ConnsPerHost: b.Proxy.ConnsPerHost, IdleTimeout: pidle,
			DenyHosts: b.Proxy.DenyHosts, Ports: b.Proxy.Ports, TestAllow: b.Proxy.TestAllow, ConnRate: b.Proxy.ConnRate,
			RequestRate: b.Proxy.RequestRate}}
}

// browserReady checks that Docker answers, the image exists with this mado's
// entrypoint contract and the state directory can be made, so the capability is
// advertised only when an instance can start.
func browserReady(b *BrowserConfig) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := browser.DockerVersion(ctx, b.Docker); err != nil {
		return err
	}
	if err := browser.CheckImage(ctx, b.Docker, b.Image); err != nil {
		return err
	}
	if err := os.MkdirAll(b.StateDir, 0o700); err != nil {
		return fmt.Errorf("[browser] state_dir: %v", err)
	}
	if len(b.Proxy.TestAllow) > 0 && !egress.TestMode() {
		slog.Default().Warn("[browser.proxy] test_allow is ignored without " + egress.TestEnv + "=1")
	}
	if b.Sandbox == "off" {
		slog.Default().Warn("BROWSER SANDBOX OFF: [browser] sandbox = \"off\"; a renderer exploit controls the whole browser, " +
			"its profile and its DevTools endpoint")
	}
	return nil
}

// msgSandboxOff is the status text of an instance that runs without the sandbox.
const msgSandboxOff = `warning: the browser runs without Chromium's sandbox ([browser] sandbox = "off" on the worker)`
