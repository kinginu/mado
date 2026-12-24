package axtree

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Effect is what an action visibly did, so the model needs no snapshot after each.
type Effect struct {
	Navigated  bool     // a new document in the tab
	URLChanged bool     // the URL changed (same-document navigations too)
	Loading    bool     // the load did not finish within the load timeout
	NewTabs    []Tab    // pages opened meanwhile (not switched to)
	Dialogs    []string // dialog types handled (alert, confirm, prompt, beforeunload)
	Downloads  []string // file names of downloads that began
	Appeared   []string // snapshot lines of interactive elements that appeared (with refs)
	Notes      []string // fixed notes: a modal dialog, a bot check, a PDF (no page text)
}

// Tab is one page target.
type Tab struct {
	ID       string // short id ("t1") the model uses
	TargetID string
	Host     string
	Path     string
	Title    string
	Active   bool
}

func (p *Page) tabID(target string) string {
	if p.opt.TabIDs != nil {
		return p.opt.TabIDs.ID(target)
	}
	if id, ok := p.tabIDs[target]; ok {
		return id
	}
	p.nextTab++
	id := "t" + strconv.Itoa(p.nextTab)
	p.tabIDs[target], p.tabRev[id] = id, target
	return id
}

// tabTarget is the target of a short tab id.
func (p *Page) tabTarget(id string) (string, bool) {
	if p.opt.TabIDs != nil {
		return p.opt.TabIDs.Target(id)
	}
	t, ok := p.tabRev[id]
	return t, ok
}

// TabIDs gives tabs short ids ("t1") that every part naming a tab shares: the
// model's results, the panel's tab list and the action log.
type TabIDs struct {
	mu       sync.Mutex
	fwd, rev map[string]string
	next     int
}

// ID is the short id of a target (assigned on first use).
func (r *TabIDs) ID(target string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fwd == nil {
		r.fwd, r.rev = map[string]string{}, map[string]string{}
	}
	if id, ok := r.fwd[target]; ok {
		return id
	}
	r.next++
	id := "t" + strconv.Itoa(r.next)
	r.fwd[target], r.rev[id] = id, target
	return id
}

// Target is the target of a short id (a target id is accepted as itself).
func (r *TabIDs) Target(id string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.rev[id]; ok {
		return t, true
	}
	_, ok := r.fwd[id]
	return id, ok
}

type mark struct {
	url, loader       string
	loads, nav, stops int
}

func (p *Page) mark(ctx context.Context) mark {
	st, _ := p.state(ctx)
	p.ev.Lock()
	defer p.ev.Unlock()
	p.newTabs, p.dialogs, p.downs = nil, nil, nil
	if st.FrameID != "" {
		p.mainFrame = st.FrameID
	}
	return mark{url: st.URL, loader: st.Loader, loads: p.loads, nav: p.navStart, stops: p.stops}
}

