package worker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/testsite"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/vault"
)

// A password the broker filled stays secret for the model after the page turns the
// field into plain text and echoes it: snapshot, read, screenshot, the approval crop
// and typing into it, in the runtime's real image.
func TestFilledSecretStaysHiddenRealRuntime(t *testing.T) {
	site := testsite.Start()
	defer site.Close()
	m, in, _ := realManager(t, site, time.Hour)
	ctx := context.Background()
	if r := doAction(m, in, "open", map[string]string{"url": site.URL + "/login/one"}); !r.OK {
		t.Fatalf("open: %+v", r)
	}
	// A pending approval carries a crop before any fill; none while a fill runs.
	m.cls = payAlways{}
	show := realRef(t, m, in, "button", "Show password")
	if r := doAction(m, in, "click", map[string]string{"ref": show}); r.Pending == nil || len(r.Pending.Crop) == 0 {
		t.Fatalf("no crop before the fill: %+v", r)
	}
	m.setBusy(in, true)
	if r := doAction(m, in, "screenshot", nil); r.Code != proto.BrowserSecretField && r.Code != proto.BrowserPaused {
		t.Fatalf("screenshot while filling: %+v", r)
	}
	if !m.captureBlocked(in) {
		t.Fatal("the capture is not masked during the fill")
	}
	m.setBusy(in, false)
	if r := doAction(m, in, "screenshot", nil); !r.OK || len(r.Image) == 0 {
		t.Fatalf("screenshot before the fill: %+v", r.Code)
	}

	// The broker fills (through the attached filler, as the vault does).
	in.mu.Lock()
	fl := in.filler
	in.mu.Unlock()
	match := vault.MatchHost
	c := &vault.Credential{Username: vault.Secret(testsite.Username), Password: vault.Secret(testsite.Password),
		Release: vault.Release{RequestID: proto.NewID(), User: "alice", SessionID: "chat-1", Ref: "aaaaaaaa-0000-4000-8000-0000000000f1",
			Origin: proto.CanonicalOrigin(site.URL), URIs: []vault.URI{{URI: site.URL, Match: &match}}}}
	fctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	err := fl.Fill(fctx, c)
	cancel()
	if err != nil {
		t.Fatalf("fill: %v", err)
	}
	if !fl.HasSecrets(in.tab.ID) {
		t.Fatal("no secret nodes after the fill")
	}
	// The page makes the field plain text and copies the value into its text.
	v := in.viewOf()
	sid := v.targetSession(v.pinnedID())
	if err := cdp.Evaluate(ctx, v.conn, sid, `(function(){var p=document.getElementById('pw');p.type='text';p.removeAttribute('autocomplete');
p.name='note';var e=document.createElement('p');e.id='echo';e.textContent='Your password: '+p.value;document.body.appendChild(e);return true})()`, nil); err != nil {
		t.Fatal(err)
	}
	snap := doAction(m, in, "snapshot", map[string]any{"interactive": false})
	read := doAction(m, in, "read", nil)
	for name, r := range map[string]*proto.BrowserResult{"snapshot": snap, "read": read} {
		if !r.OK || strings.Contains(string(r.Data), testsite.Password) || strings.Contains(string(r.Data), "battery") {
			t.Fatalf("%s leaks the password: %+v %s", name, r, r.Data)
		}
	}
	var ar browser.ActionResult
	_ = json.Unmarshal(snap.Data, &ar)
	if !strings.Contains(ar.Text, "secret=password") || !strings.Contains(string(read.Data), "[hidden]") {
		t.Fatalf("the field is not marked secret:\n%s", ar.Text)
	}
	if r := doAction(m, in, "screenshot", nil); r.Code != proto.BrowserSecretField || len(r.Image) != 0 {
		t.Fatalf("screenshot after the fill: %+v", r.Code)
	}
	// The approval crop is withheld; the filled field refuses the model's typing.
	if r := doAction(m, in, "click", map[string]string{"ref": realRef(t, m, in, "button", "Show password")}); r.Pending == nil || len(r.Pending.Crop) != 0 {
		t.Fatalf("crop after the fill: %+v", r.Pending)
	}
	m.cls = browser.NewClassifier()
	pw := realRef(t, m, in, "textbox", "Password")
	if r := doAction(m, in, "fill", map[string]string{"ref": pw, "text": "guess"}); r.Code != proto.BrowserSecretField {
		t.Fatalf("typing into the filled field: %+v", r)
	}
	// The post-fill submission reads as a sign-in (the filler's marker).
	var pc browser.PageContext
	signIn := realRef(t, m, in, "button", "Sign in")
	m.gateFn = func(ctx context.Context, in *browserInstance, a browser.Action, tg *browser.Target, p browser.PageContext,
		ap *proto.BrowserApproved, id string) *proto.BrowserResult {
		pc = p
		return result(id, proto.BrowserRefused)
	}
	doAction(m, in, "click", map[string]string{"ref": signIn})
	m.gateFn = nil
	if !pc.CredentialFill {
		t.Fatalf("page context after the fill: %+v", pc)
	}
}
