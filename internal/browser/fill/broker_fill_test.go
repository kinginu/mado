package fill_test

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
	"github.com/kinginu/mado/internal/browser/fill"
	"github.com/kinginu/mado/internal/browser/testsite"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/vault"
	"github.com/kinginu/mado/internal/vault/vaulttest"
)

// The real broker with the fake bw of §32 and the real filler in a real Chromium.

const (
	bColl   = "33333333-3333-4333-8333-333333333333"
	bMaster = "master-Secret-fill-77"
	bClient = "client-Secret-fill-99"
	bSeed   = "otpauth://totp/test?secret=" + testsite.TOTPSeed + "&issuer=testsite"
)

// spy keeps the Credential the broker hands over, to check the broker zeroed it.
type spy struct {
	*browser.FillerImpl
	mu    sync.Mutex
	creds []*vault.Credential
	held  [][]vault.Secret
}

func (s *spy) Fill(ctx context.Context, c *vault.Credential) error {
	err := s.FillerImpl.Fill(ctx, c)
	s.mu.Lock()
	s.creds = append(s.creds, c)
	s.held = append(s.held, fill.HeldForTest(s.Engine()))
	s.mu.Unlock()
	return err
}

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func allZero(s vault.Secret) bool {
	for _, c := range s {
		if c != 0 {
			return false
		}
	}
	return true
}

func TestBrokerReleaseThroughTheBrowser(t *testing.T) {
	r := newRig(t, false)
	code := testsite.TOTP(time.Now())
	dir := t.TempDir()
	fx := &vaulttest.Fixture{Email: "agent@example.org", ClientID: "user.agent", ClientSecret: bClient, Password: bMaster,
		Items: []map[string]any{vaulttest.LoginItem(ref, "Test site", bColl, testsite.Username, testsite.Password, bSeed,
			vaulttest.URI(site.URL, vault.MatchHost))},
		TOTP: map[string]string{ref: code}}
	bin, env := vaulttest.Install(t, dir, fx)
	file := filepath.Join(dir, "vault.toml")
	body := "[[account]]\nname = \"agent\"\nuser = \"alice\"\nclient_id = \"user.agent\"\nclient_secret = \"" + bClient +
		"\"\nmaster_password = \"" + bMaster + "\"\ncollection_id = \"" + bColl + "\"\n"
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuf{}
	reg := &vault.Registry{}
	b, err := vault.New(vault.Options{File: file, Dir: filepath.Join(dir, "data"), Bin: bin, Env: env, Fillers: reg,
		Log: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Check(context.Background(), &bytes.Buffer{}, ""); err != nil {
		t.Fatal(err)
	}
	s := &spy{FillerImpl: r.f}
	reg.Set("alice", s)
	var frames []any
	handle := func(f proto.Frame) *proto.VaultResult {
		res := b.Handle(context.Background(), f)
		frames = append(frames, f, res)
		return res
	}
	before := len(site.Site.Logins())

	// Username, password and code: one release, then two steps under its window.
	r.tab.Go(t, site.URL+"/login?totp=1")
	prep := handle(&proto.VaultPrepare{RequestID: proto.NewID(), User: "alice", SessionID: "chat-1", Ref: ref})
	if !prep.OK || prep.Origin != originOf(site.URL) {
		t.Fatalf("prepare %+v", prep)
	}
	approval := proto.NewID()
	res := handle(&proto.VaultFill{RequestID: approval, User: "alice", SessionID: "chat-1", Ref: ref, Origin: prep.Origin})
	if res.Code != proto.VaultNextStep {
		t.Fatalf("release %+v", res)
	}
	held := s.held[0]
	if rel := s.creds[0].Release; len(rel.URIs) != 1 || rel.RequestID != approval || rel.SessionID != "chat-1" || rel.Ref != ref {
		t.Fatalf("release context %+v", rel)
	}
	for _, sec := range []vault.Secret{s.creds[0].Username, s.creds[0].Password, s.creds[0].TOTP, s.creds[0].TOTPSeed} {
		if len(sec) == 0 || !allZero(sec) {
			t.Fatalf("the broker's credential was not zeroed: len %d", len(sec))
		}
	}
	if len(held) != 4 || held[1].Empty() || held[3].Empty() || allZero(held[1]) {
		t.Fatal("the window holds nothing for the next steps")
	}
	r.submit("button[type=submit]")
	rep1, c1 := r.step("chat-1")
	r.submit("button[type=submit]")
	rep2, c2 := r.step("chat-1")
	if c1 != proto.VaultOK || c2 != proto.VaultOK || rep2.Step != fill.StepOTP {
		t.Fatalf("steps %s %s %+v", c1, c2, rep2)
	}
	frames = append(frames, rep1, rep2)
	for i, h := range held {
		if !allZero(h) {
			t.Fatalf("held buffer %d not zeroed after the code step", i)
		}
	}
	r.submit("button[type=submit]")
	waitLogins(t, site, before+1)

	// The page moves to another origin between the card and the fill.
	r.tab.Go(t, site.URL+"/login/one")
	prep = handle(&proto.VaultPrepare{RequestID: proto.NewID(), User: "alice", SessionID: "chat-1", Ref: ref})
	if !prep.OK {
		t.Fatalf("prepare %+v", prep)
	}
	r.tab.Go(t, site.OtherURL+"/login/one")
	res = handle(&proto.VaultFill{RequestID: proto.NewID(), User: "alice", SessionID: "chat-1", Ref: ref, Origin: prep.Origin})
	if res.Code != proto.VaultNavigated || r.value("[name=username]") != "" {
		t.Fatalf("navigated release %+v", res)
	}
	// A sign-up page is refused with its own code, through the broker too.
	r.tab.Go(t, site.URL+"/signup")
	res = handle(&proto.VaultFill{RequestID: proto.NewID(), User: "alice", SessionID: "chat-1", Ref: ref, Origin: originOf(site.URL)})
	if res.Code != proto.VaultSignupForm {
		t.Fatalf("signup release %+v", res)
	}

	// No secret in the logs, the release log, the listing cache, the frames or the facts.
	places := map[string]string{"broker log": logs.String(), "filler log": r.logs.String()}
	for _, f := range []string{"releases.log", "agent/items.json"} {
		bs, _ := os.ReadFile(filepath.Join(dir, "data", f))
		places[f] = string(bs)
	}
	fb, _ := json.Marshal(frames)
	places["frames"] = string(fb)
	r.mu.Lock()
	factsJSON, _ := json.Marshal(r.facts)
	r.mu.Unlock()
	places["facts"] = string(factsJSON)
	if !strings.Contains(places["releases.log"], approval) || !strings.Contains(places["filler log"], "password") {
		t.Fatal("the scan would prove nothing: no release or step was logged")
	}
	for where, text := range places {
		for _, sec := range []string{testsite.Password, testsite.Username, code, testsite.TOTPSeed, bMaster, bClient, vaulttest.NoteText, vaulttest.FieldValue} {
			if strings.Contains(text, sec) {
				t.Errorf("%s contains %q", where, sec)
			}
		}
	}
}
