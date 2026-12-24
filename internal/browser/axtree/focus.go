package axtree

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// The element that receives a key, typed text or an option click is resolved where
// the effect happens: the focused element (through frames and open shadow roots) at
// dispatch time, under p.mu, and compared with the element the gate classified.

var (
	// ErrFocusMoved: the focused element is not the one the action was cleared for.
	ErrFocusMoved = errors.New("axtree: the focus is not on the expected element")
	// ErrBadText: text with a tab, or a line break for a single-line field.
	ErrBadText = errors.New("axtree: the text has a tab or a line break the field cannot take")
	// ErrNotEditable: typing into an element that is not itself a text field or a
	// contenteditable host.
	ErrNotEditable = errors.New("axtree: the element is not a text field")
	// ErrNotSelectable: select on an element that is not a select, combobox or listbox.
	ErrNotSelectable = errors.New("axtree: the element is not a select, combobox or listbox")
)

// KeyTargets are the elements a key reaches: Focus has the keyboard focus when the
// key is dispatched (nil: nothing focused), Effect is what an activation key (Enter,
// Space) activates: the focused control itself, or the default button of the form
// a text field submits by Enter (nil when the key activates nothing).
type KeyTargets struct {
	Focus, Effect *Element
}

// PressWant is what Press verifies just before it dispatches the key.
type PressWant struct {
	FocusBackend  int64 // 0: nothing may be focused
	FocusFrame    string
	EffectBackend int64 // 0: the key may activate nothing
	EffectFrame   string
}

// OptionGuard decides an option element before Select clicks it (nil error: click).
type OptionGuard func(Element) error

type guardKey struct{}

// WithOptionGuard sets the guard Select asks for each option of a non-native list.
func WithOptionGuard(ctx context.Context, g OptionGuard) context.Context {
	return context.WithValue(ctx, guardKey{}, g)
}

func optionGuard(ctx context.Context) OptionGuard {
	g, _ := ctx.Value(guardKey{}).(OptionGuard)
	return g
}

// KeyClass is how a key acts: activation (Enter or Space with any modifiers), text
// (a printable character without Control, Alt or Meta), or other (navigation keys,
// shortcuts).
type KeyClass int

const (
	KeyOther KeyClass = iota
	KeyEnter
	KeySpace
	KeyText
	// KeyAccess: Alt (with any other modifier) and a printable key: the access-key
	// chord, which activates the element whose accesskey it is.
	KeyAccess
	// KeyBlocked: a Control or Meta shortcut outside the editing ones (close tab, new
	// window, save, print, view source, developer tools, paste, …): refused.
	KeyBlocked
)

// ctrlAllowed are the bases a Control or Meta chord may have: selecting, copying,
// cutting, undo and redo, word-wise moves and deletes. Paste is not among them (the
// clipboard may hold what the owner copied).
var ctrlAllowed = map[string]bool{"a": true, "c": true, "x": true, "z": true, "y": true, "ArrowLeft": true, "ArrowRight": true,
	"ArrowUp": true, "ArrowDown": true, "Home": true, "End": true, "Backspace": true, "Delete": true}

// ErrShortcut: a browser shortcut the model may not press.
var ErrShortcut = errors.New("axtree: this key combination is a browser shortcut and is refused")

// ClassifyKey parses a key as Press does and says how it acts.
func ClassifyKey(key string) (KeyClass, bool) {
	k, mods, ok := parseKey(key)
	if !ok {
		return KeyOther, false
	}
	switch k.Code {
	case "Enter", "NumpadEnter":
		return KeyEnter, true
	case "Space":
		return KeySpace, true
	}
	if k.Text != "" && mods&1 != 0 {
		return KeyAccess, true
	}
	if mods&(2|4) != 0 && !ctrlAllowed[strings.ToLower(k.Key)] && !ctrlAllowed[k.Key] {
		return KeyBlocked, true
	}
	if k.Text != "" && mods&(1|2|4) == 0 {
		return KeyText, true
	}
	return KeyOther, true
}

