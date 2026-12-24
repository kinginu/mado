package fill_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser/fill"
	"github.com/kinginu/mado/internal/browser/fill/filltest"
	"github.com/kinginu/mado/internal/browser/testsite"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/vault"
)

func (r *rig) busyFlips() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return fmt.Sprint(r.busy)
}

func TestFillTwoStepLoginOneApproval(t *testing.T) {
	r := newRig(t, false)
	before := len(site.Site.Logins())
	r.tab.Go(t, site.URL+"/login")
	if code := r.fill(cred(site.URL)); code != proto.VaultNextStep {
		t.Fatalf("first step: %s", code)
	}
	if r.value("[name=username]") != testsite.Username {
		t.Fatal("username not filled")
	}
	m, ok := r.f.Marker()
	if !ok || m.PasswordDone || m.Origin != originOf(site.URL) || m.TabID != r.tab.ID || m.Steps != 1 {
		t.Fatalf("marker after the username %+v %v", m, ok)
	}
	r.submit("button[type=submit]")
	rep, code := r.step("chat-1")
	if code != proto.VaultOK || rep.Step != fill.StepPassword || strings.Join(rep.Kinds, ",") != "password" || rep.Frame != fill.FrameTop || !rep.Window {
		t.Fatalf("password step: %s %+v", code, rep)
	}
	if r.value("[name=password]") != testsite.Password {
		t.Fatal("password not filled")
	}
	if open, holds := r.f.Engine().WindowOpen(); !open || holds {
		t.Fatalf("after the password the window stays as the marker, holding nothing: open %v holds %v", open, holds)
	}
	if m, _ := r.f.Marker(); !m.PasswordDone {
		t.Fatalf("marker %+v", m)
	}
	r.submit("button[type=submit]")
	waitLogins(t, site, before+1)
	// A later call finds nothing held: a new approval is needed.
	if _, code := r.step("chat-1"); code != proto.VaultWindowClosed {
		t.Fatalf("step after the login: %s", code)
	}
	if got := r.busyFlips(); got != "[true false true false]" {
		t.Errorf("busy flips %s", got)
	}
}

func TestFillStepNeedsTheSameSessionAndLogin(t *testing.T) {
	r := newRig(t, false)
	r.tab.Go(t, site.URL+"/login")
	if code := r.fill(cred(site.URL)); code != proto.VaultNextStep {
		t.Fatal(code)
	}
	r.submit("button[type=submit]")
	if _, code := r.step("another-chat"); code != proto.VaultWindowClosed {
		t.Fatalf("another chat used the window: %s", code)
	}
	if _, code := r.f.Step(context.Background(), "chat-1", "aaaaaaaa-0000-4000-8000-0000000000ff"); code != proto.VaultWindowClosed {
		t.Fatalf("another login used the window: %s", code)
	}
	if _, code := r.step("chat-1"); code != proto.VaultOK {
		t.Fatalf("the right session: %s", code)
	}
}

func TestFillTOTPThreeSteps(t *testing.T) {
	r := newRig(t, true)
	before := len(site.Site.Logins())
	r.tab.Go(t, site.URL+"/login?totp=1")
	if code := r.fill(withTOTP(cred(site.URL))); code != proto.VaultNextStep {
		t.Fatalf("username: %s", code)
	}
	r.submit("button[type=submit]")
	if _, code := r.step("chat-1"); code != proto.VaultOK {
		t.Fatalf("password: %s", code)
	}
	if open, holds := r.f.Engine().WindowOpen(); !open || !holds {
		t.Fatalf("the window must keep the code's seed: %v %v", open, holds)
	}
	r.submit("button[type=submit]")
	rep, code := r.step("chat-1")
	if code != proto.VaultOK || rep.Step != fill.StepOTP || rep.Steps != 3 {
		t.Fatalf("code step: %s %+v", code, rep)
	}
	if open, holds := r.f.Engine().WindowOpen(); !open || holds {
		t.Fatalf("after the code nothing is held: %v %v", open, holds)
	}
	r.submit("button[type=submit]")
	waitLogins(t, site, before+1)
}

