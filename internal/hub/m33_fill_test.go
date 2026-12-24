package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/vault"
	"github.com/kinginu/mado/internal/vault/vaulttest"
)

// The vault-fill track's hub side (DESIGN §36.24): the tools for Claude Code chats too,
// only with the browser switch; the probe on the card; one approval per sign-in, the
// later pages under the worker's window; a closed window asks again.

// codedErr is a filler refusal with its reason code.
type codedErr string

func (c codedErr) Error() string    { return "filler: " + string(c) }
func (c codedErr) FillCode() string { return string(c) }

// scriptFiller answers TopURL with url and Fill with code (ok = nil).
type scriptFiller struct {
	mu    sync.Mutex
	url   string
	code  string
	fills int
}

func (f *scriptFiller) TopURL(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.url, nil
}

func (f *scriptFiller) Fill(_ context.Context, c *vault.Credential) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fills++
	if f.code == "" || f.code == proto.VaultOK {
		return nil
	}
	return codedErr(f.code)
}

// fillWorker is a worker with the vault and browser capabilities: the real broker over
// a fake bw and a scripted filler, and scripted answers to the filler's browser actions.
type fillWorker struct {
	c      *websocket.Conn
	b      *vault.Broker
	filler *scriptFiller
	wmu    sync.Mutex
	mu     sync.Mutex
	probe  func() (string, proto.FillReport)
	step   func() (string, proto.FillReport)
	seen   []proto.Frame
}

func (w *fillWorker) send(f proto.Frame) {
	b, _ := proto.Encode(f)
	w.wmu.Lock()
	defer w.wmu.Unlock()
	_ = w.c.Write(context.Background(), websocket.MessageText, b)
}

func (w *fillWorker) actions(kind string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, f := range w.seen {
		if a, ok := f.(*proto.BrowserAction); ok && a.Action == kind {
			n++
		}
	}
	return n
}