// settle waits for a navigation the action started (if any) and reports the effect.
func (p *Page) settle(ctx context.Context, m mark, scan bool) (State, Effect) {
	var ef Effect
	deadline := time.Now().Add(p.opt.SettleTime)
	navigating := false
	for time.Now().Before(deadline) && ctx.Err() == nil {
		p.ev.Lock()
		navigating = p.navStart != m.nav || p.loads != m.loads
		p.ev.Unlock()
		if navigating {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if navigating {
		ef.Loading = !p.waitLoad(ctx, m)
	}
	st, _ := p.state(ctx)
	n := p.notes(ctx, st.FrameID)
	n.Modal = "" // page text stays in snapshots, where it is marked
	ef.Notes = n.Lines()
	ef.Navigated = st.Loader != m.loader
	ef.URLChanged = st.URL != m.url
	p.ev.Lock()
	tabs, dialogs, downs := p.newTabs, p.dialogs, p.downs
	p.newTabs, p.dialogs, p.downs = nil, nil, nil
	p.ev.Unlock()
	ef.Dialogs, ef.Downloads = dialogs, downs
	if len(tabs) > 0 {
		all, _ := p.listTabs(ctx)
		for _, t := range all {
			for _, id := range tabs {
				if t.TargetID == id {
					ef.NewTabs = append(ef.NewTabs, t)
				}
			}
		}
	}
	if ef.Navigated {
		p.lastSet = nil
	} else if scan {
		ef.Appeared, _ = p.appeared(ctx, 10)
	}
	return st, ef
}

// waitLoad waits until the main frame loaded a new document, stopped loading, or a
// download began; false on the load timeout.
func (p *Page) waitLoad(ctx context.Context, m mark) bool {
	deadline := time.Now().Add(p.opt.LoadTimeout)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		p.ev.Lock()
		loaded := p.loads != m.loads
		down := len(p.downs) > 0 || p.stops != m.stops
		p.ev.Unlock()
		if loaded || down {
			return true
		}
		st, err := p.state(ctx)
		if err == nil && st.Loader != m.loader && !st.Loading {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// --- navigation

// Open loads an http(s) URL in the pinned tab.
func (p *Page) Open(ctx context.Context, raw string) (State, Effect, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return State{}, Effect{}, ErrBadURL
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.mark(ctx)
	var r struct {
		LoaderID  string `json:"loaderId"`
		ErrorText string `json:"errorText"`
	}
	if err := p.call(ctx, p.session, "Page.navigate", map[string]any{"url": u.String()}, &r); err != nil {
		return State{}, Effect{}, err
	}
	if r.ErrorText != "" && r.ErrorText != "net::ERR_ABORTED" {
		st, _ := p.state(ctx)
		return st, Effect{}, &NavError{Code: safeName(r.ErrorText)}
	}
	ef := Effect{}
	if r.LoaderID != "" && !p.waitLoad(ctx, m) {
		ef.Loading = true
	}
	st, ef2 := p.settle(ctx, m, false)
	ef2.Loading = ef2.Loading || ef.Loading
	return st, ef2, nil
}

// Back goes one entry back in the tab's history.
func (p *Page) Back(ctx context.Context) (State, Effect, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var h struct {
		CurrentIndex int `json:"currentIndex"`
		Entries      []struct {
			ID int `json:"id"`
		} `json:"entries"`
	}
	if err := p.call(ctx, p.session, "Page.getNavigationHistory", nil, &h); err != nil {
		return State{}, Effect{}, err
	}
	m := p.mark(ctx)
	if h.CurrentIndex <= 0 || h.CurrentIndex >= len(h.Entries) {
		st, _ := p.state(ctx)
		return st, Effect{}, nil
	}
	if err := p.call(ctx, p.session, "Page.navigateToHistoryEntry", map[string]any{"entryId": h.Entries[h.CurrentIndex-1].ID}, nil); err != nil {
		return State{}, Effect{}, err
	}
	st, ef := p.settle(ctx, m, false)
	return st, ef, nil
}

// --- element actions

// prepare resolves a ref for an action: attached, visible, enabled, scrolled into
// view and not covered; it returns the entry and the click point in the top-level
// viewport.
func (p *Page) prepare(ctx context.Context, ref string, needEnabled bool) (*refEntry, Element, float64, float64, error) {
	el, err := p.resolve(ctx, ref)
	if err != nil {
		return nil, el, 0, 0, err
	}
	e := p.refs[ref]
	if needEnabled && el.Disabled {
		return nil, el, 0, 0, ErrDisabled
	}
	_ = p.call(ctx, e.Session, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": e.Backend}, nil)
	obj, err := p.objectFor(ctx, e)
	if err != nil {
		return nil, el, 0, 0, err
	}
	var hit struct {
		OK    bool    `json:"ok"`
		Why   string  `json:"why"`
		Cover string  `json:"cover"`
		X     float64 `json:"x"`
		Y     float64 `json:"y"`
	}
	if err := p.callOn(ctx, e.Session, obj, hitTestJS, nil, &hit); err != nil {
		if errors.Is(err, ErrTimeout) {
			return nil, el, 0, 0, err
		}
		return nil, el, 0, 0, ErrStaleRef
	}
	switch hit.Why {
	case "hidden", "offscreen":
		return nil, el, 0, 0, ErrNotVisible
	case "covered":
		return nil, el, 0, 0, &CoveredError{Cover: RedactCards(hit.Cover)}
	}
	off, err := p.frameOffset(ctx, e)
	if err != nil {
		return nil, el, 0, 0, err
	}
	return e, el, hit.X + off.X, hit.Y + off.Y, nil
}

// hitTestJS checks the element's centre is visible and hits the element (or its
// label or shadow tree) in its own document, and returns the frame-local point.
const hitTestJS = `function () {
  const el = this, b = el.getBoundingClientRect(), cs = getComputedStyle(el);
  if (b.width <= 0 || b.height <= 0 || cs.visibility === 'hidden' || cs.display === 'none') return {ok: false, why: 'hidden'};
  const vw = el.ownerDocument.defaultView;
  const x = Math.min(Math.max(b.x + b.width / 2, b.x + 1), b.right - 1), y = Math.min(Math.max(b.y + b.height / 2, b.y + 1), b.bottom - 1);
  if (x < 0 || y < 0 || x > vw.innerWidth || y > vw.innerHeight) return {ok: false, why: 'offscreen'};
  const root = el.getRootNode();
  const hit = root.elementFromPoint ? root.elementFromPoint(x, y) : el.ownerDocument.elementFromPoint(x, y);
  if (!hit) return {ok: false, why: 'offscreen'};
  for (let h = hit; h; h = h.parentNode || h.host) if (h === el) return {ok: true, x, y};
  if (el.labels && Array.from(el.labels).some(l => l === hit || l.contains(hit))) return {ok: true, x, y};
  const val = (hit.localName === 'input' && !/^(submit|button|reset)$/i.test(hit.type)) || hit.localName === 'textarea' ? '' : hit.value;
  const name = String(hit.getAttribute('aria-label') || hit.innerText || val || '').trim().replace(/\s+/g, ' ').slice(0, 80);
  return {ok: false, why: 'covered', cover: hit.localName + (hit.id ? '#' + hit.id : '') + (name ? ' "' + name + '"' : '')};
}`

// Click clicks the element's centre with real mouse events; between the press and
// the release the element is hit-tested again, and a click whose element moved or was
// covered meanwhile is released elsewhere and refused.
func (p *Page) Click(ctx context.Context, ref string) (State, Effect, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, _, x, y, err := p.prepare(ctx, ref, true)
	if err != nil {
		return State{}, Effect{}, err
	}
	m := p.mark(ctx)
	if err := p.verifiedClick(ctx, e, x, y); err != nil {
		return State{}, Effect{}, err
	}
	st, ef := p.settle(ctx, m, true)
	return st, ef, nil
}

// dispatchCtx lets an input sequence that has started finish even if the action is
// cancelled, so a press is never left without its release; not yet started, it is dropped.
func dispatchCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx.Err() != nil {
		return ctx, func() {}
	}
	return context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
}

// verifiedClick presses at (x, y), checks that the press landed on e's element, and
// releases there; otherwise it releases at the viewport's corner (no click on the
// element) and answers CoveredError.
func (p *Page) verifiedClick(ctx context.Context, e *refEntry, x, y float64) error {
	ctx, done := dispatchCtx(ctx)
	defer done()
	for _, ev := range []map[string]any{
		{"type": "mouseMoved", "x": x, "y": y},
		{"type": "mousePressed", "x": x, "y": y, "button": "left", "buttons": 1, "clickCount": 1},
	} {
		if err := p.call(ctx, p.session, "Input.dispatchMouseEvent", ev, nil); err != nil {
			return err
		}
	}
	ok := false
	if obj, err := p.objectFor(ctx, e); err == nil {
		var hit struct {
			OK bool    `json:"ok"`
			X  float64 `json:"x"`
			Y  float64 `json:"y"`
		}
		if p.callOn(ctx, e.Session, obj, hitTestJS, nil, &hit) == nil && hit.OK {
			if off, err := p.frameOffset(ctx, e); err == nil {
				dx, dy := hit.X+off.X-x, hit.Y+off.Y-y
				ok = dx*dx+dy*dy < 4
			}
		}
	}
	rx, ry := x, y
	if !ok {
		rx, ry = 0, 0
		_ = p.call(ctx, p.session, "Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": rx, "y": ry, "buttons": 1}, nil)
	}
	if err := p.call(ctx, p.session, "Input.dispatchMouseEvent", map[string]any{"type": "mouseReleased", "x": rx, "y": ry,
		"button": "left", "buttons": 0, "clickCount": 1}, nil); err != nil {
		return err
	}
	if !ok {
		return &CoveredError{Cover: "the element moved or was covered during the click"}
	}
	return nil
}

// setValueJS sets a value through the native setter (date, time, range, color and
// other pickers that do not take typed text) and fires input and change.
const setValueJS = `function (v) {
  const el = this, proto = el.localName === 'textarea' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  Object.getOwnPropertyDescriptor(proto, 'value').set.call(el, v);
  el.dispatchEvent(new Event('input', {bubbles: true, composed: true}));
  el.dispatchEvent(new Event('change', {bubbles: true}));
  return el.value === v;
}`

// selectAllJS focuses the element and selects its content, so typed text replaces it.
const selectAllJS = `function () {
  const el = this;
  el.focus();
  if (typeof el.select === 'function') { el.select(); return true; }
  if (el.isContentEditable) { const r = el.ownerDocument.createRange(); r.selectNodeContents(el); const s = el.ownerDocument.getSelection(); s.removeAllRanges(); s.addRange(r); return true; }
  return false;
}`

const changeJS = `function () { this.dispatchEvent(new Event('change', {bubbles: true})); return true; }`

const focusJS = `function () {
  this.focus();
  let a = this.ownerDocument.activeElement;
  while (a && a.shadowRoot && a.shadowRoot.activeElement) a = a.shadowRoot.activeElement;
  return a === this;
}`

var pickerTypes = map[string]bool{"date": true, "time": true, "datetime-local": true, "month": true, "week": true, "color": true, "range": true}

// Fill replaces the field's value with text, inserted as text (no key events).
func (p *Page) Fill(ctx context.Context, ref, text string) (State, Effect, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, el, _, _, err := p.prepare(ctx, ref, true)
	if err != nil {
		return State{}, Effect{}, err
	}
	if el.Secret != SecretNone {
		return State{}, Effect{}, ErrSecretField
	}
	if !textTarget(el) {
		return State{}, Effect{}, ErrNotEditable // a form, a wrapper: the text would go to whatever has the focus
	}
	if text, err = checkText(el, text); err != nil {
		return State{}, Effect{}, err
	}
	obj, err := p.objectFor(ctx, e)
	if err != nil {
		return State{}, Effect{}, err
	}
	m := p.mark(ctx)
	if el.Tag == "input" && pickerTypes[el.InputType] {
		var ok bool
		if err := p.callOn(ctx, e.Session, obj, setValueJS, []any{text}, &ok); err != nil {
			return State{}, Effect{}, err
		}
	} else {
		if err := p.callOn(ctx, e.Session, obj, selectAllJS, nil, nil); err != nil {
			return State{}, Effect{}, err
		}
		if err := p.insertChecked(ctx, e, text, true); err != nil {
			return State{}, Effect{}, err
		}
		_ = p.callOn(ctx, e.Session, obj, changeJS, nil, nil)
	}
	st, ef := p.settle(ctx, m, true)
	return st, ef, nil
}

// insertChecked inserts text into e, which the caller resolved and found to be an
// editable field and no secret one. One script task checks that e itself has the
// focus, holds the focus there, inserts with execCommand and verifies that the field
// still has the focus afterwards. Page handlers run inside execCommand (beforeinput,
// input); the lock and the final check catch one that moves the focus, and the text
// then counts as not inserted. There is no fallback: a field execCommand cannot
// insert into is refused. Empty text with clear deletes the selection.
func (p *Page) insertChecked(ctx context.Context, e *refEntry, text string, clear bool) error {
	if text == "" && !clear {
		return nil
	}
	obj, err := p.objectFor(ctx, e)
	if err != nil {
		return err
	}
	var out string
	if err := p.callOn(ctx, e.Session, obj, insertJS, []any{text}, &out); err != nil {
		return err
	}
	switch out {
	case "ok":
		return nil
	case "moved":
		return ErrFocusMoved
	case "secret":
		return ErrSecretField
	}
	return ErrNotEditable
}

// insertJS: this is the field; the focused element must be exactly it.
const insertJS = `function (text) {
  const el = this, doc = el.ownerDocument;
  const deep = () => { let a = doc.activeElement; while (a && a.shadowRoot && a.shadowRoot.activeElement) a = a.shadowRoot.activeElement; return a; };
  if (deep() !== el) return 'moved';
  const t = String(el.type || '').toLowerCase(), ac = String(el.getAttribute('autocomplete') || ''),
    nm = (el.getAttribute('name') || '') + ' ' + (el.id || '');
  let masked = false;
  try { const ts = getComputedStyle(el).webkitTextSecurity; masked = !!ts && ts !== 'none'; } catch (e) {}
  if (t === 'password' || masked || /(cc-|one-time-code|current-password)/i.test(ac) || /(card.?num|cardnumber|cvc|cvv|csc|security.?code)/i.test(nm)) return 'secret';
  const back = () => { try { el.focus(); } catch (e) {} };
  el.addEventListener('blur', back, true);
  let ok;
  try { ok = text === '' ? doc.execCommand('delete', false) : doc.execCommand('insertText', false, text); }
  finally { el.removeEventListener('blur', back, true); }
  if (deep() !== el) return 'moved';
  return ok ? 'ok' : 'unsupported';
}`

// Type inserts text at the caret as text: no key events, so a line break never
// presses Enter and a tab never moves the focus (both refused for single-line fields).
func (p *Page) Type(ctx context.Context, ref, text string) (State, Effect, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, el, _, _, err := p.prepare(ctx, ref, true)
	if err != nil {
		return State{}, Effect{}, err
	}
	if el.Secret != SecretNone {
		return State{}, Effect{}, ErrSecretField
	}
	if !textTarget(el) {
		return State{}, Effect{}, ErrNotEditable // a form, a wrapper: the text would go to whatever has the focus
	}
	if text, err = checkText(el, text); err != nil {
		return State{}, Effect{}, err
	}
	obj, err := p.objectFor(ctx, e)
	if err != nil {
		return State{}, Effect{}, err
	}
	var focused bool
	if err := p.callOn(ctx, e.Session, obj, focusJS, nil, &focused); err != nil {
		return State{}, Effect{}, err
	}
	if !focused {
		return State{}, Effect{}, ErrFocusMoved
	}
	m := p.mark(ctx)
	if err := p.insertChecked(ctx, e, text, false); err != nil {
		return State{}, Effect{}, err
	}
	st, ef := p.settle(ctx, m, true)
	return st, ef, nil
}

// ErrKeyAborted: the page did not take the key in time, or the guard stopped it after
// its keydown; the key was released and nothing more was sent.
var ErrKeyAborted = errors.New("axtree: the key press was stopped before it finished")

// key presses one key with modifiers, bounded by dispatchCtx. The keydown and the
// character go separately: between them an armed guard is asked whether the key may go
// on (a keydown listener may have moved the focus or emptied the document). On any
// failure the keys pressed so far are released.
func (p *Page) key(ctx context.Context, k keyDef, mods int) (err error) {
	ctx, done := dispatchCtx(ctx)
	defer done()
	var down []map[string]any // what to release
	defer func() {
		if err == nil {
			return
		}
		rctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		for i := len(down) - 1; i >= 0; i-- {
			_ = p.call(rctx, p.session, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": down[i]["key"], "code": down[i]["code"],
				"windowsVirtualKeyCode": down[i]["windowsVirtualKeyCode"]}, nil)
		}
		if ctx.Err() != nil && !errors.Is(err, ErrFocusMoved) && !errors.Is(err, ErrSecretField) && !errors.Is(err, ErrUnguarded) {
			err = ErrKeyAborted
		}
	}()
	for _, bit := range []int{2, 1, 4, 8} {
		if mods&bit != 0 {
			mk := modifierKeys[bit]
			ev := map[string]any{"type": "rawKeyDown", "key": mk.Key, "code": mk.Code, "windowsVirtualKeyCode": mk.KeyCode, "modifiers": mods}
			down = append(down, ev)
			if err := p.call(ctx, p.session, "Input.dispatchKeyEvent", ev, nil); err != nil {
				return err
			}
		}
	}
	text := k.Text
	if mods&(1|2|4) != 0 {
		text = ""
	}
	kd := map[string]any{"type": "rawKeyDown", "key": k.Key, "code": k.Code, "windowsVirtualKeyCode": k.KeyCode, "modifiers": mods}
	down = append(down, kd)
	if err := p.call(ctx, p.session, "Input.dispatchKeyEvent", kd, nil); err != nil {
		return err
	}
	if text != "" {
		p.ev.Lock()
		peek := p.pressPeek
		p.ev.Unlock()
		if peek != nil {
			if err := peek(ctx); err != nil {
				return err
			}
		}
		if err := p.call(ctx, p.session, "Input.dispatchKeyEvent", map[string]any{"type": "char", "key": k.Key, "code": k.Code,
			"windowsVirtualKeyCode": k.KeyCode, "text": text, "unmodifiedText": text, "modifiers": mods}, nil); err != nil {
			return err
		}
	}
	if err := p.call(ctx, p.session, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": k.Key, "code": k.Code,
		"windowsVirtualKeyCode": k.KeyCode, "modifiers": mods}, nil); err != nil {
		return err
	}
	down = down[:len(down)-1]
	for _, bit := range []int{8, 4, 1, 2} {
		if mods&bit != 0 {
			mk := modifierKeys[bit]
			if err := p.call(ctx, p.session, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": mk.Key, "code": mk.Code,
				"windowsVirtualKeyCode": mk.KeyCode}, nil); err != nil {
				return err
			}
			down = down[:len(down)-1]
		}
	}
	return nil
}

