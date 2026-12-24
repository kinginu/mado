package vault

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/vault/vaulttest"
)

func TestMain(m *testing.M) {
	vaulttest.MaybeMain()
	os.Exit(m.Run())
}

const (
	collA = "33333333-3333-4333-8333-333333333333"
	collB = "44444444-4444-4444-8444-444444444444"
	itemA = "aaaaaaaa-0000-4000-8000-000000000001" // example.com with TOTP
	itemB = "aaaaaaaa-0000-4000-8000-000000000002" // exact URI on shop.example.net
	itemC = "aaaaaaaa-0000-4000-8000-000000000003" // in another collection
	itemR = "aaaaaaaa-0000-4000-8000-000000000004" // regex only
	itemN = "aaaaaaaa-0000-4000-8000-000000000005" // secure note
	itemP = "aaaaaaaa-0000-4000-8000-000000000006" // reprompt
	reqID = "bbbbbbbb-0000-4000-8000-000000000001"

	userA = "alice@example.org"
	// The fake secrets: none may appear in a log, frame, cache or argv.
	pwA      = "Pa55-correct-horse-A"
	userNmA  = "alice.agent@example.org"
	seedA    = "otpauth://totp/x?secret=JBSWY3DPEHPK3PXP"
	totpCode = "492039"
	masterPw = "master-Secret-77"
	clientSc = "client-Secret-99"
	pwB      = "Pa55-shop-B"
)

var allSecrets = []string{pwA, userNmA, seedA, totpCode, masterPw, clientSc, pwB, vaulttest.NoteText, vaulttest.FieldValue}

type fakeFiller struct {
	mu      sync.Mutex
	urls    []string // successive TopURL answers; the last one repeats
	calls   int
	fillErr error
	slow    time.Duration
	got     []string // "username|password|totp"
	held    []*Credential
}

func (f *fakeFiller) TopURL(ctx context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.urls[min(f.calls, len(f.urls)-1)]
	f.calls++
	if u == "" {
		return "", errors.New("no page")
	}
	return u, nil
}

