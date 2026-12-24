// Package fill finds and fills the login fields of the pinned tab in an isolated world,
// keeps the sign-in window and the secret nodes (DESIGN §36.24).
package fill

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/vault"
)

//go:embed scan.js
var scanJS string

// setFn sets one element through this world's native setter, which framework trackers
// and page overrides do not see, fires the events, and returns only whether it took.
const setFn = `async function (v, origin) {
  if (location.origin !== origin) return false;
  const el = this, proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  const d = Object.getOwnPropertyDescriptor(proto, "value");
  try { el.focus({ preventScroll: true }); } catch (e) {}
  el.dispatchEvent(new InputEvent("beforeinput", { bubbles: true, cancelable: true, composed: true, inputType: "insertText" }));
  d.set.call(el, v);
  el.dispatchEvent(new InputEvent("input", { bubbles: true, composed: true, inputType: "insertText" }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
  await new Promise((r) => setTimeout(r, 30));
  return d.get.call(el) === v;
}`

const objectGroup = "mado-fill"

// maxFrames bounds the frames scanned per step.
const maxFrames = 16

// Frame kinds (FillReport.Frame).
const (
	FrameTop         = "top"
	FrameSameOrigin  = "same_origin"
	FrameCrossOrigin = "cross_origin"
)

// codeErr is a refusal with a reason code; vault.FillCode reads it.
type codeErr string

func (c codeErr) Error() string    { return "fill: " + string(c) }
func (c codeErr) FillCode() string { return string(c) }

// errNotSet: an element did not hold the value after it was set.
var errNotSet = errors.New("fill: a field did not take the value")

// StepFact is one step for the worker's release log: kinds and codes only.
type StepFact struct {
	RequestID, User, Ref, Origin string
	Step                         int
	Kinds                        []string
	Frame                        string
	Code                         string
}

// Options configure an Engine.
type Options struct {
	Conn      cdp.Conn
	TabID     string // the pinned tab's target id
	SessionID string // a flatten session already attached to it; "" = the engine attaches its own
	Now       func() time.Time
	OnBusy    func(busy bool)  // true before a fill touches the page, false after
	OnStep    func(f StepFact) // every fill and step, for the release log
}

// Engine is the filler of one browser instance.
type Engine struct {
	conn   cdp.Conn
	now    func() time.Time
	onBusy func(bool)
	onStep func(StepFact)

	op sync.Mutex // one fill, step or probe at a time

	mu       sync.Mutex
	tabID    string
	session  string
	own      bool              // the engine attached session itself
	ready    bool              // Page.enable and auto-attach done on session
	children map[string]string // child (out-of-process frame) session -> target id
	win      *window
	secrets  map[string][]Node
	unsub    []func()
	closed   bool
}

// New builds an engine; nothing is sent until the first call.
func New(o Options) *Engine {
	if o.Now == nil {
		o.Now = time.Now
	}
	e := &Engine{conn: o.Conn, now: o.Now, onBusy: o.OnBusy, onStep: o.OnStep, tabID: o.TabID, session: o.SessionID,
		children: map[string]string{}, secrets: map[string][]Node{}}
	e.unsub = append(e.unsub,
		o.Conn.Subscribe("Page.frameNavigated", e.onNavigated),
		o.Conn.Subscribe("Page.frameDetached", e.onFrameDetached),
		o.Conn.Subscribe("Target.attachedToTarget", e.onAttached),
		o.Conn.Subscribe("Target.detachedFromTarget", e.onDetached))
	return e
}

// SetTab pins another tab (the tabs action's switch): the window closes; the secret nodes of
// every tab stay until their documents go.
func (e *Engine) SetTab(tabID, sessionID string) {
	e.op.Lock()
	defer e.op.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if tabID == e.tabID && sessionID == e.session {
		return
	}
	e.closeLocked()
	e.detachOwnLocked()
	e.tabID, e.session, e.ready, e.children = tabID, sessionID, false, map[string]string{}
}

// Close zeroes the window and stops listening (the instance detached).
func (e *Engine) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	e.closed = true
	e.closeLocked()
	e.detachOwnLocked()
	for _, u := range e.unsub {
		u()
	}
	e.secrets = map[string][]Node{}
}

