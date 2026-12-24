package browser_test

import (
	"context"
	"errors"
	"testing"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/proto"
)

// The key events the panel sends carry the DOM's key and code values (ui/browser/
// input.js); the sink derives CDP's key, code, virtual key code and text from them
// and refuses what it cannot (DESIGN §36.25).
func TestInputDOMKeys(t *testing.T) {
	f, calls := newFake()
	in := browser.NewInput(f, browser.Tab{ID: "T1"}, browser.InputOptions{Control: func() string { return proto.ControlHuman }})
	ctx := context.Background()
	for _, ev := range []proto.InputEvent{
		{Kind: proto.InKey, Type: "down", Key: "!", Code: "Digit1", Modifiers: 8, Text: "!"}, // shifted digit
		{Kind: proto.InKey, Type: "down", Key: "あ", Code: "KeyA", Text: "あ"},                 // kana keyboard
		{Kind: proto.InKey, Type: "down", Key: "é", Code: "Quote", Text: "é"},
		{Kind: proto.InKey, Type: "down", Key: "-", Code: "Minus", Text: "-"},
		{Kind: proto.InKey, Type: "down", Key: " ", Code: "Space", Text: " "},
		{Kind: proto.InKey, Type: "down", Key: "Enter", Code: "NumpadEnter"},
		{Kind: proto.InKey, Type: "up", Key: "Shift", Code: "ShiftRight"},
		{Kind: proto.InKey, Type: "up", Key: "", Code: "KeyQ"}, // released after the panel lost the key value
		{Kind: proto.InKey, Type: "down", Key: "7", Code: "Numpad7", Text: "7"},
		{Kind: proto.InKey, Type: "down", Key: "?", Code: "", Text: "?"}, // a code the table lacks: text only
	} {
		if err := in.Apply(ctx, ev); err != nil {
			t.Fatalf("%+v: %v", ev, err)
		}
	}
	want := []struct {
		typ, key, code, text string
		vk                   float64
	}{
		{"keyDown", "!", "Digit1", "!", 49},
		{"keyDown", "あ", "KeyA", "あ", 65},
		{"keyDown", "é", "Quote", "é", 222},
		{"keyDown", "-", "Minus", "-", 189},
		{"keyDown", " ", "Space", " ", 32},
		{"keyDown", "Enter", "NumpadEnter", "\r", 13},
		{"keyUp", "Shift", "ShiftRight", "", 16},
		{"keyUp", "KeyQ", "KeyQ", "", 81},
		{"keyDown", "7", "Numpad7", "7", 103},
		{"keyDown", "?", "", "?", 0},
	}
	ks := calls.params(t, "Input.dispatchKeyEvent")
	if len(ks) != len(want) {
		t.Fatalf("%d calls: %v", len(ks), ks)
	}
	for i, w := range want {
		k := ks[i]
		text, _ := k["text"].(string)
		if k["type"] != w.typ || k["key"] != w.key || k["code"] != w.code || text != w.text || k["windowsVirtualKeyCode"].(float64) != w.vk {
			t.Errorf("%d: %v, want %+v", i, k, w)
		}
	}
	// Refused explicitly: names Chromium has no table entry for, several characters,
	// the IME's placeholder values and control characters.
	for _, key := range []string{"Process", "Dead", "AudioVolumeUp", "ab", "\u0007", "\t"} {
		var r *browser.InputRefused
		if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InKey, Type: "down", Key: key}); !errors.As(err, &r) || r.Reason != "bad_event" {
			t.Errorf("%q: %v", key, err)
		}
	}
	// The back and forward mouse buttons the panel names.
	if err := in.Apply(ctx, proto.InputEvent{Kind: proto.InPointer, Type: "down", X: 5, Y: 5, Button: "back", Buttons: 8}); err != nil {
		t.Fatal(err)
	}
	ms := calls.params(t, "Input.dispatchMouseEvent")
	if m := ms[len(ms)-1]; m["button"] != "back" || m["buttons"].(float64) != 8 {
		t.Fatal(m)
	}
}
