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
// block, so a CLI change is one edit. Verified against bw 2026.11.1 (DESIGN §32.11).
const (
	envAppData      = "BITWARDENCLI_APPDATA_DIR" // all of the CLI's state: data.json
	envHome         = "HOME"                     // set to the same directory
	envNoInteract   = "BW_NOINTERACTION"         // same as --nointeraction
	envNoWarnings   = "NODE_NO_WARNINGS"
	envCA           = "NODE_EXTRA_CA_CERTS" // the only CA setting bw honours (not SSL_CERT_FILE)
	envClientID     = "BW_CLIENTID"         // login --apikey
	envClientSecret = "BW_CLIENTSECRET"
	envSession      = "BW_SESSION"       // the key unlock returns
	envPassword     = "MADO_BW_PASSWORD" // named to bw by --passwordenv
	envHTTPSProxy   = "https_proxy"      // bw honours the lower-case name only, and no no_proxy

	flagNoInteract = "--nointeraction"
	flagResponse   = "--response" // every answer and every error as one JSON object on stdout
)

func argsVersion() []string { return []string{"--version"} }
func argsStatus() []string  { return []string{"status", flagResponse, flagNoInteract} }
func argsConfigServer(url string) []string {
	return []string{"config", "server", url, flagResponse, flagNoInteract}
}
func argsLogin() []string { return []string{"login", "--apikey", flagResponse, flagNoInteract} }
func argsUnlock() []string {
	return []string{"unlock", "--passwordenv", envPassword, flagResponse, flagNoInteract}
}
func argsSync() []string { return []string{"sync", flagResponse, flagNoInteract} }
func argsListCollection(id string) []string {
	return []string{"list", "items", "--collectionid", id, flagResponse, flagNoInteract}
}
func argsListCollections() []string {
	return []string{"list", "collections", flagResponse, flagNoInteract}
}
func argsListOrganizations() []string {
	return []string{"list", "organizations", flagResponse, flagNoInteract}
}
func argsGetItem(id string) []string {
	return []string{"get", "item", id, flagResponse, flagNoInteract}
}
func argsGetTOTP(id string) []string {
	return []string{"get", "totp", id, flagResponse, flagNoInteract}
}
func argsLock() []string   { return []string{"lock", flagResponse, flagNoInteract} }
func argsLogout() []string { return []string{"logout", flagResponse, flagNoInteract} }

// passEnv are the variables of the worker's own environment a bw child may see; the
// rest of its environment is built from scratch.
var passEnv = []string{"PATH", "LANG", "LC_ALL", "TZ", envCA, "https_proxy", "http_proxy"}

// upperProxy are the conventional upper-case names bw ignores, passed on lower-case.
var upperProxy = map[string]string{"HTTPS_PROXY": "https_proxy", "HTTP_PROXY": "http_proxy"}

// Output limits per call.
const (
	maxSmallOut = 64 << 10
	maxItemOut  = 1 << 20
	maxListOut  = 16 << 20
	maxErrOut   = 64 << 10
)

// DefaultCallTimeout bounds one bw call (each took 0.2 to 0.5 s against a local server).
const DefaultCallTimeout = 45 * time.Second

// Kind classifies a failed bw call. The CLI's own output is never kept or logged,
// since it may echo what it was given.
type Kind string

const (
	KindTimeout       Kind = "timeout"
	KindNetwork       Kind = "network"
	KindTLS           Kind = "tls" // certificate not trusted, or a plain-http server
	KindNotLoggedIn   Kind = "not_logged_in"
	KindLoggedIn      Kind = "logged_in" // already logged in, or logout needed first
	KindBadAPIKey     Kind = "bad_api_key"
	KindWrongPassword Kind = "wrong_password"
	KindLocked        Kind = "locked"
	KindNotFound      Kind = "not_found"
	KindPremium       Kind = "premium_required"
	KindTooLarge      Kind = "output_too_large"
	KindBadOutput     Kind = "bad_output"
	KindNoBinary      Kind = "no_binary"
	KindUnknown       Kind = "unknown" // an error text mado does not know: refused like any failure
)