func (f *fakeFiller) Fill(ctx context.Context, c *Credential) error {
	if f.slow > 0 {
		select {
		case <-time.After(f.slow):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fillErr != nil {
		return f.fillErr
	}
	f.got = append(f.got, string(c.Username)+"|"+string(c.Password)+"|"+string(c.TOTP))
	f.held = append(f.held, c)
	return nil
}

type rig struct {
	t      *testing.T
	b      *Broker
	fx     *vaulttest.Fixture
	filler *fakeFiller
	logs   *bytes.Buffer
	dir    string
	opts   Options
}

func vaultFile(t *testing.T, path, username string) {
	t.Helper()
	body := fmt.Sprintf(`[[account]]
name = "alice"
user = %q
client_id = "user.agent-a"
client_secret = %q
master_password = %q
organization_id = "11111111-1111-4111-8111-111111111111"
collection_id = %q
username = %q

[[account]]
name = "bob"
user = "bob-sub-1234"
client_id = "user.agent-b"
client_secret = "bob-client-secret"
master_password = "bob-master"
collection_id = %q
`, userA, clientSc, masterPw, collA, username, collB)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newRig(t *testing.T, username string) *rig {
	t.Helper()
	dir := t.TempDir()
	fx := &vaulttest.Fixture{Email: "agent-a@example.org", ClientID: "user.agent-a", ClientSecret: clientSc, Password: masterPw,
		Items: []map[string]any{
			vaulttest.LoginItem(itemA, "Example (agent)", collA, userNmA, pwA, seedA, vaulttest.URI("https://example.com/login", nil)),
			vaulttest.LoginItem(itemB, "Shop", collA, "shopper", pwB, "", vaulttest.URI("https://shop.example.net/signin", MatchExact)),
			vaulttest.LoginItem(itemC, "Other collection", collB, "x", "other-pw", "", vaulttest.URI("https://example.com", nil)),
			vaulttest.LoginItem(itemR, "Regex", collA, "r", "regex-pw", "", vaulttest.URI(`^https://.*\.example\.org/`, MatchRegex)),
			{"object": "item", "id": itemN, "type": 2, "name": "A note", "collectionIds": []string{collA},
				"organizationId": "11111111-1111-4111-8111-111111111111", "notes": "secret note"},
		},
		TOTP: map[string]string{itemA: totpCode}}
	p := vaulttest.LoginItem(itemP, "Reprompt", collA, "p", "reprompt-pw", "", vaulttest.URI("https://example.com", nil))
	p["reprompt"] = 1
	fx.Items = append(fx.Items, p)
	bin, env := vaulttest.Install(t, dir, fx)
	file := filepath.Join(dir, "vault.toml")
	vaultFile(t, file, username)
	logs := &bytes.Buffer{}
	r := &rig{t: t, fx: fx, logs: logs, dir: dir, filler: &fakeFiller{urls: []string{"https://example.com/login?next=/"}}}
	r.opts = Options{File: file, Dir: filepath.Join(dir, "data"), Bin: bin, Env: env, Fillers: &Registry{},
		CallTimeout: 5 * time.Second, Log: slog.New(slog.NewTextHandler(&lockedWriter{w: logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	r.opts.Fillers.Set(userA, r.filler)
	b, err := New(r.opts)
	if err != nil {
		t.Fatal(err)
	}
	r.b = b
	t.Cleanup(func() { r.noSecrets() })
	return r
}

type lockedWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func (r *rig) appDir(name string) string { return filepath.Join(r.opts.Dir, name, "bw") }

// noSecrets checks the logs, the cache, the release log and every argv.
func (r *rig) noSecrets() {
	r.t.Helper()
	places := map[string]string{"logs": r.logs.String()}
	for _, n := range []string{"alice", "bob"} {
		b, _ := os.ReadFile(filepath.Join(r.opts.Dir, n, cacheName))
		places["cache "+n] = string(b)
		places["argv "+n] = strings.Join(vaulttest.Calls(r.t, r.appDir(n)), "\n")
	}
	b, _ := os.ReadFile(filepath.Join(r.opts.Dir, releaseLogName))
	places["release log"] = string(b)
	for where, s := range places {
		for _, sec := range allSecrets {
			if strings.Contains(s, sec) {
				r.t.Errorf("%s contains the secret %q:\n%s", where, sec, s)
			}
		}
	}
	if r.t.Failed() {
		return
	}
	if !strings.Contains(places["argv alice"], "--nointeraction") && places["argv alice"] != "" {
		r.t.Errorf("argv without --nointeraction: %s", places["argv alice"])
	}
}

func (r *rig) fill(id, origin string) *proto.VaultResult {
	return r.b.Handle(context.Background(), &proto.VaultFill{RequestID: id, User: userA, SessionID: "s", Ref: itemA, Origin: origin})
}

func (r *rig) fillRef(id, ref, origin string) *proto.VaultResult {
	return r.b.Handle(context.Background(), &proto.VaultFill{RequestID: id, User: userA, SessionID: "s", Ref: ref, Origin: origin})
}

// locked: the data directory is locked and logged out (no session, no login at rest).
func (r *rig) locked() bool {
	b, _ := os.ReadFile(filepath.Join(r.appDir("alice"), "fake-state.json"))
	var st struct {
		Key      string
		LoggedIn bool `json:"logged_in"`
	}
	_ = json.Unmarshal(b, &st)
	return st.Key == "" && !st.LoggedIn
}

func rid(n int) string { return fmt.Sprintf("bbbbbbbb-0000-4000-8000-%012d", n) }

func TestFillHappyPath(t *testing.T) {
	r := newRig(t, UsernameMasked)
	res := r.fill(reqID, "https://example.com")
	if !res.OK || res.Code != proto.VaultOK {
		t.Fatalf("fill: %+v", res)
	}
	if len(r.filler.got) != 1 || r.filler.got[0] != userNmA+"|"+pwA+"|"+totpCode {
		t.Fatalf("filled %v", r.filler.got)
	}
	// The broker zeroed the credential after Fill.
	if c := r.filler.held[0]; strings.Trim(string(c.Password), "\x00") != "" || strings.Trim(string(c.TOTP), "\x00") != "" {
		t.Errorf("credential not zeroed: %q %q", c.Password, c.TOTP)
	}
	if !r.locked() {
		t.Error("the vault stayed unlocked")
	}
	b, _ := proto.Encode(res)
	for _, s := range allSecrets {
		if bytes.Contains(b, []byte(s)) {
			t.Errorf("result frame has %q: %s", s, b)
		}
	}
	calls := strings.Join(vaulttest.Calls(t, r.appDir("alice")), "\n")
	for _, want := range []string{"status --response", "login --apikey --response", "unlock --passwordenv MADO_BW_PASSWORD --response",
		"sync --response", "list items --collectionid " + collA, "get item " + itemA, "get totp " + itemA, "lock --response", "logout --response"} {
		if !strings.Contains(calls, want) {
			t.Errorf("no %q in %s", want, calls)
		}
	}
	// The release refreshed the listing: usernames masked, no secret.
	d, err := readCache(filepath.Join(r.opts.Dir, "alice"))
	if err != nil || len(d.Items) != 4 {
		t.Fatalf("cache %v %+v", err, d)
	}
	if d.Items[0].Username != "a•••@•••.org" || !d.Items[0].TOTP {
		t.Errorf("cache item %+v", d.Items[0])
	}
	fi, _ := os.Stat(filepath.Join(r.opts.Dir, "alice", cacheName))
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("cache mode %o", fi.Mode().Perm())
	}
	es, _ := ReadLog(r.opts.Dir)
	if len(es) != 2 || es[0].Outcome != "started" || es[1].Outcome != proto.VaultOK || es[1].Item != itemA || es[1].Origin != "https://example.com" || es[1].User != userA {
		t.Errorf("release log %+v", es)
	}
	// Every release logs in and out again: nothing usable is left in the data dir.
	if res := r.fill(rid(2), "https://example.com"); !res.OK {
		t.Fatalf("second fill %+v", res)
	}
	if n := strings.Count(strings.Join(vaulttest.Calls(t, r.appDir("alice")), "\n"), "login --apikey"); n != 2 {
		t.Errorf("logged in %d times", n)
	}
	// Secrets reach bw by environment only, each only on the call that needs it.
	env := strings.Join(vaulttest.Env(t, r.appDir("alice")), " ") // the last call: logout
	for _, name := range []string{"BW_SESSION", "BW_CLIENTSECRET", "MADO_BW_PASSWORD"} {
		if strings.Contains(" "+env+" ", " "+name+" ") {
			t.Errorf("logout saw %s", name)
		}
	}
}

func TestFillReasonCodes(t *testing.T) {
	cases := []struct {
		name, want string
		setup      func(r *rig)
		ref        string
		origin     string
	}{
		{name: "origin mismatch", want: proto.VaultOriginMismatch, origin: "https://evil.example",
			setup: func(r *rig) { r.filler.urls = []string{"https://evil.example/login"} }},
		{name: "navigated before unlock", want: proto.VaultNavigated, origin: "https://example.com",
			setup: func(r *rig) { r.filler.urls = []string{"https://evil.example/"} }},
		{name: "navigated while unlocking", want: proto.VaultNavigated, origin: "https://example.com",
			setup: func(r *rig) {
				r.filler.urls = []string{"https://example.com/login", "https://example.com/login", "https://evil.example/"}
			}},
		{name: "item in another collection", want: proto.VaultItemGone, ref: itemC, origin: "https://example.com"},
		{name: "item deleted", want: proto.VaultItemGone, ref: "aaaaaaaa-0000-4000-8000-0000000000ff", origin: "https://example.com"},
		{name: "not a login", want: proto.VaultNotLogin, ref: itemN, origin: "https://example.com"},
		{name: "reprompt", want: proto.VaultReprompt, ref: itemP, origin: "https://example.com"},
		{name: "regex only", want: proto.VaultMatchUnsupported, ref: itemR, origin: "https://www.example.org",
			setup: func(r *rig) { r.filler.urls = []string{"https://www.example.org/"} }},
		{name: "exact needs the exact URL", want: proto.VaultOriginMismatch, ref: itemB, origin: "https://shop.example.net",
			setup: func(r *rig) { r.filler.urls = []string{"https://shop.example.net/signin?x=1"} }},
		{name: "wrong master password", want: proto.VaultLocked, origin: "https://example.com",
			setup: func(r *rig) { r.fx.Password = "changed"; r.fx.Save(r.t) }},
		{name: "revoked api key", want: proto.VaultLoginFailed, origin: "https://example.com",
			setup: func(r *rig) { r.fx.ClientSecret = "rotated"; r.fx.Save(r.t) }},
		{name: "network on sync", want: proto.VaultUnreachable, origin: "https://example.com",
			setup: func(r *rig) { r.fx.Fail = map[string]string{"sync": "network"}; r.fx.Save(r.t) }},
		{name: "network on login", want: proto.VaultUnreachable, origin: "https://example.com",
			setup: func(r *rig) { r.fx.Fail = map[string]string{"login": "network"}; r.fx.Save(r.t) }},
		{name: "bw hangs", want: proto.VaultTimeout, origin: "https://example.com",
			setup: func(r *rig) {
				r.fx.Fail = map[string]string{"sync": "timeout"}
				r.fx.Save(r.t)
				r.b.o.CallTimeout = 700 * time.Millisecond
			}},
		{name: "garbage item", want: proto.VaultInternal, origin: "https://example.com",
			setup: func(r *rig) { r.fx.Fail = map[string]string{"get": "garbage"}; r.fx.Save(r.t) }},
		{name: "totp without premium", want: proto.VaultTOTPFailed, origin: "https://example.com",
			setup: func(r *rig) { r.fx.Fail = map[string]string{"totp": "premium"}; r.fx.Save(r.t) }},
		{name: "filler error", want: proto.VaultFillFailed, origin: "https://example.com",
			setup: func(r *rig) { r.filler.fillErr = errors.New("no form") }},
		{name: "filler too slow", want: proto.VaultTimeout, origin: "https://example.com",
			setup: func(r *rig) { r.filler.slow = 5 * time.Second; r.b.o.FillTimeout = 1500 * time.Millisecond }},
		{name: "no browser", want: proto.VaultNoBrowser, origin: "https://example.com",
			setup: func(r *rig) { r.b.o.Fillers.Set(userA, nil) }},
		{name: "browser gone", want: proto.VaultNoBrowser, origin: "https://example.com",
			setup: func(r *rig) { r.filler.urls = []string{""} }},
		{name: "origin not canonical", want: proto.VaultBadRequest, origin: "https://EXAMPLE.com:443"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, UsernameMasked)
			if c.setup != nil {
				c.setup(r)
			}
			ref := c.ref
			if ref == "" {
				ref = itemA
			}
			res := r.fillRef(reqID, ref, c.origin)
			if res.OK || res.Code != c.want {
				t.Fatalf("got %+v, want %s", res, c.want)
			}
			if len(r.filler.got) != 0 {
				t.Errorf("filled anyway: %v", r.filler.got)
			}
			if !r.locked() {
				t.Error("the vault stayed unlocked")
			}
		})
	}
}

func TestFillHostAndStartsWith(t *testing.T) {
	r := newRig(t, UsernameMasked)
	r.fx.Items[1] = vaulttest.LoginItem(itemB, "Shop", collA, "shopper", pwB, "", vaulttest.URI("https://shop.example.net/signin", MatchStartsWith))
	r.fx.Save(t)
	r.filler.urls = []string{"https://shop.example.net/signin?return=/cart"}
	if res := r.fillRef(rid(1), itemB, "https://shop.example.net"); !res.OK {
		t.Fatalf("starts with: %+v", res)
	}
	r.fx.Items[1] = vaulttest.LoginItem(itemB, "Shop", collA, "shopper", pwB, "", vaulttest.URI("https://shop.example.net/signin", MatchHost))
	r.fx.Save(t)
	r.filler.urls = []string{"https://www.example.net/signin"}
	if res := r.fillRef(rid(2), itemB, "https://www.example.net"); res.Code != proto.VaultOriginMismatch {
		t.Fatalf("host: %+v", res)
	}
}

func TestReplayAndRateLimit(t *testing.T) {
	r := newRig(t, UsernameMasked)
	if res := r.fill(reqID, "https://example.com"); !res.OK {
		t.Fatal(res)
	}
	if res := r.fill(reqID, "https://example.com"); res.Code != proto.VaultReplay {
		t.Fatalf("replay: %+v", res)
	}
	// A restarted worker still knows the id from its release log.
	b2, err := New(r.opts)
	if err != nil {
		t.Fatal(err)
	}
	if res := b2.Handle(context.Background(), &proto.VaultFill{RequestID: reqID, User: userA, Ref: itemA, Origin: "https://example.com"}); res.Code != proto.VaultReplay {
		t.Fatalf("replay after restart: %+v", res)
	}
	r.b.o.ReleasesPerHour = 2
	if res := r.fill(rid(2), "https://example.com"); !res.OK {
		t.Fatal(res)
	}
	if res := r.fill(rid(3), "https://example.com"); res.Code != proto.VaultRateLimited {
		t.Fatalf("rate limit: %+v", res)
	}
	r.b.o.Now = func() time.Time { return time.Now().Add(61 * time.Minute) }
	if res := r.fill(rid(4), "https://example.com"); !res.OK {
		t.Fatalf("after an hour: %+v", res)
	}
	if len(r.filler.got) != 3 {
		t.Errorf("fills %d", len(r.filler.got))
	}
}

// A user reaches their own agent account only: bob's frames never touch alice's.
func TestUsersAreSeparate(t *testing.T) {
	r := newRig(t, UsernameMasked)
	res := r.b.Handle(context.Background(), &proto.VaultFill{RequestID: reqID, User: "mallory", Ref: itemA, Origin: "https://example.com"})
	if res.Code != proto.VaultNotConfigured {
		t.Fatalf("unknown user: %+v", res)
	}
	r.b.o.Fillers.Set("bob-sub-1234", r.filler)
	res = r.b.Handle(context.Background(), &proto.VaultFill{RequestID: rid(2), User: "bob-sub-1234", Ref: itemA, Origin: "https://example.com"})
	if res.OK {
		t.Fatalf("bob filled alice's item: %+v", res)
	}
	if calls := vaulttest.Calls(t, r.appDir("alice")); len(calls) > 1 || calls[0] != "" {
		t.Errorf("bob's release touched alice's data dir: %v", calls)
	}
	if us := r.b.Users(); len(us) != 2 || us[0].User != userA || !us[0].Filler || us[1].User != "bob-sub-1234" || !us[1].Filler {
		t.Errorf("users %+v", us)
	}
}

func TestListingAndPrepare(t *testing.T) {
	r := newRig(t, UsernameMasked)
	ls := r.b.Handle(context.Background(), &proto.VaultList{RequestID: reqID, User: userA})
	if ls.Code != proto.VaultNoListing {
		t.Fatalf("before a check: %+v", ls)
	}
	var out bytes.Buffer
	if err := r.b.Check(context.Background(), &out, "alice"); err != nil {
		t.Fatalf("check: %v\n%s", err, out.String())
	}
	for _, want := range []string{"bw 2026.11.1", "account alice", "login and unlock: ok", "sync: ok", "visible logins: 4 (1 with TOTP)",
		"re-prompt", "locked and logged out again", "in organization " + vaulttest.OrgID + ": visible"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("check output lacks %q:\n%s", want, out.String())
		}
	}
	if !r.locked() {
		t.Error("check left the vault unlocked")
	}
	for _, s := range allSecrets {
		if strings.Contains(out.String(), s) {
			t.Errorf("check printed %q", s)
		}
	}
	ls = r.b.Handle(context.Background(), &proto.VaultList{RequestID: reqID, User: userA})
	if !ls.OK || len(ls.Items) != 4 {
		t.Fatalf("list: %+v", ls)
	}
	for _, it := range ls.Items {
		if it.Username != "" {
			t.Errorf("username sent without the opt-in: %+v", it)
		}
	}
	ls = r.b.Handle(context.Background(), &proto.VaultList{RequestID: reqID, User: userA, Origin: "https://www.example.com"})
	if !ls.OK || len(ls.Items) != 2 || ls.Items[0].Ref != itemA || !ls.Items[0].HasTOTP || ls.Items[0].Origins[0] != "https://example.com" {
		t.Fatalf("list for origin: %+v", ls)
	}
	ls = r.b.Handle(context.Background(), &proto.VaultList{RequestID: reqID, User: userA, Origin: "https://shop.example.net"})
	if len(ls.Items) != 1 || ls.Items[0].Ref != itemB {
		t.Fatalf("list for the exact URI's origin: %+v", ls)
	}
	pr := r.b.Handle(context.Background(), &proto.VaultPrepare{RequestID: reqID, User: userA, Ref: itemA})
	if !pr.OK || pr.Origin != "https://example.com" || pr.Item.Name != "Example (agent)" || pr.Item.Username != "a•••@•••.org" {
		t.Fatalf("prepare: %+v %+v", pr, pr.Item)
	}
	r.filler.urls = []string{"https://evil.example/"}
	pr = r.b.Handle(context.Background(), &proto.VaultPrepare{RequestID: reqID, User: userA, Ref: itemA})
	if pr.Code != proto.VaultOriginMismatch || pr.Origin != "https://evil.example" || pr.Item != nil {
		t.Fatalf("prepare elsewhere: %+v", pr)
	}
	if pr := r.b.Handle(context.Background(), &proto.VaultPrepare{RequestID: reqID, User: userA, Ref: itemC}); pr.Code != proto.VaultItemGone {
		t.Fatalf("prepare outside the collection: %+v", pr)
	}
	if pr := r.b.Handle(context.Background(), &proto.VaultPrepare{RequestID: reqID, User: userA, Ref: itemP}); pr.Code != proto.VaultReprompt {
		t.Fatalf("prepare reprompt: %+v", pr)
	}
	// Listing never runs bw.
	n := len(vaulttest.Calls(t, r.appDir("alice")))
	r.b.Handle(context.Background(), &proto.VaultList{RequestID: reqID, User: userA})
	if len(vaulttest.Calls(t, r.appDir("alice"))) != n {
		t.Error("listing ran bw")
	}
}

func TestUsernamePolicies(t *testing.T) {
	r := newRig(t, UsernameModel)
	if err := r.b.Check(context.Background(), &bytes.Buffer{}, ""); err == nil {
		t.Fatal("bob's account has no fake data dir login and should fail") // bob's fixture keys differ
	}
	ls := r.b.Handle(context.Background(), &proto.VaultList{RequestID: reqID, User: userA, Origin: "https://example.com"})
	if len(ls.Items) == 0 || ls.Items[0].Username != userNmA {
		t.Fatalf("model policy: %+v", ls)
	}
	// The owner tightens the policy: the cache is masked again on the next read.
	vaultFile(t, r.opts.File, UsernameMasked)
	b2, err := New(r.opts)
	if err != nil {
		t.Fatal(err)
	}
	ls = b2.Handle(context.Background(), &proto.VaultList{RequestID: reqID, User: userA, Origin: "https://example.com"})
	if ls.Items[0].Username != "" {
		t.Fatalf("masked policy still shows %q", ls.Items[0].Username)
	}
	b, _ := os.ReadFile(filepath.Join(r.opts.Dir, "alice", cacheName))
	if strings.Contains(string(b), userNmA) {
		t.Fatalf("the cache kept the plain username: %s", b)
	}
	// allSecrets includes userNmA, so the rig's final check covers the logs too; the
	// cache held it legitimately under the model policy and has just been rewritten.
}

func TestVaultFileRules(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "vault.toml")
	vaultFile(t, p, "")
	os.Chmod(p, 0o640)
	if _, err := LoadAccounts(p); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("mode 0640 accepted: %v", err)
	}
	os.Chmod(p, 0o600)
	as, err := LoadAccounts(p)
	if err != nil || len(as) != 2 || as[0].Username != UsernameMasked || as[1].Name != "bob" {
		t.Fatalf("%v %+v", err, as)
	}
	bad := map[string][2]string{ // name line, extra line
		"name":       {`name = "Alice!"`, ""},
		"collection": {`name = "a"`, `collection_id = "not-a-uuid"`},
		"server":     {`name = "a"`, `server = "http://vault.example.org"`},
		"loopback":   {`name = "a"`, `server = "http://127.0.0.1:8080"`}, // bw refuses http even here
		"ca_file":    {`name = "a"`, `ca_file = "ca.pem"`},
		"policy":     {`name = "a"`, `username = "always"`},
		"unknown":    {`name = "a"`, `colour = "red"`},
	}
	for what, l := range bad {
		body := "[[account]]\n" + l[0] + "\nuser = \"u\"\nclient_id = \"i\"\nclient_secret = \"s\"\nmaster_password = \"m\"\n"
		if what != "collection" {
			body += "collection_id = \"" + collA + "\"\n"
		}
		os.WriteFile(p, []byte(body+l[1]+"\n"), 0o600)
		if _, err := LoadAccounts(p); err == nil {
			t.Errorf("%s: accepted", what)
		}
	}
	// A syntax error never echoes the file's text.
	os.WriteFile(p, []byte("[[account]]\nmaster_password = \"hunter2\n"), 0o600)
	if _, err := LoadAccounts(p); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("syntax error: %v", err)
	}
	// The broker refuses to start on a wider mode.
	vaultFile(t, p, "")
	os.Chmod(p, 0o644)
	if _, err := New(Options{File: p, Dir: filepath.Join(dir, "d"), Bin: "/bin/sh"}); err == nil {
		t.Fatal("broker started with a 0644 vault file")
	}
}

