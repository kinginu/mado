package browser

import (
	"context"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/proto"
)

// InputSink applies the person's input to the pinned tab (DESIGN §36.10, §36.20):
// pointer and wheel through Input.dispatchMouseEvent, touch mapped to mouse clicks
// and wheel scrolling, keys through Input.dispatchKeyEvent and committed text
// through Input.insertText (phone keyboards, Japanese input). The worker checks the
// control state first; the sink checks it again when it was given Control.
type InputSink interface {
	Apply(ctx context.Context, ev proto.InputEvent) error
}

// InputRefused is an event the sink did not apply; Reason is a fixed code the panel
// can show: agent, paused (the control state), rate, bad_coordinates, bad_event.
type InputRefused struct{ Reason string }

func (e *InputRefused) Error() string { return "browser: input refused: " + e.Reason }

// InputOptions configure a sink; zero values take the defaults.
type InputOptions struct {
	// Control returns the effective control state; input applies only in human.
	Control func() string
	// Rate and Burst bound events per second (default 200 and 400); pointer moves
	// over the bound are dropped quietly, other events refused with "rate".
	Rate, Burst float64
}

// Input is the InputSink over CDP.
type Input struct {
	conn cdp.Conn
	opt  InputOptions

	mu      sync.Mutex
	tab     Tab
	sid     string
	vp      cdp.LayoutViewport
	vpAt    time.Time
	tokens  float64
	tokAt   time.Time
	touch   *touchState
	lastTap struct {
		x, y float64
		at   time.Time
	}
}

type touchState struct {
	id           int
	x0, y0, x, y float64
	at           time.Time
	scrolling    bool
}

// Touch gestures: movement past touchSlop scrolls; a tap within doubleTap of the
// last one, and near it, is a double click.
const (
	touchSlop = 10
	doubleTap = 350 * time.Millisecond
)

// NewInputSink builds the sink for the tab.
func NewInputSink(conn cdp.Conn, tab Tab) InputSink { return NewInput(conn, tab, InputOptions{}) }

// NewInput is NewInputSink with options and the concrete type.
func NewInput(conn cdp.Conn, tab Tab, opt InputOptions) *Input {
	if opt.Rate <= 0 {
		opt.Rate = 200
	}
	if opt.Burst <= 0 {
		opt.Burst = 400
	}
	return &Input{conn: conn, opt: opt, tab: tab, tokens: opt.Burst, tokAt: time.Now()}
}

// SetTab moves the sink to another tab.
func (s *Input) SetTab(tab Tab) {
	s.mu.Lock()
	if s.tab.ID != tab.ID {
		s.tab, s.sid, s.vpAt, s.touch = tab, "", time.Time{}, nil
	}
	s.mu.Unlock()
}

func (s *Input) session(ctx context.Context) (string, error) {
	s.mu.Lock()
	sid, id := s.sid, s.tab.ID
	s.mu.Unlock()
	if sid != "" {
		return sid, nil
	}
	sid, err := s.conn.Attach(ctx, id)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if s.tab.ID == id {
		s.sid = sid
	}
	s.mu.Unlock()
	return sid, nil
}

// take spends one token; false when the bucket is empty.
func (s *Input) take() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.tokens = math.Min(s.opt.Burst, s.tokens+now.Sub(s.tokAt).Seconds()*s.opt.Rate)
	s.tokAt = now
	if s.tokens < 1 {
		return false
	}
	s.tokens--
	return true
}

// viewport is the tab's CSS layout viewport, cached for a second.
func (s *Input) viewport(ctx context.Context, sid string) (cdp.LayoutViewport, error) {
	s.mu.Lock()
	if time.Since(s.vpAt) < time.Second {
		vp := s.vp
		s.mu.Unlock()
		return vp, nil
	}
	s.mu.Unlock()
	vp, err := cdp.LayoutMetrics(ctx, s.conn, sid)
	if err != nil {
		return vp, err
	}
	s.mu.Lock()
	s.vp, s.vpAt = vp, time.Now()
	s.mu.Unlock()
	return vp, nil
}