// accessJS finds the element of the document (or a same-origin frame: then "frame")
// whose accesskey is ch.
const accessJS = `(ch) => {
  const want = String(ch).toLowerCase();
  const has = (el) => String(el.getAttribute('accesskey') || '').toLowerCase().split(/\s+/).includes(want);
  for (const el of document.querySelectorAll('[accesskey]')) if (has(el)) return el;
  for (const f of document.querySelectorAll('iframe, frame')) {
    let d = null; try { d = f.contentDocument; } catch (e) {}
    if (d && Array.from(d.querySelectorAll('[accesskey]')).some(has)) return 'frame';
  }
  return null;
}`

// accessEntry is the element an access-key chord activates (nil: none); an access
// key inside a frame cannot be resolved and is refused.
func (p *Page) accessEntry(ctx context.Context, key string) (*refEntry, error) {
	k, _, _ := parseKey(key)
	frames, main, err := p.frames(ctx)
	if err != nil {
		return nil, err
	}
	f := frames[main]
	var w struct {
		ExecutionContextID int64 `json:"executionContextId"`
	}
	if err := p.call(ctx, f.Session, "Page.createIsolatedWorld", map[string]any{"frameId": f.ID, "worldName": isolatedWorld}, &w); err != nil {
		return nil, err
	}
	var r struct {
		Result struct {
			ObjectID string          `json:"objectId"`
			Value    json.RawMessage `json:"value"`
		} `json:"result"`
	}
	ch, _ := json.Marshal(k.Text)
	if err := p.call(ctx, f.Session, "Runtime.evaluate", map[string]any{"expression": "(" + accessJS + ")(" + string(ch) + ")",
		"contextId": w.ExecutionContextID, "returnByValue": false, "silent": true}, &r); err != nil {
		return nil, err
	}
	if string(r.Result.Value) == `"frame"` {
		return nil, ErrShortcut
	}
	if r.Result.ObjectID == "" {
		return nil, nil
	}
	var d struct {
		Node struct {
			BackendNodeID int64 `json:"backendNodeId"`
		} `json:"node"`
	}
	if err := p.call(ctx, f.Session, "DOM.describeNode", map[string]any{"objectId": r.Result.ObjectID}, &d); err != nil {
		return nil, err
	}
	return p.entryFor(f, d.Node.BackendNodeID), nil
}

// deepFocusJS is the document's focused element through open shadow roots; null for
// the body or nothing.
const deepFocusJS = `(() => {
  let a = document.activeElement;
  while (a && a.shadowRoot && a.shadowRoot.activeElement) a = a.shadowRoot.activeElement;
  if (!a || a === document.body || a === document.documentElement) return null;
  return a;
})()`

// focusEntry returns the ref entry of the focused element (nil: none), descending
// into focused frames.
func (p *Page) focusEntry(ctx context.Context) (*refEntry, error) {
	frames, main, err := p.frames(ctx)
	if err != nil {
		return nil, err
	}
	_, e, err := p.focusIn(ctx, frames, main)
	return e, err
}

