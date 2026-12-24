package worker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/fill"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/vault"
)

// The credential filler on the worker (DESIGN §36.24, vault-fill track): registration
// with the broker, the busy flag, and the filler's browser actions.

// busyCredential is browserInstance.busy while a fill runs.
const busyCredential = "credential"

// attachFiller registers the instance's filler, building it from the attached
// connection and tab when the attach step did not.
func (m *browserManager) attachFiller(in *browserInstance) {
	in.mu.Lock()
	if in.filler == nil {
		if in.conn == nil || in.tab.ID == "" {
			in.mu.Unlock()
			return
		}
		in.filler = &browser.FillerImpl{Conn: in.conn, Tab: in.tab}
	}
	f := in.filler
	f.OnBusy = func(on bool) { m.setBusy(in, on) }
	f.OnStep = func(s fill.StepFact) { m.logStep(s) }
	in.mu.Unlock()
	if u := m.vaultUser(in.user); u != "" {
		m.d.fillers.Set(u, f)
	}
}

// detachFiller unregisters the filler and zeroes its window.
func (m *browserManager) detachFiller(in *browserInstance) {
	in.mu.Lock()
	f := in.filler
	in.filler = nil
	busy := in.busy == busyCredential
	if busy {
		in.busy = ""
	}
	unmask := in.unmask
	in.unmask = nil
	in.mu.Unlock()
	if unmask != nil {
		unmask()
	}
	if f == nil {
		return
	}
	if u := m.vaultUser(in.user); u != "" && m.d.fillers.Get(u) == vault.Filler(f) {
		m.d.fillers.Set(u, nil)
	}
	f.Close()
}

// vaultUser is the vault file's user string for a [browser] users entry ("" without
// a broker or an account): the same string, or the same e-mail in another case.
func (m *browserManager) vaultUser(user string) string {
	if m.d == nil || m.d.vault == nil || m.d.fillers == nil {
		return ""
	}
	for _, a := range m.d.vault.Accounts() {
		if a.User == user || (strings.Contains(user, "@") && strings.EqualFold(a.User, user)) {
			return a.User
		}
	}
	return ""
}

// setBusy sets the busy flag and tells the hub, so the person's panel shows the fill
// and the model's captures and actions wait.
func (m *browserManager) setBusy(in *browserInstance, on bool) {
	v := ""
	var release func()
	if on {
		v = busyCredential
		if c := m.viewCapture(in); c != nil {
			release = c.Mask(busyCredential) // no capture for the model while a secret is typed
		}
	}
	in.mu.Lock()
	in.busy = v
	bsid := in.bsid
	old := in.unmask
	in.unmask = release
	in.mu.Unlock()
	if old != nil {
		old()
	}
	if bsid != "" {
		m.sendEvent(&proto.BrowserEvent{BrowserSessionID: bsid, Kind: proto.EvBusy, Busy: v})
	}
}

var stepLogMu sync.Mutex

// logStep appends a step's facts to the broker's release log as one more line: the
// approval's request id, the item, the origin and "step<n>:<kinds>:<frame>:<code>".
func (m *browserManager) logStep(s fill.StepFact) {
	if m.d == nil || m.d.cfg == nil || m.d.vault == nil {
		return
	}
	kinds := strings.Join(s.Kinds, "+")
	if kinds == "" {
		kinds = "none"
	}
	frame := s.Frame
	if frame == "" {
		frame = "none"
	}
	e := vault.LogEntry{Time: time.Now().UTC(), User: s.User, RequestID: s.RequestID, Item: s.Ref, Origin: s.Origin,
		Outcome: "step" + strconv.Itoa(s.Step) + ":" + kinds + ":" + frame + ":" + s.Code}
	b, _ := json.Marshal(e)
	stepLogMu.Lock()
	defer stepLogMu.Unlock()
	f, err := os.OpenFile(filepath.Join(m.d.cfg.VaultDir, "releases.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		m.log.Warn("vault step log", "err", err)
		return
	}
	_, _ = f.Write(append(b, '\n'))
	_ = f.Close()
}

// fillAction answers the filler's browser actions; nil for every other action.
func (m *browserManager) fillAction(ctx context.Context, in *browserInstance, f *proto.BrowserAction) *proto.BrowserResult {
	if f.Action == string(browser.ActScreenshot) {
		if m.captureBlocked(in) {
			r := result(f.RequestID, proto.BrowserSecretField)
			r.Message = msgNoCapture
			return r
		}
		return nil
	}
	if f.Action != proto.VaultActionProbe && f.Action != proto.VaultActionStep {
		return nil
	}
	var args struct {
		Ref string `json:"ref"`
	}
	if json.Unmarshal(f.Args, &args) != nil || !proto.ValidVaultRef(args.Ref) {
		return result(f.RequestID, proto.BrowserBadRequest)
	}
	in.mu.Lock()
	fl, session := in.filler, in.sessionID
	in.mu.Unlock()
	user := m.vaultUser(in.user)
	if fl == nil || user == "" {
		return vaultResult(f.RequestID, proto.VaultNoBrowser, proto.FillReport{})
	}
	ctx, cancel := context.WithTimeout(ctx, vault.DefaultFillTimeout)
	defer cancel()
	if f.Action == proto.VaultActionStep {
		rep, code := fl.Step(ctx, session, args.Ref)
		return vaultResult(f.RequestID, code, rep)
	}
	rep, code := fl.Probe(ctx, m.listed(ctx, user, args.Ref))
	return vaultResult(f.RequestID, code, rep)
}

// listed says whether the account's listing has ref for a URL's origin; it is the
// probe's matcher (the release checks the item's URIs themselves).
func (m *browserManager) listed(ctx context.Context, user, ref string) func(string) bool {
	seen := map[string]bool{}
	return func(u string) bool {
		o := proto.CanonicalOrigin(u)
		if o == "" {
			return false
		}
		if v, ok := seen[o]; ok {
			return v
		}
		ok := false
		if r := m.d.vault.Handle(ctx, &proto.VaultList{RequestID: proto.NewID(), User: user, Origin: o}); r != nil && r.OK {
			for _, it := range r.Items {
				ok = ok || strings.EqualFold(it.Ref, ref)
			}
		}
		seen[o] = ok
		return ok
	}
}

const msgNoCapture = prompts.BrowserNoCapture

// captureBlocked reports whether no picture of the page may go to the model: a fill
// is running (the view's capture is masked) or a filled element is on the tab (a
// show-password toggle would put the secret into the picture).
func (m *browserManager) captureBlocked(in *browserInstance) bool {
	if c := m.viewCapture(in); c != nil {
		if masked, _ := c.Masked(); masked {
			return true
		}
	}
	in.mu.Lock()
	fl, tab, busy := in.filler, in.tab.ID, in.busy
	in.mu.Unlock()
	return busy != "" || fl != nil && fl.HasSecrets(tab)
}

// vaultResult is a browser_result carrying a vault reason code and the filler's report.
func vaultResult(requestID, code string, rep proto.FillReport) *proto.BrowserResult {
	r := &proto.BrowserResult{RequestID: requestID, OK: code == proto.VaultOK || code == proto.VaultNextStep, Code: code}
	r.Data, _ = json.Marshal(rep)
	return r
}