func TestFillControlledForm(t *testing.T) {
	r := newRig(t, true)
	before := len(site.Site.Logins())
	r.tab.Go(t, site.URL+"/login/react")
	if code := r.fill(cred(site.URL)); code != proto.VaultOK {
		t.Fatal(code)
	}
	var state string
	r.tab.Eval(t, `document.getElementById("state").textContent`, &state)
	if want := fmt.Sprintf("%d/%d", len(testsite.Username), len(testsite.Password)); state != want {
		t.Fatalf("the page's state saw %s, want %s", state, want)
	}
	r.submit("button[type=submit]")
	waitLogins(t, site, before+1)
}

// A value set through the instance's own setter is invisible to such a page: the
// test page is strict enough for the test above to prove something.
func TestControlledFormIgnoresInstanceSetter(t *testing.T) {
	r := newRig(t, true)
	r.tab.Go(t, site.URL+"/login/react")
	r.tab.Eval(t, `(function(){var u=document.getElementById("u"); u.value="x@y"; u.dispatchEvent(new Event("input",{bubbles:true})); return true})()`, nil)
	var state string
	r.tab.Eval(t, `document.getElementById("state").textContent`, &state)
	if state != "0/0" {
		t.Fatalf("state %s: the page does not model value tracking", state)
	}
}

func TestFillSegmentedCode(t *testing.T) {
	r := newRig(t, true)
	before := len(site.Site.Logins())
	r.tab.Go(t, site.URL+"/login/otp6")
	if code := r.fill(withTOTP(cred(site.URL))); code != proto.VaultOK {
		t.Fatal(code)
	}
	r.submit("button[type=submit]")
	waitLogins(t, site, before+1)
}

func TestFillCodeNeededWithoutTOTP(t *testing.T) {
	r := newRig(t, true)
	r.tab.Go(t, site.URL+"/login/otp6")
	if code := r.fill(cred(site.URL)); code != proto.VaultCodeNeeded {
		t.Fatal(code)
	}
}

func TestFillRefusesSignupAndChangePassword(t *testing.T) {
	r := newRig(t, true)
	for _, p := range []string{"/signup", "/change-password"} {
		r.tab.Go(t, site.URL+p)
		if code := r.fill(cred(site.URL)); code != proto.VaultSignupForm {
			t.Fatalf("%s: %s", p, code)
		}
		var filled bool
		r.tab.Eval(t, `Array.from(document.querySelectorAll("input")).some(function(e){return e.value!==""})`, &filled)
		if filled {
			t.Fatalf("%s: a field was filled", p)
		}
	}
	if r.f.HasSecrets(r.tab.ID) {
		t.Fatal("secret nodes without a fill")
	}
}

func TestFillPasskeyOnlyAndNothing(t *testing.T) {
	r := newRig(t, true)
	r.tab.Go(t, site.URL+"/passkey")
	if code := r.fill(cred(site.URL)); code != proto.VaultPasskeyOnly {
		t.Fatal(code)
	}
	r.tab.Go(t, site.URL+"/shop")
	if code := r.fill(cred(site.URL)); code != proto.VaultNoFields {
		t.Fatal(code)
	}
	if _, ok := r.f.Marker(); ok {
		t.Fatal("a refused fill opened a window")
	}
}

func TestFillJapaneseForm(t *testing.T) {
	r := newRig(t, true)
	before := len(site.Site.Logins())
	r.tab.Go(t, site.URL+"/ja/login")
	if code := r.fill(cred(site.URL)); code != proto.VaultOK {
		t.Fatal(code)
	}
	r.submit("button[type=submit]")
	waitLogins(t, site, before+1)
}

func TestFillShadowRoots(t *testing.T) {
	r := newRig(t, true)
	before := len(site.Site.Logins())
	r.tab.Go(t, site.URL+"/shadow/open")
	if code := r.fill(cred(site.URL)); code != proto.VaultOK {
		t.Fatal("open shadow root: " + code)
	}
	r.tab.Eval(t, `(function(){document.querySelector("login-box").shadowRoot.querySelector("button").click(); return true})()`, nil)
	r.tab.WaitLoaded(t)
	waitLogins(t, site, before+1)
	r.tab.Go(t, site.URL+"/shadow/closed")
	if code := r.fill(cred(site.URL)); code != proto.VaultClosedShadow {
		t.Fatal("closed shadow root: " + code)
	}
}

