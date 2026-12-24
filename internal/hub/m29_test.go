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

// M29a: the credential broker, hub side, against the real broker with a fake bw and
// a fake browser (DESIGN §32).

func TestMain(m *testing.M) {
	vaulttest.MaybeMain()
	os.Exit(m.Run())
}

const (
	vColl     = "33333333-3333-4333-8333-333333333333"
	vItem     = "aaaaaaaa-0000-4000-8000-000000000001"
	vItemB    = "aaaaaaaa-0000-4000-8000-000000000002"
	vPassword = "Pa55-correct-horse-A"
	vUsername = "alice.agent@example.org"
	vSeed     = "otpauth://totp/x?secret=JBSWY3DPEHPK3PXP"
	vTOTP     = "492039"
	vMaster   = "master-Secret-77"
	vClient   = "client-Secret-99"
)

var vSecrets = []string{vPassword, vUsername, vSeed, vTOTP, vMaster, vClient, vaulttest.NoteText, vaulttest.FieldValue}

type vFiller struct {
	mu   sync.Mutex
	url  string
	next string // TopURL answers this after the first call when set
	n    int
	got  []string
}

func (f *vFiller) TopURL(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	if f.next != "" && f.n > 1 {
		return f.next, nil
	}
	return f.url, nil
}

func (f *vFiller) Fill(_ context.Context, c *vault.Credential) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, string(c.Username)+"|"+string(c.Password)+"|"+string(c.TOTP))
	return nil
}

func (f *vFiller) set(url, next string) {
	f.mu.Lock()
	f.url, f.next, f.n = url, next, 0
	f.mu.Unlock()
}

func (f *vFiller) fills() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.got...)
}

// vaultWorker is a worker connection that answers vault frames with a real Broker,
// as the daemon does.
type vaultWorker struct {
	t      *testing.T
	c      *websocket.Conn
	b      *vault.Broker
	filler *vFiller
	wmu    sync.Mutex
	mu     sync.Mutex
	seen   []string // frame types received
}

func (w *vaultWorker) send(f proto.Frame) {
	b, _ := proto.Encode(f)
	w.wmu.Lock()
	defer w.wmu.Unlock()
	_ = w.c.Write(context.Background(), websocket.MessageText, b)
}

func (w *vaultWorker) got(t string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, s := range w.seen {
		if s == t {
			n++
		}
	}
	return n
}

func newVaultWorker(t *testing.T, x *chatHub, user string) *vaultWorker {
	t.Helper()
	dir := t.TempDir()
	fx := &vaulttest.Fixture{Email: "agent@example.org", ClientID: "user.agent", ClientSecret: vClient, Password: vMaster,
		Items: []map[string]any{
			vaulttest.LoginItem(vItem, "Example (agent)", vColl, vUsername, vPassword, vSeed, vaulttest.URI("https://example.com/login", nil)),
			vaulttest.LoginItem(vItemB, "Shop", vColl, "shopper", "shop-pw-B", "", vaulttest.URI("https://shop.example.net", nil)),
		},
		TOTP: map[string]string{vItem: vTOTP}}
	bin, env := vaulttest.Install(t, dir, fx)
	file := filepath.Join(dir, "vault.toml")
	body := `[[account]]
name = "agent"
user = "` + user + `"
client_id = "user.agent"
client_secret = "` + vClient + `"
master_password = "` + vMaster + `"
collection_id = "` + vColl + `"
`
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	filler := &vFiller{url: "https://example.com/login"}
	b, err := vault.New(vault.Options{File: file, Dir: filepath.Join(dir, "data"), Bin: bin, Env: env, Fillers: &vault.Registry{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Check(context.Background(), &bytes.Buffer{}, ""); err != nil { // the owner's first `mado vault check`
		t.Fatal(err)
	}
	code, _ := x.store.CreateEnrollCode("vm", time.Minute)
	tok, _ := x.store.Enroll("vm", code)
	wsURL := "ws" + strings.TrimPrefix(x.srv.URL, "http") + "/ws/worker"
	c, _, err := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + tok}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	w := &vaultWorker{t: t, c: c, b: b, filler: filler}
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
			w.seen = append(w.seen, proto.HeaderOf(f).T)
			w.mu.Unlock()
			go func() {
				if res := b.Handle(context.Background(), f); res != nil {
					w.send(res)
				}
			}()
		}
	}()
	w.send(&proto.Hello{Machine: "vm", Capabilities: []string{proto.CapVault}, Projects: []string{}})
	b.Fillers().OnChange(func() { w.send(&proto.VaultStatus{Users: b.Users()}) })
	w.send(&proto.VaultStatus{Users: b.Users()})
	waitFor(t, func() bool {
		x.h.mu.Lock()
		defer x.h.mu.Unlock()
		for _, wc := range x.h.workers {
			if len(wc.vaultUsers) > 0 {
				return true
			}
		}
		return false
	})
	return w
}