func TestChildEnvironmentFromScratch(t *testing.T) {
	t.Setenv("MADO_CANARY_SECRET", "do-not-pass")
	t.Setenv("BW_SESSION", "inherited-session")
	env := (&CLI{AppDir: "/x"}).baseEnv()
	for _, e := range env {
		if strings.Contains(e, "do-not-pass") || strings.Contains(e, "inherited-session") {
			t.Fatalf("inherited %q", e)
		}
	}
	if !strings.HasPrefix(strings.Join(env, "\n"), "PATH=") && !strings.Contains(strings.Join(env, "\n"), "\nPATH=") {
		t.Errorf("no PATH: %v", env)
	}
}

func TestClassify(t *testing.T) {
	// The texts bw 2026.11.1 printed against Vaultwarden 1.37 (DESIGN §32.11), plus
	// the documented wording of the official server.
	for _, c := range []struct {
		op, msg string
		want    Kind
	}{
		{"unlock", "Cryptography error, The decryption operation failed", KindWrongPassword},
		{"unlock", "Invalid master password.", KindWrongPassword},
		{"get item", "Cryptography error, The decryption operation failed", KindUnknown},
		{"unlock", "Master password is required. Try again in interactive mode or provide a password file or environment variable.", KindUnknown},
		{"sync", "You are not logged in.", KindNotLoggedIn},
		{"list items", "Vault is locked.", KindLocked},
		{"get item", "Not found.", KindNotFound},
		{"get totp", "Not found.", KindNotFound},
		{"get totp", "No TOTP available for this login.", KindNotFound},
		{"login", "Incorrect client_secret", KindBadAPIKey},
		{"login", "Invalid client_id", KindBadAPIKey},
		{"login", "Invalid API Key; Organization API Key currently not supported", KindBadAPIKey},
		{"login", "client_id is required.", KindBadAPIKey},
		{"login", "client_id or client_secret is incorrect. Try again.", KindBadAPIKey},
		{"sync", "Syncing failed: Incorrect client_secret", KindBadAPIKey},
		{"login", "You are already logged in as agent@mado.test.", KindLoggedIn},
		{"config server", "Logout required before server config update.", KindLoggedIn},
		{"sync", "Syncing failed: FetchError: request to https://v.example/api/accounts/revision-date failed, reason: connect ECONNREFUSED 127.0.0.1:1", KindNetwork},
		{"login", "FetchError: request to https://v.example/identity/connect/token failed, reason: getaddrinfo ENOTFOUND v.example", KindNetwork},
		{"login", "FetchError: request to https://127.0.0.1:1/identity/connect/token failed, reason: unable to verify the first certificate", KindTLS},
		{"login", "FetchError: request to https://v.example/ failed, reason: self-signed certificate", KindTLS},
		{"login", "Error: Insecure URL not allowed. All URLs must use HTTPS.", KindTLS},
		{"get totp", "Premium status is required to use this feature.", KindPremium},
		{"get item", "Something else", KindUnknown},
		{"get item", "", KindUnknown},
	} {
		if got := classify(c.op, c.msg); got != c.want {
			t.Errorf("%s %q: %s, want %s", c.op, c.msg, got, c.want)
		}
	}
}

