// Package vault is mado's credential broker on the worker (DESIGN §32): Bitwarden CLI
// per agent account, locked at rest, an approved release typed in through a Filler.
package vault

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kinginu/mado/internal/proto"
)

// Defaults.
const (
	DefaultReleasesPerHour = 10
	DefaultFillTimeout     = 60 * time.Second
	topURLTimeout          = 10 * time.Second
)

// Options configure a Broker.
type Options struct {
	File            string // the vault file (DESIGN §32.4)
	Dir             string // data directory, one subdirectory per account (0700)
	Bin             string // the bw executable
	Fillers         *Registry
	ReleasesPerHour int           // per mado user; 0 = DefaultReleasesPerHour
	CallTimeout     time.Duration // one bw call; 0 = DefaultCallTimeout
	FillTimeout     time.Duration // one release; 0 = DefaultFillTimeout
	Env             []string      // bw's base environment; nil = a fixed allowlist of this process's
	Log             *slog.Logger
	Now             func() time.Time
}

// Broker answers the vault frames for the accounts of one vault file.
type Broker struct {
	o        Options
	accounts []Account
	rlog     *releaseLog

	mu     sync.Mutex
	seen   map[string]bool        // request ids of vault_fill frames already taken
	recent map[string][]time.Time // user -> releases within the last hour
	locks  map[string]*sync.Mutex // account name -> its lock
}

// LookBW resolves the bw executable.
func LookBW(bin string) (string, error) {
	if bin == "" {
		bin = "bw"
	}
	p, err := exec.LookPath(bin)
	if err != nil {
		return "", fmt.Errorf("the Bitwarden CLI (bw) was not found at %q; install it or set bw_bin", bin)
	}
	return p, nil
}

// New checks the vault file and bw and prepares the data directory.
func New(o Options) (*Broker, error) {
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.ReleasesPerHour <= 0 {
		o.ReleasesPerHour = DefaultReleasesPerHour
	}
	if o.FillTimeout <= 0 {
		o.FillTimeout = DefaultFillTimeout
	}
	if o.Fillers == nil {
		o.Fillers = &Registry{}
	}
	bin, err := LookBW(o.Bin)
	if err != nil {
		return nil, err
	}
	o.Bin = bin
	accounts, err := LoadAccounts(o.File)
	if err != nil {
		return nil, err
	}
	if err := privateDir(o.Dir); err != nil {
		return nil, err
	}
	noCoreDumps(o.Log)
	for _, a := range accounts {
		for _, d := range []string{filepath.Join(o.Dir, a.Name), filepath.Join(o.Dir, a.Name, "bw")} {
			if err := privateDir(d); err != nil {
				return nil, err
			}
		}
	}
	b := &Broker{o: o, accounts: accounts, rlog: &releaseLog{path: filepath.Join(o.Dir, releaseLogName)},
		recent: map[string][]time.Time{}, locks: map[string]*sync.Mutex{}}
	if b.seen, err = b.rlog.requestIDs(); err != nil {
		return nil, fmt.Errorf("release log: %w", err)
	}
	return b, nil
}

// noCoreDumps sets this process's soft core-size limit to 0: a dump of the worker or
// of a bw child (which inherits the limit) would hold secrets in clear.
func noCoreDumps(log *slog.Logger) {
	var rl syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &rl); err != nil || rl.Cur == 0 {
		return
	}
	rl.Cur = 0
	if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &rl); err != nil {
		log.Warn("vault: cannot turn core dumps off", "err", err)
	}
}

func privateDir(d string) error {
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	return os.Chmod(d, 0o700)
}

// Fillers is the browser registry.
func (b *Broker) Fillers() *Registry { return b.o.Fillers }

// Users is the vault_status list.
func (b *Broker) Users() []proto.VaultUser {
	out := []proto.VaultUser{}
	for _, a := range b.accounts {
		out = append(out, proto.VaultUser{User: a.User, Filler: b.o.Fillers.Get(a.User) != nil})
	}
	return out
}

// ReleaseLog reads the broker's own release log.
func (b *Broker) ReleaseLog() ([]LogEntry, error) { return ReadLog(b.o.Dir) }

// Accounts are the configured accounts (no secrets).
func (b *Broker) Accounts() []Account { return append([]Account{}, b.accounts...) }

func (b *Broker) account(user string) *Account {
	for i := range b.accounts {
		if b.accounts[i].User == user {
			return &b.accounts[i]
		}
	}
	return nil
}

func (b *Broker) cli(a *Account) *CLI {
	return &CLI{Bin: b.o.Bin, AppDir: filepath.Join(b.o.Dir, a.Name, "bw"), CAFile: a.CAFile, Timeout: b.o.CallTimeout, Env: b.o.Env}
}

