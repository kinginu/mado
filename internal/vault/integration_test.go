package vault

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/vault/vaulttest/vwtest"
)

// The integration test against a real bw and a real Vaultwarden (DESIGN §32.11). It
// runs only when asked: tools/bw-integration.sh sets the variables below.
//
//	MADO_BW_INTEGRATION=1   run it
//	MADO_BW_BIN=<path>      the official bw binary
//	MADO_BW_SCRATCH=<dir>   where everything goes (default: a new dir under /tmp/mado-bw)
//	MADO_BW_BULK=<n>        extra logins for timing (default 0)
//	MADO_BW_KEEP=1          keep the scratch dir

type itRig struct {
	t       *testing.T
	s       *vwtest.Server
	sc      *vwtest.Scenario
	scratch string
	file    string
	b       *Broker
	filler  *recFiller
	frames  *os.File
	errs    *os.File
	nreq    int
	secrets []string
}

// recFiller is the fake browser: a page URL and the credentials it was handed, kept
// in memory only.
type recFiller struct {
	mu  sync.Mutex
	url string
	got []Credential
}

func (f *recFiller) TopURL(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.url, nil
}

func (f *recFiller) Fill(_ context.Context, c *Credential) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, Credential{Username: append(Secret{}, c.Username...), Password: append(Secret{}, c.Password...),
		TOTP: append(Secret{}, c.TOTP...)})
	return nil
}

func (f *recFiller) last() Credential {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.got[len(f.got)-1]
}

func (f *recFiller) at(u string) {
	f.mu.Lock()
	f.url = u
	f.mu.Unlock()
}

const (
	itUser       = "owner@mado.test"  // the mado user of the "agent" account
	itHiddenUser = "second@mado.test" // the mado user of the "hidden" account
)

