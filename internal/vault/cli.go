package vault

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Every flag and environment variable mado gives the Bitwarden CLI lives in this
// block, so a CLI change is one edit (DESIGN §32.11).
const (
	envAppData      = "BITWARDENCLI_APPDATA_DIR"
	envClientID     = "BW_CLIENTID"
	envClientSecret = "BW_CLIENTSECRET"
	envSession      = "BW_SESSION"
	envPassword     = "MADO_BW_PASSWORD" // named to bw by --passwordenv
)

func argsVersion() []string { return []string{"--version"} }
func argsStatus() []string  { return []string{"status", "--nointeraction"} }
func argsConfigServer(url string) []string {
	return []string{"config", "server", url, "--nointeraction"}
}
func argsLogin() []string { return []string{"login", "--apikey", "--nointeraction"} }
func argsUnlock() []string {
	return []string{"unlock", "--passwordenv", envPassword, "--raw", "--nointeraction"}
}
func argsSync() []string { return []string{"sync", "--nointeraction"} }
func argsListCollection(id string) []string {
	return []string{"list", "items", "--collectionid", id, "--nointeraction"}
}
func argsGetItem(id string) []string { return []string{"get", "item", id, "--nointeraction"} }
func argsGetTOTP(id string) []string { return []string{"get", "totp", id, "--nointeraction"} }
func argsLock() []string             { return []string{"lock", "--nointeraction"} }

// passEnv are the variables of the worker's own environment a bw child may see; the
// rest of its environment is built from scratch.
var passEnv = []string{"PATH", "LANG", "LC_ALL", "TZ", "SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS",
	"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy"}

// Output limits per call.
const (
	maxSmallOut = 64 << 10
	maxListOut  = 16 << 20
	maxErrOut   = 64 << 10
)

// DefaultCallTimeout bounds one bw call.
const DefaultCallTimeout = 45 * time.Second

// Kind classifies a failed bw call. The CLI's own output is never kept or logged,
// since it may echo what it was given.
type Kind string

const (
	KindTimeout       Kind = "timeout"
	KindNetwork       Kind = "network"
	KindNotLoggedIn   Kind = "not_logged_in"
	KindBadAPIKey     Kind = "bad_api_key"
	KindWrongPassword Kind = "wrong_password"
	KindLocked        Kind = "locked"
	KindNotFound      Kind = "not_found"
	KindPremium       Kind = "premium_required"
	KindTooLarge      Kind = "output_too_large"
	KindBadOutput     Kind = "bad_output"
	KindNoBinary      Kind = "no_binary"
	KindFailed        Kind = "failed"
)

// CLIError is a failed bw call: the command name and a Kind, nothing more.
type CLIError struct {
	Op   string
	Kind Kind
}

func (e *CLIError) Error() string { return "bw " + e.Op + ": " + string(e.Kind) }

// KindOf is the Kind of err, KindFailed for other errors.
func KindOf(err error) Kind {
	var ce *CLIError
	if errors.As(err, &ce) {
		return ce.Kind
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return KindTimeout
	}
	return KindFailed
}

// CLI drives one bw data directory (one agent account). Never through a shell.
type CLI struct {
	Bin     string
	AppDir  string        // BITWARDENCLI_APPDATA_DIR, private to one mado user
	Timeout time.Duration // per call; 0 = DefaultCallTimeout
	// Env is the base environment; nil = passEnv taken from this process.
	Env []string
}

type envVar struct {
	name string
	val  Secret
}

func (c *CLI) baseEnv() []string {
	if c.Env != nil {
		return append([]string{}, c.Env...)
	}
	var env []string
	for _, k := range passEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	if _, ok := os.LookupEnv("PATH"); !ok {
		env = append(env, "PATH=/usr/local/bin:/usr/bin:/bin")
	}
	return env
}

