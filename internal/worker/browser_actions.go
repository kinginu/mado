package worker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/egress"
	"github.com/kinginu/mado/internal/proto"
)

// The model's actions on the worker (DESIGN §36.7, §36.21). Owned by the actions
// track: decode Args per action, resolve the target (Snapshotter.Resolve), ask the
// gate (browser_gate.go) before anything runs, run the Actor with the gate's
// clearance, cap the result (proto.MaxBrowserData), and log nothing typed.

// actionTimeout bounds one action, waits and loads included.
const actionTimeout = 45 * time.Second

// actionArgs is the union of the browser tools' inputs (DESIGN §36.7).
type actionArgs struct {
	URL         string   `json:"url"`
	Interactive *bool    `json:"interactive"`
	Scope       string   `json:"scope"`
	Ref         string   `json:"ref"`
	Text        string   `json:"text"`
	Key         string   `json:"key"`
	Values      []string `json:"values"`
	DX          int      `json:"dx"`
	DY          int      `json:"dy"`
	Load        bool     `json:"load"`
	Ms          int      `json:"ms"`
	Gone        bool     `json:"gone"`
	Op          string   `json:"op"`
	ID          string   `json:"id"`
	Offset      int      `json:"offset"`
	Full        bool     `json:"full"`
	FileID      string   `json:"file_id"`
	// An approved upload's file, added by the hub: name, type, base64 bytes, and
	// person for the owner's own choice in the panel.
	Name   string `json:"name"`
	Mime   string `json:"mime"`
	Data   string `json:"data"`
	Person bool   `json:"person"`
}

var refRE = regexp.MustCompile(`^e[0-9]{1,7}$`)

// validate checks the arguments of kind; "" when they are fine, else why not.
func (a *actionArgs) validate(kind browser.ActionKind) string {
	if a.Ref != "" && !refRE.MatchString(a.Ref) {
		return "ref must look like e12"
	}
	if utf8.RuneCountInString(a.Text) > 4000 || len(a.URL) > 4096 || len(a.Scope) > 500 || len(a.Key) > 40 || len(a.Values) > 50 {
		return "an argument is too long"
	}
	for _, v := range a.Values {
		if len(v) > 500 {
			return "a value is too long"
		}
	}
	switch kind {
	case browser.ActOpen:
		if a.URL == "" {
			return "url is required"
		}
	case browser.ActClick, browser.ActFill, browser.ActType, browser.ActSelect:
		if a.Ref == "" {
			return "ref is required"
		}
		if kind == browser.ActSelect && len(a.Values) == 0 {
			return "values is required"
		}
	case browser.ActPress:
		if a.Key == "" {
			return "key is required"
		}
	case browser.ActWait:
		if a.Ms < 0 || a.Ms > 10000 {
			return "ms must be 0 to 10000"
		}
	case browser.ActTabs:
		switch a.Op {
		case "list", "switch", "close", "new", "":
		default:
			return "op must be list, switch, close or new"
		}
		if a.Op == "switch" && a.ID == "" {
			return "id is required"
		}
	case browser.ActRead:
		if a.Offset < 0 {
			return "offset must not be negative"
		}
	case browser.ActScroll:
		if a.DX < -100000 || a.DX > 100000 || a.DY < -100000 || a.DY > 100000 {
			return "dx and dy are out of range"
		}
	case browser.ActUpload:
		if a.FileID == "" {
			return "file_id is required"
		}
		if len(a.Data) > base64.StdEncoding.EncodedLen(maxUploadBytes) || len(a.Name) > 1000 || len(a.Mime) > 200 {
			return "the file is too large"
		}
	}
	return ""
}

func knownAction(k browser.ActionKind) bool {
	for _, a := range browser.Actions {
		if a == k {
			return true
		}
	}
	return false
}

// takesRef reports whether the action addresses an element (resolved before the gate).
func takesRef(k browser.ActionKind) bool {
	switch k {
	case browser.ActClick, browser.ActFill, browser.ActType, browser.ActSelect, browser.ActPress, browser.ActScroll:
		return true
	}
	return false
}