func (e *Engine) detachOwnLocked() {
	if e.own && e.session != "" {
		s := e.session
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = e.conn.Call(ctx, "", "Target.detachFromTarget", map[string]any{"sessionId": s}, nil)
		}()
	}
	e.own = false
}

// closeLocked ends the window, zeroing what it held.
func (e *Engine) closeLocked() {
	if e.win != nil {
		e.win.zero()
		if e.win.timer != nil {
			e.win.timer.Stop()
		}
		e.win = nil
	}
}

// WindowOpen reports an open window and whether it still holds a secret for a step.
func (e *Engine) WindowOpen() (open, holds bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.win == nil || e.win.expired(e.now()) {
		return false, false
	}
	return true, e.win.holds()
}

// Marker is the post-fill submission marker while the window is open.
func (e *Engine) Marker() (Marker, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.win == nil || e.win.expired(e.now()) {
		return Marker{}, false
	}
	return e.win.marker(), true
}

// --- events (on the connection's reader: short, never blocking)

func (e *Engine) mine(session string) (top bool, ok bool) {
	if session == e.session && session != "" {
		return true, true
	}
	_, ok = e.children[session]
	return false, ok
}

func (e *Engine) onNavigated(session string, raw json.RawMessage) {
	var ev struct {
		Frame struct {
			ID       string `json:"id"`
			ParentID string `json:"parentId"`
			URL      string `json:"url"`
		} `json:"frame"`
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	top, ok := e.mine(session)
	if !ok {
		return
	}
	if top && ev.Frame.ParentID == "" {
		// A new top document: its elements are gone, and leaving the origin ends the window.
		delete(e.secrets, e.tabID)
		if e.win != nil && proto.CanonicalOrigin(ev.Frame.URL) != e.win.origin {
			e.closeLocked()
		}
		return
	}
	e.forgetFrame(e.tabID, ev.Frame.ID)
}

func (e *Engine) onFrameDetached(session string, raw json.RawMessage) {
	var ev struct {
		FrameID string `json:"frameId"`
		Reason  string `json:"reason"`
	}
	if json.Unmarshal(raw, &ev) != nil || ev.Reason == "swap" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.mine(session); ok {
		e.forgetFrame(e.tabID, ev.FrameID)
	}
}

func (e *Engine) onAttached(session string, raw json.RawMessage) {
	var ev struct {
		SessionID  string `json:"sessionId"`
		TargetInfo struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
		} `json:"targetInfo"`
	}
	if json.Unmarshal(raw, &ev) != nil || ev.TargetInfo.Type != "iframe" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.mine(session); ok {
		e.children[ev.SessionID] = ev.TargetInfo.TargetID
	}
}

func (e *Engine) onDetached(_ string, raw json.RawMessage) {
	var ev struct {
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if id, ok := e.children[ev.SessionID]; ok {
		delete(e.children, ev.SessionID)
		e.forgetFrame(e.tabID, id)
	}
}

// --- the tab

// ensure attaches the engine's session when it has none and enables what it needs.
func (e *Engine) ensure(ctx context.Context) (tabID, session string, err error) {
	e.mu.Lock()
	tabID, session, ready, closed := e.tabID, e.session, e.ready, e.closed
	e.mu.Unlock()
	if closed {
		return "", "", errors.New("fill: closed")
	}
	if tabID == "" {
		return "", "", errors.New("fill: no tab")
	}
	if session == "" {
		// A session of its own: the shared one (conn.Attach) belongs to the actions
		// provider and the view, and detaching it would cut them off the tab.
		var r struct {
			SessionID string `json:"sessionId"`
		}
		if err := e.conn.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": tabID, "flatten": true}, &r); err != nil {
			return "", "", err
		}
		s := r.SessionID
		e.mu.Lock()
		if e.session == "" && e.tabID == tabID {
			e.session, e.own = s, true
		}
		session = e.session
		e.mu.Unlock()
	}
	if !ready {
		if err := e.conn.Call(ctx, session, "Page.enable", nil, nil); err != nil {
			return "", "", err
		}
		// Out-of-process frames (cross-site iframes) become sessions of their own.
		_ = e.conn.Call(ctx, session, "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": false, "flatten": true}, nil)
		e.mu.Lock()
		if e.session == session {
			e.ready = true
		}
		e.mu.Unlock()
	}
	return tabID, session, nil
}

