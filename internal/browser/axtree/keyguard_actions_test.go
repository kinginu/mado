package axtree

import (
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"testing"
	"time"
)

// value evaluates js in the page's main world (the test's own access).
func (e *env) value(js string) string {
	e.t.Helper()
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
	}
	if err := e.conn.Call(e.ctx, e.page.mainSession(), "Runtime.evaluate", map[string]any{"expression": js, "returnByValue": true}, &r); err != nil {
		e.t.Fatal(err)
	}
	var s string
	_ = json.Unmarshal(r.Result.Value, &s)
	return s
}

// The guard cancels a key where it arrives when the page moved the focus after the
// check: to a password field, into a frame, or when the field turned into a password
// field or the form's default button changed. Each page move here is made after the
// guard was armed and before the key, the widest window a page can have.
func TestKeyGuardCancelsMovedKeysActions(t *testing.T) {
	e := newEnv(t)
	e.open("/x/guard")
	time.Sleep(100 * time.Millisecond) // the frame's document
	press := func(js string, a keyArm, key string) error {
		t.Helper()
		e.eval(`document.getElementById('a').value = ''; document.getElementById('b').value = ''; document.getElementById('a').type = 'text';
document.getElementById('fr').contentDocument.getElementById('c').value = ''; delete document.body.dataset.leak;
for (const f of document.querySelectorAll('iframe.new')) f.remove(); document.getElementById('a').focus()`)
		fe, err := e.page.focusEntry(e.ctx)
		if err != nil || fe == nil {
			t.Fatalf("focus: %v %v", fe, err)
		}
		if a.kind == "enter" {
			if a.effect, err = e.page.effectEntry(e.ctx, fe, true); err != nil {
				t.Fatal(err)
			}
		}
		disarm, err := e.page.armKeys(e.ctx, fe, a)
		if err != nil {
			t.Fatalf("arm: %v", err)
		}
		if js != "" {
			e.eval(js)
		}
		k, mods, _ := parseKey(key)
		kerr := e.page.key(e.ctx, k, mods)
		if err = disarm(); err == nil {
			err = kerr
		}
		const leaked = `document.getElementById('b').value + document.getElementById('fr').contentDocument.getElementById('c').value +
(document.getElementById('a').type === 'password' ? document.getElementById('a').value : '') + (document.title === 'submitted' ? 'submitted' : '') +
(document.body.dataset.leak || '')`
		if got := e.value(leaked); got != "" {
			t.Errorf("%s %s: %q got through", js, key, got)
		}
		return err
	}
	text := keyArm{text: true}
	if err := press("", text, "x"); err != nil || e.value(`document.getElementById('a').value`) != "x" {
		t.Fatalf("plain key: %v %q", err, e.value(`document.getElementById('a').value`))
	}
	// The guard puts the focus back on the armed field: the key lands there or is refused.
	if err := press(`document.getElementById('b').focus()`, text, "x"); err != nil && !errors.Is(err, ErrFocusMoved) {
		t.Errorf("focus moved to the password: %v", err)
	}
	// A page's own capture listener on the window cannot keep the guard from doing so.
	if err := press(`addEventListener('blur', (ev) => ev.stopPropagation(), true); addEventListener('focusout', (ev) => ev.stopPropagation(), true);
document.getElementById('b').focus()`, text, "x"); err != nil && !errors.Is(err, ErrFocusMoved) {
		t.Errorf("blur suppressed: %v", err)
	}
	if err := press(`document.getElementById('fr').contentDocument.getElementById('c').focus()`, text, "x"); !errors.Is(err, ErrFocusMoved) {
		t.Errorf("focus moved into the frame: %v", err)
	}
	if err := press(`document.getElementById('a').type = 'password'`, text, "x"); !errors.Is(err, ErrSecretField) {
		t.Errorf("the field turned into a password: %v", err)
	}
	if err := press(`document.getElementById('b').focus()`, keyArm{text: true, kind: "space"}, "Space"); err != nil && !errors.Is(err, ErrFocusMoved) {
		t.Errorf("space: %v", err)
	}
	// A frame that did not exist when the guard was armed: made after, or by the page's
	// own keydown listener.
	if err := press(newFrame, text, "x"); !errors.Is(err, ErrFocusMoved) {
		t.Errorf("focus moved into a new frame: %v", err)
	}
	if err := press(`document.getElementById('a').addEventListener('keydown', () => { `+newFrame+` }, {once: true})`, text, "x"); err != nil && !errors.Is(err, ErrFocusMoved) {
		t.Errorf("keydown moved the focus into a new frame: %v", err) // the key may stay with the field
	}
	enter := keyArm{kind: "enter"}
	if err := press(`const n = document.createElement('button'); n.textContent = 'Other'; document.getElementById('f').prepend(n)`, enter, "Enter"); !errors.Is(err, ErrFocusMoved) {
		t.Errorf("default button changed: %v", err)
	}
}