// activates reports whether the key is Enter or Space (with any modifiers).
func activates(key string) bool { return browser.Activates(key) }

// action answers browser_action.
func (m *browserManager) action(ctx context.Context, in *browserInstance, f *proto.BrowserAction) *proto.BrowserResult {
	in.mu.Lock()
	snap, act, dl := in.snap, in.act, in.dl
	in.mu.Unlock()
	if snap == nil || act == nil {
		return result(f.RequestID, proto.BrowserNotRunning)
	}
	kind := browser.ActionKind(f.Action)
	if !knownAction(kind) {
		return failed(f.RequestID, proto.BrowserBadRequest, "unknown action")
	}
	var a actionArgs
	if len(f.Args) > 0 && string(f.Args) != "null" {
		if err := json.Unmarshal(f.Args, &a); err != nil {
			return failed(f.RequestID, proto.BrowserBadRequest, "the arguments are not valid JSON for this action")
		}
	}
	if why := a.validate(kind); why != "" {
		return failed(f.RequestID, proto.BrowserBadRequest, why)
	}
	m.touch(in)
	if f.Sites != nil {
		in.setSites(f.Sites) // the hub's sanctioned sites as of this action
	}
	if f.Control == proto.ControlAgent {
		in.mu.Lock()
		if in.control == proto.ControlPaused { // the pause ended; never overrides the owner's control
			in.control = proto.ControlAgent
		}
		in.mu.Unlock()
	}
	ctx, cancel := context.WithTimeout(ctx, actionTimeout)
	defer cancel()
	defer m.track(f.RequestID, cancel)()
	start := time.Now()
	var tgt, focus *browser.Target
	kr, keyed := snap.(browser.KeyResolver)
	if kind == browser.ActPress && keyed {
		// The key is judged by what it reaches at dispatch: the focused element, or what
		// Enter or Space activates there (the actor checks both again just before).
		fo, eff, err := kr.KeyTarget(ctx, a.Ref, a.Key)
		if err != nil {
			return errResult(f.RequestID, err)
		}
		focus, tgt = fo, eff
		if tgt == nil && !browser.IsAccessKey(a.Key) { // an access key with no element activates nothing
			tgt = fo
		}
	} else if a.Ref != "" && takesRef(kind) {
		t, err := snap.Resolve(ctx, a.Ref)
		if err != nil {
			return errResult(f.RequestID, err)
		}
		tgt = &t
	}
	var pc browser.PageContext
	if pcx, ok := snap.(browser.PageContexter); ok {
		var err error
		if pc, err = pcx.PageContext(ctx); err != nil && kind.Mutating() {
			// Without the page's URL and title the payment signals are lost: refuse
			// rather than judge the target alone.
			return errResult(f.RequestID, err)
		}
	}
	pc.CredentialFill = m.credentialFill(in, pc, tgt)
	if f.Approved != nil {
		pc.NavigatedSince = m.navigatedSince(in, f.Approved.Fingerprint)
	}
	ba := browser.Action{Kind: kind, Key: a.Key, Text: a.Text, URL: a.URL, File: a.FileID, Person: kind == browser.ActUpload && a.Person}
	if kind == browser.ActDownload {
		ba.File = downloadName(ctx, dl, a.ID)
	}
	gate := m.gateFn
	if gate == nil {
		gate = m.gate
	}
	if r := gate(browser.WithFocus(ctx, focus), in, ba, tgt, pc, f.Approved, f.RequestID); r != nil {
		return r
	}
	runCtx, runTgt := ctx, tgt
	switch kind {
	case browser.ActPress:
		runTgt = nil // the actor focuses the ref, if any, itself
		if a.Ref != "" {
			runTgt = focus
		}
		eff := tgt
		if eff == focus && !activates(a.Key) && !browser.IsAccessKey(a.Key) {
			eff = nil
		}
		runCtx = browser.WithKeyExpect(runCtx, focus, eff)
	case browser.ActSelect:
		runCtx = browser.WithOptionCheck(runCtx, m.cls, pc)
	}
	if kind == browser.ActWait {
		var stop context.CancelFunc
		runCtx, stop = m.waitContext(ctx, in) // taking control aborts the wait
		defer stop()
	}
	if ctx.Err() == context.Canceled {
		return failed(f.RequestID, proto.BrowserCancelled, "cancelled before it ran")
	}
	r := m.run(browser.GateCleared(runCtx), in, act, snap, dl, kind, &a, runTgt, f.RequestID)
	if kind == browser.ActOpen && r.OK {
		// A plain http page the proxy refused loads its one-line refusal as the document.
		if why := m.proxyRefused(in, a.URL, r.Host, start); why == egress.ReasonLimit {
			r = failed(f.RequestID, proto.BrowserLimit, "The browser is busy (too many connections open); try again shortly.")
		} else if why != "" {
			r = failed(f.RequestID, proto.BrowserRefused, "Refused: the browser's proxy does not let it reach this address ("+why+").")
		}
	}
	if kind == browser.ActWait && !r.OK && runCtx.Err() != nil && ctx.Err() == nil {
		// Control left agent mid-wait.
		if in.viewControl() == proto.ControlHuman {
			r = failed(f.RequestID, proto.BrowserOwnerControl, browser.MsgOwnerControl)
		} else {
			r = failed(f.RequestID, proto.BrowserPaused, browser.MsgPaused)
		}
	}
	if ds := m.viewDialogsSince(in, start); len(ds) > 0 {
		r = withDialogs(r, ds)
	}
	// A cancelled action is still scrubbed and checked for a new site.
	post, postDone := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer postDone()
	if kind.Mutating() {
		r = m.newSiteAfter(post, in, snap, r, pc.Host, start)
	}
	scrubResult(post, act, r)
	if m.log != nil {
		// The one line of a cleared action (logGate wrote the refusals): never the
		// typed text, the values or the URL's query.
		approval := ""
		if f.Approved != nil {
			approval = f.Approved.ApprovalID
		}
		m.log.Info("browser action", "user_key", in.key, "browser_session", f.BrowserSessionID, "action", string(kind),
			"host", r.Host, "outcome", r.Code, "approval", approval, "ms", time.Since(start).Milliseconds())
	}
	return r
}

