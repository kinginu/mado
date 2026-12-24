package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/fill/filltest"
	"github.com/kinginu/mado/internal/browser/testsite"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/vault"
	"github.com/kinginu/mado/internal/vault/vaulttest"
)

// The vault-fill track's worker wiring (DESIGN §36.24): registration, busy, the
// filler's browser actions and the step lines of the release log.

const (
	vfRef    = "aaaaaaaa-0000-4000-8000-0000000000f1"
	vfColl   = "33333333-3333-4333-8333-333333333333"
	vfMaster = "master-Secret-wk-77"
	vfClient = "client-Secret-wk-99"
)

// fillDaemon is browserDaemon with a real broker (fake bw) whose account belongs to
// owner@example.net and whose item matches itemURL.
func fillDaemon(t *testing.T, itemURL string, log *slog.Logger) (*Daemon, chan proto.Frame) {
	t.Helper()
	d, got := browserDaemon(t)
	if log != nil {
		d.log = log
	}
	dir := t.TempDir()
	fx := &vaulttest.Fixture{Email: "agent@example.org", ClientID: "user.agent", ClientSecret: vfClient, Password: vfMaster,
		Items: []map[string]any{vaulttest.LoginItem(vfRef, "Test site", vfColl, testsite.Username, testsite.Password, "",
			vaulttest.URI(itemURL, vault.MatchHost))}}
	bin, env := vaulttest.Install(t, dir, fx)
	file := filepath.Join(dir, "vault.toml")
	body := "[[account]]\nname = \"agent\"\nuser = \"owner@example.net\"\nclient_id = \"user.agent\"\nclient_secret = \"" + vfClient +
		"\"\nmaster_password = \"" + vfMaster + "\"\ncollection_id = \"" + vfColl + "\"\n"
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	d.cfg = &Config{VaultDir: filepath.Join(dir, "data")}
	d.fillers = &vault.Registry{}
	b, err := vault.New(vault.Options{File: file, Dir: d.cfg.VaultDir, Bin: bin, Env: env, Fillers: d.fillers, Log: d.log})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Check(context.Background(), &bytes.Buffer{}, ""); err != nil {
		t.Fatal(err)
	}
	d.vault = b
	d.fillers.OnChange(d.sendVaultStatus)
	return d, got
}

func next[T proto.Frame](t *testing.T, ch chan proto.Frame) T {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		select {
		case f := <-ch:
			if v, ok := f.(T); ok {
				return v
			}
		case <-deadline:
			var zero T
			t.Fatalf("no %T", zero)
			return zero
		}
	}
}

func TestFillerRegisteredWithTheBroker(t *testing.T) {
	d, got := fillDaemon(t, "https://example.com", nil)
	m := newBrowserManager(d, BrowserConfig{Enabled: true, Users: []string{"Owner@Example.net", "bob"}}, browsertest.NewRuntime(), d.log)
	d.browser = m
	in := m.instance("Owner@Example.net")
	in.conn, in.tab, in.bsid = browsertest.NewCDP(), browser.Tab{ID: "T1"}, "bs-1"
	m.attachFiller(in)
	if st := next[*proto.VaultStatus](t, got); len(st.Users) != 1 || !st.Users[0].Filler || st.Users[0].User != "owner@example.net" {
		t.Fatalf("status %+v", st)
	}
	if d.fillers.Get("owner@example.net") != vault.Filler(in.filler) {
		t.Fatal("not registered")
	}
	// bob has no account: nothing is registered for him.
	bob := m.instance("bob")
	bob.conn, bob.tab = browsertest.NewCDP(), browser.Tab{ID: "T1"}
	m.attachFiller(bob)
	if d.fillers.Get("bob") != nil {
		t.Fatal("bob has a filler")
	}
	in.filler.OnBusy(true)
	if ev := next[*proto.BrowserEvent](t, got); ev.Kind != proto.EvBusy || ev.Busy != busyCredential || ev.BrowserSessionID != "bs-1" {
		t.Fatalf("event %+v", ev)
	}
	if in.busy != busyCredential {
		t.Fatal("busy flag")
	}
	in.filler.OnBusy(false)
	if ev := next[*proto.BrowserEvent](t, got); ev.Busy != "" || in.busy != "" {
		t.Fatalf("event %+v", ev)
	}
	m.detachFiller(in)
	if st := next[*proto.VaultStatus](t, got); st.Users[0].Filler || d.fillers.Get("owner@example.net") != nil || in.filler != nil {
		t.Fatalf("after detach %+v", st)
	}
	// Other actions go on to the actions track; malformed filler actions are refused.
	if r := m.fillAction(context.Background(), in, &proto.BrowserAction{RequestID: "r", Action: "click"}); r != nil {
		t.Fatal("click taken by the filler")
	}
	r := m.fillAction(context.Background(), in, &proto.BrowserAction{RequestID: "r", Action: proto.VaultActionStep, Args: json.RawMessage(`{"ref":"x"}`)})
	if r.Code != proto.BrowserBadRequest {
		t.Fatal(r.Code)
	}
	r = m.fillAction(context.Background(), in, &proto.BrowserAction{RequestID: "r", Action: proto.VaultActionStep, Args: json.RawMessage(`{"ref":"` + vfRef + `"}`)})
	if r.Code != proto.VaultNoBrowser {
		t.Fatal(r.Code)
	}
}

var (
	wbOnce sync.Once
	wb     *filltest.Browser
	wbWhy  string
)

