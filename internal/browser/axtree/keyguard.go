package axtree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// The key guard (DESIGN §36.22). Every frame runs it in mado's world before the page's
// scripts (Page.addScriptToEvaluateOnNewDocument), so its capture listeners on the
// window come first and the page can neither remove nor see them. A press arms it in
// the frame that holds the focus with the element the gate checked, and makes every
// other frame refuse keys. Where an event is delivered, one that reaches another
// element, a secret field, another default button or access key, or another frame is
// cancelled, so a page that moves the focus between the check and the key gains
// nothing; the press then answers as refused.

// ErrUnguarded: the focused frame's document was loaded before the guard (or lost its
// listeners to document.open), so a page listener could run ahead of it; keys are
// refused there until the page is opened again.
var ErrUnguarded = errors.New("axtree: the page loaded before mado's key guard")

// ErrGuardFailed: a frame of the page could not be armed or read back, or a press did
// not finish in time; the press is refused rather than run unguarded.
var ErrGuardFailed = errors.New("axtree: the key guard could not cover every frame")

// keyGuardJS installs the guard once per document and returns whether it came before
// the page's scripts (no document element yet). Run again, it checks that its listeners
// are still there (document.open removes every listener of the window, ours too) and
// puts them back; such a document no longer counts as guarded early.
const keyGuardJS = `(() => {
  const g = globalThis;
  if (g.__madoKeys) { if (!g.__madoKeys.ping()) g.__madoKeys.reinstall(); return g.__madoKeys.early(); }
  let early = !document.documentElement;
  let a = null, denyUntil = 0;
  const rnd = new Uint32Array(4); crypto.getRandomValues(rnd);
  const probe = 'mado-' + Array.from(rnd, (x) => x.toString(36)).join('');
  let alive = false;
  const first = (ev) => { const p = ev.composedPath(); return p.length ? p[0] : null; };
  const deep = () => { let x = document.activeElement; while (x && x.shadowRoot && x.shadowRoot.activeElement) x = x.shadowRoot.activeElement; return x; };
  const secret = (el) => {
    if (!el || el.nodeType !== 1) return false;
    const t = String(el.type || '').toLowerCase(), ac = String(el.getAttribute('autocomplete') || ''),
      nm = (el.getAttribute('name') || '') + ' ' + (el.id || '');
    let masked = false;
    try { const ts = getComputedStyle(el).webkitTextSecurity; masked = !!ts && ts !== 'none'; } catch (e) {}
    return t === 'password' || masked || /(cc-|one-time-code|current-password|new-password)/i.test(ac) ||
      /(card.?num|cardnumber|cvc|cvv|csc|security.?code)/i.test(nm);
  };
  const effectOf = (el) => {
    const tag = el && el.localName, t = String((el && el.type) || '').toLowerCase();
    if (tag === 'input' && !/^(submit|button|reset|image)$/.test(t) && el.form) {
      for (const c of Array.from(el.form.elements)) {
        if ((c.localName === 'button' && String(c.type).toLowerCase() === 'submit') || (c.localName === 'input' && /^(submit|image)$/i.test(c.type))) return c;
      }
    }
    return el;
  };
  const accessOf = (ch) => {
    const want = String(ch).toLowerCase();
    const has = (el) => String(el.getAttribute('accesskey') || '').toLowerCase().split(/\s+/).includes(want);
    for (const el of document.querySelectorAll('[accesskey]')) if (has(el)) return el;
    return null;
  };
  // a frame made during a press has an unarmed guard: it refuses keys for its armed
  // parent, and while the press's own new-document script said so
  const up = () => { try { return window.parent !== window ? window.parent.__madoKeys || null : null; } catch (e) { return null; } };
  const busy = () => { const u = up(); return (!!u && u.armed()) || Date.now() < denyUntil; };
  const bodyish = (t) => t === null || t === document || t === document.body || t === document.documentElement;
  const refuse = (why) => { const u = up(); if (u) u.flag(why); else denied = denied || why; };
  let denied = '';
  const check = (ev) => {
    if (!a) {
      if ((ev.type !== 'keyup') && busy()) { ev.preventDefault(); ev.stopImmediatePropagation(); refuse('moved'); }
      return;
    }
    const t = first(ev), ty = ev.type;
    if (ty === 'keyup' && a.kind !== 'space') return;
    if (ty === 'keydown') a.seen++;
    let why = '';
    if (a.deny || (a.node ? t !== a.node : !bodyish(t))) why = 'moved';
    else if ((a.text || ty === 'beforeinput') && secret(t)) why = 'secret';
    else if (a.kind === 'enter' && (ty === 'keydown' || ty === 'keypress') && effectOf(t) !== a.effect) why = 'moved';
    else if (a.kind === 'access' && ty === 'keydown' && accessOf(a.ch) !== a.effect) why = 'moved';
    if (!why) return;
    ev.preventDefault();
    ev.stopImmediatePropagation();
    if (!a.hit) a.hit = why;
  };
  const onInput = (ev) => {
    if (a && (a.deny || secret(first(ev)))) a.leak = true;
    else if (!a && busy()) refuse('leak');
  };
  // the focus stays on the armed element within the document (registered first, a page's
  // own capture listener on the window cannot keep it from running); into a frame it
  // may go, where the frame's guard refuses the key
  const onBlur = (ev) => { if (a && a.node && ev.target === a.node && ev.relatedTarget) { try { a.node.focus(); } catch (e) {} } };
  const install = () => {
    for (const ty of ['keydown', 'keypress', 'keyup', 'beforeinput']) addEventListener(ty, check, true);
    addEventListener('input', onInput, true);
    addEventListener('blur', onBlur, true);
    addEventListener('focusout', onBlur, true);
    addEventListener(probe, () => { alive = true; }, true);
  };
  install();
  g.__madoKeys = Object.freeze({
    early() { return early; },
    ping() { alive = false; try { dispatchEvent(new Event(probe)); } catch (e) {} return alive; },
    reinstall() { early = false; install(); return true; },
    arm(node, text, kind, ch) {
      a = {node: node || null, text: !!text, kind: kind || '', ch: ch || '', effect: null, deny: false, hit: '', leak: false, seen: 0};
      return true;
    },
    effect(node) { if (a) a.effect = node || null; return true; },
    deny() { a = {deny: true, hit: '', leak: false, seen: 0}; return true; },
    denyFor(ms) { denyUntil = Date.now() + ms; return true; },
    armed() { return !!a || busy(); },
    flag(why) {
      if (!a) { if (busy()) refuse(why); return; }
      if (why === 'leak') a.leak = true; else if (!a.hit) a.hit = why;
    },
    // what the press has seen so far, without disarming: '' while the key may go on
    peek() {
      if (!this.ping()) return 'lost';
      if (!a) return denied;
      if (a.leak) return 'leak';
      if (a.hit) return a.hit;
      if (a.deny) return '';
      if (a.node && deep() !== a.node) return 'moved';
      if (a.kind === 'enter' && a.node && effectOf(deep()) !== a.effect) return 'moved';
      return '';
    },
    disarm() {
      const x = a, d = denied;
      a = null; denied = ''; denyUntil = 0;
      const lost = !this.ping();
      if (lost) { early = false; install(); }
      if (!x) return lost ? 'lost' : d || 'unarmed';
      if (lost) return 'lost';
      if (x.leak) return 'leak';
      if (x.hit) return x.hit;
      return !x.deny && !x.seen ? 'unseen' : '';
    },
  });
  return early;
})()`

