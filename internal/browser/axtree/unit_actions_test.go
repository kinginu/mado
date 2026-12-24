package axtree

import (
	"slices"
	"strings"
	"testing"
)

func TestSecretKindActions(t *testing.T) {
	cases := []struct {
		f    Field
		want string
	}{
		{Field{Tag: "input", Type: "password"}, SecretPassword},
		{Field{Tag: "input", Type: "text", Autocomplete: "section-x current-password"}, SecretPassword},
		{Field{Tag: "input", Autocomplete: "new-password"}, SecretPassword},
		{Field{Tag: "input", Autocomplete: "cc-number"}, SecretCard},
		{Field{Tag: "input", Autocomplete: "billing cc-csc"}, SecretCard},
		{Field{Tag: "input", Autocomplete: "cc-exp-month"}, SecretCardMeta},
		{Field{Tag: "input", Autocomplete: "cc-exp"}, SecretCardMeta},
		{Field{Tag: "input", Autocomplete: "one-time-code"}, SecretOTP},
		{Field{Tag: "input", Name: "cardnumber"}, SecretCard},
		{Field{Tag: "input", Label: "Security code"}, SecretCard},
		{Field{Tag: "input", Label: "カード番号"}, SecretCard},
		{Field{Tag: "input", ID: "cvv"}, SecretCard},
		{Field{Tag: "input", Autocomplete: "cc-name"}, SecretNone},
		{Field{Tag: "input", Type: "email", Autocomplete: "username"}, SecretNone},
		{Field{Tag: "input", Type: "hidden", Name: "cardnumber"}, SecretNone},
		{Field{Tag: "button", Label: "Card number"}, SecretNone},
		{Field{Tag: "textarea", Name: "notes"}, SecretNone},
	}
	for _, c := range cases {
		if got := SecretKind(c.f); got != c.want {
			t.Errorf("%+v: %q, want %q", c.f, got, c.want)
		}
	}
	if !TypingRefused(SecretPassword) || !TypingRefused(SecretCard) || TypingRefused(SecretCardMeta) || TypingRefused(SecretOTP) {
		t.Fatal("typing rules")
	}
}