func TestOutputLimit(t *testing.T) {
	r := newRig(t, UsernameMasked)
	big := strings.Repeat("x", maxSmallOut*16)
	r.fx.Items[0]["notes"] = big
	r.fx.Save(t)
	if res := r.fill(reqID, "https://example.com"); res.Code != proto.VaultInternal {
		t.Fatalf("an oversized item: %+v", res)
	}
	if !r.locked() {
		t.Error("left unlocked")
	}
}

func TestSecretJSON(t *testing.T) {
	for _, s := range []string{`"plain"`, `"a\"b\\c\/d\n\t"`, `"\u00e9\u4e2d"`, `"\ud83d\ude00 smile"`, `""`, `"\ud800 lone"`} {
		var want string
		if err := json.Unmarshal([]byte(s), &want); err != nil {
			t.Fatal(err)
		}
		var got Secret
		if err := json.Unmarshal([]byte(s), &got); err != nil || string(got) != want {
			t.Errorf("%s: %q, want %q (%v)", s, got, want, err)
		}
	}
	var got Secret
	if err := json.Unmarshal([]byte(`null`), &got); err != nil || got != nil {
		t.Errorf("null: %q", got)
	}
	b, _ := json.Marshal(struct{ P Secret }{Secret("hunter2")})
	if strings.Contains(string(b), "hunter2") || fmt.Sprint(Secret("hunter2")) != "[redacted]" {
		t.Errorf("a Secret printed itself: %s", b)
	}
}