// installGuard adds the guard to the session's new documents and runs it in the
// documents it has now (those count as late).
func (p *Page) installGuard(ctx context.Context, sid string) error {
	return p.call(ctx, sid, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": keyGuardJS,
		"worldName": isolatedWorld, "runImmediately": true}, nil)
}

// keyArm is what a press arms the guard with.
type keyArm struct {
	kind   string // "enter", "space", "access" or ""
	text   bool   // the key types a character (printable or Space)
	ch     string // the access key's character
	effect *refEntry
}

type armedFrame struct {
	sid   string
	ctxID int64
	focus bool
	frame string
}

// worldEval evaluates expr in an execution context and decodes its value into out.
func (p *Page) worldEval(ctx context.Context, sid string, ctxID int64, expr string, out any) error {
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := p.call(ctx, sid, "Runtime.evaluate", map[string]any{"expression": expr, "contextId": ctxID,
		"returnByValue": true, "silent": true}, &r); err != nil {
		return err
	}
	if r.Exception != nil {
		return errors.New("axtree: guard script: " + r.Exception.Text)
	}
	if out != nil && len(r.Result.Value) > 0 {
		return json.Unmarshal(r.Result.Value, out)
	}
	return nil
}

// pressDeny is how long a document made during a press refuses keys when its parent
// is out of its reach (a cross-origin frame in the same process); past the press's bound.
const pressDeny = 30 * time.Second