// scrubResult replaces the values of the page's secret fields (now, or earlier in
// this document) in every string of the result: a page can put a typed password into
// its title, a dialog or a file name.
func scrubResult(ctx context.Context, act browser.Actor, r *proto.BrowserResult) {
	sv, ok := act.(interface {
		SecretValues(context.Context) []string
	})
	if !ok || r == nil {
		return
	}
	vals := sv.SecretValues(ctx)
	if len(vals) == 0 {
		return
	}
	r.Message = browser.ScrubValues(r.Message, vals)
	if len(r.Data) == 0 {
		return
	}
	var v any
	if json.Unmarshal(r.Data, &v) != nil {
		return
	}
	var walk func(any) any
	walk = func(x any) any {
		switch t := x.(type) {
		case string:
			return browser.ScrubValues(t, vals)
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
		case map[string]any:
			for k := range t {
				t[k] = walk(t[k])
			}
		}
		return x
	}
	if b, err := json.Marshal(walk(v)); err == nil {
		r.Data = b
	}
}

// proxyRefused is the proxy's refusal reason for the opened URL or the page it ended
// on (host[:port]) since start, "" when the proxy refused neither.
func (m *browserManager) proxyRefused(in *browserInstance, raw, pageHost string, start time.Time) string {
	if m.rt == nil {
		return ""
	}
	type hp struct {
		host string
		port int
	}
	var want []hp
	if u, err := url.Parse(raw); err == nil {
		port, _ := strconv.Atoi(u.Port())
		if port == 0 {
			port = map[string]int{"http": 80, "https": 443}[u.Scheme]
		}
		if h, _, ok := egress.NormalizeHost(u.Hostname()); ok {
			want = append(want, hp{h, port})
		}
	}
	if pageHost != "" {
		h, ps, err := net.SplitHostPort(pageHost)
		if err != nil {
			h, ps = pageHost, ""
		}
		port, _ := strconv.Atoi(ps)
		if n, _, ok := egress.NormalizeHost(h); ok {
			if port == 0 { // the page's host has no port: http or https
				want = append(want, hp{n, 80}, hp{n, 443})
			} else {
				want = append(want, hp{n, port})
			}
		}
	}
	for _, e := range m.rt.Destinations(in.key, 200) {
		if e.Time.Before(start) || e.Outcome == egress.OutcomeOK || e.Outcome == egress.OutcomeTestAllowed {
			continue
		}
		for _, w := range want {
			if e.Host == w.host && e.Port == w.port {
				return e.Outcome
			}
		}
	}
	return ""
}

