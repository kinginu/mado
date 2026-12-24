package browser

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	browserimage "github.com/kinginu/mado/deploy/browser"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/egress"
	"github.com/kinginu/mado/internal/proto"
)

// Container labels: every instance carries both, so orphans of this state_dir are
// found without touching another worker's containers.
const (
	LabelInstance = "org.mado.browser.instance" // the user key
	LabelState    = "org.mado.browser.state"    // StateLabel(state_dir)
)

// Crash handling: back-off doubles from crashBackoff to crashBackoffMax; more than
// crashLimit crashes within crashWindow leave the instance in state error.
var (
	crashBackoff    = time.Second
	crashBackoffMax = 30 * time.Second
	crashLimit      = 5
	crashWindow     = 10 * time.Minute
	stopGrace       = 5 * time.Second
)

// StateLabel is the value of LabelState for a state directory.
func StateLabel(stateDir string) string {
	abs, err := filepath.Abs(stateDir)
	if err != nil {
		abs = stateDir
	}
	sum := sha256.Sum256([]byte(abs))
	return hex.EncodeToString(sum[:8])
}

type dockerRuntime struct {
	cfg   RuntimeConfig
	eng   engine
	log   *slog.Logger
	user  string // --user
	label string

	evMu    sync.Mutex
	onEvent func(RuntimeEvent)

	mu     sync.Mutex
	inst   map[UserKey]*rtInstance
	closed bool
	stop   chan struct{}
	wg     sync.WaitGroup
}

// rtInstance is one user's container. op serialises start, stop and restart; mu
// guards the fields.
type rtInstance struct {
	key UserKey
	op  sync.Mutex

	mu       sync.Mutex
	state    string
	err      string
	since    time.Time
	lastUsed time.Time
	gen      int  // bumped by every start and stop; a stale watcher or restart gives up
	stopping bool // a requested stop: the exit is not a crash
	rules    egress.Rules
	ep       Endpoint
	proxy    *egress.Proxy
	proxyLn  net.Listener
	blocked  *blockCoalescer
	exited   chan struct{} // closed when the current container exits
	crashes  []time.Time
	profile  Usage     // the profile's size at usageAt (the quota check)
	usageAt  time.Time //
}

