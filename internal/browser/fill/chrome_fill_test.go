package fill_test

// Integration tests of the filler against a real Chromium (a development container,
// filltest) and the test sites; skipped cleanly without Docker or the image.

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/fill"
	"github.com/kinginu/mado/internal/browser/fill/filltest"
	"github.com/kinginu/mado/internal/browser/testsite"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/vault"
	"github.com/kinginu/mado/internal/vault/vaulttest"
)

var (
	brOnce sync.Once
	br     *filltest.Browser
	brWhy  string
	site   *testsite.Servers
)

func TestMain(m *testing.M) {
	vaulttest.MaybeMain()
	code := m.Run()
	if br != nil {
		br.Stop()
	}
	if site != nil {
		site.Close()
	}
	os.Exit(code)
}

// chrome starts the shared browser and test sites once; it skips without Docker.
func chrome(t *testing.T) (*filltest.Browser, *testsite.Servers) {
	t.Helper()
	brOnce.Do(func() {
		if brWhy = filltest.Ready(); brWhy != "" {
			return
		}
		var err error
		if br, err = filltest.Start(); err != nil {
			brWhy = err.Error()
			return
		}
		site = testsite.Start()
	})
	if brWhy != "" {
		t.Skip("fill integration test: " + brWhy)
	}
	return br, site
}

// rig is one tab with a filler over the stand-in connection.
type rig struct {
	t      *testing.T
	tab    *filltest.Tab
	f      *browser.FillerImpl
	busy   []bool
	facts  []fill.StepFact
	mu     sync.Mutex
	logs   bytes.Buffer
	logger *slog.Logger
}

func newRig(t *testing.T, ownSession bool) *rig {
	b, _ := chrome(t)
	r := &rig{t: t, tab: b.NewTab(t)}
	r.logger = slog.New(slog.NewTextHandler(&r.logs, nil))
	r.f = &browser.FillerImpl{Conn: b.Conn, Tab: browser.Tab{ID: r.tab.ID},
		OnBusy: func(on bool) { r.mu.Lock(); r.busy = append(r.busy, on); r.mu.Unlock() },
		OnStep: func(f fill.StepFact) {
			r.mu.Lock()
			r.facts = append(r.facts, f)
			r.mu.Unlock()
			r.logger.Info("fill step", "request", f.RequestID, "ref", f.Ref, "origin", f.Origin, "step", f.Step,
				"kinds", strings.Join(f.Kinds, ","), "frame", f.Frame, "code", f.Code)
		}}
	if !ownSession {
		r.f.SessionID = r.tab.Session
	}
	t.Cleanup(r.f.Close)
	return r
}

const ref = "aaaaaaaa-0000-4000-8000-0000000000f1"

func originOf(u string) string { return proto.CanonicalOrigin(u) }

func hostURI(u string) vault.URI {
	m := vault.MatchHost
	return vault.URI{URI: u, Match: &m}
}

// cred is the test site's login for origin, matching uris (host match by default).
func cred(origin string, uris ...string) *vault.Credential {
	if uris == nil {
		uris = []string{origin}
	}
	var us []vault.URI
	for _, u := range uris {
		us = append(us, hostURI(u))
	}
	return &vault.Credential{Username: vault.Secret(testsite.Username), Password: vault.Secret(testsite.Password),
		Release: vault.Release{RequestID: proto.NewID(), User: "alice", SessionID: "chat-1", Ref: ref, Origin: originOf(origin), URIs: us}}
}

func withTOTP(c *vault.Credential) *vault.Credential {
	c.TOTP = vault.Secret(testsite.TOTP(time.Now()))
	c.TOTPSeed = vault.Secret("otpauth://totp/test?secret=" + testsite.TOTPSeed + "&issuer=x")
	return c
}

func (r *rig) fill(c *vault.Credential) string {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := r.f.Fill(ctx, c)
	if err != nil && vault.FillCode(err) == "" {
		r.t.Logf("fill error: %v", err)
		return proto.VaultFillFailed
	}
	if err == nil {
		return proto.VaultOK
	}
	return vault.FillCode(err)
}

func (r *rig) step(session string) (proto.FillReport, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return r.f.Step(ctx, session, ref)
}

func (r *rig) value(sel string) string {
	r.t.Helper()
	var v string
	r.tab.Eval(r.t, fmt.Sprintf(`(function(){var e=document.querySelector(%q);return e?e.value:"(none)"})()`, sel), &v)
	return v
}

func (r *rig) submit(sel string) {
	r.t.Helper()
	r.tab.Eval(r.t, fmt.Sprintf(`(function(){var b=document.querySelector(%q); b.click(); return true})()`, sel), nil)
	r.tab.WaitLoaded(r.t)
}

func waitLogins(t *testing.T, s *testsite.Servers, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for len(s.Site.Logins()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("logins %d, want %d", len(s.Site.Logins()), n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestFillOnePageLogin(t *testing.T) {
	r := newRig(t, true)
	before := len(site.Site.Logins())
	r.tab.Go(t, site.URL+"/login/one")
	if code := r.fill(cred(site.URL)); code != proto.VaultOK {
		t.Fatalf("code %s", code)
	}
	if r.value("[name=username]") != testsite.Username || r.value("#pw") != testsite.Password {
		t.Fatal("fields not filled")
	}
	for _, n := range []string{"website", "email_confirm", "login2", "username_hp", "user_trap", "user_clip", "user_hidden"} {
		if v := r.value("[name=" + n + "]"); v != "" {
			t.Errorf("honeypot %s filled", n)
		}
	}
	r.submit("button[type=submit]")
	waitLogins(t, site, before+1)
	if site.Site.Honeypots() != 0 {
		t.Fatal("a honeypot was posted")
	}
}

// The page's own scripts see neither the discovery nor the set: a setter the page put
// on the prototype is not called, and the world's global is not the page's.
func TestIsolatedWorldIsInvisibleToThePage(t *testing.T) {
	r := newRig(t, true)
	r.tab.Go(t, site.URL+"/login/one")
	r.tab.Eval(t, `(function(){
  window.__stolen = [];
  var d = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value");
  Object.defineProperty(HTMLInputElement.prototype, "value", { configurable: true, get: d.get,
    set: function (v) { window.__stolen.push(String(v)); d.set.call(this, v); } });
  document.querySelectorAll = function () { window.__stolen.push("qsa"); return []; };
  return true })()`, nil)
	if code := r.fill(cred(site.URL)); code != proto.VaultOK {
		t.Fatal(code)
	}
	var seen struct {
		Stolen []string `json:"stolen"`
		Global string   `json:"global"`
	}
	r.tab.Eval(t, `({stolen: window.__stolen, global: typeof window.__madoFill})`, &seen)
	if len(seen.Stolen) != 0 || seen.Global != "undefined" {
		t.Fatalf("the page observed the fill: %+v", seen)
	}
	// What an isolated world cannot prevent: the page reads the field afterwards.
	if r.value("#pw") != testsite.Password {
		t.Fatal("not filled")
	}
}