func (s *Input) checkXY(ctx context.Context, sid string, x, y float64) error {
	if math.IsNaN(x) || math.IsNaN(y) || math.IsInf(x, 0) || math.IsInf(y, 0) {
		return &InputRefused{Reason: "bad_coordinates"}
	}
	vp, err := s.viewport(ctx, sid)
	if err != nil {
		return err
	}
	if x < 0 || y < 0 || x > vp.ClientWidth+1 || y > vp.ClientHeight+1 {
		return &InputRefused{Reason: "bad_coordinates"}
	}
	return nil
}

// Apply implements InputSink.
func (s *Input) Apply(ctx context.Context, ev proto.InputEvent) error {
	if s.opt.Control != nil {
		if st := s.opt.Control(); st != proto.ControlHuman {
			if st == "" {
				st = proto.ControlAgent
			}
			return &InputRefused{Reason: st}
		}
	}
	if !s.take() {
		if ev.Kind == proto.InPointer && ev.Type == "move" || ev.Kind == proto.InTouch && ev.Type == "move" {
			return nil
		}
		return &InputRefused{Reason: "rate"}
	}
	sid, err := s.session(ctx)
	if err != nil {
		return err
	}
	switch ev.Kind {
	case proto.InPointer:
		return s.pointer(ctx, sid, ev)
	case proto.InWheel:
		if err := s.checkXY(ctx, sid, ev.X, ev.Y); err != nil {
			return err
		}
		if math.Abs(ev.DX) > 10000 || math.Abs(ev.DY) > 10000 {
			return &InputRefused{Reason: "bad_event"}
		}
		return s.mouse(ctx, sid, "mouseWheel", ev.X, ev.Y, "none", 0, 0, ev.Modifiers, ev.DX, ev.DY)
	case proto.InTouch:
		return s.touchEvent(ctx, sid, ev)
	case proto.InKey:
		return s.key(ctx, sid, ev)
	case proto.InText:
		if ev.Text == "" || len(ev.Text) > proto.MaxInputText || !utf8.ValidString(ev.Text) {
			return &InputRefused{Reason: "bad_event"}
		}
		return s.conn.Call(ctx, sid, "Input.insertText", map[string]any{"text": ev.Text}, nil)
	}
	return &InputRefused{Reason: "bad_event"}
}

var mouseTypes = map[string]string{"down": "mousePressed", "up": "mouseReleased", "move": "mouseMoved"}

func (s *Input) pointer(ctx context.Context, sid string, ev proto.InputEvent) error {
	typ, ok := mouseTypes[ev.Type]
	if !ok {
		return &InputRefused{Reason: "bad_event"}
	}
	if err := s.checkXY(ctx, sid, ev.X, ev.Y); err != nil {
		return err
	}
	button := ev.Button
	switch button {
	case "left", "middle", "right", "back", "forward":
	case "":
		button = "none"
		if ev.Type != "move" {
			button = "left"
		}
	default:
		return &InputRefused{Reason: "bad_event"}
	}
	if ev.Type == "move" && ev.Buttons == 0 {
		button = "none"
	}
	clicks := min(max(ev.ClickCount, 0), 3)
	if ev.Type != "move" && clicks == 0 {
		clicks = 1
	}
	return s.mouse(ctx, sid, typ, ev.X, ev.Y, button, ev.Buttons&31, clicks, ev.Modifiers, 0, 0)
}

func (s *Input) mouse(ctx context.Context, sid, typ string, x, y float64, button string, buttons, clicks, mods int, dx, dy float64) error {
	p := map[string]any{"type": typ, "x": x, "y": y, "button": button, "buttons": buttons, "clickCount": clicks,
		"modifiers": mods & 15}
	if typ == "mouseWheel" {
		p["deltaX"], p["deltaY"] = dx, dy
	}
	return s.conn.Call(ctx, sid, "Input.dispatchMouseEvent", p, nil)
}