func TestFillSameOriginFrame(t *testing.T) {
	r := newRig(t, true)
	before := len(site.Site.Logins())
	r.tab.Go(t, site.URL+"/frame/same-one")
	if code := r.fill(cred(site.URL)); code != proto.VaultOK {
		t.Fatal(code)
	}
	m, _ := r.f.Marker()
	if m.FrameOrigin != originOf(site.URL) || m.FrameID == "" {
		t.Fatalf("marker %+v", m)
	}
	r.tab.Eval(t, `(function(){document.querySelector("iframe").contentDocument.querySelector("button[type=submit]").click(); return true})()`, nil)
	waitLogins(t, site, before+1)
}

func TestFillCrossOriginFrames(t *testing.T) {
	r := newRig(t, true)
	top := site.URL + "/frame/cross-one"
	cases := []struct {
		name string
		uris []string
		want string
	}{
		{"matching frame in a page of another site", []string{site.OtherURL}, proto.VaultFramedLogin},
		{"frame of a site the login does not match", []string{site.URL}, proto.VaultFrameOrigin},
		{"frame and page both match", []string{site.URL, site.OtherURL}, proto.VaultOK},
	}
	for _, c := range cases {
		r.tab.Go(t, top)
		if code := r.fill(cred(site.URL, c.uris...)); code != c.want {
			t.Fatalf("%s: %s, want %s", c.name, code, c.want)
		}
	}
	m, _ := r.f.Marker()
	if m.FrameOrigin != originOf(site.OtherURL) || m.Origin != originOf(site.URL) {
		t.Fatalf("marker %+v", m)
	}
}

// localhost and 127.0.0.1 are different sites, so the frame runs out of process and
// is reached through its own session.
func TestFillOutOfProcessFrame(t *testing.T) {
	r := newRig(t, true)
	port, _ := strings.CutPrefix(site.URL, "http://127.0.0.1")
	top := "http://localhost" + port
	r.tab.Go(t, top+"/frame/cross-one")
	if code := r.fill(cred(top, top, site.OtherURL)); code != proto.VaultOK {
		t.Fatal(code)
	}
	if m, _ := r.f.Marker(); m.FrameOrigin != originOf(site.OtherURL) {
		t.Fatalf("marker %+v", m)
	}
	ts, _ := br.Conn.Targets(context.Background())
	oopif := false
	for _, x := range ts {
		oopif = oopif || (x.Type == "iframe" && strings.HasPrefix(x.URL, site.OtherURL))
	}
	if !oopif {
		t.Fatalf("the frame is not out of process; the test proves nothing: %+v", ts)
	}
	r.tab.Go(t, top+"/frame/cross-one")
	if code := r.fill(cred(top, site.OtherURL)); code != proto.VaultFramedLogin {
		t.Fatal(code)
	}
}

func TestFillRefusesAnotherOrigin(t *testing.T) {
	r := newRig(t, true)
	r.tab.Go(t, site.OtherURL+"/login/one")
	if code := r.fill(cred(site.URL)); code != proto.VaultNavigated {
		t.Fatalf("approved origin differs from the page: %s", code)
	}
	if r.value("[name=username]") != "" {
		t.Fatal("filled")
	}
}

func TestWindowClosesOnNavigationAway(t *testing.T) {
	r := newRig(t, true)
	r.tab.Go(t, site.URL+"/login")
	if code := r.fill(cred(site.URL)); code != proto.VaultNextStep {
		t.Fatal(code)
	}
	r.tab.Go(t, site.OtherURL+"/login/password")
	r.tab.Go(t, site.URL+"/login/password")
	if _, code := r.step("chat-1"); code != proto.VaultWindowClosed {
		t.Fatalf("after leaving the origin: %s", code)
	}
	if _, ok := r.f.Marker(); ok {
		t.Fatal("the marker outlived the navigation away")
	}
}

func TestWindowStepLimit(t *testing.T) {
	r := newRig(t, true)
	r.tab.Go(t, site.URL+"/login")
	if code := r.fill(cred(site.URL)); code != proto.VaultNextStep {
		t.Fatal(code)
	}
	for i := 2; i <= fill.MaxSteps; i++ {
		r.tab.Go(t, site.URL+"/login")
		if _, code := r.step("chat-1"); code != proto.VaultNextStep {
			t.Fatalf("step %d: %s", i, code)
		}
	}
	r.tab.Go(t, site.URL+"/login")
	if _, code := r.step("chat-1"); code != proto.VaultWindowClosed {
		t.Fatalf("step %d: %s", fill.MaxSteps+1, code)
	}
	if open, _ := r.f.Engine().WindowOpen(); open {
		t.Fatal("window open past its steps")
	}
}