func (b *Broker) accountDir(a *Account) string { return filepath.Join(b.o.Dir, a.Name) }

// lockAccount serialises work on one bw data directory, in this process (mutex) and
// against `mado vault check` (flock).
func (b *Broker) lockAccount(ctx context.Context, a *Account) (func(), error) {
	b.mu.Lock()
	m := b.locks[a.Name]
	if m == nil {
		m = &sync.Mutex{}
		b.locks[a.Name] = m
	}
	b.mu.Unlock()
	m.Lock()
	unlockFile, err := flockDir(ctx, b.accountDir(a))
	if err != nil {
		m.Unlock()
		return nil, err
	}
	return func() { unlockFile(); m.Unlock() }, nil
}

func flockDir(ctx context.Context, dir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Handle answers a vault_list, vault_prepare or vault_fill frame; nil for other frames.
func (b *Broker) Handle(ctx context.Context, f proto.Frame) *proto.VaultResult {
	switch m := f.(type) {
	case *proto.VaultList:
		return b.list(m)
	case *proto.VaultPrepare:
		return b.prepare(ctx, m)
	case *proto.VaultFill:
		return b.fill(ctx, m)
	}
	return nil
}

func result(reqID, code string) *proto.VaultResult {
	return &proto.VaultResult{RequestID: reqID, OK: code == proto.VaultOK, Code: code}
}

// listing reads the account's cache, masking usernames again if the policy became
// stricter since it was written.
func (b *Broker) listing(a *Account) (*cacheDoc, error) {
	d, err := readCache(b.accountDir(a))
	if err != nil {
		return nil, err
	}
	if a.Username == UsernameMasked && d.Policy != UsernameMasked {
		for i := range d.Items {
			d.Items[i].Username = maskUsername([]byte(d.Items[i].Username))
		}
		d.Policy = UsernameMasked
		_ = writeCache(b.accountDir(a), d.Policy, d.Items, d.RefreshedAt)
	}
	return d, nil
}

func (b *Broker) list(m *proto.VaultList) *proto.VaultResult {
	a := b.account(m.User)
	if a == nil {
		return result(m.RequestID, proto.VaultNotConfigured)
	}
	origin := ""
	if m.Origin != "" {
		if origin = proto.CanonicalOrigin(m.Origin); origin == "" {
			return result(m.RequestID, proto.VaultBadRequest)
		}
	}
	d, err := b.listing(a)
	if err != nil {
		return result(m.RequestID, proto.VaultNoListing)
	}
	res := result(m.RequestID, proto.VaultOK)
	res.Items = []proto.VaultItem{}
	for _, it := range d.Items {
		if origin != "" && !MatchesOrigin(origin, it.URIs) {
			continue
		}
		v := proto.VaultItem{Ref: it.Ref, Name: it.Name, Origins: Origins(it.URIs), HasTOTP: it.TOTP}
		if a.Username == UsernameModel && d.Policy == UsernameModel {
			v.Username = it.Username
		}
		res.Items = append(res.Items, v)
	}
	return res
}

func matchCode(err error) string {
	if errors.Is(err, errMatchUnsupported) {
		return proto.VaultMatchUnsupported
	}
	return proto.VaultOriginMismatch
}

func (b *Broker) topURL(ctx context.Context, f Filler) (string, string, error) {
	tctx, cancel := context.WithTimeout(ctx, topURLTimeout)
	defer cancel()
	u, err := f.TopURL(tctx)
	if err != nil {
		return "", "", err
	}
	return u, proto.CanonicalOrigin(u), nil
}

func (b *Broker) prepare(ctx context.Context, m *proto.VaultPrepare) *proto.VaultResult {
	a := b.account(m.User)
	switch {
	case a == nil:
		return result(m.RequestID, proto.VaultNotConfigured)
	case !proto.ValidVaultRef(m.Ref):
		return result(m.RequestID, proto.VaultBadRequest)
	}
	d, err := b.listing(a)
	if err != nil {
		return result(m.RequestID, proto.VaultNoListing)
	}
	var it *cacheItem
	for i := range d.Items {
		if strings.EqualFold(d.Items[i].Ref, m.Ref) {
			it = &d.Items[i]
		}
	}
	if it == nil {
		return result(m.RequestID, proto.VaultItemGone)
	}
	if it.Reprompt {
		return result(m.RequestID, proto.VaultReprompt)
	}
	if it.NoPassword {
		return result(m.RequestID, proto.VaultNotLogin)
	}
	f := b.o.Fillers.Get(a.User)
	if f == nil {
		return result(m.RequestID, proto.VaultNoBrowser)
	}
	top, origin, err := b.topURL(ctx, f)
	if err != nil {
		return result(m.RequestID, proto.VaultNoBrowser)
	}
	res := result(m.RequestID, proto.VaultOK)
	res.Origin = origin
	if origin == "" {
		res.OK, res.Code = false, proto.VaultOriginMismatch
		return res
	}
	if err := Matches(top, it.URIs); err != nil {
		res.OK, res.Code = false, matchCode(err)
		return res
	}
	res.Item = &proto.VaultItem{Ref: it.Ref, Name: it.Name, Origins: Origins(it.URIs), HasTOTP: it.TOTP, Username: it.Username}
	return res
}

// take records a fill's request id (refusing a replay) and counts it against the
// user's hourly limit.
func (b *Broker) take(m *proto.VaultFill) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.seen[m.RequestID] {
		return proto.VaultReplay
	}
	b.seen[m.RequestID] = true
	now := b.o.Now()
	var keep []time.Time
	for _, t := range b.recent[m.User] {
		if now.Sub(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	if len(keep) >= b.o.ReleasesPerHour {
		b.recent[m.User] = keep
		return proto.VaultRateLimited
	}
	b.recent[m.User] = append(keep, now)
	return ""
}

func (b *Broker) fill(ctx context.Context, m *proto.VaultFill) *proto.VaultResult {
	a := b.account(m.User)
	switch {
	case !proto.ValidRequestID(m.RequestID) || !proto.ValidVaultRef(m.Ref) || m.Origin == "" || proto.CanonicalOrigin(m.Origin) != m.Origin:
		return result(m.RequestID, proto.VaultBadRequest)
	case a == nil:
		return result(m.RequestID, proto.VaultNotConfigured)
	}
	entry := LogEntry{User: a.User, Account: a.Name, RequestID: m.RequestID, Item: m.Ref, Origin: m.Origin}
	if code := b.take(m); code != "" {
		entry.Time, entry.Outcome = b.o.Now().UTC(), code
		b.logEntry(entry)
		b.o.Log.Warn("vault release refused", "user", a.User, "request", m.RequestID, "code", code)
		return result(m.RequestID, code)
	}
	entry.Time, entry.Outcome = b.o.Now().UTC(), "started"
	if err := b.rlog.append(entry); err != nil {
		b.o.Log.Error("vault release log", "err", err)
		return result(m.RequestID, proto.VaultInternal) // no witness, no release
	}
	ctx, cancel := context.WithTimeout(ctx, b.o.FillTimeout)
	defer cancel()
	code := b.release(ctx, a, m)
	if code != proto.VaultOK && ctx.Err() != nil {
		code = proto.VaultTimeout
	}
	entry.Time, entry.Outcome = b.o.Now().UTC(), code
	b.logEntry(entry)
	b.o.Log.Info("vault release", "user", a.User, "account", a.Name, "request", m.RequestID, "item", m.Ref, "origin", m.Origin, "code", code)
	return result(m.RequestID, code)
}

func (b *Broker) logEntry(e LogEntry) {
	if err := b.rlog.append(e); err != nil {
		b.o.Log.Error("vault release log", "err", err)
	}
}

// cliCode is the reason code of a failed bw call; fallback for the kinds the call
// itself decides (an unknown error text among them).
func cliCode(err error, fallback string) string {
	switch KindOf(err) {
	case KindTimeout:
		return proto.VaultTimeout
	case KindNetwork, KindTLS:
		return proto.VaultUnreachable
	case KindBadAPIKey, KindNotLoggedIn:
		return proto.VaultLoginFailed
	}
	return fallback
}

// open logs in and unlocks for one release or check; the caller must call close. The
// data directory is left logged out between uses, so it holds no API key, access
// token or vault copy at rest, and a rotated key or password takes effect at once.
func (b *Broker) open(ctx context.Context, a *Account, c *CLI) (Secret, string, error) {
	sec, err := readSecrets(b.o.File, a.Name)
	if err != nil {
		b.o.Log.Error("vault file", "err", err)
		return nil, proto.VaultNotConfigured, err
	}
	defer sec.zero()
	st, err := c.Status(ctx)
	if err != nil {
		return nil, cliCode(err, proto.VaultInternal), fmt.Errorf("status: %w", err)
	}
	if st.Status != StatusUnauthenticated {
		// Left logged in by an interrupted run: start clean.
		if err := c.Logout(ctx); err != nil {
			return nil, cliCode(err, proto.VaultInternal), fmt.Errorf("logout of a stale login: %w", err)
		}
	}
	if a.Server != "" && strings.TrimRight(st.ServerURL, "/") != strings.TrimRight(a.Server, "/") {
		if err := c.ConfigServer(ctx, a.Server); err != nil {
			return nil, cliCode(err, proto.VaultLoginFailed), fmt.Errorf("config server: %w", err)
		}
	}
	// A call killed by the timeout may still have logged in or stored a key: log out.
	if err := c.Login(ctx, sec.ClientID, sec.ClientSecret); err != nil && KindOf(err) != KindLoggedIn {
		b.close(ctx, a, c, nil)
		return nil, cliCode(err, proto.VaultLoginFailed), fmt.Errorf("login: %w", err)
	}
	key, err := c.Unlock(ctx, sec.Password)
	if err != nil {
		b.close(ctx, a, c, nil)
		return nil, cliCode(err, proto.VaultLocked), fmt.Errorf("unlock: %w", err)
	}
	return key, "", nil
}

// close locks, logs out and zeroes the key, even when ctx is done.
func (b *Broker) close(ctx context.Context, a *Account, c *CLI, key Secret) {
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if key != nil {
		if err := c.Lock(lctx, key); err != nil {
			b.o.Log.Warn("vault lock", "account", a.Name, "err", err)
		}
		key.Zero()
	}
	if err := c.Logout(lctx); err != nil {
		b.o.Log.Warn("vault logout", "account", a.Name, "err", err)
	}
}

// release is one approved fill with the vault unlocked for its length only.
func (b *Broker) release(ctx context.Context, a *Account, m *proto.VaultFill) string {
	f := b.o.Fillers.Get(a.User)
	if f == nil {
		return proto.VaultNoBrowser
	}
	if _, origin, err := b.topURL(ctx, f); err != nil {
		return proto.VaultNoBrowser
	} else if origin != m.Origin {
		return proto.VaultNavigated
	}
	unlock, err := b.lockAccount(ctx, a)
	if err != nil {
		return proto.VaultTimeout
	}
	defer unlock()
	c := b.cli(a)
	key, code, err := b.open(ctx, a, c)
	if code != "" {
		b.o.Log.Warn("vault open", "account", a.Name, "code", code, "err", err)
		return code
	}
	defer b.close(ctx, a, c, key)
	// A removed item must be gone: without a sync the local copy could still have it.
	if err := c.Sync(ctx, key); err != nil {
		return cliCode(err, proto.VaultUnreachable)
	}
	b.refresh(ctx, a, c, key)
	it, err := c.GetItem(ctx, key, m.Ref)
	if err != nil {
		if KindOf(err) == KindNotFound {
			return proto.VaultItemGone
		}
		return cliCode(err, proto.VaultInternal)
	}
	defer it.Zero()
	switch {
	case !itemInScope(it, *a):
		return proto.VaultItemGone
	// A null password is also what bw shows for "Can view, except passwords".
	case it.Type != ItemTypeLogin || it.Login == nil || it.Login.Password.Empty():
		return proto.VaultNotLogin
	case it.Reprompt != 0:
		return proto.VaultReprompt
	}
	top, origin, err := b.topURL(ctx, f)
	if err != nil {
		return proto.VaultNoBrowser
	}
	if origin != m.Origin {
		return proto.VaultNavigated
	}
	if err := Matches(top, it.Login.URIs); err != nil {
		return matchCode(err)
	}
	cred := &Credential{Username: append(Secret{}, it.Login.Username...), Password: append(Secret{}, it.Login.Password...),
		Release: Release{RequestID: m.RequestID, User: a.User, SessionID: m.SessionID, Ref: m.Ref, Origin: m.Origin, URIs: it.Login.URIs}}
	defer cred.Zero()
	if !it.Login.TOTP.Empty() {
		code, err := c.GetTOTP(ctx, key, it.ID)
		if err != nil {
			return cliCode(err, proto.VaultTOTPFailed)
		}
		cred.TOTPSeed = append(Secret{}, it.Login.TOTP...)
		cred.TOTP = code
	}
	// The last look before typing: the page may have moved while the vault was opened.
	if _, origin, err := b.topURL(ctx, f); err != nil {
		return proto.VaultNoBrowser
	} else if origin != m.Origin {
		return proto.VaultNavigated
	}
	if err := f.Fill(ctx, cred); err != nil {
		if ctx.Err() != nil {
			return proto.VaultTimeout
		}
		if code := FillCode(err); code != "" {
			return code
		}
		return proto.VaultFillFailed
	}
	return proto.VaultOK
}

// refresh rewrites the listing cache while the vault is open and returns what it
// wrote; failures also log.
func (b *Broker) refresh(ctx context.Context, a *Account, c *CLI, key Secret) ([]cacheItem, error) {
	items, err := c.ListCollection(ctx, key, a.CollectionID)
	if err != nil {
		b.o.Log.Warn("vault listing refresh", "account", a.Name, "err", err)
		return nil, err
	}
	defer zeroItems(items)
	ci := buildCache(items, *a)
	if err := writeCache(b.accountDir(a), a.Username, ci, b.o.Now()); err != nil {
		b.o.Log.Warn("vault listing write", "account", a.Name, "err", err)
		return nil, err
	}
	return ci, nil
}