// withDialogs adds the dialogs an action caused to its result's data as
// extra.dialogs; their texts are page content, wrapped as untrusted here.
func withDialogs(r *proto.BrowserResult, ds []DialogInfo) *proto.BrowserResult {
	type dialog struct {
		Type    string `json:"type"`
		Message string `json:"message,omitempty"`
		Default string `json:"default,omitempty"`
		Host    string `json:"host,omitempty"`
		Action  string `json:"action"`
	}
	list := make([]dialog, 0, len(ds))
	for _, d := range ds {
		x := dialog{Type: d.Type, Host: d.Host, Action: d.Action}
		if d.Message != "" {
			x.Message = browser.WrapUntrustedInline(d.Message)
		}
		if d.Default != "" {
			x.Default = browser.WrapUntrustedInline(d.Default)
		}
		list = append(list, x)
	}
	data := map[string]json.RawMessage{}
	if len(r.Data) > 0 && json.Unmarshal(r.Data, &data) != nil {
		return r // not an object: left as it is
	}
	extra := map[string]json.RawMessage{}
	if raw, ok := data["extra"]; ok && json.Unmarshal(raw, &extra) != nil {
		return r
	}
	extra["dialogs"], _ = json.Marshal(list)
	data["extra"], _ = json.Marshal(extra)
	if b, err := json.Marshal(data); err == nil && len(b) <= proto.MaxBrowserData {
		r.Data = b
	}
	return r
}