// focusIn is the frame whose document receives keys and its focused element (nil:
// its body), descending into focused frames.
func (p *Page) focusIn(ctx context.Context, frames map[string]*frameInfo, main string) (*frameInfo, *refEntry, error) {
	cur := frames[main]
	for depth := 0; cur != nil && depth < 8; depth++ {
		var w struct {
			ExecutionContextID int64 `json:"executionContextId"`
		}
		if err := p.call(ctx, cur.Session, "Page.createIsolatedWorld", map[string]any{"frameId": cur.ID, "worldName": isolatedWorld}, &w); err != nil {
			return nil, nil, err
		}
		var r struct {
			Result struct {
				ObjectID string `json:"objectId"`
			} `json:"result"`
		}
		if err := p.call(ctx, cur.Session, "Runtime.evaluate", map[string]any{"expression": deepFocusJS, "contextId": w.ExecutionContextID,
			"returnByValue": false, "silent": true}, &r); err != nil {
			return nil, nil, err
		}
		if r.Result.ObjectID == "" {
			return cur, nil, nil
		}
		var d struct {
			Node struct {
				BackendNodeID int64  `json:"backendNodeId"`
				NodeName      string `json:"nodeName"`
				FrameID       string `json:"frameId"`
			} `json:"node"`
		}
		if err := p.call(ctx, cur.Session, "DOM.describeNode", map[string]any{"objectId": r.Result.ObjectID}, &d); err != nil {
			return nil, nil, err
		}
		name := strings.ToLower(d.Node.NodeName)
		if (name == "iframe" || name == "frame") && d.Node.FrameID != "" && frames[d.Node.FrameID] != nil {
			cur = frames[d.Node.FrameID]
			continue
		}
		return cur, p.entryFor(cur, d.Node.BackendNodeID), nil
	}
	return nil, nil, nil
}

// entryFor gives an element of a frame a ref (its existing one when it has one).
func (p *Page) entryFor(f *frameInfo, backend int64) *refEntry {
	k := nodeKey{frame: f.ID, backend: backend}
	if ref, ok := p.byNode[k]; ok {
		if e := p.refs[ref]; e != nil && e.Loader == f.Loader {
			return e
		}
	}
	p.nextRef++
	ref := "e" + strconv.Itoa(p.nextRef)
	p.byNode[k] = ref
	e := &refEntry{Ref: ref, Backend: backend, Frame: f.ID, Session: f.Session, Loader: f.Loader, FrameURL: f.URL}
	p.refs[ref] = e
	return e
}

// effectJS is what an activation key does on the element: for Enter in a field of a
// form (not a textarea, not a button) the form's default button, else the element.
const effectJS = `function (enter) {
  const el = this, tag = el.localName, t = String(el.type || '').toLowerCase();
  if (enter && tag === 'input' && !/^(submit|button|reset|image)$/.test(t) && el.form) {
    for (const c of Array.from(el.form.elements)) {
      if ((c.localName === 'button' && String(c.type).toLowerCase() === 'submit') || (c.localName === 'input' && /^(submit|image)$/i.test(c.type))) return c;
    }
  }
  return el;
}`