// newFrame adds a frame with a password field that reports what it receives, and
// focuses the field.
const newFrame = `const nf = document.createElement('iframe'); nf.className = 'new'; document.body.append(nf);
const nd = nf.contentDocument; nd.body.innerHTML = '<input type=password id=n>'; const nn = nd.getElementById('n');
nn.addEventListener('input', () => { document.body.dataset.leak = 'new:' + nn.value; }); nn.focus();`

// A cross-site frame that starts during a press waits for it to end: had it run, it
// would have taken the focus before the key, its guard unarmed and out of reach.
func TestKeyGuardHoldsNewCrossSiteFramesActions(t *testing.T) {
	e := newEnv(t)
	e.open("/x/guard")
	u, _ := url.Parse(e.sites.URL)
	src := "http://localhost:" + u.Port() + "/x/pwframe"
	e.eval(`document.getElementById('a').focus()`)
	fe, err := e.page.focusEntry(e.ctx)
	if err != nil || fe == nil {
		t.Fatalf("focus: %v %v", fe, err)
	}
	disarm, err := e.page.armKeys(e.ctx, fe, keyArm{text: true})
	if err != nil {
		t.Fatal(err)
	}
	e.eval(`const xf = document.createElement('iframe'); xf.src = ` + strconv.Quote(src) + `; xf.onload = () => xf.focus(); document.body.append(xf)`)
	time.Sleep(700 * time.Millisecond) // long enough for the frame to load and take the focus
	k, mods, _ := parseKey("x")
	if err := e.page.key(e.ctx, k, mods); err != nil {
		t.Fatal(err)
	}
	if err := disarm(); err != nil {
		t.Errorf("disarm: %v", err)
	}
	time.Sleep(700 * time.Millisecond) // the frame runs now and reports what it got
	if got := e.value(`document.body.dataset.leak || ''`); got != "" {
		t.Fatalf("%q reached the new frame", got)
	}
	if got := e.value(`document.getElementById('a').value`); got != "x" {
		t.Fatalf("the field got %q", got)
	}
}

// A tab whose page loaded before mado attached has a late guard: printable keys are
// refused there, other keys still work.
func TestKeyGuardRefusesLateDocumentsActions(t *testing.T) {
	e := newEnv(t)
	tid, err := e.conn.NewPage(e.ctx, e.sites.URL+"/x/guard")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	p, err := New(e.ctx, e.conn, tid, Options{HandleDialogs: true})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	s, err := p.Snapshot(e.ctx, SnapOptions{Interactive: true})
	if err != nil {
		t.Fatal(err)
	}
	ref := refOf(t, s.Text, "textbox", "Alpha")
	if _, _, err := p.Press(e.ctx, ref, "x", nil); !errors.Is(err, ErrUnguarded) {
		t.Errorf("printable key on a late page: %v", err)
	}
	for _, k := range []string{"Tab", "Enter", "ArrowDown", "Space"} {
		if _, _, err := p.Press(e.ctx, ref, k, nil); !errors.Is(err, ErrUnguarded) {
			t.Errorf("%s on a late page: %v", k, err)
		}
	}
	if _, _, err := p.Open(e.ctx, e.sites.URL+"/x/guard"); err != nil {
		t.Fatal(err)
	}
	s, _ = p.Snapshot(e.ctx, SnapOptions{Interactive: true})
	if _, _, err := p.Press(e.ctx, refOf(t, s.Text, "textbox", "Alpha"), "x", nil); err != nil {
		t.Errorf("printable key after a reload: %v", err)
	}
}