func TestFillActionsThroughTheWorker(t *testing.T) {
	wbOnce.Do(func() {
		if wbWhy = filltest.Ready(); wbWhy == "" {
			var err error
			if wb, err = filltest.Start(); err != nil {
				wbWhy = err.Error()
			}
		}
	})
	if wbWhy != "" {
		t.Skip("fill integration test: " + wbWhy)
	}
	t.Cleanup(wb.Stop)
	site := testsite.Start()
	t.Cleanup(site.Close)
	logs := &bytes.Buffer{}
	var lmu sync.Mutex
	d, got := fillDaemon(t, site.URL, slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) { lmu.Lock(); defer lmu.Unlock(); return logs.Write(p) }), nil)))
	m := newBrowserManager(d, BrowserConfig{Enabled: true, Users: []string{"owner@example.net"}}, browsertest.NewRuntime(), d.log)
	d.browser = m
	tab := wb.NewTab(t)
	in := m.instance("owner@example.net")
	in.conn, in.tab, in.bsid, in.sessionID = wb.Conn, browser.Tab{ID: tab.ID}, "bs-1", "chat-1"
	m.attachFiller(in)
	t.Cleanup(func() { m.detachFiller(in) })
	var frames []proto.Frame
	collect := func(f proto.Frame) proto.Frame { frames = append(frames, f); return f }

	tab.Go(t, site.URL+"/login")
	d.browserFrame(context.Background(), &proto.BrowserAction{RequestID: "p1", User: "owner@example.net", BrowserSessionID: "bs-1",
		Action: proto.VaultActionProbe, Args: json.RawMessage(`{"ref":"` + vfRef + `"}`)})
	res := collect(next[*proto.BrowserResult](t, got)).(*proto.BrowserResult)
	var rep proto.FillReport
	_ = json.Unmarshal(res.Data, &rep)
	if res.Code != proto.VaultOK || rep.Step != "username" || rep.Title != "Sign in" || rep.Frame != "top" || rep.Window {
		t.Fatalf("probe %+v %+v", res, rep)
	}
	approval := proto.NewID()
	vr := d.vault.Handle(context.Background(), &proto.VaultFill{RequestID: approval, User: "owner@example.net", SessionID: "chat-1",
		Ref: vfRef, Origin: proto.CanonicalOrigin(site.URL)})
	collect(vr)
	if vr.Code != proto.VaultNextStep {
		t.Fatalf("release %+v", vr)
	}
	if ev := next[*proto.BrowserEvent](t, got); ev.Busy != busyCredential {
		t.Fatalf("busy %+v", ev)
	}
	if ev := next[*proto.BrowserEvent](t, got); ev.Busy != "" {
		t.Fatalf("busy %+v", ev)
	}
	tab.Eval(t, `(function(){document.querySelector("button[type=submit]").click(); return true})()`, nil)
	tab.WaitLoaded(t)
	d.browserFrame(context.Background(), &proto.BrowserAction{RequestID: "s1", User: "owner@example.net", BrowserSessionID: "bs-1",
		Action: proto.VaultActionStep, Args: json.RawMessage(`{"ref":"` + vfRef + `"}`)})
	res = collect(next[*proto.BrowserResult](t, got)).(*proto.BrowserResult)
	_ = json.Unmarshal(res.Data, &rep)
	if res.Code != proto.VaultOK || !res.OK || rep.Step != "password" || !rep.Window || rep.Steps != 2 {
		t.Fatalf("step %+v %+v", res, rep)
	}
	// A filled element on the page: no screenshot for the model.
	shot := func(id string) *proto.BrowserResult {
		d.browserFrame(context.Background(), &proto.BrowserAction{RequestID: id, User: "owner@example.net", BrowserSessionID: "bs-1",
			Action: "screenshot", Args: json.RawMessage(`{}`)})
		return next[*proto.BrowserResult](t, got)
	}
	if r := shot("sh1"); r.Code != proto.BrowserSecretField {
		t.Fatalf("screenshot with a filled field: %+v", r)
	}
	tab.Eval(t, `(function(){document.querySelector("button[type=submit]").click(); return true})()`, nil)
	tab.WaitLoaded(t)
	if r := shot("sh2"); r.Code == proto.BrowserSecretField {
		t.Fatalf("screenshot still refused on the next page: %+v", r)
	}
	if n := len(site.Site.Logins()); n != 1 {
		t.Fatalf("logins %d", n)
	}
	// The release log has the release and both steps' facts.
	es, _ := d.vault.ReleaseLog()
	var outs []string
	for _, e := range es {
		if e.RequestID == approval {
			outs = append(outs, e.Outcome)
		}
	}
	if strings.Join(outs, ",") != "started,step1:username:top:next_step,next_step,step2:password:top:ok" {
		t.Fatalf("release log %v", outs)
	}
	raw, _ := os.ReadFile(filepath.Join(d.cfg.VaultDir, "releases.log"))
	fb, _ := json.Marshal(frames)
	lmu.Lock()
	all := string(raw) + string(fb) + logs.String()
	lmu.Unlock()
	if !strings.Contains(all, "vault release") || !strings.Contains(all, "step2:password") {
		t.Fatal("the scan would prove nothing: no release logged")
	}
	for _, sec := range []string{testsite.Password, testsite.Username, vfMaster, vfClient} {
		if strings.Contains(all, sec) {
			t.Errorf("a log, frame or the release log holds %q", sec)
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