// TopURL is the pinned tab's top-frame URL as the browser process knows it.
func (e *Engine) TopURL(ctx context.Context) (string, error) {
	e.mu.Lock()
	tabID := e.tabID
	e.mu.Unlock()
	if tabID == "" {
		return "", errors.New("fill: no tab")
	}
	var r struct {
		TargetInfo struct {
			URL string `json:"url"`
		} `json:"targetInfo"`
	}
	if err := e.conn.Call(ctx, "", "Target.getTargetInfo", map[string]any{"targetId": tabID}, &r); err != nil {
		return "", err
	}
	if r.TargetInfo.URL == "" {
		return "", errors.New("fill: no page")
	}
	return r.TargetInfo.URL, nil
}

type frameRef struct {
	session, id, url, origin, kind string
}

type frameTree struct {
	Frame struct {
		ID             string `json:"id"`
		ParentID       string `json:"parentId"`
		URL            string `json:"url"`
		SecurityOrigin string `json:"securityOrigin"`
	} `json:"frame"`
	ChildFrames []frameTree `json:"childFrames"`
}

// frames lists the tab's frames: the top one, then same-origin ones, then the others,
// including out-of-process frames from their own sessions.
func (e *Engine) frames(ctx context.Context, session string) ([]frameRef, error) {
	var top frameTree
	var res struct {
		FrameTree frameTree `json:"frameTree"`
	}
	if err := e.conn.Call(ctx, session, "Page.getFrameTree", nil, &res); err != nil {
		return nil, err
	}
	top = res.FrameTree
	topOrigin := proto.CanonicalOrigin(top.Frame.SecurityOrigin)
	if topOrigin == "" {
		topOrigin = proto.CanonicalOrigin(top.Frame.URL)
	}
	var all []frameRef
	seen := map[string]bool{}
	var walk func(s string, t frameTree, isTop bool)
	walk = func(s string, t frameTree, isTop bool) {
		if len(all) >= 4*maxFrames || seen[t.Frame.ID] {
			return
		}
		seen[t.Frame.ID] = true
		o := proto.CanonicalOrigin(t.Frame.SecurityOrigin)
		kind := FrameCrossOrigin
		switch {
		case isTop:
			kind = FrameTop
		case o != "" && o == topOrigin:
			kind = FrameSameOrigin
		}
		all = append(all, frameRef{session: s, id: t.Frame.ID, url: t.Frame.URL, origin: o, kind: kind})
		for _, c := range t.ChildFrames {
			walk(s, c, false)
		}
	}
	walk(session, top, true)
	e.mu.Lock()
	var kids []string
	for s := range e.children {
		kids = append(kids, s)
	}
	e.mu.Unlock()
	for _, s := range kids {
		var cr struct {
			FrameTree frameTree `json:"frameTree"`
		}
		if e.conn.Call(ctx, s, "Page.getFrameTree", nil, &cr) != nil {
			continue
		}
		// The frame's own entry in the page's tree (if any) belongs to this session.
		for i := range all {
			if all[i].id == cr.FrameTree.Frame.ID {
				all = append(all[:i], all[i+1:]...)
				delete(seen, cr.FrameTree.Frame.ID)
				break
			}
		}
		walk(s, cr.FrameTree, false)
	}
	var out []frameRef
	for _, kind := range []string{FrameTop, FrameSameOrigin, FrameCrossOrigin} {
		for _, f := range all {
			if f.kind == kind && len(out) < maxFrames {
				out = append(out, f)
			}
		}
	}
	return out, nil
}

// scanned is one frame's scan in its isolated world.
type scanned struct {
	fr    frameRef
	ctxID int
	scan  Scan
	plan  Plan
}