// CLIError is a failed bw call: the command name and a Kind, nothing more.
type CLIError struct {
	Op   string
	Kind Kind
}

func (e *CLIError) Error() string { return "bw " + e.Op + ": " + string(e.Kind) }

// KindOf is the Kind of err, KindUnknown for other errors.
func KindOf(err error) Kind {
	var ce *CLIError
	if errors.As(err, &ce) {
		return ce.Kind
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return KindTimeout
	}
	return KindUnknown
}

// CLI drives one bw data directory (one agent account). Never through a shell.
type CLI struct {
	Bin     string
	AppDir  string        // BITWARDENCLI_APPDATA_DIR, private to one mado user
	CAFile  string        // NODE_EXTRA_CA_CERTS for a server with a private CA; "" = inherited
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
	have := map[string]bool{}
	for _, k := range passEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
			have[k] = true
		}
	}
	for up, low := range upperProxy {
		if v, ok := os.LookupEnv(up); ok && !have[low] {
			env = append(env, low+"="+v)
		}
	}
	if _, ok := os.LookupEnv("PATH"); !ok {
		env = append(env, "PATH=/usr/local/bin:/usr/bin:/bin")
	}
	return env
}

// env is the child's whole environment; later entries win, so CAFile overrides.
func (c *CLI) env(extra []envVar) []string {
	env := append(c.baseEnv(), envAppData+"="+c.AppDir, envHome+"="+c.AppDir, envNoInteract+"=true", envNoWarnings+"=1")
	if c.CAFile != "" {
		env = append(env, envCA+"="+c.CAFile)
	}
	for _, e := range extra {
		env = append(env, e.name+"="+string(e.val)) // exec needs strings (DESIGN §32.9)
	}
	return env
}

// run starts bw with args and the extra (secret) variables, and returns its stdout
// once the call succeeded; the caller zeroes it after decoding.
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
	cmd.Env = c.env(extra)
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
		// With --response the reason is the envelope's message on stdout; stderr carries
		// unrelated noise (stack traces of a failed config fetch, Rust log lines).
		msg, ok := failureMessage(out.b)
		if !ok {
			msg = string(errb.b)
		}
		out.zero()
		return nil, &CLIError{Op: op, Kind: classify(op, msg)}
	}
	return out, nil
}

// failureMessage is the message of a --response envelope that reports a failure.
func failureMessage(b []byte) (string, bool) {
	var env struct {
		Success *bool  `json:"success"`
		Message string `json:"message"`
	}
	if json.Unmarshal(jsonPart(b, '{'), &env) != nil || env.Success == nil || *env.Success {
		return "", false
	}
	return env.Message, true
}

// The stable fragments of bw's error messages (bw 2026.11.1 against Vaultwarden 1.37,
// plus the official server's wording where it differs), lower-cased.
var (
	fragWrongPassword = []string{"invalid master password", "cryptography error", "decryption operation failed"}
	fragBadAPIKey     = []string{"client_secret", "client_id", "invalid api key", "invalid_client", "invalid_grant"}
	fragNotLoggedIn   = []string{"you are not logged in"}
	fragLocked        = []string{"vault is locked"}
	fragLoggedIn      = []string{"already logged in", "logout required"}
	fragPremium       = []string{"premium"}
	fragTLS           = []string{"certificate", "self-signed", "self signed", "altnames", "unable to verify", "insecure url",
		"ssl routines", "eproto", "tls"}
	fragNetwork = []string{"fetcherror", "econnrefused", "enotfound", "eai_again", "etimedout", "econnreset", "ehostunreach",
		"enetunreach", "getaddrinfo", "socket hang up", "fetch failed", "failed to fetch", "network", "too many requests"}
	fragNotFound = []string{"not found.", "no totp available"}
)