func TestWindowTimeLimit(t *testing.T) {
	b, _ := chrome(t)
	tab := b.NewTab(t)
	var mu sync.Mutex
	now := time.Now()
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	e := fill.New(fill.Options{Conn: b.Conn, TabID: tab.ID, Now: clock})
	t.Cleanup(e.Close)
	tab.Go(t, site.URL+"/login")
	if err := e.Fill(context.Background(), cred(site.URL)); vault.FillCode(err) != proto.VaultNextStep {
		t.Fatal(err)
	}
	mu.Lock()
	now = now.Add(fill.WindowTTL)
	mu.Unlock()
	tab.Go(t, site.URL+"/login/password")
	if _, code := e.Step(context.Background(), "chat-1", ref); code != proto.VaultWindowClosed {
		t.Fatalf("after %s: %s", fill.WindowTTL, code)
	}
	if _, ok := e.Marker(); ok {
		t.Fatal("marker after the window's time")
	}
}

// extract stands in for a model-facing DOM text extraction: every input's type and
// value, leaving out the nodes in skip.
func extract(t *testing.T, tab *filltest.Tab, skip []fill.Node) string {
	t.Helper()
	ctx := context.Background()
	var doc struct {
		Root node `json:"root"`
	}
	if err := br.Conn.Call(ctx, tab.Session, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true}, &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	var walk func(n *node)
	walk = func(n *node) {
		if strings.EqualFold(n.NodeName, "input") {
			secret := false
			for _, s := range skip {
				secret = secret || s.BackendNodeID == n.BackendNodeID
			}
			var r struct {
				Object struct {
					ObjectID string `json:"objectId"`
				} `json:"object"`
			}
			if !secret && br.Conn.Call(ctx, tab.Session, "DOM.resolveNode", map[string]any{"backendNodeId": n.BackendNodeID}, &r) == nil {
				var v struct {
					Result struct {
						Value string `json:"value"`
					} `json:"result"`
				}
				_ = br.Conn.Call(ctx, tab.Session, "Runtime.callFunctionOn", map[string]any{"objectId": r.Object.ObjectID,
					"functionDeclaration": "function(){return this.type + '=' + this.value}", "returnByValue": true}, &v)
				out = append(out, v.Result.Value)
			}
		}
		for i := range n.Children {
			walk(&n.Children[i])
		}
	}
	walk(&doc.Root)
	return strings.Join(out, "\n")
}

type node struct {
	NodeName      string `json:"nodeName"`
	BackendNodeID int64  `json:"backendNodeId"`
	Children      []node `json:"children"`
}

func TestSecretNodesSurviveShowPassword(t *testing.T) {
	r := newRig(t, false)
	r.tab.Go(t, site.URL+"/login/one")
	if code := r.fill(cred(site.URL)); code != proto.VaultOK {
		t.Fatal(code)
	}
	var typ string
	r.tab.Eval(t, `(function(){document.getElementById("show").click(); return document.getElementById("pw").type})()`, &typ)
	if typ != "text" {
		t.Fatalf("the toggle did not work: %s", typ)
	}
	naive := extract(t, r.tab, nil)
	if !strings.Contains(naive, "text="+testsite.Password) {
		t.Fatalf("a naive extraction should show the password once the field is text:\n%s", naive)
	}
	nodes := r.f.SecretNodes(r.tab.ID)
	if len(nodes) != 2 || !r.f.HasSecrets(r.tab.ID) {
		t.Fatalf("secret nodes %+v", nodes)
	}
	safe := extract(t, r.tab, nodes)
	if strings.Contains(safe, testsite.Password) || strings.Contains(safe, testsite.Username) {
		t.Fatalf("the extraction honouring the secret set shows a secret:\n%s", safe)
	}
	r.tab.Go(t, site.URL+"/shop")
	if r.f.HasSecrets(r.tab.ID) {
		t.Fatal("secret nodes outlived their document")
	}
}