func (e *Engine) scan(ctx context.Context, fr frameRef) (*scanned, error) {
	var w struct {
		ID int `json:"executionContextId"`
	}
	if err := e.conn.Call(ctx, fr.session, "Page.createIsolatedWorld",
		map[string]any{"frameId": fr.id, "worldName": "mado-fill", "grantUniveralAccess": false}, &w); err != nil {
		return nil, err
	}
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails json.RawMessage `json:"exceptionDetails"`
	}
	if err := e.conn.Call(ctx, fr.session, "Runtime.evaluate",
		map[string]any{"expression": scanJS, "contextId": w.ID, "returnByValue": true, "silent": true}, &r); err != nil {
		return nil, err
	}
	if len(r.ExceptionDetails) > 0 {
		return nil, errors.New("fill: the scan failed in the page")
	}
	s := &scanned{fr: fr, ctxID: w.ID}
	if err := json.Unmarshal(r.Result.Value, &s.scan); err != nil {
		return nil, err
	}
	s.plan = Classify(s.scan)
	return s, nil
}

// look scans the tab's frames and picks the one to fill. match says whether a URL
// matches the item; topMatches whether the top frame does. The code is the refusal.
func (e *Engine) look(ctx context.Context, session string, match func(string) bool, topMatches bool) (*scanned, string, string, error) {
	frames, err := e.frames(ctx, session)
	if err != nil {
		return nil, "", "", err
	}
	var scans []*scanned
	title := ""
	for _, fr := range frames {
		s, err := e.scan(ctx, fr)
		if err != nil {
			if fr.kind == FrameTop {
				return nil, "", "", err
			}
			continue
		}
		if fr.kind == FrameTop {
			title = s.scan.Title
		}
		scans = append(scans, s)
	}
	pick, code := decide(scans, match, topMatches)
	if pick == nil && code == proto.VaultNoFields && e.closedShadow(ctx, session) {
		code = proto.VaultClosedShadow
	}
	return pick, code, title, nil
}

// decide applies the frame rules: the top frame first, then same-origin frames, then a
// cross-origin frame only when its origin matches the item and so does the top page.
func decide(scans []*scanned, match func(string) bool, topMatches bool) (*scanned, string) {
	signup, passkey := false, false
	frameRefused := ""
	for _, s := range scans {
		switch {
		case s.plan.Code == proto.VaultSignupForm:
			signup = true
			continue
		case s.plan.Code == proto.VaultPasskeyOnly:
			passkey = true
			continue
		case !s.plan.Fillable():
			continue
		}
		if s.fr.kind == FrameCrossOrigin {
			if s.fr.origin == "" || !match(s.fr.url) {
				if frameRefused == "" {
					frameRefused = proto.VaultFrameOrigin
				}
				continue
			}
			if !topMatches {
				return nil, proto.VaultFramedLogin
			}
		} else if !topMatches {
			return nil, proto.VaultOriginMismatch
		}
		return s, ""
	}
	switch {
	case !topMatches:
		return nil, proto.VaultOriginMismatch
	case frameRefused != "":
		return nil, frameRefused
	case signup:
		return nil, proto.VaultSignupForm
	case passkey:
		return nil, proto.VaultPasskeyOnly
	}
	return nil, proto.VaultNoFields
}

// closedShadow reports a password input inside a closed shadow root, which the page's
// own world cannot reach either; only the protocol's DOM view shows it.
func (e *Engine) closedShadow(ctx context.Context, session string) bool {
	var r struct {
		Root domNode `json:"root"`
	}
	if e.conn.Call(ctx, session, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true}, &r) != nil {
		return false
	}
	var find func(n *domNode, closed bool) bool
	find = func(n *domNode, closed bool) bool {
		if closed && strings.EqualFold(n.NodeName, "input") {
			return true
		}
		for i := range n.ShadowRoots {
			if find(&n.ShadowRoots[i], closed || n.ShadowRoots[i].ShadowRootType == "closed") {
				return true
			}
		}
		for i := range n.Children {
			if find(&n.Children[i], closed) {
				return true
			}
		}
		return false
	}
	return find(&r.Root, false)
}