func newFillWorker(t *testing.T, x *chatHub, user string) *fillWorker {
	t.Helper()
	dir := t.TempDir()
	fx := &vaulttest.Fixture{Email: "agent@example.org", ClientID: "user.agent", ClientSecret: vClient, Password: vMaster,
		Items: []map[string]any{vaulttest.LoginItem(vItem, "Example (agent)", vColl, vUsername, vPassword, vSeed,
			vaulttest.URI("https://example.com/login", nil))},
		TOTP: map[string]string{vItem: vTOTP}}
	bin, env := vaulttest.Install(t, dir, fx)
	file := filepath.Join(dir, "vault.toml")
	body := "[[account]]\nname = \"agent\"\nuser = \"" + user + "\"\nclient_id = \"user.agent\"\nclient_secret = \"" + vClient +
		"\"\nmaster_password = \"" + vMaster + "\"\ncollection_id = \"" + vColl + "\"\n"
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := vault.New(vault.Options{File: file, Dir: filepath.Join(dir, "data"), Bin: bin, Env: env, Fillers: &vault.Registry{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Check(context.Background(), &bytes.Buffer{}, ""); err != nil {
		t.Fatal(err)
	}
	code, _ := x.store.CreateEnrollCode("vm", time.Minute)
	tok, _ := x.store.Enroll("vm", code)
	c, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(x.srv.URL, "http")+"/ws/worker",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + tok}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	w := &fillWorker{c: c, b: b, filler: &scriptFiller{url: "https://example.com/login"},
		probe: func() (string, proto.FillReport) {
			return proto.VaultOK, proto.FillReport{Step: "login", Kinds: []string{"username", "password"}, Frame: "top", Title: "Sign in"}
		},
		step: func() (string, proto.FillReport) { return proto.VaultWindowClosed, proto.FillReport{} }}
	go func() {
		for {
			_, raw, err := c.Read(context.Background())
			if err != nil {
				return
			}
			f, err := proto.Decode(raw)
			if err != nil {
				continue
			}
			w.mu.Lock()
			w.seen = append(w.seen, f)
			w.mu.Unlock()
			go func() {
				if a, ok := f.(*proto.BrowserAction); ok {
					var code string
					var rep proto.FillReport
					if a.Action == proto.VaultActionProbe {
						code, rep = w.probe()
					} else {
						code, rep = w.step()
					}
					data, _ := json.Marshal(rep)
					w.send(&proto.BrowserResult{RequestID: a.RequestID, OK: code == proto.VaultOK || code == proto.VaultNextStep, Code: code, Data: data})
					return
				}
				if res := b.Handle(context.Background(), f); res != nil {
					w.send(res)
				}
			}()
		}
	}()
	w.send(&proto.Hello{Machine: "vm", Capabilities: []string{proto.CapVault, proto.CapBrowser}, Projects: []string{}})
	w.send(&proto.BrowserStatus{Users: []proto.BrowserUser{{User: user, State: proto.BrowserRunning, BrowserSessionID: "bs-1"}}})
	b.Fillers().Set(user, w.filler)
	w.send(&proto.VaultStatus{Users: b.Users()})
	waitFor(t, func() bool {
		tg, bt := x.h.vaultTargetFor("local"), x.h.browserTargetFor("local")
		return tg != nil && tg.filler && bt != nil && bt.bsid == "bs-1"
	})
	return w
}

func cardFields(p apView) map[string]string {
	m := map[string]string{}
	for _, f := range p.Detail.Fields {
		m[f.Key] = f.Value
	}
	return m
}

func TestVaultToolsNeedTheBrowserSwitch(t *testing.T) {
	x := newChatHub(t)
	newFillWorker(t, x, "local")
	sid := x.newChat(t, "glm-5.3", "")
	if x.h.vaultTools(&Session{ID: sid, OwnerSub: "local"}) != nil {
		t.Fatal("offered without the browser switch")
	}
	x.store.SetSessionBrowser(sid, SessionBrowser{On: true})
	if x.h.vaultTools(&Session{ID: sid, OwnerSub: "local"}) == nil {
		t.Fatal("not offered with the switch and a filler")
	}
	var vp *toolProvider
	for _, p := range toolProviders() {
		if p.name == "vault" {
			vp = &p
		}
	}
	if vp == nil || !vp.applies(toolCtx{Kind: tkClaudeChat}) || !vp.applies(toolCtx{Kind: tkChat}) || vp.applies(toolCtx{Kind: tkCode}) ||
		vp.applies(toolCtx{Kind: tkConcierge}) {
		t.Fatalf("provider kinds %+v", vp)
	}
}

func TestVaultOneCardPerMultiStepSignIn(t *testing.T) {
	x := newChatHub(t)
	w := newFillWorker(t, x, "local")
	w.filler.code = proto.VaultNextStep
	w.probe = func() (string, proto.FillReport) {
		return proto.VaultOK, proto.FillReport{Step: "username", Kinds: []string{"username"}, Frame: "top", Title: "Sign in\x07 to Example"}
	}
	x.script(
		toolStream("m1", "t1", toolname.SiteLogin, map[string]any{"ref": vItem}), chatStream("m2", "Waiting for your approval."),
		toolStream("m3", "t2", toolname.SiteLogin, map[string]any{"ref": vItem}), chatStream("m4", "Password filled."))
	sid := x.newChat(t, "glm-5.3", "")
	x.store.SetSessionBrowser(sid, SessionBrowser{On: true})
	x.send(t, sid, "sign in to example.com")
	ps := x.pending(t)
	if len(ps) != 1 {
		t.Fatalf("pending %+v", ps)
	}
	f := cardFields(ps[0])
	if f["Page"] != "Sign in  to Example" || !strings.HasPrefix(f["Fills now"], "the username (the password goes in on the next page") ||
		f["Typed into"] != "https://example.com" || f["Form"] != "" || !strings.Contains(ps[0].Detail.Text, "next pages of this sign-in") {
		t.Fatalf("card %v %q", f, ps[0].Detail.Text)
	}
	// The password page: the model's next site_login (in the approval's turn) goes
	// through the window, without a card.
	w.step = func() (string, proto.FillReport) {
		return proto.VaultOK, proto.FillReport{Step: "password", Kinds: []string{"password"}, Frame: "top", Window: true, Steps: 2}
	}
	x.do(t, "POST", "/api/approvals/"+ps[0].ID, map[string]any{"decision": "approve"}, nil)
	a := waitRelease(t, x, ps[0].ID, apDone, apFailed)
	if a.State != apDone || !strings.Contains(a.Outcome, `Filled the username of the login "Example (agent)" into the page on https://example.com`) ||
		!strings.Contains(a.Outcome, "call site_login with the same ref again") {
		t.Fatalf("outcome %s %s", a.State, a.Outcome)
	}
	if rs := x.store.vaultReleases("local"); len(rs) != 1 || rs[0].Code != proto.VaultNextStep {
		t.Fatalf("release %+v", rs)
	}
	x.waitRequests(t, 4)
	x.h.runner.Wait(sid)
	if u := lastUserText(x.llm.req(3)); !strings.Contains(u, "Filled the password of the login") || !strings.Contains(u, "no new card") {
		t.Fatalf("step result: %s", u)
	}
	if n := len(x.pending(t)); n != 0 || w.actions(proto.VaultActionStep) != 1 || w.filler.fills != 1 {
		t.Fatalf("pending %d, steps %d, fills %d", n, w.actions(proto.VaultActionStep), w.filler.fills)
	}
	if rs := x.store.vaultReleases("local"); len(rs) != 1 {
		t.Fatalf("a step counted as a release: %+v", rs)
	}
	rows, _ := x.store.AuditFor("local", 50)
	if !slices.ContainsFunc(rows, func(r AuditRow) bool { return r.Action == "vault_step" && strings.Contains(r.Detail, a.ID) }) {
		t.Fatal("no vault_step audit row")
	}
	x.noVaultSecrets(t)
}

func TestVaultClosedWindowAsksAgain(t *testing.T) {
	x := newChatHub(t)
	w := newFillWorker(t, x, "local")
	x.script(
		toolStream("m1", "t1", toolname.SiteLogin, map[string]any{"ref": vItem}), chatStream("m2", "Waiting."),
		toolStream("m3", "t2", toolname.SiteLogin, map[string]any{"ref": vItem}), chatStream("m4", "Waiting again."))
	sid := x.newChat(t, "glm-5.3", "")
	x.store.SetSessionBrowser(sid, SessionBrowser{On: true})
	x.send(t, sid, "sign in")
	ps := x.pending(t)
	x.do(t, "POST", "/api/approvals/"+ps[0].ID, map[string]any{"decision": "approve"}, nil)
	waitRelease(t, x, ps[0].ID, apDone)
	// The model's next site_login (in the approval's turn) meets a window the worker
	// closed (time, steps, navigation): a new card.
	x.waitRequests(t, 4)
	x.h.runner.Wait(sid)
	ps = x.pending(t)
	if len(ps) != 1 || w.actions(proto.VaultActionStep) != 1 {
		t.Fatalf("pending %+v, steps %d", ps, w.actions(proto.VaultActionStep))
	}
	if _, open := x.h.vaultWindow(sid, vItem); open {
		t.Fatal("the hub still believes in the window")
	}
}

func TestVaultProbeRefusesBeforeTheCard(t *testing.T) {
	x := newChatHub(t)
	w := newFillWorker(t, x, "local")
	sid := x.newChat(t, "glm-5.3", "")
	x.store.SetSessionBrowser(sid, SessionBrowser{On: true})
	vt := x.h.vaultTools(&Session{ID: sid, OwnerSub: "local"})
	in := json.RawMessage(`{"ref":"` + vItem + `"}`)
	for _, code := range []string{proto.VaultSignupForm, proto.VaultPasskeyOnly, proto.VaultNoFields, proto.VaultClosedShadow, proto.VaultFrameOrigin} {
		w.probe = func() (string, proto.FillReport) { return code, proto.FillReport{Step: "none"} }
		res, err := vt.Run(context.Background(), toolname.SiteLogin, in)
		if err == nil || res.Approval != nil || !strings.Contains(err.Error(), code) {
			t.Fatalf("%s: %+v %v", code, res, err)
		}
	}
	// A matching login framed in a page of another site: the prepare says mismatch,
	// the probe names the phishing shape.
	w.filler.url = "https://evil.example/frame"
	w.probe = func() (string, proto.FillReport) { return proto.VaultFramedLogin, proto.FillReport{} }
	if _, err := vt.Run(context.Background(), toolname.SiteLogin, in); err == nil || !strings.Contains(err.Error(), proto.VaultFramedLogin) {
		t.Fatalf("framed: %v", err)
	}
	// A login in a same-site frame gets a card that says so.
	w.filler.url = "https://example.com/login"
	w.probe = func() (string, proto.FillReport) {
		return proto.VaultOK, proto.FillReport{Step: "login", Kinds: []string{"username", "password"}, Frame: "cross_origin",
			FrameOrigin: "https://auth.example.com", Title: "Example"}
	}
	res, err := vt.Run(context.Background(), toolname.SiteLogin, in)
	if err != nil || res.Approval == nil {
		t.Fatal(err)
	}
	f := map[string]string{}
	for _, fl := range res.Approval.Detail.Fields {
		f[fl.Key] = fl.Value
	}
	if f["Form"] != "inside a frame from https://auth.example.com" || f["Fills now"] != "the username and the password" ||
		!strings.Contains(res.Approval.Detail.Text, "inside a frame") {
		t.Fatalf("card %v", f)
	}
	if w.filler.fills != 0 {
		t.Fatal("a probe filled")
	}
}

// site_login appears in a live Claude Code chat once the browser's filler does: the
// worker's vault_status changes and the chat gets its new tool list.
func TestVaultToolsFollowTheFillerInClaudeChat(t *testing.T) {
	x := newM31(t, []string{proto.CapHubTools, proto.CapChat, proto.CapVault, proto.CapBrowser})
	x.fw.send(&proto.VaultStatus{Users: []proto.VaultUser{{User: "local", Filler: false}}})
	id, st := x.createChat(t, map[string]any{"kind": "claude_chat", "profile": "r", "browser": map[string]any{"on": true}})
	if strings.Contains(names(st.ToolDefs), toolname.SiteLogin) {
		t.Fatal("site_login offered without a filler")
	}
	x.fw.send(&proto.VaultStatus{Users: []proto.VaultUser{{User: "local", Filler: true}}})
	deadline := time.After(5 * time.Second)
	for {
		select {
		case f := <-x.fw.ch:
			if tf, ok := f.(*proto.SessionTools); ok && tf.SessionID == id && strings.Contains(names(tf.Tools), toolname.SiteLogin) {
				return
			}
		case <-deadline:
			t.Fatal("no session_tools with site_login after the filler appeared")
		}
	}
}