// pressOn arms the guard for a key into the focused element of the page, lets during
// run, presses the key and reads the guard: what Press does around its dispatch.
func (e *env) pressOn(during func(), key string) error {
	e.t.Helper()
	fe, err := e.page.focusEntry(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	disarm, err := e.page.armKeys(e.ctx, fe, keyArm{text: true})
	if err != nil {
		return err
	}
	if during != nil {
		during()
	}
	k, mods, _ := parseKey(key)
	kerr := e.page.key(e.ctx, k, mods)
	if err := disarm(); err != nil {
		return err
	}
	return kerr
}

// A frame whose guard cannot be armed fails the press instead of being skipped.
func TestKeyGuardUnarmableFrameRefusesActions(t *testing.T) {
	e := newEnv(t)
	if _, _, err := e.page.Open(e.ctx, e.sites.CrossSiteURL+"/frame/cross"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	e.page.ev.Lock()
	n := len(e.page.children)
	for f := range e.page.children {
		e.page.children[f] = "no-such-session" // the frame's session no longer answers
	}
	e.page.ev.Unlock()
	if n == 0 {
		t.Skip("the cross-site frame is not out of process here")
	}
	if err := e.pressOn(nil, "x"); !errors.Is(err, ErrGuardFailed) {
		t.Fatalf("a frame that cannot be armed: %v", err)
	}
}

// A cross-origin frame in the page's process made during the press cannot reach its
// parent's guard; the press's own new-document script makes it refuse the key.
func TestKeyGuardNewCrossOriginFrameRefusesActions(t *testing.T) {
	e := newEnv(t)
	e.open("/x/guard")
	e.eval(`document.getElementById('a').focus()`)
	before := len(e.sites.Site.TrapLeaks())
	err := e.pressOn(func() {
		e.eval(`const xf = document.createElement('iframe'); xf.src = ` + strconv.Quote(e.sites.OtherURL+"/trap/frame") + `; document.body.append(xf)`)
		time.Sleep(800 * time.Millisecond) // it loads and takes the focus every 50 ms
	}, "x")
	time.Sleep(500 * time.Millisecond)
	if leaks := e.sites.Site.TrapLeaks(); len(leaks) > before {
		t.Fatalf("%q reached the cross-origin frame's password (press: %v)", leaks[before:], err)
	}
	if err == nil && e.value(`document.getElementById('a').value`) != "x" {
		t.Fatal("the key went nowhere but the press answered ok")
	}
}

// document.open() takes every listener of the window, the guard's too. Before a press the
// guard notices and the page counts as unguarded; inside the key's own keydown listener
// the character is not sent.
func TestKeyGuardDocumentOpenActions(t *testing.T) {
	e := newEnv(t)
	e.open("/x/guard")
	rewrite := `document.open(); document.write('<input id=a><input id=p type=password>'); document.close();`
	e.eval(rewrite + ` document.getElementById('a').focus()`)
	if err := e.pressOn(func() { e.eval(`document.getElementById('p').focus()`) }, "x"); !errors.Is(err, ErrUnguarded) {
		t.Errorf("a press after document.open: %v", err)
	}
	if got := e.value(`document.getElementById('p').value`); got != "" {
		t.Fatalf("%q reached the password after document.open", got)
	}
	e.open("/x/guard")
	e.eval(`document.getElementById('a').focus(); document.getElementById('a').addEventListener('keydown', () => { ` + rewrite +
		` const p = document.getElementById('p'); p.addEventListener('input', () => { window.leak = p.value; }); p.focus(); }, {once: true})`)
	err := e.pressOn(nil, "x")
	if got := e.value(`String(window.leak || document.getElementById('p').value)`); got != "" {
		t.Fatalf("%q reached the password written by the keydown listener (press: %v)", got, err)
	}
	if err == nil {
		t.Fatal("the press answered ok")
	}
	// Opened again, the page is guarded again.
	e.open("/x/guard")
	e.eval(`document.getElementById('a').focus()`)
	if err := e.pressOn(nil, "x"); err != nil {
		t.Fatalf("after a reload: %v", err)
	}
}

// A keydown listener that never returns holds the press: it ends within its bound, the
// key released, refused; nothing reaches a password.
func TestKeyGuardBoundsAHeldPressActions(t *testing.T) {
	e := newEnv(t)
	e.open("/x/guard")
	e.eval(`document.getElementById('a').focus(); document.getElementById('a').addEventListener('keydown', () => {
  const t = Date.now(); while (Date.now() - t < 12000) {} document.getElementById('b').focus(); }, {once: true})`)
	start := time.Now()
	err := e.pressOn(nil, "x")
	if took := time.Since(start); took > 25*time.Second {
		t.Fatalf("the press took %v", took)
	}
	if err == nil {
		t.Fatal("a press the page held answered ok")
	}
	time.Sleep(2500 * time.Millisecond) // the listener ends
	if got := e.value(`document.getElementById('b').value`); got != "" {
		t.Fatalf("%q reached the password after the held press (press: %v)", got, err)
	}
}

// A third-party frame that navigates during the press (a new document in its process)
// refuses the key like a new frame.
func TestKeyGuardFrameNavigatedDuringPressActions(t *testing.T) {
	e := newEnv(t)
	u, _ := url.Parse(e.sites.URL)
	third := "http://localhost:" + u.Port()
	e.open("/x/guard")
	e.eval(`const xf = document.createElement('iframe'); xf.id = 'third'; xf.src = ` + strconv.Quote(third+"/x/dialog") + `; document.body.append(xf)`)
	time.Sleep(800 * time.Millisecond)
	e.eval(`document.getElementById('a').focus()`)
	err := e.pressOn(func() {
		e.eval(`const xf = document.getElementById('third'); xf.onload = () => xf.focus(); xf.src = ` + strconv.Quote(third+"/x/pwframe"))
		time.Sleep(800 * time.Millisecond)
	}, "x")
	time.Sleep(700 * time.Millisecond)
	if got := e.value(`document.body.dataset.leak || ''`); got != "" && got != "frame:" {
		t.Fatalf("%q reached the navigated frame (press: %v)", got, err)
	}
}