type domNode struct {
	NodeName       string    `json:"nodeName"`
	ShadowRootType string    `json:"shadowRootType"`
	Children       []domNode `json:"children"`
	ShadowRoots    []domNode `json:"shadowRoots"`
}

// --- setting values

// appendJSONString writes b as a JSON string without making a Go string of it.
func appendJSONString(dst, b []byte) []byte {
	const hexd = "0123456789abcdef"
	dst = append(dst, '"')
	for _, c := range b {
		switch {
		case c == '"' || c == '\\':
			dst = append(dst, '\\', c)
		case c < 0x20 || c == 0x7f:
			dst = append(dst, '\\', 'u', '0', '0', hexd[c>>4], hexd[c&0xf])
		default:
			dst = append(dst, c)
		}
	}
	return append(dst, '"')
}

// set puts value into the scanned element idx and marks the element secret first.
func (e *Engine) set(ctx context.Context, tabID string, s *scanned, idx int, value []byte) error {
	var ev struct {
		Result struct {
			ObjectID string `json:"objectId"`
		} `json:"result"`
	}
	if err := e.conn.Call(ctx, s.fr.session, "Runtime.evaluate", map[string]any{"expression": "globalThis.__madoFill.els[" + strconv.Itoa(idx) + "]",
		"contextId": s.ctxID, "objectGroup": objectGroup, "silent": true}, &ev); err != nil {
		return err
	}
	if ev.Result.ObjectID == "" {
		return errNotSet
	}
	var dn struct {
		Node struct {
			BackendNodeID int64 `json:"backendNodeId"`
		} `json:"node"`
	}
	if err := e.conn.Call(ctx, s.fr.session, "DOM.describeNode", map[string]any{"objectId": ev.Result.ObjectID}, &dn); err != nil {
		return err
	}
	e.mu.Lock()
	e.markSecret(tabID, Node{FrameID: s.fr.id, BackendNodeID: dn.Node.BackendNodeID})
	e.mu.Unlock()
	head, _ := json.Marshal(map[string]any{"objectId": ev.Result.ObjectID, "functionDeclaration": setFn,
		"awaitPromise": true, "returnByValue": true, "silent": true})
	origin, _ := json.Marshal(s.fr.origin)
	buf := make([]byte, 0, len(head)+len(value)*2+len(origin)+32)
	buf = append(buf, head[:len(head)-1]...)
	buf = append(buf, `,"arguments":[{"value":`...)
	buf = appendJSONString(buf, value)
	buf = append(buf, `},{"value":`...)
	buf = append(buf, origin...)
	buf = append(buf, `}]}`...)
	var r struct {
		Result struct {
			Value bool `json:"value"`
		} `json:"result"`
	}
	err := e.conn.Call(ctx, s.fr.session, "Runtime.callFunctionOn", json.RawMessage(buf), &r)
	for i := range buf {
		buf[i] = 0
	}
	if err != nil {
		return err
	}
	if !r.Result.Value {
		return errNotSet
	}
	return nil
}

func (e *Engine) release(s *scanned) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = e.conn.Call(ctx, s.fr.session, "Runtime.releaseObjectGroup", map[string]any{"objectGroup": objectGroup}, nil)
	_ = e.conn.Call(ctx, s.fr.session, "Runtime.evaluate", map[string]any{"expression": "delete globalThis.__madoFill", "contextId": s.ctxID, "silent": true}, nil)
}

// held is what one step may type; owned by the step, zeroed after it.
type held struct {
	user, pw, totp, seed vault.Secret
}

func (h *held) zero() {
	zeroSecret(&h.user)
	zeroSecret(&h.pw)
	zeroSecret(&h.totp)
	zeroSecret(&h.seed)
}

func clone(s vault.Secret) vault.Secret {
	if s.Empty() {
		return nil
	}
	return append(vault.Secret{}, s...)
}