// run executes a cleared action and builds its result.
func (m *browserManager) run(ctx context.Context, in *browserInstance, act browser.Actor, snap browser.Snapshotter, dl browser.Downloads,
	kind browser.ActionKind, a *actionArgs, t *browser.Target, requestID string) *proto.BrowserResult {
	var info browser.PageInfo
	var err error
	switch kind {
	case browser.ActOpen:
		info, err = act.Open(ctx, a.URL)
	case browser.ActClick:
		info, err = act.Click(ctx, *t)
	case browser.ActFill:
		info, err = act.Fill(ctx, *t, a.Text)
	case browser.ActType:
		info, err = act.Type(ctx, *t, a.Text)
	case browser.ActPress:
		info, err = act.Press(ctx, t, a.Key)
	case browser.ActSelect:
		info, err = act.Select(ctx, *t, a.Values)
	case browser.ActScroll:
		info, err = act.Scroll(ctx, t, a.DX, a.DY)
	case browser.ActBack:
		info, err = act.Back(ctx)
	case browser.ActWait:
		info, err = act.Wait(ctx, browser.WaitSpec{Text: a.Text, Ref: a.Ref, Load: a.Load, Millis: a.Ms, Gone: a.Gone, URL: a.URL})
	case browser.ActSnapshot:
		interactive := a.Interactive == nil || *a.Interactive
		s, err := snap.Snapshot(ctx, browser.SnapshotOptions{InteractiveOnly: interactive, Scope: a.Scope, MaxChars: browser.DefaultLimits.SnapshotChars,
			Ceiling: browser.LookCeiling})
		if err != nil {
			return errResult(requestID, err)
		}
		pi := pageOf(ctx, act, s.URL, s.Title)
		extra, _ := json.Marshal(map[string]any{"refs": s.Refs, "truncated": s.Truncated, "interactive": interactive})
		return dataResult(requestID, browser.ActionResult{Page: pi, Text: s.Text, Extra: extra}, pi.Host)
	case browser.ActRead:
		r, err := act.Read(ctx, a.Offset, browser.LookCeiling)
		if err != nil {
			return errResult(requestID, err)
		}
		pi := pageOf(ctx, act, "", "")
		extra, _ := json.Marshal(map[string]int{"offset": r.Offset, "next_offset": r.NextOffset, "total": r.Total})
		return dataResult(requestID, browser.ActionResult{Page: pi, Text: r.Text, Extra: extra}, pi.Host)
	case browser.ActScreenshot:
		if m.captureBlocked(in) { // checked again right before the capture
			return failed(requestID, proto.BrowserSecretField, msgNoCapture)
		}
		img, mime, err := act.Screenshot(ctx, a.Full)
		if err != nil {
			return errResult(requestID, err)
		}
		if len(img) > proto.MaxBrowserImage {
			return failed(requestID, proto.BrowserLimit, "the screenshot is too large")
		}
		pi := pageOf(ctx, act, "", "")
		extra, _ := json.Marshal(map[string]string{"mime": mime})
		r := dataResult(requestID, browser.ActionResult{Page: pi, Extra: extra}, pi.Host)
		r.Image = img
		return r
	case browser.ActTabs:
		tabs, err := act.Tabs(ctx, browser.TabOp{Op: a.Op, ID: a.ID, URL: a.URL})
		if err != nil {
			return errResult(requestID, err)
		}
		b, _ := json.Marshal(map[string]any{"tabs": tabs})
		r := result(requestID, proto.BrowserOK)
		r.Data = b
		for _, t := range tabs {
			if t.Active {
				r.Host = t.Host
			}
		}
		return r
	case browser.ActDownload:
		return m.downloadAction(ctx, dl, a, requestID)
	case browser.ActUpload:
		if dl == nil {
			return result(requestID, proto.BrowserNotRunning)
		}
		ch, err := dl.Chooser(ctx)
		if errors.Is(err, browser.ErrNotImplemented) {
			return result(requestID, proto.BrowserNotImplemented)
		}
		if err != nil || ch == nil {
			return failed(requestID, proto.BrowserNoChooser, "no file chooser is open: click the page's upload control first")
		}
		return m.upload(ctx, in, act, dl, a, requestID)
	default:
		return result(requestID, proto.BrowserNotImplemented)
	}
	if err != nil {
		r := errResult(requestID, err)
		var cov *browser.CoveredError
		if errors.As(err, &cov) {
			b, _ := json.Marshal(browser.ActionResult{Page: info, Text: "covered by: " + cov.Cover})
			r.Data = b
		} else if errors.Is(err, browser.ErrTimeout) && info.Host != "" {
			b, _ := json.Marshal(browser.ActionResult{Page: info})
			r.Data = b
		}
		return r
	}
	res := browser.ActionResult{Page: info, Changed: info.Navigated}
	if len(info.Appeared) > 0 {
		res.Text = "new interactive elements:\n" + strings.Join(info.Appeared, "\n")
	}
	return dataResult(requestID, res, info.Host)
}

// pageOf is the current page for results of read-only actions.
func pageOf(ctx context.Context, act browser.Actor, url, title string) browser.PageInfo {
	if ps, ok := act.(interface {
		PageState(context.Context) (browser.PageInfo, error)
	}); ok {
		if pi, err := ps.PageState(ctx); err == nil {
			return pi
		}
	}
	return browser.PageInfo{URL: url, Title: title}
}