// classify maps an error message of the call op to a Kind; an unknown text is
// KindUnknown, which every caller treats as a failure.
func classify(op, message string) Kind {
	msg := strings.ToLower(message)
	has := func(subs []string) bool {
		for _, s := range subs {
			if strings.Contains(msg, s) {
				return true
			}
		}
		return false
	}
	switch {
	case msg == "":
		return KindUnknown
	case op == "unlock" && has(fragWrongPassword):
		return KindWrongPassword
	case has(fragBadAPIKey):
		return KindBadAPIKey
	case has(fragNotLoggedIn):
		return KindNotLoggedIn
	case has(fragLocked):
		return KindLocked
	case has(fragLoggedIn):
		return KindLoggedIn
	case has(fragPremium):
		return KindPremium
	case has(fragTLS):
		return KindTLS
	case has(fragNetwork):
		return KindNetwork
	case has(fragNotFound):
		return KindNotFound
	}
	return KindUnknown
}

// decode reads a --response envelope into data. A success:false envelope with exit
// status 0 is classified like a failed call.
func decode[T any](op string, out *zbuf, data *T) error {
	var env struct {
		Success *bool  `json:"success"`
		Message string `json:"message"` // set on failures only
		Data    *T     `json:"data"`
	}
	env.Data = data
	if err := json.Unmarshal(jsonPart(out.b, '{'), &env); err != nil || env.Success == nil {
		return &CLIError{Op: op, Kind: KindBadOutput}
	}
	if !*env.Success {
		return &CLIError{Op: op, Kind: classify(op, env.Message)}
	}
	return nil
}

// simple runs a call whose answer is only a success flag.
func (c *CLI) simple(ctx context.Context, op string, args []string, extra []envVar) error {
	out, err := c.run(ctx, op, args, extra, maxSmallOut)
	if err != nil {
		return err
	}
	defer out.zero()
	return decode(op, out, &struct{}{})
}

// Version is `bw --version` (plain text: --response does not apply).
func (c *CLI) Version(ctx context.Context) (string, error) {
	out, err := c.run(ctx, "version", argsVersion(), nil, maxSmallOut)
	if err != nil {
		return "", err
	}
	defer out.zero()
	return strings.TrimSpace(string(out.b)), nil
}

// Status is `bw status`; it needs no session.
func (c *CLI) Status(ctx context.Context) (Status, error) {
	var data struct {
		Template Status `json:"template"`
	}
	out, err := c.run(ctx, "status", argsStatus(), nil, maxSmallOut)
	if err != nil {
		return data.Template, err
	}
	defer out.zero()
	if err := decode("status", out, &data); err != nil {
		return data.Template, err
	}
	if data.Template.Status == "" {
		return data.Template, &CLIError{Op: "status", Kind: KindBadOutput}
	}
	return data.Template, nil
}

// ConfigServer points the data directory at a self-hosted server (logged out only).
func (c *CLI) ConfigServer(ctx context.Context, url string) error {
	return c.simple(ctx, "config server", argsConfigServer(url), nil)
}

// Login logs in with the agent account's personal API key. Its answer carries a
// session key that unlocks nothing (the vault stays locked); it is zeroed unread.
func (c *CLI) Login(ctx context.Context, clientID, clientSecret Secret) error {
	return c.simple(ctx, "login", argsLogin(), []envVar{{envClientID, clientID}, {envClientSecret, clientSecret}})
}

// Unlock returns the session key; the caller zeroes it. A second unlock of the same
// data directory makes the first key useless.
func (c *CLI) Unlock(ctx context.Context, password Secret) (Secret, error) {
	out, err := c.run(ctx, "unlock", argsUnlock(), []envVar{{envPassword, password}}, maxSmallOut)
	if err != nil {
		return nil, err
	}
	defer out.zero()
	var data struct {
		Raw Secret `json:"raw"`
	}
	if err := decode("unlock", out, &data); err != nil {
		data.Raw.Zero()
		return nil, err
	}
	key := data.Raw
	if len(key) < 16 || bytes.ContainsAny(key, " \t\r\n\"") {
		key.Zero()
		return nil, &CLIError{Op: "unlock", Kind: KindBadOutput}
	}
	return key, nil
}