// touchEvent maps one finger to the mouse: a tap clicks where it started (two quick
// taps double-click), a drag past touchSlop scrolls the page under the finger. Other
// fingers are ignored (no pinch zoom of the page).
func (s *Input) touchEvent(ctx context.Context, sid string, ev proto.InputEvent) error {
	if len(ev.Points) == 0 && ev.Type != "end" && ev.Type != "cancel" {
		return &InputRefused{Reason: "bad_event"}
	}
	var pt proto.TouchPoint
	if len(ev.Points) > 0 {
		pt = ev.Points[0]
		if err := s.checkXY(ctx, sid, pt.X, pt.Y); err != nil {
			return err
		}
	}
	s.mu.Lock()
	ts := s.touch
	s.mu.Unlock()
	switch ev.Type {
	case "start":
		if ts != nil {
			return nil // a second finger
		}
		s.mu.Lock()
		s.touch = &touchState{id: pt.ID, x0: pt.X, y0: pt.Y, x: pt.X, y: pt.Y, at: time.Now()}
		s.mu.Unlock()
		return s.mouse(ctx, sid, "mouseMoved", pt.X, pt.Y, "none", 0, 0, ev.Modifiers, 0, 0)
	case "move":
		if ts == nil || len(ev.Points) == 0 {
			return nil
		}
		for _, p := range ev.Points {
			if p.ID == ts.id {
				pt = p
			}
		}
		s.mu.Lock()
		if !ts.scrolling && math.Hypot(pt.X-ts.x0, pt.Y-ts.y0) > touchSlop {
			ts.scrolling = true
		}
		dx, dy := ts.x-pt.X, ts.y-pt.Y
		scroll := ts.scrolling
		if scroll {
			ts.x, ts.y = pt.X, pt.Y
		}
		s.mu.Unlock()
		if !scroll || (dx == 0 && dy == 0) {
			return nil
		}
		return s.mouse(ctx, sid, "mouseWheel", pt.X, pt.Y, "none", 0, 0, ev.Modifiers, dx, dy)
	case "end", "cancel":
		s.mu.Lock()
		s.touch = nil
		tap := ts != nil && !ts.scrolling && ev.Type == "end"
		clicks := 1
		if tap {
			if time.Since(s.lastTap.at) < doubleTap && math.Hypot(ts.x0-s.lastTap.x, ts.y0-s.lastTap.y) < 2*touchSlop {
				clicks = 2
			}
			s.lastTap.x, s.lastTap.y, s.lastTap.at = ts.x0, ts.y0, time.Now()
		}
		s.mu.Unlock()
		if !tap {
			return nil
		}
		if err := s.mouse(ctx, sid, "mousePressed", ts.x0, ts.y0, "left", 1, clicks, ev.Modifiers, 0, 0); err != nil {
			return err
		}
		return s.mouse(ctx, sid, "mouseReleased", ts.x0, ts.y0, "left", 0, clicks, ev.Modifiers, 0, 0)
	}
	return &InputRefused{Reason: "bad_event"}
}

// keyDef is a key the panel can send: its DOM code, Windows virtual key code and the
// text it types (if any).
type keyDef struct {
	code string
	vk   int
	text string
}

var namedKeys = map[string]keyDef{
	"Enter":      {"Enter", 13, "\r"},
	"Tab":        {"Tab", 9, ""},
	"Backspace":  {"Backspace", 8, ""},
	"Delete":     {"Delete", 46, ""},
	"Escape":     {"Escape", 27, ""},
	"ArrowLeft":  {"ArrowLeft", 37, ""},
	"ArrowUp":    {"ArrowUp", 38, ""},
	"ArrowRight": {"ArrowRight", 39, ""},
	"ArrowDown":  {"ArrowDown", 40, ""},
	"Home":       {"Home", 36, ""},
	"End":        {"End", 35, ""},
	"PageUp":     {"PageUp", 33, ""},
	"PageDown":   {"PageDown", 34, ""},
	"Insert":     {"Insert", 45, ""},
	" ":          {"Space", 32, " "},
	"Shift":      {"ShiftLeft", 16, ""},
	"Control":    {"ControlLeft", 17, ""},
	"Alt":        {"AltLeft", 18, ""},
	"Meta":       {"MetaLeft", 91, ""},
}