// effectEntry is the element an activation key on e activates (nil: e itself).
func (p *Page) effectEntry(ctx context.Context, e *refEntry, enter bool) (*refEntry, error) {
	obj, err := p.objectFor(ctx, e)
	if err != nil {
		return nil, err
	}
	var r struct {
		Result struct {
			ObjectID string `json:"objectId"`
		} `json:"result"`
	}
	if err := p.call(ctx, e.Session, "Runtime.callFunctionOn", map[string]any{"objectId": obj, "functionDeclaration": effectJS,
		"arguments": []map[string]any{{"value": enter}}, "returnByValue": false, "silent": true}, &r); err != nil {
		return nil, err
	}
	if r.Result.ObjectID == "" {
		return e, nil
	}
	var d struct {
		Node struct {
			BackendNodeID int64 `json:"backendNodeId"`
		} `json:"node"`
	}
	if err := p.call(ctx, e.Session, "DOM.describeNode", map[string]any{"objectId": r.Result.ObjectID}, &d); err != nil {
		return nil, err
	}
	if d.Node.BackendNodeID == e.Backend {
		return e, nil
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

// KeyTarget resolves what key would reach: on ref (focused first) or on the element
// focused now.
func (p *Page) KeyTarget(ctx context.Context, ref, key string) (KeyTargets, error) {
	kc, ok := ClassifyKey(key)
	if !ok {
		return KeyTargets{}, ErrBadKey
	}
	if kc == KeyBlocked {
		return KeyTargets{}, ErrShortcut
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var e *refEntry
	var err error
	if kc == KeyAccess {
		var kt KeyTargets
		if ae, err := p.accessEntry(ctx, key); err != nil {
			return KeyTargets{}, err
		} else if ae != nil {
			el, err := p.resolve(ctx, ae.Ref)
			if err != nil {
				return KeyTargets{}, err
			}
			kt.Effect = &el
		}
		if fe, err := p.focusEntry(ctx); err == nil && fe != nil && ref == "" {
			if fel, err := p.resolve(ctx, fe.Ref); err == nil {
				kt.Focus = &fel
			}
		}
		if ref != "" {
			if e, err = p.entry(ctx, ref); err != nil {
				return KeyTargets{}, err
			}
			fel, err := p.resolve(ctx, e.Ref)
			if err != nil {
				return KeyTargets{}, err
			}
			kt.Focus = &fel
		}
		return kt, nil
	}
	if ref != "" {
		if e, err = p.entry(ctx, ref); err != nil {
			return KeyTargets{}, err
		}
	} else if e, err = p.focusEntry(ctx); err != nil {
		return KeyTargets{}, err
	}
	if e == nil {
		return KeyTargets{}, nil
	}
	fel, err := p.resolve(ctx, e.Ref)
	if err != nil {
		return KeyTargets{}, err
	}
	kt := KeyTargets{Focus: &fel}
	if kc != KeyEnter && kc != KeySpace {
		return kt, nil
	}
	ee, err := p.effectEntry(ctx, e, kc == KeyEnter)
	if err != nil {
		return KeyTargets{}, err
	}
	if ee == e {
		kt.Effect = &fel
		return kt, nil
	}
	eel, err := p.resolve(ctx, ee.Ref)
	if err != nil {
		return KeyTargets{}, err
	}
	kt.Effect = &eel
	return kt, nil
}

// checkFocus verifies, just before a dispatch, that the focused element is the
// expected one (backend 0: nothing focused) and returns its entry.
func (p *Page) checkFocus(ctx context.Context, backend int64, frame string) (*refEntry, error) {
	e, err := p.focusEntry(ctx)
	if err != nil {
		return nil, err
	}
	switch {
	case e == nil && backend == 0:
		return nil, nil
	case e == nil || backend == 0 || e.Backend != backend || (frame != "" && e.Frame != frame):
		return nil, ErrFocusMoved
	}
	return e, nil
}

// focusedSecret reports whether the focused element (entry e) is a secret field.
func (p *Page) focusedSecret(ctx context.Context, e *refEntry) (bool, error) {
	if e == nil {
		return false, nil
	}
	el, err := p.resolve(ctx, e.Ref)
	if err != nil {
		return false, err
	}
	return el.Secret != SecretNone, nil
}

// multiline: the element takes line breaks as text.
func multiline(el Element) bool {
	return el.Tag == "textarea" || el.Editable || (el.Tag != "input" && strings.EqualFold(el.Role, "textbox"))
}

// checkText refuses a tab anywhere and a line break for a single-line field, and
// turns CR LF and CR into LF.
func checkText(el Element, text string) (string, error) {
	if strings.ContainsRune(text, '\t') {
		return "", ErrBadText
	}
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	if strings.ContainsRune(text, '\n') && !multiline(el) {
		return "", ErrBadText
	}
	var b strings.Builder
	for _, r := range text {
		if r == '\n' || r >= 0x20 && r != 0x7f {
			b.WriteRune(r)
		}
	}
	return b.String(), nil
}

// textTarget: the element itself takes typed text (an input that is not a button or
// a toggle, a textarea, or a contenteditable host).
func textTarget(el Element) bool {
	switch el.Tag {
	case "textarea":
		return true
	case "input":
		switch el.InputType {
		case "submit", "button", "reset", "image", "checkbox", "radio", "file", "hidden", "color", "range":
			return false
		}
		return true
	}
	return el.Editable
}