// run starts bw with args and the extra (secret) variables, and returns its stdout;
// the caller zeroes it once parsed.
func (c *CLI) run(ctx context.Context, op string, args []string, extra []envVar, maxOut int) (*zbuf, error) {
	if c.Bin == "" {
		return nil, &CLIError{Op: op, Kind: KindNoBinary}
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultCallTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Bin, args...)
	env := append(c.baseEnv(), envAppData+"="+c.AppDir, "HOME="+c.AppDir, "BW_NOINTERACTION=true", "NODE_NO_WARNINGS=1")
	for _, e := range extra {
		env = append(env, e.name+"="+string(e.val)) // exec needs strings (DESIGN §32.9)
	}
	cmd.Env = env
	cmd.Dir = c.AppDir
	cmd.Stdin = nil
	out := &zbuf{max: maxOut}
	errb := &zbuf{max: maxErrOut}
	cmd.Stdout, cmd.Stderr = out, errb
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	defer errb.zero()
	switch {
	case ctx.Err() != nil:
		out.zero()
		return nil, &CLIError{Op: op, Kind: KindTimeout}
	case out.over:
		out.zero()
		return nil, &CLIError{Op: op, Kind: KindTooLarge}
	case errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist):
		return nil, &CLIError{Op: op, Kind: KindNoBinary}
	case err != nil:
		k := classify(errb.b, out.b)
		out.zero()
		return nil, &CLIError{Op: op, Kind: k}
	}
	return out, nil
}

// classify reads bw's error text (English messages of the official CLI).
func classify(stderr, stdout []byte) Kind {
	msg := strings.ToLower(string(stderr) + "\n" + string(stdout))
	has := func(subs ...string) bool {
		for _, s := range subs {
			if strings.Contains(msg, s) {
				return true
			}
		}
		return false
	}
	switch {
	case has("invalid master password"):
		return KindWrongPassword
	case has("client_id", "client_secret", "invalid_client", "api key", "invalid_grant"):
		return KindBadAPIKey
	case has("you are not logged in", "not logged in"):
		return KindNotLoggedIn
	case has("vault is locked"):
		return KindLocked
	case has("premium"):
		return KindPremium
	case has("econnrefused", "enotfound", "eai_again", "etimedout", "econnreset", "getaddrinfo", "fetch failed",
		"socket hang up", "network", "unable to connect", "failed to fetch", "certificate"):
		return KindNetwork
	case has("not found"):
		return KindNotFound
	}
	return KindFailed
}

// Version is `bw --version`.
func (c *CLI) Version(ctx context.Context) (string, error) {
	out, err := c.run(ctx, "version", argsVersion(), nil, maxSmallOut)
	if err != nil {
		return "", err
	}
	defer out.zero()
	return strings.TrimSpace(string(out.b)), nil
}

// Status is `bw status`.
func (c *CLI) Status(ctx context.Context) (Status, error) {
	var st Status
	out, err := c.run(ctx, "status", argsStatus(), nil, maxSmallOut)
	if err != nil {
		return st, err
	}
	defer out.zero()
	if err := json.Unmarshal(jsonPart(out.b, '{'), &st); err != nil || st.Status == "" {
		return st, &CLIError{Op: "status", Kind: KindBadOutput}
	}
	return st, nil
}

// ConfigServer points the data directory at a self-hosted server (logged out only).
func (c *CLI) ConfigServer(ctx context.Context, url string) error {
	out, err := c.run(ctx, "config server", argsConfigServer(url), nil, maxSmallOut)
	if err == nil {
		out.zero()
	}
	return err
}

// Login logs in with the agent account's personal API key.
func (c *CLI) Login(ctx context.Context, clientID, clientSecret Secret) error {
	out, err := c.run(ctx, "login", argsLogin(), []envVar{{envClientID, clientID}, {envClientSecret, clientSecret}}, maxSmallOut)
	if err == nil {
		out.zero()
	}
	return err
}

// Unlock returns the session key; the caller zeroes it.
func (c *CLI) Unlock(ctx context.Context, password Secret) (Secret, error) {
	out, err := c.run(ctx, "unlock", argsUnlock(), []envVar{{envPassword, password}}, maxSmallOut)
	if err != nil {
		return nil, err
	}
	defer out.zero()
	key := Secret(append([]byte{}, bytes.TrimSpace(out.b)...))
	if len(key) < 16 || bytes.ContainsAny(key, " \t\r\n") {
		key.Zero()
		return nil, &CLIError{Op: "unlock", Kind: KindBadOutput}
	}
	return key, nil
}

// Sync pulls the vault from the server, so a removed item is gone.
func (c *CLI) Sync(ctx context.Context, session Secret) error {
	out, err := c.run(ctx, "sync", argsSync(), []envVar{{envSession, session}}, maxSmallOut)
	if err == nil {
		out.zero()
	}
	return err
}