func TestRedactCardsActions(t *testing.T) {
	for in, want := range map[string]string{
		"pay with 4242 4242 4242 4242 now": "pay with [card number hidden] now",
		"4111-1111-1111-1111":              "[card number hidden]",
		"378282246310005":                  "[card number hidden]",   // Amex, 15 digits
		"order 1234567890123 ok":           "order 1234567890123 ok", // fails Luhn
		"tel 03-1234-5678":                 "tel 03-1234-5678",
		"¥3,980":                           "¥3,980",
	} {
		if got := RedactCards(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestPricesActions(t *testing.T) {
	for in, want := range map[string][]string{
		"Order total ¥3,980 Place order": {"¥3,980"},
		"合計 ¥8,800（税込） 予約を確定する":          {"¥8,800"},
		"お支払い 3,980円":                    {"3,980円"},
		"Total $ 12.50 or €9 or 10 USD":  {"$ 12.50", "€9", "10 USD"},
		"￥1,200 です":                      {"￥1,200"},
		"no price here, 3 items":         nil,
		"£5 £5 £5":                       {"£5"},
	} {
		if got := Prices(in); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestParseKeyActions(t *testing.T) {
	for in, want := range map[string]string{"Enter": "Enter", "enter": "Enter", "Control+a": "a", "Shift+Tab": "Tab", "a": "a", "あ": "あ", "+": "+"} {
		k, _, ok := parseKey(in)
		if !ok || k.Key != want {
			t.Errorf("%q: %+v %v", in, k, ok)
		}
	}
	if _, m, _ := parseKey("Control+Shift+a"); m != 2|8 {
		t.Fatalf("mods %d", m)
	}
	for _, bad := range []string{"", "Hyper+a", "Enterr", strings.Repeat("a", 50), "--help"} {
		if _, _, ok := parseKey(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestHostPathActions(t *testing.T) {
	for in, want := range map[string][2]string{
		"https://shop.example.com/cart/checkout?session=abc#x": {"shop.example.com", "/cart/checkout"},
		"http://127.0.0.1:8781":                                {"127.0.0.1:8781", "/"},
		"about:blank":                                          {"", "about:blank"},
		"not a url":                                            {"", ""},
	} {
		h, p := HostPath(in)
		if h != want[0] || p != want[1] {
			t.Errorf("%q: %q %q", in, h, p)
		}
	}
}

func TestRenderAndRefsActions(t *testing.T) {
	if got := insertRef(`button "Pay \"now\" ¥1" {disabled}`, "e3"); got != `button "Pay \"now\" ¥1" [ref=e3] {disabled}` {
		t.Fatal(got)
	}
	items := []item{
		{line: "heading \"A\" [level=1]"},
		{line: "Total ", text: true, depth: 1},
		{line: "¥3,980", text: true, depth: 1},
		{role: "break"},
		{line: "next", text: true, depth: 1},
		{line: strings.Repeat("x", 300), text: true, depth: 0},
	}
	out, trunc := render(items, false, 1000)
	if trunc || !strings.Contains(out, "  - text: Total ¥3,980\n  - text: next") {
		t.Fatalf("%q", out)
	}
	out, trunc = render(items, false, 60)
	if !trunc || !strings.HasSuffix(out, TruncatedMarker+"\n") {
		t.Fatalf("%q", out)
	}
	if got := scrubValues("pw hunter2 and hunter2x", []string{"hunter2", "ab"}); got != "pw [hidden] and [hidden]x" {
		t.Fatal(got)
	}
	if got := safeName("../../etc/passwd\n.exe"); strings.ContainsAny(got, "/\n") {
		t.Fatal(got)
	}
	if Fingerprint("F", 7, "button", "Pay", "http://a/b#c") != Fingerprint("F", 7, "button", "Pay", "http://a/b#d") {
		t.Fatal("fragment changes the fingerprint")
	}
	if Fingerprint("F", 7, "button", "Pay", "http://a/b") == Fingerprint("F", 8, "button", "Pay", "http://a/b") {
		t.Fatal("node does not change the fingerprint")
	}
	if Fingerprint("F", 7, "button", "Pay", "http://a/b", "a/order", "post", "") == Fingerprint("F", 7, "button", "Pay", "http://a/b", "evil/order", "post", "") {
		t.Fatal("the form action does not change the fingerprint")
	}
}

// Keys parse to how they act: any chord with Enter or Space is an activation.
func TestClassifyKey(t *testing.T) {
	for k, want := range map[string]KeyClass{"Enter": KeyEnter, "Shift+Enter": KeyEnter, "Control+Enter": KeyEnter, "Meta+Alt+Enter": KeyEnter,
		" ": KeySpace, "Space": KeySpace, "Shift+Space": KeySpace, "Control+ ": KeySpace, "a": KeyText, "Shift+A": KeyText,
		"Control+a": KeyOther, "Tab": KeyOther, "Shift+Tab": KeyOther, "ArrowDown": KeyOther,
		"Alt+p": KeyAccess, "Alt+Shift+P": KeyAccess, "Control+Alt+p": KeyAccess, "Control+w": KeyBlocked, "Meta+t": KeyBlocked,
		"Control+s": KeyBlocked, "Control+p": KeyBlocked, "Control+v": KeyBlocked, "Control+Shift+i": KeyBlocked, "Control+c": KeyOther,
		"Control+ArrowLeft": KeyOther, "Control+Backspace": KeyOther} {
		if got, ok := ClassifyKey(k); !ok || got != want {
			t.Errorf("%q: %v %v, want %v", k, got, ok, want)
		}
	}
	for _, s := range []string{"a\tb", "x\ny", "x\ry"} {
		if _, err := checkText(Element{Tag: "input"}, s); err != ErrBadText {
			t.Errorf("%q into a single-line field: %v", s, err)
		}
	}
	if got, err := checkText(Element{Tag: "textarea"}, "a\r\nb"); err != nil || got != "a\nb" {
		t.Errorf("textarea: %q %v", got, err)
	}
	if _, err := checkText(Element{Tag: "textarea"}, "a\tb"); err != ErrBadText {
		t.Error("a tab into a textarea")
	}
}

// Secrecy by a conjunction of signals: new-password on a search box is no password,
// a masked or password-typed field always is.
func TestSecretKindSignals(t *testing.T) {
	for _, c := range []struct {
		f    Field
		want string
	}{
		{Field{Tag: "input", Type: "text", Autocomplete: "new-password", Role: "combobox", Name: "q"}, SecretNone},
		{Field{Tag: "input", Type: "search", Autocomplete: "new-password"}, SecretNone},
		{Field{Tag: "input", Type: "text", Autocomplete: "new-password", Role: "combobox", Masked: true}, SecretPassword},
		{Field{Tag: "input", Type: "password", Autocomplete: "off", Role: "combobox"}, SecretPassword},
		{Field{Tag: "input", Type: "text", Autocomplete: "new-password", Role: "textbox", Name: "pw2"}, SecretPassword},
		{Field{Tag: "input", Type: "text", Autocomplete: "current-password", Role: "combobox", Name: "q"}, SecretPassword},
		{Field{Tag: "input", Type: "text", Masked: true}, SecretPassword},
		{Field{Tag: "input", Type: "email", Autocomplete: "username webauthn"}, SecretNone},
	} {
		if got := SecretKind(c.f); got != c.want {
			t.Errorf("%+v: %q, want %q", c.f, got, c.want)
		}
	}
}

// An about: URL's query and fragment are not part of the model's path.
func TestHostPathAboutDropsQuery(t *testing.T) {
	if h, p := HostPath("about:blank?SECRET#x"); h != "" || p != "about:blank" {
		t.Fatal(h, p)
	}
}