func integrationSetup(t *testing.T) *itRig {
	if os.Getenv("MADO_BW_INTEGRATION") != "1" {
		t.Skip("integration test against a real bw and Vaultwarden: run tools/bw-integration.sh (sets MADO_BW_INTEGRATION=1)")
	}
	bin := os.Getenv("MADO_BW_BIN")
	if bin == "" {
		t.Skip("MADO_BW_BIN is not set (the official bw binary; tools/bw-integration.sh fetches it)")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Skipf("MADO_BW_BIN: %v", err)
	}
	if err := vwtest.DockerAvailable(); err != nil {
		t.Skipf("docker: %v", err)
	}
	if !vwtest.ImagePresent(vwtest.Image) {
		t.Skipf("image %s is not present; tools/bw-integration.sh pulls it", vwtest.Image)
	}
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	tag := hex.EncodeToString(rnd[:])
	scratch := os.Getenv("MADO_BW_SCRATCH")
	if scratch == "" {
		scratch = filepath.Join("/tmp/mado-bw", "it-"+tag)
	}
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	r := &itRig{t: t, scratch: scratch, filler: &recFiller{}}
	s, err := vwtest.Start(context.Background(), filepath.Join(scratch, "server"), vwtest.Image, "mado-bw-it-"+tag)
	if err != nil {
		t.Fatal(err)
	}
	r.s = s
	t.Cleanup(func() {
		s.Remove()
		if os.Getenv("MADO_BW_KEEP") != "1" && !t.Failed() {
			os.RemoveAll(scratch)
		} else {
			t.Logf("scratch kept in %s", scratch)
		}
	})
	bulk := 0
	fmt.Sscan(os.Getenv("MADO_BW_BULK"), &bulk)
	t0 := time.Now()
	if r.sc, err = vwtest.Populate(s, bulk); err != nil {
		t.Fatal(err)
	}
	t.Logf("server %s up and populated (%d bulk items) in %s", s.URL, bulk, time.Since(t0).Round(time.Millisecond))
	r.secrets = append(r.secrets, r.sc.Secrets...)
	for _, c := range r.sc.Plain {
		r.secrets = append(r.secrets, c.Password, c.Username)
	}
	r.secrets = append(r.secrets, "bulkpw-")
	// Excluded from the scan: the server's own data and the files that hold secrets.
	secretDir := filepath.Join(scratch, "secret")
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// The shim records argv and the variable names bw gets (scanned), and the session
	// keys (not scanned: they are what the scan looks for).
	shim := filepath.Join(scratch, "bw-shim")
	body := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + filepath.Join(scratch, "argv.log") + "\n" +
		"env | cut -d= -f1 | sort | tr '\\n' ' ' >> " + filepath.Join(scratch, "envnames.log") + "\necho >> " + filepath.Join(scratch, "envnames.log") + "\n" +
		"[ -n \"$BW_SESSION\" ] && printf '%s\\n' \"$BW_SESSION\" >> " + filepath.Join(secretDir, "sessions") + "\n" +
		"exec " + bin + " \"$@\"\n"
	if err := os.WriteFile(shim, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	r.file = filepath.Join(secretDir, "vault.toml")
	r.writeVaultFile(r.sc.Agent.Password, r.sc.ClientSecret, true)
	logf, err := os.OpenFile(filepath.Join(scratch, "worker.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logf.Close() })
	r.frames, _ = os.OpenFile(filepath.Join(scratch, "frames.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	r.errs, _ = os.OpenFile(filepath.Join(scratch, "errors.txt"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	o := Options{File: r.file, Dir: filepath.Join(scratch, "state"), Bin: shim, Fillers: &Registry{}, ReleasesPerHour: 1000,
		FillTimeout: 3 * time.Minute, Log: slog.New(slog.NewTextHandler(logf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	o.Fillers.Set(itUser, r.filler)
	o.Fillers.Set(itHiddenUser, r.filler)
	if r.b, err = New(o); err != nil {
		t.Fatal(err)
	}
	return r
}

// writeVaultFile writes the two accounts: "agent" on the shared collection and
// "hidden" on the "Can view, except passwords" one (same Bitwarden account).
func (r *itRig) writeVaultFile(password, clientSecret string, withCA bool) {
	ca := ""
	if withCA {
		ca = fmt.Sprintf("ca_file = %q\n", r.s.CAFile)
	}
	acct := func(name, user, coll string) string {
		return fmt.Sprintf("[[account]]\nname = %q\nuser = %q\nclient_id = %q\nclient_secret = %q\nmaster_password = %q\n"+
			"server = %q\n%scollection_id = %q\norganization_id = %q\n\n",
			name, user, r.sc.ClientID, clientSecret, password, r.s.URL, ca, coll, r.sc.Org.ID)
	}
	body := acct("agent", itUser, r.sc.Shared) + acct("hidden", itHiddenUser, r.sc.HidePw)
	if err := os.WriteFile(r.file, []byte(body), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *itRig) record(res *proto.VaultResult) *proto.VaultResult {
	b, _ := proto.Encode(res)
	r.frames.Write(append(b, '\n'))
	return res
}

func (r *itRig) check(name string) (string, error) {
	var out bytes.Buffer
	err := r.b.Check(context.Background(), &out, name)
	if err != nil {
		fmt.Fprintf(&out, "error: %v\n", err)
	}
	f, _ := os.OpenFile(filepath.Join(r.scratch, "check.txt"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	f.Write(out.Bytes())
	f.Close()
	return out.String(), err
}

func (r *itRig) fill(user, label, page string) *proto.VaultResult {
	r.t.Helper()
	r.nreq++
	r.filler.at(page)
	origin := proto.CanonicalOrigin(page)
	ref := r.sc.Items[label]
	return r.record(r.b.Handle(context.Background(), &proto.VaultFill{RequestID: fmt.Sprintf("cccccccc-0000-4000-8000-%012d", r.nreq),
		User: user, SessionID: "s", Ref: ref, Origin: origin}))
}

func (r *itRig) wantFill(user, label, page, code string) {
	r.t.Helper()
	res := r.fill(user, label, page)
	if res.Code != code {
		r.t.Errorf("fill %s at %s: %s, want %s", label, page, res.Code, code)
	}
}

// totpAt is RFC 6238 with SHA-1 for a base32 seed.
func totpAt(seed string, t time.Time, period int64, digits int) string {
	key, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimRight(seed, "=")))
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(t.Unix()/period))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	h := m.Sum(nil)
	o := h[len(h)-1] & 0xf
	v := binary.BigEndian.Uint32(h[o:o+4]) & 0x7fffffff
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, v%mod)
}

func TestIntegrationRealBW(t *testing.T) {
	r := integrationSetup(t)
	sc := r.sc
	ctx := context.Background()
	shared := 11 + sc.Bulk // the logins of the shared collection (the card and the note are not)

	// Listing before any check: nothing yet, and listing never runs bw.
	if res := r.record(r.b.Handle(ctx, &proto.VaultList{RequestID: "l1", User: itUser})); res.Code != proto.VaultNoListing {
		t.Fatalf("list before a check: %+v", res)
	}
	out, err := r.check("")
	t.Logf("mado vault check:\n%s", out)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	for _, want := range []string{fmt.Sprintf("visible logins: %d (2 with TOTP)", shared), "1 login(s) ask for master password re-prompt",
		"1 login(s) show no password", "visible logins: 1 (0 with TOTP)", "locked and logged out again"} {
		if !strings.Contains(out, want) {
			t.Errorf("check output lacks %q", want)
		}
	}
	res := r.record(r.b.Handle(ctx, &proto.VaultList{RequestID: "l2", User: itUser}))
	if !res.OK || len(res.Items) != shared {
		t.Fatalf("listing: %d items, want %d (%s)", len(res.Items), shared, res.Code)
	}
	for _, it := range res.Items {
		for _, gone := range []string{"private", "personal", "hidden", "card", "note"} {
			if it.Ref == sc.Items[gone] {
				t.Errorf("listing shows %s", gone)
			}
		}
		if it.Username != "" {
			t.Errorf("listing shows a username without the opt-in")
		}
	}
	res = r.record(r.b.Handle(ctx, &proto.VaultList{RequestID: "l3", User: itUser, Origin: "https://jp.example.jp"}))
	if len(res.Items) != 1 || res.Items[0].Name != "日本語のログイン 🔑" {
		t.Errorf("listing for the Japanese item: %+v", res.Items)
	}

	// Prepare: the card's facts, masked username.
	r.filler.at("https://plain.example.com/login")
	pr := r.record(r.b.Handle(ctx, &proto.VaultPrepare{RequestID: "p1", User: itUser, Ref: sc.Items["plain"]}))
	if !pr.OK || pr.Origin != "https://plain.example.com" || pr.Item.Name != "Plain login" || pr.Item.Username != "p•••@•••.test" {
		t.Errorf("prepare: %+v %+v", pr, pr.Item)
	}
	if pr := r.record(r.b.Handle(ctx, &proto.VaultPrepare{RequestID: "p2", User: itUser, Ref: sc.Items["reprompt"]})); pr.Code != proto.VaultReprompt {
		t.Errorf("prepare reprompt: %+v", pr)
	}
	if pr := r.record(r.b.Handle(ctx, &proto.VaultPrepare{RequestID: "p3", User: itUser, Ref: sc.Items["private"]})); pr.Code != proto.VaultItemGone {
		t.Errorf("prepare private: %+v", pr)
	}

	// Approved releases: unlock, sync, fetch, match, fill, lock, log out.
	r.wantFill(itUser, "plain", "https://plain.example.com/login", proto.VaultOK)
	if c := r.filler.last(); string(c.Password) != sc.Plain["plain"].Password || string(c.Username) != sc.Plain["plain"].Username || len(c.TOTP) != 0 {
		t.Error("plain: wrong credential handed to the filler")
	}
	matchCases := []struct{ page, code string }{
		{"https://login.multi.example.net/", proto.VaultOK},            // domain
		{"https://host.example.org:8443/signin", proto.VaultOK},        // host with port
		{"https://host.example.org/signin", proto.VaultOriginMismatch}, // host, other port
		{"https://sw.example.com/app/login", proto.VaultOK},            // starts with
		{"https://sw.example.com/other", proto.VaultOriginMismatch},
		{"https://exact.example.com/login?x=1", proto.VaultOK}, // exact
		{"https://exact.example.com/login", proto.VaultOriginMismatch},
		{"https://never.example.com/", proto.VaultOriginMismatch}, // never
		{"http://login.multi.example.net/", proto.VaultOriginMismatch},
		{"https://multi.example.net.evil.test/", proto.VaultOriginMismatch},
	}
	for _, c := range matchCases {
		r.wantFill(itUser, "multi", c.page, c.code)
	}
	r.wantFill(itUser, "regex", "https://re.example.com/x", proto.VaultMatchUnsupported)
	before := time.Now()
	r.wantFill(itUser, "totp", "https://totp.example.com/", proto.VaultOK)
	code := string(r.filler.last().TOTP)
	after := time.Now()
	if code != totpAt(vwtest.TOTPSeed, before, 30, 6) && code != totpAt(vwtest.TOTPSeed, after, 30, 6) {
		t.Errorf("totp: the code is not the seed's current one (len %d)", len(code))
	}
	r.wantFill(itUser, "totp_uri", "https://totp2.example.com/", proto.VaultOK)
	if code := string(r.filler.last().TOTP); code != totpAt(vwtest.TOTPSeed, time.Now(), 60, 8) && code != totpAt(vwtest.TOTPSeed, before, 60, 8) {
		t.Errorf("otpauth totp: digits=8 period=60 not honoured (len %d)", len(code))
	}
	r.wantFill(itUser, "jp", "https://jp.example.jp/login", proto.VaultOK)
	if string(r.filler.last().Username) != sc.Plain["jp"].Username {
		t.Error("the Japanese username was not handed over intact")
	}
	r.wantFill(itUser, "big", "https://big.example.com/", proto.VaultOK)
	r.wantFill(itUser, "two_colls", "https://two.example.com/", proto.VaultOK)
	r.wantFill(itUser, "history", "https://hist.example.com/", proto.VaultOK)
	// Refusals.
	r.wantFill(itUser, "plain", "https://evil.example.org/login", proto.VaultOriginMismatch)
	r.wantFill(itUser, "reprompt", "https://reprompt.example.com/", proto.VaultReprompt)
	r.wantFill(itUser, "nopass", "https://nopass.example.com/", proto.VaultNotLogin)
	r.wantFill(itUser, "note", "https://plain.example.com/", proto.VaultNotLogin)
	r.wantFill(itUser, "card", "https://plain.example.com/", proto.VaultNotLogin)
	r.wantFill(itUser, "private", "https://private.example.com/", proto.VaultItemGone)
	r.wantFill(itUser, "personal", "https://personal.example.com/", proto.VaultItemGone)
	r.wantFill(itUser, "hidden", "https://hidden.example.com/", proto.VaultItemGone)
	r.wantFill(itHiddenUser, "hidden", "https://hidden.example.com/", proto.VaultNotLogin) // "Can view, except passwords"

	// The owner changes an item after the card: the release fills the new password.
	r.filler.at("https://hist.example.com/")
	if pr := r.b.Handle(ctx, &proto.VaultPrepare{RequestID: "p4", User: itUser, Ref: sc.Items["history"]}); !pr.OK {
		t.Fatalf("prepare history: %+v", pr)
	}
	changed := sc.Plain["history"]
	changed.Password = "changed-" + hex.EncodeToString([]byte(time.Now().String()))[:16]
	r.secrets = append(r.secrets, changed.Password)
	if err := r.s.UpdateOrgCipher(sc.Owner, sc.Org, sc.Items["history"], changed); err != nil {
		t.Fatal(err)
	}
	r.wantFill(itUser, "history", "https://hist.example.com/", proto.VaultOK)
	if string(r.filler.last().Password) != changed.Password {
		t.Error("the release filled the password from before the change")
	}
	// Revocation: the item leaves the collection between the card and the release.
	r.filler.at("https://plain.example.com/login")
	if pr := r.b.Handle(ctx, &proto.VaultPrepare{RequestID: "p5", User: itUser, Ref: sc.Items["plain"]}); !pr.OK {
		t.Fatalf("prepare plain: %+v", pr)
	}
	if err := r.s.SetCipherCollections(sc.Owner, sc.Items["plain"], []string{sc.Private}); err != nil {
		t.Fatal(err)
	}
	r.wantFill(itUser, "plain", "https://plain.example.com/login", proto.VaultItemGone)
	if pr := r.b.Handle(ctx, &proto.VaultPrepare{RequestID: "p6", User: itUser, Ref: sc.Items["plain"]}); pr.Code != proto.VaultItemGone {
		t.Errorf("the listing still has the removed item: %+v", pr)
	}
	if err := r.s.DeleteCipher(sc.Owner, sc.Items["big"]); err != nil {
		t.Fatal(err)
	}
	r.wantFill(itUser, "big", "https://big.example.com/", proto.VaultItemGone)

	// Two releases and a check at once on one account: serialised, all succeed.
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := []string{}
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.filler.at("https://jp.example.jp/")
			res := r.record(r.b.Handle(ctx, &proto.VaultFill{RequestID: fmt.Sprintf("dddddddd-0000-4000-8000-%012d", i),
				User: itUser, SessionID: "s", Ref: sc.Items["jp"], Origin: "https://jp.example.jp"}))
			mu.Lock()
			codes = append(codes, res.Code)
			mu.Unlock()
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := r.check("agent"); err != nil {
			mu.Lock()
			codes = append(codes, "check: "+err.Error())
			mu.Unlock()
		}
	}()
	wg.Wait()
	if strings.Join(codes, ",") != "ok,ok" {
		t.Errorf("concurrent releases: %v", codes)
	}

	// Failures the owner can provoke, with what check says about each.
	failCase := func(name, wantCode string, kindWord string, setup, undo func()) {
		t.Run(name, func(t *testing.T) {
			setup()
			defer undo()
			r.wantFill(itUser, "jp", "https://jp.example.jp/", wantCode)
			out, err := r.check("agent")
			t.Logf("mado vault check (%s):\n%s", name, out)
			if err == nil || !strings.Contains(out, kindWord) || !strings.Contains(out, "fix:") {
				t.Errorf("check output for %s lacks %q and a fix", name, kindWord)
			}
			fmt.Fprintf(r.errs, "%s: %v\n", name, err)
		})
	}
	failCase("wrong master password", proto.VaultLocked, "wrong_password",
		func() { r.writeVaultFile("wrong-master-password", sc.ClientSecret, true) },
		func() { r.writeVaultFile(sc.Agent.Password, sc.ClientSecret, true) })
	failCase("wrong api key", proto.VaultLoginFailed, "bad_api_key",
		func() { r.writeVaultFile(sc.Agent.Password, "wrong-client-secret-0000000", true) },
		func() { r.writeVaultFile(sc.Agent.Password, sc.ClientSecret, true) })
	failCase("untrusted certificate", proto.VaultUnreachable, "tls",
		func() { r.writeVaultFile(sc.Agent.Password, sc.ClientSecret, false); r.b.accounts[0].CAFile = "" },
		func() {
			r.writeVaultFile(sc.Agent.Password, sc.ClientSecret, true)
			r.b.accounts[0].CAFile = r.s.CAFile
		})
	failCase("server down", proto.VaultUnreachable, "network",
		func() {
			if err := r.s.Stop(); err != nil {
				t.Fatal(err)
			}
		},
		func() {
			if err := r.s.Resume(ctx); err != nil {
				t.Fatal(err)
			}
		})
	// A rotated API key stops the old one at the next release.
	newSecret, err := r.s.RotateAPIKey(sc.Agent)
	if err != nil {
		t.Fatal(err)
	}
	r.secrets = append(r.secrets, newSecret)
	r.wantFill(itUser, "jp", "https://jp.example.jp/", proto.VaultLoginFailed)
	r.writeVaultFile(sc.Agent.Password, newSecret, true)
	r.wantFill(itUser, "jp", "https://jp.example.jp/", proto.VaultOK)

	r.timings(ctx)
	r.scan()
}

// timings runs each bw call once more, directly, and logs how long it took.
func (r *itRig) timings(ctx context.Context) {
	t := r.t
	a := &r.b.accounts[0]
	c := r.b.cli(a)
	sec, err := readSecrets(r.file, a.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer sec.zero()
	var lines []string
	step := func(name string, f func() error) {
		t0 := time.Now()
		err := f()
		lines = append(lines, fmt.Sprintf("%-18s %6.2f s %v", name, time.Since(t0).Seconds(), err))
	}
	var key Secret
	step("status", func() error { _, err := c.Status(ctx); return err })
	step("login --apikey", func() error { return c.Login(ctx, sec.ClientID, sec.ClientSecret) })
	step("unlock", func() error { var err error; key, err = c.Unlock(ctx, sec.Password); return err })
	step("sync", func() error { return c.Sync(ctx, key) })
	var n int
	step("list items", func() error {
		items, err := c.ListCollection(ctx, key, a.CollectionID)
		n = len(items)
		zeroItems(items)
		return err
	})
	step("get item", func() error { it, err := c.GetItem(ctx, key, r.sc.Items["jp"]); it.Zero(); return err })
	step("get totp", func() error { code, err := c.GetTOTP(ctx, key, r.sc.Items["totp"]); code.Zero(); return err })
	step("lock", func() error { return c.Lock(ctx, key) })
	step("logout", func() error { return c.Logout(ctx) })
	key.Zero()
	report := fmt.Sprintf("bw call timings (%d items in the collection):\n%s\n", n, strings.Join(lines, "\n"))
	t.Log(report)
	_ = os.WriteFile(filepath.Join(r.scratch, "timings.txt"), []byte(report), 0o600)
}

// scan looks for every secret in everything the run wrote, except the server's own
// data and the secret files; the CLI's data.json is scanned too, since every release
// ends logged out.
func (r *itRig) scan() {
	t := r.t
	r.frames.Sync()
	r.errs.Sync()
	if b, err := os.ReadFile(filepath.Join(r.scratch, "secret", "sessions")); err == nil {
		r.secrets = append(r.secrets, strings.Fields(string(b))...)
	} else {
		t.Error("the shim recorded no session key")
	}
	skip := map[string]bool{filepath.Join(r.scratch, "server"): true, filepath.Join(r.scratch, "secret"): true}
	scanned := 0
	filepath.WalkDir(r.scratch, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skip[p] {
				return filepath.SkipDir
			}
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		scanned++
		for _, s := range r.secrets {
			if s != "" && bytes.Contains(b, []byte(s)) {
				t.Errorf("%s contains a secret (%.6s…)", p, s)
			}
		}
		if fi, _ := d.Info(); fi != nil && fi.Mode().Perm()&0o077 != 0 && strings.HasPrefix(p, filepath.Join(r.scratch, "state")) {
			t.Errorf("%s has mode %o", p, fi.Mode().Perm())
		}
		return nil
	})
	t.Logf("scanned %d files for %d secrets", scanned, len(r.secrets))
	argv, _ := os.ReadFile(filepath.Join(r.scratch, "argv.log"))
	for _, l := range strings.Split(strings.TrimSpace(string(argv)), "\n") {
		if l != "--version" && !strings.Contains(l, "--nointeraction") {
			t.Errorf("a call without --nointeraction: %s", l)
		}
	}
	var data map[string]any
	b, _ := os.ReadFile(filepath.Join(r.scratch, "state", "agent", "bw", "data.json"))
	if err := json.Unmarshal(b, &data); err != nil {
		t.Fatalf("data.json: %v", err)
	}
	for k, v := range data {
		for _, end := range []string{"_token_apiKeyClientSecret", "_token_accessToken", "_ciphers_ciphers", "_crypto_organizationKeys"} {
			if strings.HasSuffix(k, end) && v != nil {
				t.Errorf("data.json holds %s at rest", end)
			}
		}
		if strings.HasPrefix(k, "__PROTECTED__") {
			t.Errorf("data.json holds a session-protected key at rest")
		}
	}
}