// codeVK maps the DOM code values the panel can send to Windows virtual key codes
// (US layout positions; the text a key types comes from the DOM key value).
var codeVK = func() map[string]int {
	m := map[string]int{"Space": 32, "Minus": 189, "Equal": 187, "BracketLeft": 219, "BracketRight": 221,
		"Backslash": 220, "Semicolon": 186, "Quote": 222, "Backquote": 192, "Comma": 188, "Period": 190, "Slash": 191,
		"IntlBackslash": 226, "IntlRo": 193, "IntlYen": 220, "NumpadAdd": 107, "NumpadSubtract": 109,
		"NumpadMultiply": 106, "NumpadDivide": 111, "NumpadDecimal": 110, "NumpadEnter": 13, "NumpadEqual": 187,
		"ShiftRight": 16, "ControlRight": 17, "AltRight": 18, "MetaRight": 92}
	for _, d := range namedKeys {
		m[d.code] = d.vk
	}
	for i := 0; i < 26; i++ {
		m["Key"+string(rune('A'+i))] = 65 + i
	}
	for i := 0; i < 10; i++ {
		m["Digit"+string(rune('0'+i))] = 48 + i
		m["Numpad"+string(rune('0'+i))] = 96 + i
	}
	for i := 1; i <= 12; i++ {
		m["F"+strconv.Itoa(i)] = 111 + i
	}
	return m
}()

// keyOf resolves the DOM key and code values of a key event (DESIGN §36.25): the
// named keys, F1..F12, any one printable character (its text is the key value; the
// virtual key code comes from the code when the table knows it), and a bare known
// code (a key released after the panel lost the key value). Anything else is refused.
func keyOf(key, code string) (keyDef, bool) {
	if _, ok := codeVK[code]; !ok {
		code = ""
	}
	if d, ok := namedKeys[key]; ok {
		if code != "" && codeVK[code] == d.vk {
			d.code = code // ShiftRight, NumpadEnter, …
		}
		return d, true
	}
	if len(key) >= 2 && len(key) <= 3 && key[0] == 'F' {
		if n, err := strconv.Atoi(key[1:]); err == nil && n >= 1 && n <= 12 {
			return keyDef{key, 111 + n, ""}, true
		}
	}
	if r, size := utf8.DecodeRuneInString(key); size == len(key) && size > 0 && r != utf8.RuneError &&
		unicode.IsPrint(r) && !unicode.IsSpace(r) {
		d := keyDef{code: code, text: key}
		switch {
		case r >= 'a' && r <= 'z':
			d.vk = int(r-'a') + 65
			if d.code == "" {
				d.code = "Key" + strings.ToUpper(key)
			}
		case r >= 'A' && r <= 'Z':
			d.vk = int(r-'A') + 65
			if d.code == "" {
				d.code = "Key" + key
			}
		case r >= '0' && r <= '9' && (code == "" || strings.HasPrefix(code, "Digit")):
			d.vk = int(r-'0') + 48
			if d.code == "" {
				d.code = "Digit" + key
			}
		default:
			d.vk = codeVK[code] // 0 when unknown: Chromium then types the text only
		}
		return d, true
	}
	if key == "" || key == "Unidentified" {
		if vk, ok := codeVK[code]; ok && code != "" {
			return keyDef{code: code, vk: vk}, true
		}
	}
	return keyDef{}, false
}

// key dispatches a key: down, up or press (down then up). A key with Ctrl, Alt or
// Meta types no text, so the page sees a shortcut (Ctrl+A, Ctrl+C, Ctrl+V within the
// page).
func (s *Input) key(ctx context.Context, sid string, ev proto.InputEvent) error {
	d, ok := keyOf(ev.Key, ev.Code)
	if !ok {
		return &InputRefused{Reason: "bad_event"}
	}
	mods := ev.Modifiers & 15
	text := d.text
	if mods&(1|2|4) != 0 {
		text = ""
	} else if mods&8 != 0 && len(text) == 1 && text[0] >= 'a' && text[0] <= 'z' {
		text = strings.ToUpper(text)
	}
	key := ev.Key
	if text != "" && len(key) == 1 {
		key = text
	} else if key == "" || key == "Unidentified" {
		key = d.code
	}
	send := func(typ string) error {
		p := map[string]any{"type": typ, "key": key, "code": d.code, "windowsVirtualKeyCode": d.vk,
			"nativeVirtualKeyCode": d.vk, "modifiers": mods}
		if typ == "keyDown" {
			p["text"], p["unmodifiedText"] = text, text
		}
		return s.conn.Call(ctx, sid, "Input.dispatchKeyEvent", p, nil)
	}
	down := "rawKeyDown"
	if text != "" {
		down = "keyDown"
	}
	switch ev.Type {
	case "down":
		return send(down)
	case "up":
		return send("keyUp")
	case "press", "":
		if err := send(down); err != nil {
			return err
		}
		return send("keyUp")
	}
	return &InputRefused{Reason: "bad_event"}
}
