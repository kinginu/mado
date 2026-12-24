package agentbrowser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Errors of Run. Command failures carry agent-browser's own code, sanitised; its
// error text and stderr are page-influenced and never returned.
var (
	ErrUnsafeArg  = errors.New("agentbrowser: an operand would be read as a flag")
	ErrCommand    = errors.New("agentbrowser: command not allowed")
	ErrHung       = errors.New("agentbrowser: the command hung; the daemon was killed and refs are stale")
	ErrOutputSize = errors.New("agentbrowser: output too large")
	ErrBadOutput  = errors.New("agentbrowser: output is not the expected JSON")
)

// Failed is a command agent-browser answered with success false.
type Failed struct{ Code string }

func (f *Failed) Error() string { return "agentbrowser: command failed: " + f.Code }

// Runner runs commands for one browser session. Commands run one at a time.
type Runner struct {
	Bin       string        // the verified binary (Locate)
	StateDir  string        // private to one user: home/ and sock/ are created below it (0700)
	Session   string        // SessionName of the browser session
	CDP       string        // the tab's DevTools endpoint: a loopback port or ws:// URL
	Timeout   time.Duration // per command (default 30 s)
	MaxOutput int           // stdout cap in bytes (default 2 MiB)

	mu sync.Mutex
}

// SessionName derives agent-browser's session name from a mado browser session id
// (letters, digits and underscores only, as agent-browser requires).
func SessionName(browserSessionID string) string {
	sum := sha256.Sum256([]byte(browserSessionID))
	return "mado_" + hex.EncodeToString(sum[:8])
}

// Response is agent-browser's --json answer.
type Response struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   *string         `json:"error"` // untrusted text: never forward it
	Code    string          `json:"code"`
}

// dashCommands take their operands after "--" (agent-browser --help, the pinned
// version); every other allowed command refuses operands that start with "-".
var dashCommands = map[string]bool{
	"open": true, "goto": true, "navigate": true, "back": true, "forward": true, "reload": true,
	"click": true, "dblclick": true, "hover": true, "focus": true, "check": true, "uncheck": true,
	"scroll": true, "scrollintoview": true, "screenshot": true, "snapshot": true, "frame": true,
	"close": true, "select": true, "upload": true, "press": true, "keyboard": true, "tab": true, "dialog": true,
}

// subCommands name the subcommands allowed before "--" or the operands.
var subCommands = map[string]map[string]bool{
	"keyboard": {"type": true, "inserttext": true},
	"dialog":   {"accept": true, "dismiss": true},
	"get":      {"text": true, "value": true, "attr": true, "title": true, "url": true, "box": true, "count": true},
	"is":       {"visible": true, "enabled": true, "checked": true},
}

var plainCommands = map[string]bool{"get": true, "wait": true, "is": true, "fill": true, "type": true, "eval": true}

var flagRE = regexp.MustCompile(`^--?[a-z][a-z0-9-]*$`)

// valueFlags take the next element as their value.
var valueFlags = map[string]bool{"-s": true, "--selector": true, "-d": true, "--depth": true, "--by": true, "--timeout": true,
	"--text": true, "--url": true, "--load": true}

// Argv builds the command line: global options, the command, its flags (constants
// of the caller, checked), then the operands (page-controlled values).
func (r *Runner) Argv(cmd string, flags []string, operands ...string) ([]string, error) {
	if !dashCommands[cmd] && !plainCommands[cmd] {
		return nil, ErrCommand
	}
	args := []string{"--session", r.Session, "--json"}
	if r.CDP != "" {
		args = append(args, "--cdp", r.CDP)
	}
	args = append(args, cmd)
	for i, f := range flags {
		// The value of a value-taking flag must not look like a flag; anything else
		// must be a flag.
		if i > 0 && valueFlags[flags[i-1]] {
			if f == "" || strings.HasPrefix(f, "-") {
				return nil, ErrUnsafeArg
			}
			continue
		}
		if !flagRE.MatchString(f) {
			return nil, ErrUnsafeArg
		}
	}
	args = append(args, flags...)
	if subs := subCommands[cmd]; subs != nil {
		// The subcommand (a constant of the caller) comes before the boundary.
		if len(operands) == 0 || !subs[operands[0]] {
			return nil, ErrCommand
		}
		args = append(args, operands[0])
		operands = operands[1:]
	}
	if dashCommands[cmd] {
		if len(operands) > 0 {
			args = append(args, "--")
		}
	} else {
		for _, o := range operands {
			if strings.HasPrefix(o, "-") {
				return nil, ErrUnsafeArg
			}
		}
	}
	return append(args, operands...), nil
}