func TestMatches(t *testing.T) {
	m := func(v int) *int { return &v }
	cases := []struct {
		page string
		uris []URI
		want error
	}{
		{"https://login.example.com/x", []URI{{URI: "https://example.com"}}, nil},
		{"https://example.co.uk/", []URI{{URI: "https://shop.example.co.uk"}}, nil},
		{"https://other.co.uk/", []URI{{URI: "https://example.co.uk"}}, errNoMatch},
		{"https://example.com.evil.net/", []URI{{URI: "https://example.com"}}, errNoMatch},
		{"https://example.com/", []URI{{URI: "example.com"}}, nil},
		{"http://example.com/", []URI{{URI: "https://example.com"}}, errNoMatch}, // no downgrade
		{"http://example.com/", []URI{{URI: "http://example.com"}}, nil},
		{"https://a.example.com/", []URI{{URI: "https://b.example.com", Match: m(MatchHost)}}, errNoMatch},
		{"https://a.example.com:8443/", []URI{{URI: "https://a.example.com", Match: m(MatchHost)}}, errNoMatch},
		{"https://a.example.com:8443/", []URI{{URI: "https://a.example.com:8443", Match: m(MatchHost)}}, nil},
		{"https://example.com.evil.net/login", []URI{{URI: "https://example.com", Match: m(MatchStartsWith)}}, errNoMatch},
		{"https://example.com/login/x", []URI{{URI: "https://example.com/login", Match: m(MatchStartsWith)}}, nil},
		{"https://example.com/login", []URI{{URI: "https://example.com/login", Match: m(MatchExact)}}, nil},
		{"https://example.com/", []URI{{URI: "https://example.com", Match: m(MatchNever)}}, errNoMatch},
		{"https://example.com/", []URI{{URI: ".*", Match: m(MatchRegex)}}, errMatchUnsupported},
		{"https://example.com/", []URI{{URI: "androidapp://com.example"}}, errNoMatch},
		{"https://192.168.1.10/", []URI{{URI: "https://192.168.1.11"}}, errNoMatch},
		{"https://192.168.1.10/", []URI{{URI: "https://192.168.1.10"}}, nil},
		{"https://user:pw@example.com/", []URI{{URI: "https://example.com"}}, errNoMatch},
		{"javascript:alert(1)", []URI{{URI: "https://example.com"}}, errNoMatch},
	}
	for _, c := range cases {
		if got := Matches(c.page, c.uris); !errors.Is(got, c.want) && got != c.want {
			t.Errorf("%s vs %v: %v, want %v", c.page, c.uris, got, c.want)
		}
	}
}