// downloadName is a download's file name for the classifier ("" when unknown).
func downloadName(ctx context.Context, dl browser.Downloads, id string) string {
	if dl == nil || id == "" {
		return ""
	}
	list, _ := dl.List(ctx)
	for _, d := range list {
		if d.ID == id {
			return d.Name
		}
	}
	return ""
}

// credentialFill reports whether the action is the bounded submission after a fill
// of the broker (the filler's marker covers this tab, page and frame).
func (m *browserManager) credentialFill(in *browserInstance, pc browser.PageContext, t *browser.Target) bool {
	in.mu.Lock()
	fl, tab := in.filler, in.tab.ID
	in.mu.Unlock()
	if fl == nil || pc.URL == "" {
		return false
	}
	mk, ok := fl.Marker()
	if !ok {
		return false
	}
	frame := pc.URL
	if t != nil && t.FrameOrigin != "" {
		frame = t.FrameOrigin
	}
	return mk.Covers(tab, pc.URL, frame, time.Now())
}

// navigatedSince reports a navigation of the pinned tab (started, or a tab switch)
// after the gate asked for the approval with this fingerprint.
func (m *browserManager) navigatedSince(in *browserInstance, fp string) bool {
	v := in.viewOf()
	in.mu.Lock()
	asked, ok := in.pendingAt[fp]
	in.mu.Unlock()
	if v == nil || !ok {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.navAt.After(asked)
}

func (m *browserManager) downloadAction(ctx context.Context, dl browser.Downloads, a *actionArgs, requestID string) *proto.BrowserResult {
	if dl == nil {
		return result(requestID, proto.BrowserNotRunning)
	}
	list, err := dl.List(ctx)
	if errors.Is(err, browser.ErrNotImplemented) {
		return result(requestID, proto.BrowserNotImplemented)
	}
	if err != nil {
		return failed(requestID, proto.BrowserInternal, "the downloads could not be listed")
	}
	r := result(requestID, proto.BrowserOK)
	if a.ID == "" {
		if list == nil {
			list = []browser.Download{}
		}
		r.Data, _ = json.Marshal(map[string]any{"downloads": list})
		return r
	}
	for _, d := range list {
		if d.ID == a.ID {
			r.Data, _ = json.Marshal(map[string]any{"file": map[string]string{"id": d.ID, "name": d.Name}})
			return r
		}
	}
	return failed(requestID, proto.BrowserBadRequest, "no such download")
}

func failed(requestID, code, message string) *proto.BrowserResult {
	r := result(requestID, code)
	r.Message = message
	return r
}

func errResult(requestID string, err error) *proto.BrowserResult {
	code, msg := browser.ResultCode(err)
	return failed(requestID, code, msg)
}

// dataResult marshals an action result, shortening its text to fit MaxBrowserData.
func dataResult(requestID string, res browser.ActionResult, host string) *proto.BrowserResult {
	r := result(requestID, proto.BrowserOK)
	r.Host = host
	b, _ := json.Marshal(res)
	for len(b) > proto.MaxBrowserData && res.Text != "" {
		cut := len(res.Text) - (len(b) - proto.MaxBrowserData) - 64
		if cut < 0 {
			cut = 0
		}
		for cut > 0 && !utf8.RuneStart(res.Text[cut]) {
			cut--
		}
		res.Text = res.Text[:cut] + "\n[cut to fit the result size]"
		b, _ = json.Marshal(res)
	}
	r.Data = b
	return r
}

// track registers a running action's cancel under its request id; the returned func
// removes it.
func (m *browserManager) track(requestID string, cancel context.CancelFunc) func() {
	if requestID == "" {
		return func() {}
	}
	m.mu.Lock()
	if m.running == nil {
		m.running = map[string]context.CancelFunc{}
	}
	m.running[requestID] = cancel
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		delete(m.running, requestID)
		m.mu.Unlock()
	}
}

// cancelAction is browser_cancel: the action stops before its dispatch, or stops
// waiting after it; an unknown or finished request is ignored.
func (m *browserManager) cancelAction(requestID string) {
	m.mu.Lock()
	cancel := m.running[requestID]
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}