// apply fills the plan of s with h; fresh says the code may come from the seed now.
func (e *Engine) apply(ctx context.Context, tabID string, s *scanned, h *held, fresh bool) error {
	p := &s.plan
	if p.Username != nil && h.user.Empty() {
		switch {
		case p.Password != nil && !h.pw.Empty():
			p.Username = nil // a login without a username: the password alone
		case fresh:
			return codeErr(proto.VaultWindowClosed) // the window no longer holds it
		default:
			return codeErr(proto.VaultNoFields)
		}
	}
	if p.Password != nil && h.pw.Empty() {
		return codeErr(proto.VaultWindowClosed)
	}
	var code vault.Secret
	if len(p.OTP) > 0 {
		if fresh && !h.seed.Empty() {
			code = currentTOTP(h.seed, e.now())
		}
		if code == nil {
			code = clone(h.totp)
		}
		if code == nil {
			return codeErr(proto.VaultCodeNeeded)
		}
		defer code.Zero()
		if len(p.OTP) > 1 && len(p.OTP) != len(code) {
			return codeErr(proto.VaultNoFields)
		}
	}
	if p.Username != nil {
		if err := e.set(ctx, tabID, s, p.Username.Idx, h.user); err != nil {
			return err
		}
	}
	if p.Password != nil {
		if err := e.set(ctx, tabID, s, p.Password.Idx, h.pw); err != nil {
			return err
		}
	}
	if len(p.OTP) == 1 {
		if err := e.set(ctx, tabID, s, p.OTP[0].Idx, code); err != nil {
			return err
		}
	} else {
		for i, f := range p.OTP {
			if err := e.set(ctx, tabID, s, f.Idx, code[i:i+1]); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) busy(on bool) {
	if e.onBusy != nil {
		e.onBusy(on)
	}
}

func (e *Engine) step(f StepFact) {
	if e.onStep != nil {
		e.onStep(f)
	}
}

func report(s *scanned, title string) proto.FillReport {
	r := proto.FillReport{Title: title, Step: StepNone}
	if s != nil {
		r.Step, r.Kinds, r.Frame, r.FrameOrigin = s.plan.Step, s.plan.Kinds(), s.fr.kind, s.fr.origin
	}
	return r
}

func matcher(uris []vault.URI) func(string) bool {
	return func(u string) bool { return vault.Matches(u, uris) == nil }
}

// run is one fill on the page: the origin check, the scan, the frame rules, the values.
func (e *Engine) run(ctx context.Context, rel vault.Release, origin string, h *held, fresh bool) (proto.FillReport, *scanned, error) {
	tabID, session, err := e.ensure(ctx)
	if err != nil {
		return proto.FillReport{}, nil, err
	}
	top, err := e.TopURL(ctx)
	if err != nil {
		return proto.FillReport{}, nil, codeErr(proto.VaultNoBrowser)
	}
	if proto.CanonicalOrigin(top) != origin {
		return proto.FillReport{}, nil, codeErr(proto.VaultNavigated)
	}
	match := matcher(rel.URIs)
	pick, code, title, err := e.look(ctx, session, match, match(top))
	if err != nil {
		return proto.FillReport{}, nil, err
	}
	if code != "" {
		return report(pick, title), nil, codeErr(code)
	}
	defer e.release(pick)
	err = e.apply(ctx, tabID, pick, h, fresh)
	return report(pick, title), pick, err
}

// Fill is an approved release (vault.Filler): it fills the step the page shows and
// opens the sign-in window. A username alone answers next_step.
func (e *Engine) Fill(ctx context.Context, c *vault.Credential) error {
	e.op.Lock()
	defer e.op.Unlock()
	e.mu.Lock()
	e.closeLocked() // a new approval replaces any window
	e.mu.Unlock()
	e.busy(true)
	defer e.busy(false)
	h := &held{user: clone(c.Username), pw: clone(c.Password), totp: clone(c.TOTP), seed: clone(c.TOTPSeed)}
	rep, pick, err := e.run(ctx, c.Release, c.Release.Origin, h, false)
	fact := StepFact{RequestID: c.Release.RequestID, User: c.Release.User, Ref: c.Release.Ref, Origin: c.Release.Origin, Step: 1,
		Kinds: rep.Kinds, Frame: rep.Frame, Code: codeOf(err)}
	if err != nil {
		h.zero()
		e.step(fact)
		return err
	}
	e.mu.Lock()
	w := &window{rel: c.Release, tabID: e.tabID, origin: c.Release.Origin, frameOrigin: pick.fr.origin, frameID: pick.fr.id,
		opened: e.now(), user: h.user, pw: h.pw, totp: h.totp, seed: h.seed}
	w.rel.URIs = append([]vault.URI(nil), c.Release.URIs...)
	w.keep(rep.Kinds)
	e.win = w
	w.timer = time.AfterFunc(WindowTTL, func() { e.expire(w) })
	next := rep.Step == StepUsername
	e.mu.Unlock()
	if next {
		fact.Code = proto.VaultNextStep
		e.step(fact)
		return codeErr(proto.VaultNextStep)
	}
	e.step(fact)
	return nil
}

func (e *Engine) expire(w *window) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.win == w {
		e.closeLocked()
	}
}

func codeOf(err error) string {
	switch {
	case err == nil:
		return proto.VaultOK
	case vault.FillCode(err) != "":
		return vault.FillCode(err)
	}
	return proto.VaultFillFailed
}

// Step fills the next page of a sign-in under the open window, without a new approval.
// sessionID is the chat session asking; ref the login. The code is a vault reason code.
func (e *Engine) Step(ctx context.Context, sessionID, ref string) (proto.FillReport, string) {
	e.op.Lock()
	defer e.op.Unlock()
	e.mu.Lock()
	w := e.win
	if code := w.admit(e.now(), e.tabID, sessionID, ref); code != "" {
		if w != nil && (w.expired(e.now()) || w.steps >= MaxSteps || w.tabID != e.tabID) {
			e.closeLocked()
		}
		e.mu.Unlock()
		return proto.FillReport{}, code
	}
	h := &held{user: clone(w.user), pw: clone(w.pw), totp: clone(w.totp), seed: clone(w.seed)}
	rel, origin := w.rel, w.origin
	w.steps++ // every attempt counts
	e.mu.Unlock()
	defer h.zero()
	e.busy(true)
	defer e.busy(false)
	rep, pick, err := e.run(ctx, rel, origin, h, true)
	code := codeOf(err)
	e.mu.Lock()
	switch {
	case e.win != w:
		code = proto.VaultWindowClosed // closed while the step ran (navigation away, expiry)
	case code == proto.VaultNavigated || code == proto.VaultOriginMismatch || code == proto.VaultFramedLogin || code == proto.VaultFrameOrigin:
		e.closeLocked()
	case err == nil:
		w.steps--
		w.keep(rep.Kinds)
		w.frameOrigin, w.frameID = pick.fr.origin, pick.fr.id
		if rep.Step == StepUsername {
			code = proto.VaultNextStep
		}
	}
	if e.win != nil {
		rep.Window, rep.Steps = true, e.win.steps
	}
	e.mu.Unlock()
	e.step(StepFact{RequestID: rel.RequestID, User: rel.User, Ref: rel.Ref, Origin: origin, Step: rep.Steps, Kinds: rep.Kinds, Frame: rep.Frame, Code: code})
	return rep, code
}

// Probe reports, without filling, what a fill would do (for the card); match says
// whether a URL matches the login, nil skips the frame rules.
func (e *Engine) Probe(ctx context.Context, match func(string) bool) (proto.FillReport, string) {
	e.op.Lock()
	defer e.op.Unlock()
	_, session, err := e.ensure(ctx)
	if err != nil {
		return proto.FillReport{}, proto.VaultNoBrowser
	}
	top, err := e.TopURL(ctx)
	if err != nil {
		return proto.FillReport{}, proto.VaultNoBrowser
	}
	if match == nil {
		match = func(string) bool { return true }
	}
	pick, code, title, err := e.look(ctx, session, match, match(top))
	if err != nil {
		return proto.FillReport{}, proto.VaultFillFailed
	}
	if pick != nil {
		e.release(pick)
	}
	rep := report(pick, title)
	if open, _ := e.WindowOpen(); open {
		rep.Window = true
	}
	if code == "" {
		code = proto.VaultOK
	}
	return rep, code
}