// ListCollection lists the items of a collection; the caller zeroes them.
func (c *CLI) ListCollection(ctx context.Context, session Secret, collectionID string) ([]Item, error) {
	out, err := c.run(ctx, "list items", argsListCollection(collectionID), []envVar{{envSession, session}}, maxListOut)
	if err != nil {
		return nil, err
	}
	defer out.zero()
	var items []Item
	if err := json.Unmarshal(jsonPart(out.b, '['), &items); err != nil {
		zeroItems(items)
		return nil, &CLIError{Op: "list items", Kind: KindBadOutput}
	}
	return items, nil
}

// GetItem fetches one item; the caller zeroes it.
func (c *CLI) GetItem(ctx context.Context, session Secret, id string) (*Item, error) {
	out, err := c.run(ctx, "get item", argsGetItem(id), []envVar{{envSession, session}}, maxSmallOut*16)
	if err != nil {
		return nil, err
	}
	defer out.zero()
	var it Item
	if err := json.Unmarshal(jsonPart(out.b, '{'), &it); err != nil || it.ID == "" {
		it.Zero()
		return nil, &CLIError{Op: "get item", Kind: KindBadOutput}
	}
	return &it, nil
}

// GetTOTP returns the item's current TOTP code; the caller zeroes it.
func (c *CLI) GetTOTP(ctx context.Context, session Secret, id string) (Secret, error) {
	out, err := c.run(ctx, "get totp", argsGetTOTP(id), []envVar{{envSession, session}}, maxSmallOut)
	if err != nil {
		return nil, err
	}
	defer out.zero()
	code := Secret(append([]byte{}, bytes.TrimSpace(out.b)...))
	if len(code) < 4 || len(code) > 16 || bytes.ContainsFunc(code, func(r rune) bool { return r <= ' ' || r > '~' }) {
		code.Zero()
		return nil, &CLIError{Op: "get totp", Kind: KindBadOutput}
	}
	return code, nil
}

// Lock locks the vault; the session key is useless afterwards.
func (c *CLI) Lock(ctx context.Context, session Secret) error {
	out, err := c.run(ctx, "lock", argsLock(), []envVar{{envSession, session}}, maxSmallOut)
	if err == nil {
		out.zero()
	}
	return err
}

// jsonPart skips anything bw prints before the JSON (an update notice, say).
func jsonPart(b []byte, open byte) []byte {
	if i := bytes.IndexByte(b, open); i > 0 {
		return b[i:]
	}
	return b
}

// zbuf is a capped output buffer that overwrites what it held when it grows and when
// it is zeroed.
type zbuf struct {
	b    []byte
	max  int
	over bool
}

func (z *zbuf) Write(p []byte) (int, error) {
	if len(z.b)+len(p) > z.max {
		z.over = true
		return 0, fmt.Errorf("output over %d bytes", z.max)
	}
	if len(z.b)+len(p) > cap(z.b) {
		nb := make([]byte, len(z.b), max(2*cap(z.b), len(z.b)+len(p), 4096))
		copy(nb, z.b)
		Secret(z.b[:cap(z.b)]).Zero()
		z.b = nb
	}
	z.b = append(z.b, p...)
	return len(p), nil
}

// ReadFrom lets io.Copy (used by os/exec) read straight into the buffer instead of
// through a scratch buffer of its own that nobody would overwrite.
func (z *zbuf) ReadFrom(r io.Reader) (int64, error) {
	var n int64
	for {
		if len(z.b) == cap(z.b) {
			if cap(z.b) >= z.max {
				var one [1]byte
				if k, _ := r.Read(one[:]); k > 0 {
					z.over = true
					one[0] = 0
					_, _ = io.Copy(io.Discard, r) // drain so the child can exit
				}
				return n, nil
			}
			nb := make([]byte, len(z.b), min(max(2*cap(z.b), 4096), z.max))
			copy(nb, z.b)
			Secret(z.b[:cap(z.b)]).Zero()
			z.b = nb
		}
		k, err := r.Read(z.b[len(z.b):cap(z.b)])
		z.b = z.b[:len(z.b)+k]
		n += int64(k)
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}

func (z *zbuf) zero() {
	Secret(z.b[:cap(z.b)]).Zero()
	z.b = z.b[:0]
}