func (r *Runner) dirs() (home, sock string) {
	return filepath.Join(r.StateDir, "home"), filepath.Join(r.StateDir, "sock")
}

// env is the child's whole environment: nothing of the worker's leaks in, and
// agent-browser's state, sockets and config stay under StateDir.
func (r *Runner) env() []string {
	home, sock := r.dirs()
	return []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"TMPDIR=" + filepath.Join(home, "tmp"),
		"AGENT_BROWSER_SOCKET_DIR=" + sock,
		"AGENT_BROWSER_NO_VERSION_CHECK=1",
		"AGENT_BROWSER_NO_AUTO_DIALOG=1",
		"AGENT_BROWSER_IDLE_TIMEOUT_MS=600000",
		"NO_COLOR=1",
	}
}

// Run runs one command and decodes its JSON answer.
func (r *Runner) Run(ctx context.Context, cmd string, flags []string, operands ...string) (*Response, error) {
	args, err := r.Argv(cmd, flags, operands...)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	home, sock := r.dirs()
	for _, d := range []string{home, sock, filepath.Join(home, "tmp")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	timeout, max := r.Timeout, r.MaxOutput
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if max <= 0 {
		max = 2 << 20
	}
	out, errb := &capBuffer{max: max}, &capBuffer{max: 64 << 10}
	c := exec.Command(r.Bin, args...)
	c.Env, c.Dir, c.Stdout, c.Stderr = r.env(), home, out, errb
	setGroup(c)
	if err := c.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		r.kill(c, done)
		return nil, ErrHung
	case <-ctx.Done():
		r.kill(c, done)
		return nil, ErrHung
	}
	if out.over {
		return nil, ErrOutputSize
	}
	var resp Response
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		return nil, ErrBadOutput
	}
	if !resp.Success {
		return &resp, &Failed{Code: sanitizeCode(resp.Code)}
	}
	return &resp, nil
}

// kill ends the CLI's process group and the session's daemon (a stuck evaluate
// wedges the daemon), so the next command starts a fresh daemon and re-attaches.
func (r *Runner) kill(c *exec.Cmd, done chan error) {
	killGroup(c.Process.Pid)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	r.KillDaemon()
}

// KillDaemon kills the session's daemon when its pid file names our binary, and
// removes the session's socket files.
func (r *Runner) KillDaemon() {
	_, sock := r.dirs()
	b, err := os.ReadFile(filepath.Join(sock, r.Session+".pid"))
	if err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 && isOurs(pid, r.Bin) {
			killGroup(pid)
			killPid(pid)
		}
	}
	matches, _ := filepath.Glob(filepath.Join(sock, r.Session+".*"))
	for _, m := range matches {
		os.Remove(m)
	}
}

// DaemonPID is the session daemon's pid from its pid file (0 when none).
func (r *Runner) DaemonPID() int {
	_, sock := r.dirs()
	b, err := os.ReadFile(filepath.Join(sock, r.Session+".pid"))
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid
}

// isOurs reports whether pid runs bin (Linux: /proc/<pid>/exe), so a stale pid
// file can never make us kill an unrelated process.
func isOurs(pid int, bin string) bool {
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return false
	}
	want, err := filepath.EvalSymlinks(bin)
	if err != nil {
		return false
	}
	want, _ = filepath.Abs(want)
	return strings.TrimSuffix(exe, " (deleted)") == want
}

var codeRE = regexp.MustCompile(`[^a-z0-9_]+`)

func sanitizeCode(s string) string {
	s = codeRE.ReplaceAllString(strings.ToLower(s), "_")
	if len(s) > 40 {
		s = s[:40]
	}
	if s == "" {
		return "failed"
	}
	return s
}

// capBuffer keeps at most max bytes and records an overflow.
type capBuffer struct {
	b    []byte
	max  int
	over bool
}

func (c *capBuffer) Write(p []byte) (int, error) {
	if room := c.max - len(c.b); room > 0 {
		c.b = append(c.b, p[:min(room, len(p))]...)
	}
	if len(c.b)+len(p) > c.max {
		c.over = true
	}
	return len(p), nil
}

func (c *capBuffer) Bytes() []byte { return c.b }
