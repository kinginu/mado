package axtree

import (
	"strings"
	"unicode/utf8"
)

// keyDef is one key for Input.dispatchKeyEvent.
type keyDef struct {
	Key, Code string
	KeyCode   int
	Text      string
}

var namedKeys = map[string]keyDef{
	"enter":       {"Enter", "Enter", 13, "\r"},
	"return":      {"Enter", "Enter", 13, "\r"},
	"numpadenter": {"Enter", "NumpadEnter", 13, "\r"},
	"spacebar":    {" ", "Space", 32, " "},
	"tab":         {"Tab", "Tab", 9, ""},
	"escape":      {"Escape", "Escape", 27, ""},
	"esc":         {"Escape", "Escape", 27, ""},
	"backspace":   {"Backspace", "Backspace", 8, ""},
	"delete":      {"Delete", "Delete", 46, ""},
	"space":       {" ", "Space", 32, " "},
	" ":           {" ", "Space", 32, " "},
	"arrowup":     {"ArrowUp", "ArrowUp", 38, ""},
	"arrowdown":   {"ArrowDown", "ArrowDown", 40, ""},
	"arrowleft":   {"ArrowLeft", "ArrowLeft", 37, ""},
	"arrowright":  {"ArrowRight", "ArrowRight", 39, ""},
	"up":          {"ArrowUp", "ArrowUp", 38, ""},
	"down":        {"ArrowDown", "ArrowDown", 40, ""},
	"left":        {"ArrowLeft", "ArrowLeft", 37, ""},
	"right":       {"ArrowRight", "ArrowRight", 39, ""},
	"home":        {"Home", "Home", 36, ""},
	"end":         {"End", "End", 35, ""},
	"pageup":      {"PageUp", "PageUp", 33, ""},
	"pagedown":    {"PageDown", "PageDown", 34, ""},
	"f5":          {"F5", "F5", 116, ""},
}

var modifierBits = map[string]int{"alt": 1, "control": 2, "ctrl": 2, "meta": 4, "cmd": 4, "shift": 8}

var modifierKeys = map[int]keyDef{
	1: {"Alt", "AltLeft", 18, ""}, 2: {"Control", "ControlLeft", 17, ""},
	4: {"Meta", "MetaLeft", 91, ""}, 8: {"Shift", "ShiftLeft", 16, ""},
}

// parseKey reads "Enter", "a", "Control+a", "Shift+Tab". ok is false for anything else.
func parseKey(s string) (k keyDef, mods int, ok bool) {
	if s == "" || len(s) > 40 {
		return k, 0, false
	}
	parts := strings.Split(s, "+")
	if s == "+" {
		parts = []string{"+"}
	}
	for _, m := range parts[:len(parts)-1] {
		bit, ok := modifierBits[strings.ToLower(m)]
		if !ok {
			return k, 0, false
		}
		mods |= bit
	}
	last := parts[len(parts)-1]
	if d, ok := namedKeys[strings.ToLower(last)]; ok {
		return d, mods, true
	}
	if utf8.RuneCountInString(last) == 1 {
		return charKey(last), mods, true
	}
	return k, 0, false
}

// charKey describes a printable character.
func charKey(ch string) keyDef {
	r, _ := utf8.DecodeRuneInString(ch)
	k := keyDef{Key: ch, Text: ch}
	switch {
	case r >= 'a' && r <= 'z':
		k.Code, k.KeyCode = "Key"+strings.ToUpper(ch), int(r-'a'+'A')
	case r >= 'A' && r <= 'Z':
		k.Code, k.KeyCode = "Key"+ch, int(r)
	case r >= '0' && r <= '9':
		k.Code, k.KeyCode = "Digit"+ch, int(r)
	case r == ' ':
		k.Code, k.KeyCode = "Space", 32
	}
	return k
}