// Sync pulls the vault from the server, so a removed item is gone. It works while
// locked too (it needs the login, not the session).
func (c *CLI) Sync(ctx context.Context, session Secret) error {
	return c.simple(ctx, "sync", argsSync(), []envVar{{envSession, session}})
}

// ListCollection lists the items of a collection; the caller zeroes them. An unknown
// collection id is an empty list, not an error.
func (c *CLI) ListCollection(ctx context.Context, session Secret, collectionID string) ([]Item, error) {
	out, err := c.run(ctx, "list items", argsListCollection(collectionID), []envVar{{envSession, session}}, maxListOut)
	if err != nil {
		return nil, err
	}
	defer out.zero()
	var data struct {
		Data []Item `json:"data"`
	}
	if err := decode("list items", out, &data); err != nil {
		zeroItems(data.Data)
		return nil, err
	}
	return data.Data, nil
}

// Named is a collection or organization as `bw list` shows it to the agent.
type Named struct {
	ID             string `json:"id"`
	OrganizationID string `json:"organizationId"`
	Name           string `json:"name"`
}

func (c *CLI) listNamed(ctx context.Context, op string, args []string, session Secret) ([]Named, error) {
	out, err := c.run(ctx, op, args, []envVar{{envSession, session}}, maxListOut)
	if err != nil {
		return nil, err
	}
	defer out.zero()
	var data struct {
		Data []Named `json:"data"`
	}
	if err := decode(op, out, &data); err != nil {
		return nil, err
	}
	return data.Data, nil
}

// Collections are the collections the agent account can see (for `mado vault check`).
func (c *CLI) Collections(ctx context.Context, session Secret) ([]Named, error) {
	return c.listNamed(ctx, "list collections", argsListCollections(), session)
}

// Organizations are the agent account's organizations (for `mado vault check`).
func (c *CLI) Organizations(ctx context.Context, session Secret) ([]Named, error) {
	return c.listNamed(ctx, "list organizations", argsListOrganizations(), session)
}

// GetItem fetches one item by id; the caller zeroes it.
func (c *CLI) GetItem(ctx context.Context, session Secret, id string) (*Item, error) {
	out, err := c.run(ctx, "get item", argsGetItem(id), []envVar{{envSession, session}}, maxItemOut)
	if err != nil {
		return nil, err
	}
	defer out.zero()
	var it Item
	if err := decode("get item", out, &it); err != nil {
		it.Zero()
		return nil, err
	}
	if it.ID == "" {
		return nil, &CLIError{Op: "get item", Kind: KindBadOutput}
	}
	return &it, nil
}

// GetTOTP returns the item's current TOTP code; the caller zeroes it. An item without
// a seed answers "Not found." (KindNotFound).
func (c *CLI) GetTOTP(ctx context.Context, session Secret, id string) (Secret, error) {
	out, err := c.run(ctx, "get totp", argsGetTOTP(id), []envVar{{envSession, session}}, maxSmallOut)
	if err != nil {
		return nil, err
	}
	defer out.zero()
	var data struct {
		Data Secret `json:"data"`
	}
	if err := decode("get totp", out, &data); err != nil {
		data.Data.Zero()
		return nil, err
	}
	code := data.Data
	if len(code) < 4 || len(code) > 16 || bytes.ContainsFunc(code, func(r rune) bool { return r <= ' ' || r > '~' }) {
		code.Zero()
		return nil, &CLIError{Op: "get totp", Kind: KindBadOutput}
	}
	return code, nil
}

// Lock locks the vault; the session key is useless afterwards.
func (c *CLI) Lock(ctx context.Context, session Secret) error {
	return c.simple(ctx, "lock", argsLock(), []envVar{{envSession, session}})
}

// Logout clears the login: the access token, the stored API key and the encrypted
// vault copy leave data.json.
func (c *CLI) Logout(ctx context.Context) error {
	err := c.simple(ctx, "logout", argsLogout(), nil)
	if KindOf(err) == KindNotLoggedIn {
		return nil
	}
	return err
}

// jsonPart skips anything bw prints before the JSON (bw 2026.11.1 printed nothing
// there; kept for safety against a future notice).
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