func newDockerRuntime(cfg RuntimeConfig, eng engine) (*dockerRuntime, error) {
	if cfg.Docker == "" {
		cfg.Docker = "docker"
	}
	if cfg.Image == "" {
		cfg.Image = browserimage.DefaultImage
	}
	if cfg.StateDir == "" {
		return nil, errors.New("browser runtime: no state directory")
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = IdleTimeout
	}
	for p, d := range map[*string]string{&cfg.Memory: "2g", &cfg.CPUs: "2", &cfg.ShmSize: "1g", &cfg.TmpSize: "512m",
		&cfg.ContainerPrefix: "mado-browser-", &cfg.Sandbox: "userns"} {
		if *p == "" {
			*p = d
		}
	}
	if cfg.Sandbox != "userns" && cfg.Sandbox != "off" {
		return nil, fmt.Errorf("browser runtime: sandbox %q: userns or off", cfg.Sandbox)
	}
	if cfg.PidsLimit <= 0 {
		cfg.PidsLimit = 4096
	}
	if cfg.StartTimeout <= 0 {
		cfg.StartTimeout = 45 * time.Second
	}
	if cfg.QuotaEvery <= 0 {
		cfg.QuotaEvery = time.Minute
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if eng == nil {
		eng = dockerCLI{bin: cfg.Docker}
	}
	abs, err := filepath.Abs(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	cfg.StateDir = abs
	if strings.Contains(abs, ",") {
		return nil, errors.New("browser runtime: the state directory may not contain a comma")
	}
	if len(filepath.Join(abs, "run", "0123456789abcdef", "proxy.sock")) > 100 {
		return nil, errors.New("browser runtime: the state directory path is too long for a Unix socket")
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(abs, 0o700); err != nil {
		return nil, err
	}
	for _, d := range []string{"profiles", "downloads", "quarantine", "uploads", "run", "control", "logs"} {
		if err := os.MkdirAll(filepath.Join(abs, d), 0o700); err != nil {
			return nil, err
		}
	}
	if cfg.Sandbox == "userns" {
		if err := os.WriteFile(filepath.Join(abs, "seccomp.json"), browserimage.Seccomp, 0o600); err != nil {
			return nil, err
		}
	}
	r := &dockerRuntime{cfg: cfg, eng: eng, log: cfg.Logger, label: StateLabel(abs),
		inst: map[UserKey]*rtInstance{}, stop: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r.user = fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	if eng.Rootless(ctx) {
		r.user = "0:0" // rootless Docker maps container root to this user
	}
	r.removeOrphans(ctx)
	r.wg.Add(2)
	go r.idleLoop()
	go r.quotaLoop()
	return r, nil
}

// SetEventHandler sets the function that gets RuntimeEvents (the worker's manager).
func (r *dockerRuntime) SetEventHandler(fn func(RuntimeEvent)) {
	r.evMu.Lock()
	r.onEvent = fn
	r.evMu.Unlock()
}

func (r *dockerRuntime) emit(ev RuntimeEvent) {
	r.evMu.Lock()
	fn := r.onEvent
	r.evMu.Unlock()
	if fn != nil {
		fn(ev)
	}
}

// removeOrphans removes containers of this state_dir left by an earlier process.
func (r *dockerRuntime) removeOrphans(ctx context.Context) {
	names, err := r.eng.List(ctx, map[string]string{LabelState: r.label})
	if err != nil {
		r.log.Warn("browser: listing old containers failed", "err", err)
		return
	}
	for _, n := range names {
		if err := r.eng.Remove(ctx, n); err != nil {
			r.log.Warn("browser: removing an old container failed", "container", n, "err", err)
			continue
		}
		r.log.Info("browser: removed a container left by an earlier run", "container", n)
	}
}

func (r *dockerRuntime) get(key UserKey) (*rtInstance, error) {
	if !validKey(key) {
		return nil, errors.New("browser runtime: bad user key")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, errors.New("browser runtime: closed")
	}
	in := r.inst[key]
	if in == nil {
		in = &rtInstance{key: key, state: proto.BrowserStopped, since: time.Now()}
		r.inst[key] = in
	}
	return in, nil
}

func validKey(k UserKey) bool {
	if len(k) != 16 {
		return false
	}
	for _, c := range k {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Paths of one instance.
func (r *dockerRuntime) dir(kind string, key UserKey) string {
	return filepath.Join(r.cfg.StateDir, kind, string(key))
}

func (r *dockerRuntime) name(key UserKey) string { return r.cfg.ContainerPrefix + string(key) }

// RunDir is the 0700 directory with an instance's DevTools socket and proxy.sock;
// the container writes it.
func (r *dockerRuntime) RunDir(key UserKey) string { return r.dir("run", key) }

// ControlDir is the worker's own directory of an instance (the stop marker); the
// container never sees it.
func (r *dockerRuntime) ControlDir(key UserKey) string { return r.dir("control", key) }

func (in *rtInstance) set(state, errText string) {
	in.mu.Lock()
	if in.state != state {
		in.since = time.Now()
	}
	in.state, in.err = state, errText
	in.mu.Unlock()
}

// Start starts or resumes the user's instance.
func (r *dockerRuntime) Start(ctx context.Context, key UserKey, rules egress.Rules) (Endpoint, error) {
	in, err := r.get(key)
	if err != nil {
		return Endpoint{}, err
	}
	in.op.Lock()
	defer in.op.Unlock()
	in.mu.Lock()
	if in.state == proto.BrowserRunning && in.exited != nil && !isClosed(in.exited) {
		in.rules = rules
		in.proxy.SetRules(rules)
		in.lastUsed = time.Now()
		ep := in.ep
		in.mu.Unlock()
		return ep, nil
	}
	in.rules = rules
	in.crashes = nil
	in.mu.Unlock()
	if why := r.overQuota(in); why != "" {
		in.set(proto.BrowserError, why)
		return Endpoint{}, fmt.Errorf("%w: %s", ErrOverQuota, why)
	}
	return r.startLocked(ctx, in)
}

func isClosed(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// startLocked starts the container with in.rules; in.op is held.
func (r *dockerRuntime) startLocked(ctx context.Context, in *rtInstance) (Endpoint, error) {
	in.mu.Lock()
	in.gen++
	gen := in.gen
	in.stopping = false
	rules := in.rules
	in.mu.Unlock()
	in.set(proto.BrowserStarting, "")
	ep, err := r.launch(ctx, in, gen, rules)
	if err != nil {
		in.mu.Lock()
		in.gen++ // the watcher must not take the removal for a crash
		in.mu.Unlock()
		r.teardown(in)
		in.set(proto.BrowserError, err.Error())
		return Endpoint{}, err
	}
	in.mu.Lock()
	in.ep = ep
	in.lastUsed = time.Now()
	in.mu.Unlock()
	in.set(proto.BrowserRunning, "")
	return ep, nil
}

// launch prepares the directories and the proxy, runs the container and waits for
// DevTools to answer.
func (r *dockerRuntime) launch(ctx context.Context, in *rtInstance, gen int, rules egress.Rules) (Endpoint, error) {
	key := in.key
	profile, downloads, uploads, run := r.dir("profiles", key), r.dir("downloads", key), r.dir("uploads", key), r.dir("run", key)
	control := r.ControlDir(key)
	for _, d := range []string{profile, downloads, r.dir("quarantine", key), uploads, run, control} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return Endpoint{}, err
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return Endpoint{}, err
		}
	}
	clearRunDir(run)
	_ = os.Remove(filepath.Join(control, StopMarker))
	_ = os.Remove(filepath.Join(control, "proxy.sock"))
	_ = r.eng.Remove(ctx, r.name(key)) // a container of the same name that outlived its process

	// The proxy socket is made and chmodded in the worker's own directory, then renamed
	// into the container's: a link planted there is replaced, never followed.
	sock := filepath.Join(control, "proxy.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return Endpoint{}, fmt.Errorf("proxy socket: %w", err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		ln.Close()
		return Endpoint{}, err
	}
	if err := os.Rename(sock, filepath.Join(run, "proxy.sock")); err != nil {
		ln.Close()
		return Endpoint{}, fmt.Errorf("proxy socket: %w", err)
	}
	// The DevTools socket's name is new at every start and known only to the worker
	// and the container: reaching run/<key> is not enough to guess it.
	cdpName := "cdp-" + randomHex(16) + ".sock"
	px := egress.New(rules, r.cfg.Resolver, filepath.Join(r.cfg.StateDir, "logs", string(key)+".jsonl"))
	co := newBlockCoalescer(func(e egress.LogEntry, n, hosts int) {
		r.emit(RuntimeEvent{User: key, Kind: RtBlocked, Blocked: &e, Count: n, Hosts: hosts})
	})
	px.OnBlocked = co.add
	in.mu.Lock()
	in.proxy, in.proxyLn, in.blocked = px, ln, co
	in.mu.Unlock()
	go px.Serve(context.Background(), ln)

	spec := containerSpec{Name: r.name(key), Image: r.cfg.Image, User: r.user, Memory: r.cfg.Memory, CPUs: r.cfg.CPUs,
		ShmSize: r.cfg.ShmSize, TmpSize: r.cfg.TmpSize, Pids: r.cfg.PidsLimit, ReadOnly: true,
		Labels: map[string]string{LabelInstance: string(key), LabelState: r.label},
		Mounts: []mount{{Src: profile, Dst: "/profile"}, {Src: downloads, Dst: "/downloads"},
			{Src: uploads, Dst: "/uploads", RO: true}, {Src: run, Dst: "/run/mado"}}}
	if r.cfg.Sandbox == "userns" {
		spec.Seccomp = filepath.Join(r.cfg.StateDir, "seccomp.json")
	} else {
		spec.Args = append(spec.Args, "--no-sandbox")
	}
	// A UTF-8 locale: Chromium reads non-ASCII file names (a staged upload) only then.
	spec.Env = append(spec.Env, "LANG=C.UTF-8", "MADO_CDP_SOCK="+cdpName)
	if r.cfg.Headless {
		spec.Env = append(spec.Env, "MADO_HEADLESS=1")
	} else {
		spec.Args = append(spec.Args, "--window-size="+headfulWindow)
	}
	if err := r.eng.Run(ctx, spec); err != nil {
		return Endpoint{}, err
	}
	exited := make(chan struct{})
	in.mu.Lock()
	in.exited = exited
	in.mu.Unlock()
	r.wg.Add(1)
	go r.watch(in, gen, exited)

	dial := cdp.Dialer(checkedDialer(run, cdpName, os.Getuid()))
	wctx, cancel := context.WithTimeout(ctx, r.cfg.StartTimeout)
	defer cancel()
	for {
		v, err := ReadDevToolsVersion(wctx, dial)
		if err == nil {
			return Endpoint{Dial: dial, WSPath: v.WSPath(), DownloadsDir: downloads, QuarantineDir: r.dir("quarantine", key),
				UploadsDir: uploads, Started: time.Now()}, nil
		}
		select {
		case <-exited:
			return Endpoint{}, fmt.Errorf("the browser exited during start: %s", lastLine(r.eng.Logs(context.Background(), r.name(key), 30)))
		case <-wctx.Done():
			return Endpoint{}, fmt.Errorf("the browser did not answer within %s: %s", r.cfg.StartTimeout,
				lastLine(r.eng.Logs(context.Background(), r.name(key), 30)))
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// reURLQuery matches a URL's query and fragment in a log line (page data: dropped).
var reURLQuery = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^\s?#"']*)[?#][^\s"']*`)

// headfulWindow is the browser window on Xvfb: its top controls take 87 px, so the
// page's viewport is ViewportWidth×ViewportHeight (measured; TestRuntimeViewport).
const headfulWindow = "1280,887"

// The page viewport of every tab (CSS pixels at device scale 1).
const (
	ViewportWidth  = 1280
	ViewportHeight = 800
)

// lastLine is the most telling line of a container's log for an error message, with
// the query and fragment of any URL in it removed.
func lastLine(logs string) string {
	return reURLQuery.ReplaceAllString(lastLogLine(logs), "$1")
}

func lastLogLine(logs string) string {
	lines := strings.Split(strings.TrimSpace(logs), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if strings.Contains(l, "dbus") {
			continue // Chromium's noise about the missing session bus
		}
		if strings.Contains(l, "ERROR") || strings.Contains(l, "FATAL") || strings.Contains(l, "sandbox") {
			return capStr(l, 300)
		}
	}
	if len(lines) > 0 {
		return capStr(lines[len(lines)-1], 300)
	}
	return ""
}

func capStr(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// watch waits for the container to exit; an exit nobody asked for is a crash.
func (r *dockerRuntime) watch(in *rtInstance, gen int, exited chan struct{}) {
	defer r.wg.Done()
	code, err := r.eng.Wait(context.Background(), r.name(in.key))
	close(exited)
	in.mu.Lock()
	requested := in.stopping || in.gen != gen
	in.mu.Unlock()
	if requested {
		return
	}
	if marker := filepath.Join(r.ControlDir(in.key), StopMarker); regularFile(marker) {
		os.Remove(marker)
		r.wg.Add(1)
		go r.externalStop(in, gen)
		return
	}
	reason := lastLine(r.eng.Logs(context.Background(), r.name(in.key), 30))
	if err != nil {
		reason = err.Error()
	}
	r.log.Warn("browser: the instance exited", "user", in.key, "code", code, "reason", reason)
	r.wg.Add(1)
	go r.recover(in, gen, fmt.Sprintf("exit %d", code))
}

// StopMarker is the file in an instance's control directory by which `mado browser
// stop` tells the worker's runtime that the coming exit is a stop, not a crash.
const StopMarker = "stop-requested"

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// clearRunDir removes what an earlier container or worker left in a run directory:
// the sockets and the stop marker of older versions (links are removed, not followed).
func clearRunDir(run string) {
	f, err := os.Open(run)
	if err != nil {
		return
	}
	names, _ := f.Readdirnames(256)
	f.Close()
	for _, n := range names {
		if n == "proxy.sock" || n == StopMarker || strings.HasPrefix(n, "cdp") && strings.HasSuffix(n, ".sock") {
			_ = os.Remove(filepath.Join(run, n))
		}
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// externalStop finishes a stop `mado browser stop` asked for.
func (r *dockerRuntime) externalStop(in *rtInstance, gen int) {
	defer r.wg.Done()
	in.op.Lock()
	defer in.op.Unlock()
	in.mu.Lock()
	stale := in.gen != gen || in.stopping
	in.gen++
	in.stopping = true
	in.mu.Unlock()
	if stale {
		return
	}
	r.teardown(in)
	in.mu.Lock()
	in.ep = Endpoint{}
	in.mu.Unlock()
	in.set(proto.BrowserStopped, "")
	r.emit(RuntimeEvent{User: in.key, Kind: RtStopped})
}

// recover restarts a crashed instance with back-off, or gives up.
func (r *dockerRuntime) recover(in *rtInstance, gen int, why string) {
	defer r.wg.Done()
	stale := func() bool {
		in.mu.Lock()
		defer in.mu.Unlock()
		return in.gen != gen || in.stopping
	}
	in.op.Lock()
	if stale() {
		in.op.Unlock()
		return
	}
	in.mu.Lock()
	now := time.Now()
	var recent []time.Time
	for _, t := range in.crashes {
		if now.Sub(t) < crashWindow {
			recent = append(recent, t)
		}
	}
	in.crashes = append(recent, now)
	n := len(in.crashes)
	in.mu.Unlock()
	r.teardown(in)
	if n > crashLimit {
		in.set(proto.BrowserError, "the browser crashed repeatedly")
		in.op.Unlock()
		r.emit(RuntimeEvent{User: in.key, Kind: RtFailed, Error: "the browser crashed repeatedly"})
		return
	}
	in.set(proto.BrowserStarting, "")
	in.op.Unlock()
	r.emit(RuntimeEvent{User: in.key, Kind: RtCrashed, Error: why})
	select {
	case <-time.After(min(crashBackoff<<(n-1), crashBackoffMax)):
	case <-r.stop:
		return
	}
	in.op.Lock()
	defer in.op.Unlock()
	if stale() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), r.cfg.StartTimeout+30*time.Second)
	defer cancel()
	ep, err := r.startLocked(ctx, in)
	if err != nil {
		r.emit(RuntimeEvent{User: in.key, Kind: RtFailed, Error: err.Error()})
		return
	}
	r.emit(RuntimeEvent{User: in.key, Kind: RtRestarted, Endpoint: ep})
}

// teardown removes the container and closes the proxy; safe when nothing runs.
func (r *dockerRuntime) teardown(in *rtInstance) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = r.eng.Remove(ctx, r.name(in.key))
	in.mu.Lock()
	px, ln, exited, co := in.proxy, in.proxyLn, in.exited, in.blocked
	in.proxy, in.proxyLn, in.blocked = nil, nil, nil
	in.mu.Unlock()
	if co != nil {
		co.close()
	}
	if exited != nil {
		select {
		case <-exited:
		case <-ctx.Done():
		}
	}
	if ln != nil {
		ln.Close()
	}
	if px != nil {
		px.Close()
	}
}

// SetRules replaces the proxy rules of a running instance.
func (r *dockerRuntime) SetRules(key UserKey, rules egress.Rules) {
	in, err := r.get(key)
	if err != nil {
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	in.rules = rules
	if in.proxy != nil {
		in.proxy.SetRules(rules)
	}
}

// SetPriority names the hosts the instance's proxy serves first at its connection
// cap: the pinned tab's host (the worker, from the browser's navigations).
func (r *dockerRuntime) SetPriority(key UserKey, hosts []string) {
	in, err := r.get(key)
	if err != nil {
		return
	}
	in.mu.Lock()
	px := in.proxy
	in.mu.Unlock()
	if px != nil {
		px.SetPriority(hosts)
	}
}

// Destinations are the proxy's newest log entries, newest first.
func (r *dockerRuntime) Destinations(key UserKey, n int) []egress.LogEntry {
	in, err := r.get(key)
	if err != nil {
		return nil
	}
	in.mu.Lock()
	px := in.proxy
	in.mu.Unlock()
	if px == nil {
		return readLogTail(filepath.Join(r.cfg.StateDir, "logs", string(key)+".jsonl"), n)
	}
	return px.Recent(n)
}

// Stop stops the instance (gracefully: Browser.close, then docker stop) and keeps
// its profile unless clear.
func (r *dockerRuntime) Stop(ctx context.Context, key UserKey, clear bool) error {
	in, err := r.get(key)
	if err != nil {
		return err
	}
	in.op.Lock()
	defer in.op.Unlock()
	return r.stopLocked(ctx, in, clear)
}

func (r *dockerRuntime) stopLocked(ctx context.Context, in *rtInstance, clear bool) error {
	in.mu.Lock()
	in.gen++
	in.stopping = true
	ep, exited, running := in.ep, in.exited, in.state == proto.BrowserRunning
	in.mu.Unlock()
	if exited != nil && !isClosed(exited) {
		in.set(proto.BrowserStopping, "")
		if running && ep.Dial != nil {
			_ = closeBrowser(ctx, ep)
		}
		select {
		case <-exited:
		case <-time.After(stopGrace):
			sctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			_ = r.eng.Stop(sctx, r.name(in.key), stopGrace)
			cancel()
		}
	}
	r.teardown(in)
	in.mu.Lock()
	in.ep = Endpoint{}
	in.mu.Unlock()
	var errOut error
	if clear {
		for _, d := range []string{r.dir("profiles", in.key), r.dir("downloads", in.key), r.dir("quarantine", in.key)} {
			if err := os.RemoveAll(d); err != nil {
				errOut = err
			}
			_ = os.MkdirAll(d, 0o700)
		}
	}
	in.set(proto.BrowserStopped, "")
	return errOut
}

// Status reports the instance without changing it.
func (r *dockerRuntime) Status(ctx context.Context, key UserKey) (InstanceStatus, error) {
	in, err := r.get(key)
	if err != nil {
		return InstanceStatus{}, err
	}
	in.mu.Lock()
	st := InstanceStatus{State: in.state, Error: in.err, Since: in.since, LastUsed: in.lastUsed}
	in.mu.Unlock()
	in.mu.Lock()
	u, at := in.profile, in.usageAt
	in.mu.Unlock()
	if time.Since(at) > 2*time.Minute { // the quota check's figure when fresh, else a short walk
		u, _ = TreeUsage(r.dir("profiles", key), quotaEntries, time.Now().Add(2*time.Second))
	}
	st.ProfileMB = (u.Bytes + 1<<20 - 1) >> 20
	return st, nil
}

// Touch records activity.
func (r *dockerRuntime) Touch(key UserKey) {
	in, err := r.get(key)
	if err != nil {
		return
	}
	in.mu.Lock()
	in.lastUsed = time.Now()
	in.mu.Unlock()
}

// idleLoop stops instances nobody touched for IdleTimeout.
func (r *dockerRuntime) idleLoop() {
	defer r.wg.Done()
	every := min(max(r.cfg.IdleTimeout/4, 50*time.Millisecond), 30*time.Second)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-t.C:
		}
		r.mu.Lock()
		var idle []*rtInstance
		for _, in := range r.inst {
			in.mu.Lock()
			if in.state == proto.BrowserRunning && time.Since(in.lastUsed) > r.cfg.IdleTimeout {
				idle = append(idle, in)
			}
			in.mu.Unlock()
		}
		r.mu.Unlock()
		for _, in := range idle {
			r.wg.Add(1)
			go r.idleStop(in)
		}
	}
}

func (r *dockerRuntime) idleStop(in *rtInstance) {
	defer r.wg.Done()
	if !in.op.TryLock() {
		return // a start or stop is running: it is not idle
	}
	defer in.op.Unlock()
	in.mu.Lock()
	still := in.state == proto.BrowserRunning && time.Since(in.lastUsed) > r.cfg.IdleTimeout
	in.mu.Unlock()
	if !still {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := r.stopLocked(ctx, in, false); err != nil {
		r.log.Warn("browser: idle stop", "user", in.key, "err", err)
	}
	r.log.Info("browser: stopped an idle instance", "user", in.key)
	r.emit(RuntimeEvent{User: in.key, Kind: RtIdleStop})
}

// Close stops every instance and the proxies.
func (r *dockerRuntime) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	close(r.stop)
	list := make([]*rtInstance, 0, len(r.inst))
	for _, in := range r.inst {
		list = append(list, in)
	}
	r.mu.Unlock()
	var wg sync.WaitGroup
	for _, in := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			in.op.Lock()
			defer in.op.Unlock()
			_ = r.stopLocked(ctx, in, false)
		}()
	}
	wg.Wait()
	r.wg.Wait()
	return nil
}

// readLogTail reads the newest n entries of a stopped instance's log file.
func readLogTail(path string, n int) []egress.LogEntry {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if n <= 0 || n > len(lines) {
		n = len(lines)
	}
	out := make([]egress.LogEntry, 0, n)
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		var e egress.LogEntry
		if err := json.Unmarshal([]byte(lines[i]), &e); err == nil {
			out = append(out, e)
		}
	}
	return out
}