// guardRead maps what a guard answered to the press's error.
func guardRead(r string, out error) error {
	switch r {
	case "leak", "secret":
		return ErrSecretField
	case "lost":
		if out == nil || errors.Is(out, ErrFocusMoved) {
			return ErrUnguarded // document.open took the guard's listeners: refused until reopened
		}
	case "moved", "unseen":
		if out == nil {
			return ErrFocusMoved
		}
	}
	return out
}

// armKeys arms the guard for one press: in the frame holding the focus the key must
// reach fe's element (nil: the document body), every other frame refuses keys, and so
// does any document made while the press lasts. A frame that cannot be armed fails the
// press. The returned disarm reads what the guards saw and must be called after the
// dispatch; until then p.pressPeek tells key whether the key may go on.
func (p *Page) armKeys(ctx context.Context, fe *refEntry, a keyArm) (disarm func() error, err error) {
	frames, main, err := p.frames(ctx)
	if err != nil {
		return nil, err
	}
	focus := main
	if fe != nil {
		focus = fe.Frame
	} else if f, _, err := p.focusIn(ctx, frames, main); err != nil {
		return nil, err
	} else if f != nil {
		focus = f.ID
	}
	if frames[focus] == nil || a.effect != nil && a.effect.Frame != focus {
		return nil, ErrFocusMoved
	}
	// An out-of-process frame whose session did not list its tree would go unarmed.
	listed := map[string]bool{}
	for _, f := range frames {
		listed[f.Session] = true
	}
	p.ev.Lock()
	for _, sid := range p.children {
		if !listed[sid] {
			p.ev.Unlock()
			return nil, ErrGuardFailed
		}
	}
	p.ev.Unlock()
	var armed []armedFrame
	scripts := map[string]string{} // session -> the press's new-document script
	pressing := make(chan struct{})
	p.ev.Lock()
	p.pressing = pressing
	p.ev.Unlock()
	read := func(dctx context.Context, expr string) (error, bool) {
		var out error
		reached := true
		for _, x := range armed {
			var r string
			if err := p.worldEval(dctx, x.sid, x.ctxID, expr, &r); err != nil {
				if dctx.Err() != nil {
					reached = false // still armed in a page that does not answer
				}
				continue // the document went away (a submission navigated): nothing to read
			}
			out = guardRead(r, out)
		}
		return out, reached
	}
	disarm = func() error {
		p.ev.Lock()
		p.pressPeek = nil
		p.ev.Unlock()
		// the press's own context may be cancelled by now; the guards must still disarm
		dctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for sid, id := range scripts {
			_ = p.call(dctx, sid, "Page.removeScriptToEvaluateOnNewDocument", map[string]any{"identifier": id}, nil)
		}
		out, reached := read(dctx, `globalThis.__madoKeys ? globalThis.__madoKeys.disarm() : 'gone'`)
		// documents made during the press: what their unarmed guards refused
		if fs, _, err := p.frames(dctx); err == nil {
			for _, f := range fs {
				known := false
				for _, x := range armed {
					known = known || x.frame == f.ID
				}
				if _, ours := scripts[f.Session]; known || !ours {
					continue // a frame that attached during the press is still held: nothing reached it
				}
				var w struct {
					ExecutionContextID int64 `json:"executionContextId"`
				}
				var r string
				if p.call(dctx, f.Session, "Page.createIsolatedWorld", map[string]any{"frameId": f.ID, "worldName": isolatedWorld}, &w) == nil &&
					p.worldEval(dctx, f.Session, w.ExecutionContextID, `globalThis.__madoKeys ? globalThis.__madoKeys.disarm() : 'gone'`, &r) == nil {
					if r == "unarmed" || r == "unseen" {
						r = ""
					}
					out = guardRead(r, out)
				}
			}
		}
		end := func() {
			p.ev.Lock()
			if p.pressing == pressing {
				p.pressing = nil
			}
			p.ev.Unlock()
			close(pressing)
		}
		if reached {
			end()
		} else {
			// Frames held for this press stay held until every guard is disarmed.
			go func() {
				defer end()
				for i := 0; i < 24; i++ {
					c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					_, ok := read(c, `globalThis.__madoKeys ? globalThis.__madoKeys.disarm() : 'gone'`)
					cancel()
					if ok {
						return
					}
				}
			}()
			if out == nil {
				out = ErrGuardFailed
			}
		}
		return out
	}
	fail := func(err error) (func() error, error) {
		_ = disarm()
		return nil, err
	}
	// A frame that cannot be armed fails the press, unless it is gone by now.
	unarmable := func(f *frameInfo, err error) error {
		if f.ID == focus {
			return err
		}
		if fs, _, ferr := p.frames(ctx); ferr == nil && fs[f.ID] == nil {
			return nil
		}
		return ErrGuardFailed
	}
	for _, f := range frames {
		if _, ok := scripts[f.Session]; !ok {
			var r struct {
				Identifier string `json:"identifier"`
			}
			if err := p.call(ctx, f.Session, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"worldName": isolatedWorld,
				"source": fmt.Sprintf(`globalThis.__madoKeys && globalThis.__madoKeys.denyFor(%d)`, pressDeny.Milliseconds())}, &r); err != nil {
				return fail(ErrGuardFailed)
			}
			scripts[f.Session] = r.Identifier
		}
		var w struct {
			ExecutionContextID int64 `json:"executionContextId"`
		}
		if err := p.call(ctx, f.Session, "Page.createIsolatedWorld", map[string]any{"frameId": f.ID, "worldName": isolatedWorld}, &w); err != nil {
			if err := unarmable(f, err); err != nil {
				return fail(err)
			}
			continue
		}
		var early bool
		if err := p.worldEval(ctx, f.Session, w.ExecutionContextID, keyGuardJS, &early); err != nil {
			if err := unarmable(f, err); err != nil {
				return fail(err)
			}
			continue
		}
		if f.ID != focus {
			if err := p.worldEval(ctx, f.Session, w.ExecutionContextID, `globalThis.__madoKeys.deny()`, nil); err != nil {
				if err := unarmable(f, err); err != nil {
					return fail(err)
				}
				continue
			}
			armed = append(armed, armedFrame{sid: f.Session, ctxID: w.ExecutionContextID, frame: f.ID})
			continue
		}
		if !early {
			return fail(ErrUnguarded) // every key: a page listener could run ahead of the guard
		}
		args, _ := json.Marshal([]any{a.text, a.kind, a.ch})
		if fe == nil {
			if err := p.worldEval(ctx, f.Session, w.ExecutionContextID, `globalThis.__madoKeys.arm(null, ...`+string(args)+`)`, nil); err != nil {
				return fail(err)
			}
		} else {
			obj, err := p.objectFor(ctx, fe)
			if err != nil {
				return fail(err)
			}
			if err := p.callOn(ctx, f.Session, obj, `function (text, kind, ch) { return globalThis.__madoKeys.arm(this, text, kind, ch); }`,
				[]any{a.text, a.kind, a.ch}, nil); err != nil {
				return fail(err)
			}
		}
		armed = append(armed, armedFrame{sid: f.Session, ctxID: w.ExecutionContextID, focus: true, frame: f.ID})
		if a.effect != nil {
			obj, err := p.objectFor(ctx, a.effect)
			if err != nil {
				return fail(err)
			}
			if err := p.callOn(ctx, f.Session, obj, `function () { return globalThis.__madoKeys.effect(this); }`, nil, nil); err != nil {
				return fail(err)
			}
		}
	}
	p.ev.Lock()
	p.pressPeek = func(c context.Context) error {
		out, reached := read(c, `globalThis.__madoKeys ? globalThis.__madoKeys.peek() : 'gone'`)
		if !reached && out == nil {
			out = ErrGuardFailed
		}
		return out
	}
	p.ev.Unlock()
	return disarm, nil
}