// Press presses a key ("Enter", "Control+a"), on the ref's element when given (it
// must take the focus). Just before the dispatch the focused element, and for Enter
// and Space what they activate, are compared with want (nil: not compared), and a
// printable key or Space into a secret field is refused whatever want says.
func (p *Page) Press(ctx context.Context, ref, key string, want *PressWant) (State, Effect, error) {
	k, mods, ok := parseKey(key)
	if !ok {
		return State{}, Effect{}, ErrBadKey
	}
	kc, _ := ClassifyKey(key)
	if kc == KeyBlocked {
		return State{}, Effect{}, ErrShortcut
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if ref != "" {
		e, el, _, _, err := p.prepare(ctx, ref, true)
		if err != nil {
			return State{}, Effect{}, err
		}
		if el.Secret != SecretNone && (kc == KeyText || kc == KeySpace) {
			return State{}, Effect{}, ErrSecretField
		}
		obj, err := p.objectFor(ctx, e)
		if err != nil {
			return State{}, Effect{}, err
		}
		var focused bool
		if err := p.callOn(ctx, e.Session, obj, focusJS, nil, &focused); err != nil {
			return State{}, Effect{}, err
		}
		if !focused {
			return State{}, Effect{}, ErrFocusMoved
		}
	}
	fe, err := p.focusEntry(ctx)
	if err != nil {
		return State{}, Effect{}, err
	}
	if want != nil {
		if fe, err = p.checkFocus(ctx, want.FocusBackend, want.FocusFrame); err != nil {
			return State{}, Effect{}, err
		}
		if kc == KeyAccess {
			var eb int64
			ae, err := p.accessEntry(ctx, key)
			if err != nil {
				return State{}, Effect{}, err
			}
			if ae != nil {
				eb = ae.Backend
			}
			if eb != want.EffectBackend {
				return State{}, Effect{}, ErrFocusMoved
			}
		}
		if kc == KeyEnter || kc == KeySpace {
			var eb int64
			if fe != nil {
				ee, err := p.effectEntry(ctx, fe, kc == KeyEnter)
				if err != nil {
					return State{}, Effect{}, err
				}
				eb = ee.Backend
			}
			if eb != want.EffectBackend {
				return State{}, Effect{}, ErrFocusMoved
			}
		}
	}
	if kc == KeyText || kc == KeySpace {
		if secret, err := p.focusedSecret(ctx, fe); err != nil || secret {
			if err == nil {
				err = ErrSecretField
			}
			return State{}, Effect{}, err
		}
	}
	arm := keyArm{text: kc == KeyText || kc == KeySpace}
	switch kc {
	case KeySpace:
		arm.kind = "space"
	case KeyEnter:
		if fe != nil {
			arm.kind = "enter"
			if arm.effect, err = p.effectEntry(ctx, fe, true); err != nil {
				return State{}, Effect{}, err
			}
		}
	case KeyAccess:
		arm.kind, arm.ch = "access", k.Text
		if arm.effect, err = p.accessEntry(ctx, key); err != nil {
			return State{}, Effect{}, err
		}
	}
	disarm, err := p.armKeys(ctx, fe, arm)
	if err != nil {
		return State{}, Effect{}, err
	}
	m := p.mark(ctx)
	err = p.key(ctx, k, mods)
	if gerr := disarm(); gerr != nil {
		return State{}, Effect{}, gerr // the guard cancelled the key where it arrived
	}
	if err != nil {
		return State{}, Effect{}, err
	}
	st, ef := p.settle(ctx, m, true)
	return st, ef, nil
}

// selectJS picks options of a native select by value or visible text.
const selectJS = `function (values) {
  const el = this, want = values.map(v => String(v).trim());
  const picked = [];
  for (const o of Array.from(el.options)) {
    const hit = want.includes(o.value) || want.includes(o.text.trim()) || want.includes(o.label.trim());
    if (hit && (el.multiple || picked.length === 0)) { o.selected = true; picked.push(o.text.trim()); }
    else if (el.multiple) o.selected = false;
  }
  if (!picked.length) return null;
  el.dispatchEvent(new Event('input', {bubbles: true, composed: true}));
  el.dispatchEvent(new Event('change', {bubbles: true}));
  return picked;
}`

// Select chooses options: a native select by value or label, without a click; an
// ARIA combobox by clicking it open, a listbox directly, then each option with that
// name inside the list the element owns (aria-controls, aria-owns or descendants),
// after the option guard of ctx cleared that option. Other elements are refused.
func (p *Page) Select(ctx context.Context, ref string, values []string) (State, Effect, error) {
	if len(values) == 0 {
		return State{}, Effect{}, ErrNoOption
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, el, x, y, err := p.prepare(ctx, ref, true)
	if err != nil {
		return State{}, Effect{}, err
	}
	m := p.mark(ctx)
	if el.Tag == "select" {
		obj, err := p.objectFor(ctx, e)
		if err != nil {
			return State{}, Effect{}, err
		}
		var picked []string
		if err := p.callOn(ctx, e.Session, obj, selectJS, []any{values}, &picked); err != nil {
			return State{}, Effect{}, err
		}
		if len(picked) == 0 {
			return State{}, Effect{}, ErrNoOption
		}
		st, ef := p.settle(ctx, m, true)
		return st, ef, nil
	}
	role := strings.ToLower(el.Role)
	if role != "combobox" && role != "listbox" {
		return State{}, Effect{}, ErrNotSelectable
	}
	if role == "combobox" {
		if err := p.verifiedClick(ctx, e, x, y); err != nil {
			return State{}, Effect{}, err
		}
	}
	for _, v := range values {
		oe, err := p.findOwnedOption(ctx, e, v)
		if err != nil {
			return State{}, Effect{}, err
		}
		oel, err := p.resolve(ctx, oe.Ref)
		if err != nil {
			return State{}, Effect{}, err
		}
		if g := optionGuard(ctx); g != nil {
			if err := g(oel); err != nil {
				return State{}, Effect{}, err
			}
		}
		pe, _, ox, oy, err := p.prepare(ctx, oe.Ref, true)
		if err != nil {
			return State{}, Effect{}, err
		}
		if err := p.verifiedClick(ctx, pe, ox, oy); err != nil {
			return State{}, Effect{}, err
		}
	}
	st, ef := p.settle(ctx, m, true)
	return st, ef, nil
}

// ownedOptionJS finds a visible option named want in the lists the element owns.
const ownedOptionJS = `function (want) {
  const el = this, doc = el.ownerDocument, root = el.getRootNode(), conts = [el];
  for (const a of ['aria-controls', 'aria-owns']) for (const id of String(el.getAttribute(a) || '').split(/\s+/)) {
    if (!id) continue;
    const c = (root.getElementById ? root.getElementById(id) : null) || doc.getElementById(id);
    if (c) conts.push(c);
  }
  const sel = '[role=option],[role=menuitem],[role=menuitemradio],[role=menuitemcheckbox],[role=treeitem],option';
  const w = String(want).trim().replace(/\s+/g, ' ').toLowerCase();
  for (const c of conts) {
    const all = c.matches && c.matches(sel) ? [c] : [];
    for (const o of all.concat(Array.from(c.querySelectorAll(sel)))) {
      const n = String(o.getAttribute('aria-label') || o.innerText || o.textContent || '').trim().replace(/\s+/g, ' ').toLowerCase();
      const b = o.getBoundingClientRect();
      if (n === w && b.width > 0 && b.height > 0) return o;
    }
  }
  return null;
}`

// findOwnedOption waits up to 2 s for a visible option named v in e's lists.
func (p *Page) findOwnedOption(ctx context.Context, e *refEntry, v string) (*refEntry, error) {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		obj, err := p.objectFor(ctx, e)
		if err != nil {
			return nil, err
		}
		var r struct {
			Result struct {
				ObjectID string `json:"objectId"`
			} `json:"result"`
		}
		if err := p.call(ctx, e.Session, "Runtime.callFunctionOn", map[string]any{"objectId": obj, "functionDeclaration": ownedOptionJS,
			"arguments": []map[string]any{{"value": v}}, "returnByValue": false, "silent": true}, &r); err != nil {
			return nil, err
		}
		if r.Result.ObjectID != "" {
			var d struct {
				Node struct {
					BackendNodeID int64 `json:"backendNodeId"`
				} `json:"node"`
			}
			if err := p.call(ctx, e.Session, "DOM.describeNode", map[string]any{"objectId": r.Result.ObjectID}, &d); err != nil {
				return nil, err
			}
			frames, _, err := p.frames(ctx)
			if err != nil {
				return nil, err
			}
			f := frames[e.Frame]
			if f == nil {
				return nil, ErrStaleRef
			}
			return p.entryFor(f, d.Node.BackendNodeID), nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil, ErrNoOption
}

// Scroll scrolls by dx, dy CSS pixels with the wheel, over the ref's element when
// given (scrolled into view first) or the viewport's centre.
func (p *Page) Scroll(ctx context.Context, ref string, dx, dy int) (State, Effect, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	x, y := 640.0, 400.0
	var m layoutMetrics
	if err := p.call(ctx, p.session, "Page.getLayoutMetrics", nil, &m); err == nil && m.CSSLayoutViewport.ClientWidth > 0 {
		x, y = float64(m.CSSLayoutViewport.ClientWidth)/2, float64(m.CSSLayoutViewport.ClientHeight)/2
		if ref == "" && dx == 0 && dy == 0 {
			dy = m.CSSLayoutViewport.ClientHeight * 8 / 10
		}
	}
	if ref != "" {
		_, _, ex, ey, err := p.prepare(ctx, ref, false)
		var cov *CoveredError
		if err != nil && !errors.As(err, &cov) {
			return State{}, Effect{}, err
		}
		if err == nil {
			x, y = ex, ey
		}
	}
	mk := p.mark(ctx)
	if dx != 0 || dy != 0 {
		if err := p.call(ctx, p.session, "Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": x, "y": y, "deltaX": dx, "deltaY": dy}, nil); err != nil {
			return State{}, Effect{}, err
		}
		time.Sleep(150 * time.Millisecond)
	}
	st, ef := p.settle(ctx, mk, true)
	return st, ef, nil
}

type layoutMetrics struct {
	CSSLayoutViewport struct {
		PageX        int `json:"pageX"`
		PageY        int `json:"pageY"`
		ClientWidth  int `json:"clientWidth"`
		ClientHeight int `json:"clientHeight"`
	} `json:"cssLayoutViewport"`
	CSSContentSize struct {
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	} `json:"cssContentSize"`
}

// --- waiting

// WaitFor is one bounded wait; the first condition set decides.
type WaitFor struct {
	Text  string // until the page's text contains it
	Ref   string // until the element is visible (Gone: until it is not)
	Gone  bool
	URL   string // until host+path contains it
	Load  bool   // until the document loaded and the network was idle
	Delay time.Duration
	Max   time.Duration // the bound (at most 10 s)
}

// Wait waits for a condition, at most w.Max (10 s); ErrTimeout when it did not hold.
func (p *Page) Wait(ctx context.Context, w WaitFor) (State, error) {
	if w.Max <= 0 || w.Max > 10*time.Second {
		w.Max = 10 * time.Second
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if w.Delay > 0 {
		d := min(w.Delay, w.Max)
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return State{}, ErrTimeout
		}
		return p.state(ctx)
	}
	deadline := time.Now().Add(w.Max)
	for {
		ok, err := p.check(ctx, w)
		if err != nil && !errors.Is(err, ErrStaleRef) {
			return State{}, err
		}
		if ok {
			return p.state(ctx)
		}
		if !time.Now().Before(deadline) {
			st, _ := p.state(ctx)
			return st, ErrTimeout
		}
		select {
		case <-time.After(150 * time.Millisecond):
		case <-ctx.Done():
			return State{}, ErrTimeout
		}
	}
}

func (p *Page) check(ctx context.Context, w WaitFor) (bool, error) {
	switch {
	case w.Text != "":
		var r struct {
			Result struct {
				Value bool `json:"value"`
			} `json:"result"`
		}
		err := p.call(ctx, p.session, "Runtime.evaluate", map[string]any{"expression": `(function (t) {
  const seen = new Set();
  function walk(d) { if (!d || seen.has(d)) return false; seen.add(d);
    if (d.body && d.body.innerText.includes(t)) return true;
    for (const f of Array.from(d.querySelectorAll('iframe, frame'))) { let cd = null; try { cd = f.contentDocument; } catch (e) {} if (walk(cd)) return true; }
    return false; }
  return walk(document);
})(` + strconv.Quote(w.Text) + `)`, "returnByValue": true, "silent": true}, &r)
		return r.Result.Value, err
	case w.Ref != "":
		el, err := p.resolve(ctx, w.Ref)
		if errors.Is(err, ErrStaleRef) {
			return w.Gone, nil
		}
		if err != nil {
			return false, err
		}
		return el.Visible != w.Gone, nil
	case w.URL != "":
		st, err := p.state(ctx)
		return err == nil && strings.Contains(st.Host+st.Path, w.URL), err
	case w.Load:
		st, err := p.state(ctx)
		if err != nil || st.Loading {
			return false, err
		}
		var r struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		_ = p.call(ctx, p.session, "Runtime.evaluate", map[string]any{"expression": "document.readyState", "returnByValue": true}, &r)
		p.ev.Lock()
		idle := p.idle[st.Loader]
		p.ev.Unlock()
		return r.Result.Value == "complete" && idle, nil
	}
	return true, nil
}

// --- tabs

func (p *Page) listTabs(ctx context.Context) ([]Tab, error) {
	ts, err := p.conn.Targets(ctx)
	if err != nil {
		return nil, err
	}
	var out []Tab
	for _, t := range ts {
		if t.Type != "page" || strings.HasPrefix(t.URL, "devtools://") || strings.HasPrefix(t.URL, "chrome://") {
			continue
		}
		h, path := HostPath(t.URL)
		out = append(out, Tab{ID: p.tabID(t.TargetID), TargetID: t.TargetID, Host: h, Path: path, Title: capRunes(URLFreeTitle(t.URL, t.Title), 120), Active: t.TargetID == p.target})
	}
	return out, nil
}

// Tabs lists, switches, closes or opens tabs; the pinned tab follows a switch.
func (p *Page) Tabs(ctx context.Context, op, id, rawURL string) ([]Tab, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch op {
	case "list", "":
	case "switch":
		target, ok := p.tabTarget(id)
		if !ok {
			return nil, ErrNoTab
		}
		if err := p.switchTo(ctx, target); err != nil {
			return nil, err
		}
	case "close":
		target := p.target
		if id != "" {
			var ok bool
			if target, ok = p.tabTarget(id); !ok {
				return nil, ErrNoTab
			}
		}
		if err := p.call(ctx, "", "Target.closeTarget", map[string]any{"targetId": target}, nil); err != nil {
			return nil, ErrNoTab
		}
		if target == p.target {
			time.Sleep(100 * time.Millisecond)
			tabs, err := p.listTabs(ctx)
			if err != nil {
				return nil, err
			}
			next := ""
			for _, t := range tabs {
				if t.TargetID != target {
					next = t.TargetID
				}
			}
			if next == "" {
				var r struct {
					TargetID string `json:"targetId"`
				}
				if err := p.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &r); err != nil {
					return nil, err
				}
				next = r.TargetID
			}
			if err := p.switchTo(ctx, next); err != nil {
				return nil, err
			}
		}
	case "new":
		u := "about:blank"
		if rawURL != "" {
			pu, err := url.Parse(rawURL)
			if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
				return nil, ErrBadURL
			}
			u = pu.String()
		}
		var r struct {
			TargetID string `json:"targetId"`
		}
		if err := p.call(ctx, "", "Target.createTarget", map[string]any{"url": u}, &r); err != nil {
			return nil, err
		}
		if err := p.switchTo(ctx, r.TargetID); err != nil {
			return nil, err
		}
		for deadline := time.Now().Add(p.opt.LoadTimeout); rawURL != "" && time.Now().Before(deadline); {
			if st, err := p.state(ctx); err == nil && st.URL != "about:blank" && !st.Loading {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	default:
		return nil, ErrNoTab
	}
	return p.listTabs(ctx)
}

func (p *Page) switchTo(ctx context.Context, target string) error {
	if err := p.pin(ctx, target); err != nil {
		return err
	}
	_ = p.call(ctx, "", "Target.activateTarget", map[string]any{"targetId": target}, nil)
	if p.opt.OnSwitch != nil {
		p.opt.OnSwitch(target)
	}
	return nil
}