func (w *vaultWorker) attach(user string) { w.b.Fillers().Set(user, w.filler) }

// waitRelease waits for a request's final state; a release runs several bw calls,
// each a fresh process (slow under -race).
func waitRelease(t *testing.T, x *chatHub, id string, states ...string) *toolApproval {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		a, _ := x.store.ToolApproval(id)
		if a != nil && slices.Contains(states, a.State) {
			return a
		}
		if time.Now().After(deadline) {
			t.Fatalf("request %s did not reach %v: %+v", id, states, a)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func toolNames(req map[string]any) []string {
	var out []string
	ts, _ := req["tools"].([]any)
	for _, t := range ts {
		if m, ok := t.(map[string]any); ok {
			out = append(out, m["name"].(string))
		}
	}
	return out
}

func (x *chatHub) noVaultSecrets(t *testing.T) {
	t.Helper()
	x.store.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	db, _ := os.ReadFile(filepath.Join(x.dir, "hub.db"))
	if !bytes.Contains(db, []byte(vItem)) {
		t.Fatal("the database file holds no release record; the secret scan would prove nothing")
	}
	for _, f := range []string{"hub.db", "hub.db-wal"} {
		b, _ := os.ReadFile(filepath.Join(x.dir, f))
		for _, s := range vSecrets {
			if bytes.Contains(b, []byte(s)) {
				t.Errorf("%s contains %q", f, s)
			}
		}
	}
	for i := 0; i < x.llm.count(); i++ {
		b, _ := json.Marshal(x.llm.req(i))
		for _, s := range vSecrets {
			if bytes.Contains(b, []byte(s)) {
				t.Errorf("model request %d contains %q", i, s)
			}
		}
	}
}

func TestVaultToolsOnlyWithABrowser(t *testing.T) {
	x := newChatHub(t)
	sid := x.newChat(t, "glm-5.3", "")
	x.store.SetSessionBrowser(sid, SessionBrowser{On: true}) // the tools need the browser switch (DESIGN §36.24)
	x.send(t, sid, "hello")
	if n := toolNames(x.llm.req(0)); slices.Contains(n, toolname.SiteLogin) || slices.Contains(n, toolname.SiteLogins) {
		t.Fatalf("vault tools without a vault worker: %v", n)
	}
	w := newVaultWorker(t, x, "local@localhost") // matched by the e-mail the hub knows
	x.send(t, sid, "hello again")
	if n := toolNames(x.llm.req(1)); slices.Contains(n, toolname.SiteLogin) {
		t.Fatalf("vault tools without a browser: %v", n)
	}
	w.attach("local@localhost")
	waitFor(t, func() bool { tg := x.h.vaultTargetFor("local"); return tg != nil && tg.filler })
	x.send(t, sid, "and now")
	if n := toolNames(x.llm.req(2)); !slices.Contains(n, toolname.SiteLogin) || !slices.Contains(n, toolname.SiteLogins) {
		t.Fatalf("vault tools missing with a browser: %v", n)
	}
	// Another user, with no account on the worker, never gets them.
	x.store.UpsertUser(User{Sub: "bob", Email: "bob@example.org"})
	if x.h.vaultTargetFor("bob") != nil || x.h.vaultTools(&Session{ID: "s", OwnerSub: "bob"}) != nil {
		t.Fatal("bob reaches local's agent account")
	}
	// The concierge does not get them either.
	if x.h.vaultTools(&Session{ID: "s", OwnerSub: "local", Concierge: true}) != nil {
		t.Fatal("concierge got vault tools")
	}
	off := false
	x.h.cfg.Vault.Enabled = &off
	if x.h.vaultTools(&Session{ID: "s", OwnerSub: "local"}) != nil {
		t.Fatal("[vault] enabled = false ignored")
	}
}

func TestVaultSignInEndToEnd(t *testing.T) {
	x := newChatHub(t)
	w := newVaultWorker(t, x, "local")
	w.attach("local")
	waitFor(t, func() bool { tg := x.h.vaultTargetFor("local"); return tg != nil && tg.filler })
	x.script(
		toolStream("m1", "t1", toolname.SiteLogins, map[string]any{"origin": "https://www.example.com"}),
		toolStream("m2", "t2", toolname.SiteLogin, map[string]any{"ref": vItem}),
		chatStream("m3", "Waiting for your approval."),
		chatStream("m4", "Signed in."))
	sid := x.newChat(t, "glm-5.3", "")
	x.store.SetSessionBrowser(sid, SessionBrowser{On: true}) // the tools need the browser switch (DESIGN §36.24)
	x.send(t, sid, "sign in to example.com")
	x.waitRequests(t, 3)
	listing := lastUserText(x.llm.req(1))
	if !strings.Contains(listing, vItem) || !strings.Contains(listing, "Example (agent)") || !strings.Contains(listing, `\"has_totp\":true`) ||
		strings.Contains(listing, "Shop") || strings.Contains(listing, "username") {
		t.Fatalf("listing for the model: %s", listing)
	}
	if u := lastUserText(x.llm.req(2)); !strings.Contains(u, "This action has NOT run") {
		t.Fatalf("not told to wait: %s", u)
	}
	ps := x.pending(t)
	if len(ps) != 1 || ps[0].Tool != toolname.SiteLogin || ps[0].Risk != "credential" || strings.Join(ps[0].Scopes, ",") != "once" ||
		ps[0].Title != "Sign in to example.com with Example (agent)" {
		t.Fatalf("card %+v", ps)
	}
	fields := map[string]string{}
	for _, f := range ps[0].Detail.Fields {
		fields[f.Key] = f.Value
	}
	if fields["Username"] != "a•••@•••.org" || fields["Typed into"] != "https://example.com" || fields["Browser on"] != "vm" ||
		!strings.HasPrefix(fields["One-time code"], "yes") {
		t.Fatalf("card fields %v", fields)
	}
	if left := time.Until(time.UnixMilli(ps[0].ExpiresAt)); left > 5*time.Minute || left < 4*time.Minute {
		t.Errorf("card expires in %s", left)
	}
	if w.got(proto.TVaultFill) != 0 || len(w.filler.fills()) != 0 {
		t.Fatal("filled before the approval")
	}
	// Grants are refused for credentials.
	if st := x.do(t, "POST", "/api/approvals/"+ps[0].ID, map[string]any{"decision": "approve", "scope": "session"}, nil); st != 400 {
		t.Fatalf("session grant for a credential: %d", st)
	}
	if st := x.do(t, "POST", "/api/approvals/"+ps[0].ID, map[string]any{"decision": "approve"}, nil); st != 200 {
		t.Fatalf("approve %d", st)
	}
	a := waitRelease(t, x, ps[0].ID, apDone, apFailed)
	if a.State != apDone || !strings.Contains(a.Outcome, `Filled the login "Example (agent)" into the page on https://example.com`) {
		t.Fatalf("outcome %s: %s", a.State, a.Outcome)
	}
	if got := w.filler.fills(); len(got) != 1 || got[0] != vUsername+"|"+vPassword+"|"+vTOTP {
		t.Fatalf("fills %v", got)
	}
	x.waitRequests(t, 4)
	x.h.runner.Wait(sid)
	if notes := noteEvents(t, x, sid, "approval"); len(notes) != 1 || !strings.Contains(notes[0], "Filled the login") {
		t.Fatalf("notes %v", notes)
	}
	rs := x.store.vaultReleases("local")
	if len(rs) != 1 || rs[0].Code != proto.VaultOK || rs[0].Ref != vItem || rs[0].Origin != "https://example.com" || rs[0].DecidedBy != "owner" ||
		rs[0].ApprovalID != a.ID || rs[0].FinishedAt == 0 {
		t.Fatalf("release record %+v", rs)
	}
	rows, _ := x.store.AuditFor("local", 50)
	var acts []string
	for _, r := range rows {
		acts = append(acts, r.Action)
	}
	if !slices.Contains(acts, "vault_release") || !slices.Contains(acts, "approval_approve") {
		t.Errorf("audit %v", acts)
	}
	// The same approval cannot release twice, whatever its state.
	if code := x.h.sendVaultFill(context.Background(), a.ID); code != proto.VaultNotApproved {
		t.Fatalf("second send: %s", code)
	}
	x.store.db.Exec(`UPDATE tool_approvals SET state=? WHERE id=?`, apRunning, a.ID)
	if code := x.h.sendVaultFill(context.Background(), a.ID); code != proto.VaultReplay {
		t.Fatalf("second send of a running request: %s", code)
	}
	// Even a hub that skipped its own check meets the worker's replay rule.
	res := w.b.Handle(context.Background(), &proto.VaultFill{RequestID: a.ID, User: "local", Ref: vItem, Origin: "https://example.com"})
	if res.Code != proto.VaultReplay || w.got(proto.TVaultFill) != 1 {
		t.Fatalf("worker replay: %+v, fills sent %d", res, w.got(proto.TVaultFill))
	}
	// The worker's own log witnessed the release and the refused replay.
	es, _ := w.b.ReleaseLog()
	var outs []string
	for _, e := range es {
		if e.RequestID == a.ID {
			outs = append(outs, e.Outcome)
		}
	}
	if strings.Join(outs, ",") != "started,ok,replay" {
		t.Errorf("worker log for the approval: %v", outs)
	}
	x.noVaultSecrets(t)
}

func TestVaultFillNeedsAnApprovedRequest(t *testing.T) {
	x := newChatHub(t)
	x.h.cfg.Chat.Tools.DemoApproval.Enabled = true
	w := newVaultWorker(t, x, "local")
	w.attach("local")
	waitFor(t, func() bool { tg := x.h.vaultTargetFor("local"); return tg != nil && tg.filler })
	x.script(
		toolStream("m1", "t1", toolname.SiteLogin, map[string]any{"ref": vItem}), chatStream("m2", "Waiting."),
		toolStream("m3", "t2", toolname.SiteLogin, map[string]any{"ref": vItemB}), chatStream("m4", "Waiting."),
		toolStream("m5", "t3", toolname.DemoApproval, map[string]any{"text": "x"}), chatStream("m6", "Waiting."))
	sid := x.newChat(t, "glm-5.3", "")
	x.store.SetSessionBrowser(sid, SessionBrowser{On: true}) // the tools need the browser switch (DESIGN §36.24)
	w.filler.set("https://example.com/login", "")
	x.send(t, sid, "one")
	w.filler.set("https://shop.example.net/", "")
	x.send(t, sid, "two")
	x.send(t, sid, "three")
	ps := x.pending(t)
	if len(ps) != 3 {
		t.Fatalf("pending %+v", ps)
	}
	byTool := map[string][]apView{}
	for _, p := range ps {
		byTool[p.Tool] = append(byTool[p.Tool], p)
	}
	pending := byTool[toolname.SiteLogin][0].ID
	other := byTool[toolname.SiteLogin][1].ID
	demo := byTool[toolname.DemoApproval][0].ID
	// Pending, unknown, another tool's approved request: refused before anything is sent.
	if st := x.do(t, "POST", "/api/approvals/"+demo, map[string]any{"decision": "approve"}, nil); st != 200 {
		t.Fatal(st)
	}
	waitRelease(t, x, demo, apDone)
	for _, id := range []string{pending, proto.NewID(), demo} {
		if code := x.h.sendVaultFill(context.Background(), id); code != proto.VaultNotApproved {
			t.Fatalf("%s: %s", id, code)
		}
	}
	// Rejected and expired.
	if st := x.do(t, "POST", "/api/approvals/"+other, map[string]any{"decision": "reject"}, nil); st != 200 {
		t.Fatal(st)
	}
	if code := x.h.sendVaultFill(context.Background(), other); code != proto.VaultNotApproved {
		t.Fatalf("rejected: %s", code)
	}
	x.store.db.Exec(`UPDATE tool_approvals SET expires_at=? WHERE id=?`, nowMS()-1, pending)
	if st := x.do(t, "POST", "/api/approvals/"+pending, map[string]any{"decision": "approve"}, nil); st != 409 {
		t.Fatalf("approving an expired request: %d", st)
	}
	if code := x.h.sendVaultFill(context.Background(), pending); code != proto.VaultNotApproved {
		t.Fatalf("expired: %s", code)
	}
	// Approved long ago (a stale running row): refused too.
	x.store.db.Exec(`UPDATE tool_approvals SET state=?, scope='once', decided_by='owner', decided_at=?, expires_at=? WHERE id=?`,
		apRunning, nowMS()-10*60_000, nowMS()+60_000, pending)
	if code := x.h.sendVaultFill(context.Background(), pending); code != proto.VaultNotApproved {
		t.Fatalf("stale: %s", code)
	}
	// Approved under a grant (impossible through the routes): refused.
	x.store.db.Exec(`UPDATE tool_approvals SET decided_by='grant:x', decided_at=? WHERE id=?`, nowMS(), pending)
	if code := x.h.sendVaultFill(context.Background(), pending); code != proto.VaultNotApproved {
		t.Fatalf("grant: %s", code)
	}
	time.Sleep(100 * time.Millisecond)
	if n := w.got(proto.TVaultFill); n != 0 {
		t.Fatalf("%d vault_fill frames sent without an approval", n)
	}
	if len(w.filler.fills()) != 0 {
		t.Fatal("filled")
	}
	x.noVaultSecrets(t)
}

func TestVaultNavigationAndMismatch(t *testing.T) {
	x := newChatHub(t)
	w := newVaultWorker(t, x, "local")
	w.attach("local")
	waitFor(t, func() bool { tg := x.h.vaultTargetFor("local"); return tg != nil && tg.filler })
	x.script(
		toolStream("m1", "t1", toolname.SiteLogin, map[string]any{"ref": vItem}), chatStream("m2", "That page is not example.com."),
		toolStream("m3", "t2", toolname.SiteLogin, map[string]any{"ref": vItem}), chatStream("m4", "Waiting."),
		chatStream("m5", "The page moved."))
	sid := x.newChat(t, "glm-5.3", "")
	x.store.SetSessionBrowser(sid, SessionBrowser{On: true}) // the tools need the browser switch (DESIGN §36.24)
	// The page is elsewhere: no card at all.
	w.filler.set("https://examp1e.com/login", "")
	x.send(t, sid, "one")
	if u := lastUserText(x.llm.req(1)); !strings.Contains(u, "origin_mismatch") || !strings.Contains(u, "https://examp1e.com") {
		t.Fatalf("mismatch result: %s", u)
	}
	if len(x.pending(t)) != 0 {
		t.Fatal("a card for a mismatching page")
	}
	// The page moves after the card was made.
	w.filler.set("https://example.com/login", "")
	x.send(t, sid, "two")
	ps := x.pending(t)
	if len(ps) != 1 {
		t.Fatalf("pending %+v", ps)
	}
	w.filler.set("https://evil.example/phish", "")
	x.do(t, "POST", "/api/approvals/"+ps[0].ID, map[string]any{"decision": "approve"}, nil)
	a := waitRelease(t, x, ps[0].ID, apDone, apFailed)
	if a.State != apFailed || !strings.Contains(a.Outcome, "navigated") {
		t.Fatalf("outcome %s %s", a.State, a.Outcome)
	}
	if len(w.filler.fills()) != 0 {
		t.Fatal("filled a moved page")
	}
	rs := x.store.vaultReleases("local")
	if len(rs) != 1 || rs[0].Code != proto.VaultNavigated {
		t.Fatalf("release record %+v", rs)
	}
	x.waitRequests(t, 5)
	x.h.runner.Wait(sid)
	if notes := noteEvents(t, x, sid, "approval"); len(notes) != 1 || !strings.Contains(notes[0], "navigated") {
		t.Fatalf("notes %v", notes)
	}
	x.noVaultSecrets(t)
}

func TestVaultRateLimitAndOffline(t *testing.T) {
	x := newChatHub(t)
	x.h.cfg.Vault.ReleasesPerHour = 1
	w := newVaultWorker(t, x, "local")
	w.attach("local")
	waitFor(t, func() bool { tg := x.h.vaultTargetFor("local"); return tg != nil && tg.filler })
	x.script(
		toolStream("m1", "t1", toolname.SiteLogin, map[string]any{"ref": vItem}), chatStream("m2", "Waiting."),
		chatStream("m3", "Done."),
		toolStream("m4", "t2", toolname.SiteLogin, map[string]any{"ref": vItem}), chatStream("m5", "Limited."))
	sid := x.newChat(t, "glm-5.3", "")
	x.store.SetSessionBrowser(sid, SessionBrowser{On: true}) // the tools need the browser switch (DESIGN §36.24)
	x.send(t, sid, "one")
	ps := x.pending(t)
	x.do(t, "POST", "/api/approvals/"+ps[0].ID, map[string]any{"decision": "approve"}, nil)
	waitRelease(t, x, ps[0].ID, apDone)
	x.waitRequests(t, 3)
	x.h.runner.Wait(sid)
	x.send(t, sid, "again")
	if u := lastUserText(x.llm.req(4)); !strings.Contains(u, "rate_limited") {
		t.Fatalf("second sign-in: %s", u)
	}
	// The worker goes away between approval and fill.
	x.h.cfg.Vault.ReleasesPerHour = 10
	x.script(toolStream("m6", "t3", toolname.SiteLogin, map[string]any{"ref": vItem}), chatStream("m7", "Waiting."), chatStream("m8", "Offline."))
	x.send(t, sid, "third")
	var id string
	for _, p := range x.pending(t) {
		id = p.ID
	}
	w.c.CloseNow()
	waitFor(t, func() bool { return x.h.vaultTargetFor("local") == nil })
	x.do(t, "POST", "/api/approvals/"+id, map[string]any{"decision": "approve"}, nil)
	a := waitRelease(t, x, id, apDone, apFailed)
	if a.State != apFailed || !strings.Contains(a.Outcome, proto.VaultOffline) {
		t.Fatalf("offline: %s %s", a.State, a.Outcome)
	}
}

func TestVaultResultFromAnotherMachineIsIgnored(t *testing.T) {
	x := newChatHub(t)
	ch := make(chan *proto.VaultResult, 1)
	x.h.vaultMu.Lock()
	x.h.vaultWaits = map[string]vaultWaiter{"r1": {machineID: "m-a", ch: ch}}
	x.h.vaultMu.Unlock()
	x.h.onVaultResult(&workerConn{machineID: "m-b"}, &proto.VaultResult{RequestID: "r1", OK: true, Code: proto.VaultOK})
	select {
	case <-ch:
		t.Fatal("accepted a result from another machine")
	default:
	}
	// vault_status from a worker without the capability is ignored.
	wc := &workerConn{machineID: "m-c"}
	x.h.onVaultStatus(wc, &proto.VaultStatus{Users: []proto.VaultUser{{User: "local", Filler: true}}})
	if wc.vaultUsers != nil {
		t.Fatal("vault users without the capability")
	}
	if !strings.Contains(string(errVault("nonsense", "")), proto.VaultInternal) {
		t.Fatal("an unknown code is not mapped to internal")
	}
}
