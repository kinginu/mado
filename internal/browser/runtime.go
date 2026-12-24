package browser

import (
	"context"
	"log/slog"
	"time"

	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/egress"
)

// Runtime runs one browser instance per user (DESIGN §36.3): a container with
// --network none, the profile, downloads and socket directories bind-mounted, the
// DevTools endpoint and the proxy bridged over Unix sockets. Owned by the runtime
// track (runtime_docker.go and more files of its own).
type Runtime interface {
	// Start starts or resumes the user's instance and returns how to reach its
	// DevTools endpoint, with its proxy on rules. A running instance is returned as is
	// and gets the rules.
	Start(ctx context.Context, user UserKey, rules egress.Rules) (Endpoint, error)
	// SetRules replaces the proxy rules of a running instance.
	SetRules(user UserKey, rules egress.Rules)
	// Destinations are the proxy's newest log entries for the user, newest first.
	Destinations(user UserKey, n int) []egress.LogEntry
	// Stop stops the instance and keeps its profile; clear deletes the profile too.
	Stop(ctx context.Context, user UserKey, clear bool) error
	// Status reports the instance without changing it.
	Status(ctx context.Context, user UserKey) (InstanceStatus, error)
	// Touch records activity, so the idle stop waits IdleTimeout from now.
	Touch(user UserKey)
	// Close stops every instance (worker shutdown) and the proxies.
	Close() error
}

// Endpoint is how the worker reaches a running instance.
type Endpoint struct {
	Dial   cdp.Dialer // dials the instance's DevTools Unix socket
	WSPath string     // "/devtools/browser/<id>" from /json/version
	// DownloadsDir is the host directory the browser saves downloads into (quarantine).
	DownloadsDir string
	// QuarantineDir is the worker's own directory, never mounted into the container,
	// where finished downloads are copied and their sidecars kept.
	QuarantineDir string
	// UploadsDir is the host directory the browser sees read-only at /uploads (the
	// worker stages a file there for a file chooser).
	UploadsDir string
	Started    time.Time
}

// InstanceStatus is one instance's state for browser_status and the settings page.
type InstanceStatus struct {
	State     string // proto.BrowserStopped, …Starting, …Running, …Stopping, …Error
	Error     string
	Since     time.Time
	LastUsed  time.Time
	ProfileMB int64
}

// RuntimeConfig is what the worker hands the runtime ([browser] in worker.toml).
type RuntimeConfig struct {
	Docker      string        // the docker CLI
	Image       string        // the image tag built by `mado browser build-image`
	StateDir    string        // profiles/<key>, downloads/<key>, run/<key>, proxy logs (0700)
	IdleTimeout time.Duration // stop an idle instance after this
	Memory      string        // docker --memory (default 2g; swap is not allowed)
	CPUs        string        // docker --cpus (default 2)
	ShmSize     string        // docker --shm-size (default 1g)
	Proxy       egress.Config

	// The runtime track's additions (DESIGN §36.19); zero values are the defaults.
	PidsLimit int    // docker --pids-limit (default 4096; threads and the bridge's per-connection socat processes count)
	TmpSize   string // the /tmp tmpfs (default 512m)
	// Sandbox is "userns" (default: Chromium's namespace sandbox, allowed by the
	// seccomp profile of deploy/browser) or "off" (--no-sandbox, the container the only
	// boundary; for a host without unprivileged user namespaces).
	Sandbox string
	// Headless runs --headless=new without Xvfb (default headful on Xvfb).
	Headless bool
	// ContainerPrefix names the containers <prefix><key> (default "mado-browser-").
	ContainerPrefix string
	// StartTimeout bounds a start until DevTools answers (default 45s).
	StartTimeout time.Duration
	// ProfileMaxMB and DownloadsMaxMB cap an instance's profile and its downloads
	// (the browser's tree and the quarantine) on disk; 0 = no cap. QuotaEvery is how
	// often a running instance is measured (default 1 min).
	ProfileMaxMB   int64
	DownloadsMaxMB int64
	QuotaEvery     time.Duration
	// Resolver is the proxy's resolver (default net.DefaultResolver).
	Resolver egress.Resolver
	// Logger gets the runtime's log lines (default slog.Default()).
	Logger *slog.Logger
}

// RuntimeEvent is something the runtime did on its own; the worker turns it into
// browser_status and browser_event frames (SetEventHandler).
type RuntimeEvent struct {
	User     UserKey
	Kind     string           // RtIdleStop, RtStopped, RtCrashed, RtRestarted, RtFailed, RtBlocked
	Endpoint Endpoint         // RtRestarted: the new endpoint to attach to
	Error    string           // RtCrashed, RtFailed: a short reason
	Blocked  *egress.LogEntry // RtBlocked: the refused destination
	// Count is how many refusals Blocked stands for (repeats are coalesced); Hosts,
	// for the summary with Outcome "many", how many destinations they went to.
	Count, Hosts int
}

// Runtime event kinds.
const (
	RtIdleStop  = "idle_stop" // stopped after IdleTimeout without Touch
	RtStopped   = "stopped"   // stopped by `mado browser stop` (StopMarker)
	RtCrashed   = "crashed"   // the container exited on its own; a restart follows
	RtRestarted = "restarted" // running again after a crash, with a new endpoint
	RtFailed    = "failed"    // too many crashes: left stopped in state error
	RtBlocked   = "blocked"   // the proxy refused a destination
)

// NewDockerRuntime is the Docker runtime (runtime_docker.go). It removes the
// containers a previous run of a worker with the same state_dir left behind.
func NewDockerRuntime(cfg RuntimeConfig) (Runtime, error) {
	return newDockerRuntime(cfg, nil)
}
