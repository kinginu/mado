package fill

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser/testsite"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/vault"
)

func fld(i int, typ, ac, hint string) Field {
	return Field{Idx: i, Type: typ, AC: ac, Hint: hint, MaxLen: -1, Form: 0, Group: -1, Order: i}
}

func TestClassifyHeuristics(t *testing.T) {
	hidden := func(f Field, why string) Field { f.Why = why; return f }
	seg := func(i int) Field {
		f := fld(i, "text", "", "digit")
		f.MaxLen, f.Group, f.InputMode = 1, 7, "numeric"
		return f
	}
	cases := []struct {
		name string
		scan Scan
		step string
		code string
		user int // Idx of the username field, -1 none
		pw   int
		otp  int // number of code fields
		ign  int
	}{
		{"one page", Scan{Fields: []Field{fld(0, "email", "username", "email"), fld(1, "password", "current-password", "password")}},
			StepLogin, "", 0, 1, 0, 0},
		{"username only", Scan{Fields: []Field{fld(0, "email", "username", "email")}}, StepUsername, "", 0, -1, 0, 0},
		{"password only", Scan{Fields: []Field{fld(0, "password", "current-password", "password")}}, StepPassword, "", -1, 0, 0, 0},
		{"honeypots left out", Scan{Fields: []Field{
			hidden(fld(0, "text", "username", "username_hp"), "aria_hidden"), hidden(fld(1, "email", "", "email_confirm"), "offscreen"),
			hidden(fld(2, "text", "", "login2"), "size"), hidden(fld(3, "text", "", "user"), "opacity"),
			fld(4, "email", "username", "email"), fld(5, "password", "current-password", "pw")}},
			StepLogin, "", 4, 5, 0, 4},
		{"sign-up", Scan{Fields: []Field{fld(0, "email", "email", "email"), fld(1, "password", "new-password", "pw"), fld(2, "password", "new-password", "confirm")}},
			StepNone, proto.VaultSignupForm, -1, -1, 0, 0},
		{"sign-up without autocomplete", Scan{Fields: []Field{fld(0, "email", "", "email"), fld(1, "password", "", "password"), fld(2, "password", "", "password2")}},
			StepNone, proto.VaultSignupForm, -1, -1, 0, 0},
		{"sign-up by its button", Scan{Fields: []Field{fld(0, "email", "", "email"), fld(1, "password", "", "password")},
			Buttons: []Button{{Text: "create account", Form: 0, Vis: true, Submit: true}}}, StepNone, proto.VaultSignupForm, -1, -1, 0, 0},
		{"login beside a sign-up form", Scan{Fields: []Field{
			fld(0, "email", "username", "email"), fld(1, "password", "current-password", "pw"),
			{Idx: 2, Type: "email", Hint: "email", Form: 1, Group: -1, Order: 2}, {Idx: 3, Type: "password", AC: "new-password", Form: 1, Group: -1, Order: 3}}},
			StepLogin, "", 0, 1, 0, 0},
		{"change password", Scan{Fields: []Field{fld(0, "password", "current-password", "old"), fld(1, "password", "new-password", "new")}},
			StepNone, proto.VaultSignupForm, -1, -1, 0, 0},
		{"one-time code", Scan{Fields: []Field{fld(0, "text", "one-time-code", "code")}}, StepOTP, "", -1, -1, 1, 0},
		{"named numeric code", Scan{Fields: []Field{{Idx: 0, Type: "text", Hint: "認証コード", InputMode: "numeric", MaxLen: 6, Group: -1}}},
			StepOTP, "", -1, -1, 1, 0},
		{"card security code is not a code", Scan{Fields: []Field{{Idx: 0, Type: "text", AC: "cc-csc", Hint: "security code", InputMode: "numeric", MaxLen: 4, Group: -1}}},
			StepNone, proto.VaultNoFields, -1, -1, 0, 0},
		{"segmented code", Scan{Fields: []Field{seg(0), seg(1), seg(2), seg(3), seg(4), seg(5)}}, StepOTP, "", -1, -1, 6, 0},
		{"japanese", Scan{Fields: []Field{{Idx: 0, Type: "text", Hint: "loginid", Near: "ログインid", Group: -1}, {Idx: 1, Type: "password", Hint: "pass", Order: 1, Group: -1}}},
			StepLogin, "", 0, 1, 0, 0},
		{"japanese label only", Scan{Fields: []Field{{Idx: 0, Type: "text", Hint: "", Near: "メールアドレス", Group: -1}}},
			StepUsername, "", 0, -1, 0, 0},
		{"search box is not a username", Scan{Fields: []Field{fld(0, "text", "", "search query")}}, StepNone, proto.VaultNoFields, -1, -1, 0, 0},
		{"passkey only", Scan{Buttons: []Button{{Text: "sign in with a passkey", Vis: true, Form: -1}}}, StepNone, proto.VaultPasskeyOnly, -1, -1, 0, 0},
		{"username before the password wins", Scan{Fields: []Field{fld(0, "text", "", "name"), fld(1, "text", "", "login"), fld(2, "password", "", "pw"), fld(3, "text", "", "remember")}},
			StepLogin, "", 1, 2, 0, 0},
	}
	for _, c := range cases {
		p := Classify(c.scan)
		got := func(f *Field) int {
			if f == nil {
				return -1
			}
			return f.Idx
		}
		if p.Step != c.step || p.Code != c.code || got(p.Username) != c.user || got(p.Password) != c.pw || len(p.OTP) != c.otp || p.Ignored != c.ign {
			t.Errorf("%s: step %s code %q user %d pw %d otp %d ignored %d", c.name, p.Step, p.Code, got(p.Username), got(p.Password), len(p.OTP), p.Ignored)
		}
	}
}

func TestDecideFrameRules(t *testing.T) {
	login := Plan{Step: StepLogin, Username: &Field{}, Password: &Field{}}
	sc := func(kind, origin string, p Plan) *scanned {
		return &scanned{fr: frameRef{kind: kind, origin: origin, url: origin + "/login"}, plan: p}
	}
	match := func(u string) bool { return strings.HasPrefix(u, "https://bank.example") }
	none := Plan{Step: StepNone, Code: proto.VaultNoFields}
	cases := []struct {
		name  string
		scans []*scanned
		top   bool
		want  string
		kind  string
	}{
		{"top login", []*scanned{sc(FrameTop, "https://bank.example", login)}, true, "", FrameTop},
		{"same-origin frame", []*scanned{sc(FrameTop, "https://bank.example", none), sc(FrameSameOrigin, "https://bank.example", login)}, true, "", FrameSameOrigin},
		{"matching frame, matching top", []*scanned{sc(FrameTop, "https://bank.example", none), sc(FrameCrossOrigin, "https://bank.example:8443", login)}, true, "", FrameCrossOrigin},
		{"matching frame, other top", []*scanned{sc(FrameTop, "https://evil.example", none), sc(FrameCrossOrigin, "https://bank.example", login)}, false, proto.VaultFramedLogin, ""},
		{"other frame, matching top", []*scanned{sc(FrameTop, "https://bank.example", none), sc(FrameCrossOrigin, "https://ads.example", login)}, true, proto.VaultFrameOrigin, ""},
		{"opaque frame", []*scanned{sc(FrameTop, "https://bank.example", none), sc(FrameCrossOrigin, "", login)}, true, proto.VaultFrameOrigin, ""},
		{"top login on another site", []*scanned{sc(FrameTop, "https://evil.example", login)}, false, proto.VaultOriginMismatch, ""},
		{"top first", []*scanned{sc(FrameTop, "https://bank.example", login), sc(FrameCrossOrigin, "https://ads.example", login)}, true, "", FrameTop},
		{"signup only", []*scanned{sc(FrameTop, "https://bank.example", Plan{Step: StepNone, Code: proto.VaultSignupForm})}, true, proto.VaultSignupForm, ""},
		{"nothing", []*scanned{sc(FrameTop, "https://bank.example", none)}, true, proto.VaultNoFields, ""},
	}
	for _, c := range cases {
		pick, code := decide(c.scans, match, c.top)
		kind := ""
		if pick != nil {
			kind = pick.fr.kind
		}
		if code != c.want || kind != c.kind {
			t.Errorf("%s: code %q kind %q", c.name, code, kind)
		}
	}
}

func TestWindowAdmitAndKeep(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	mk := func() *window {
		return &window{rel: vault.Release{Ref: "R", SessionID: "S"}, tabID: "T", origin: "https://a.example", opened: now,
			user: vault.Secret("u"), pw: vault.Secret("p"), totp: vault.Secret("123456"), seed: vault.Secret("seed"), steps: 1}
	}
	w := mk()
	if c := w.admit(now.Add(time.Minute), "T", "S", "r"); c != "" {
		t.Fatalf("admit: %s", c)
	}
	for name, c := range map[string]string{
		"expired":     w.admit(now.Add(WindowTTL), "T", "S", "R"),
		"other tab":   w.admit(now, "T2", "S", "R"),
		"other chat":  w.admit(now, "T", "S2", "R"),
		"other login": w.admit(now, "T", "S", "R2"),
	} {
		if c != proto.VaultWindowClosed {
			t.Errorf("%s admitted: %q", name, c)
		}
	}
	w.steps = MaxSteps
	if w.admit(now, "T", "S", "R") != proto.VaultWindowClosed {
		t.Error("past the step limit")
	}
	var nilw *window
	if nilw.admit(now, "T", "S", "R") != proto.VaultWindowClosed {
		t.Error("no window")
	}
	// The password step drops username and password; the code step drops the seed.
	w = mk()
	user, pw, seed := w.user, w.pw, w.seed
	w.keep([]string{"password"})
	if w.user != nil || w.pw != nil || string(user) != "\x00" || string(pw) != "\x00" || !w.holds() || !w.pwDone {
		t.Fatalf("after the password: %+v", w)
	}
	w.keep([]string{"otp"})
	if w.holds() || string(seed) != "\x00\x00\x00\x00" || w.steps != 3 {
		t.Fatalf("after the code: %+v", w)
	}
	if w.admit(now, "T", "S", "R") != proto.VaultWindowClosed {
		t.Fatal("a window holding nothing admits a step")
	}
	// Without a code, the password ends what is held at once.
	w = mk()
	w.totp, w.seed = nil, nil
	w.keep([]string{"username"})
	if !w.holds() || w.pwDone {
		t.Fatal("the username step must keep the password")
	}
	w.keep([]string{"password"})
	if w.holds() {
		t.Fatal("held after a complete login")
	}
}

func TestMarkerCovers(t *testing.T) {
	now := time.Now()
	m := Marker{TabID: "T", Origin: "https://a.example", FrameOrigin: "https://a.example", Until: now.Add(time.Minute)}
	if !m.Covers("T", "https://a.example/", "https://a.example:443", now) {
		t.Fatal("the bounded submission is not covered")
	}
	for name, ok := range map[string]bool{
		"other tab":    m.Covers("T2", "https://a.example", "https://a.example", now),
		"other origin": m.Covers("T", "https://b.example", "https://a.example", now),
		"other frame":  m.Covers("T", "https://a.example", "https://ads.example", now),
		"too late":     m.Covers("T", "https://a.example", "https://a.example", now.Add(time.Minute)),
		"zero marker":  Marker{}.Covers("", "", "", now),
	} {
		if ok {
			t.Errorf("%s covered", name)
		}
	}
}

func TestTOTPMatchesTheTestSite(t *testing.T) {
	at := time.Unix(1_800_000_123, 0)
	for _, seed := range []string{testsite.TOTPSeed, strings.ToLower(testsite.TOTPSeed), "otpauth://totp/x?secret=" + testsite.TOTPSeed + "&issuer=y",
		"JBSW Y3DP EHPK 3PXP"} {
		if got := string(currentTOTP([]byte(seed), at)); got != testsite.TOTP(at) {
			t.Errorf("%q: %s, want %s", seed, got, testsite.TOTP(at))
		}
	}
	// RFC 6238 appendix B, SHA-1, 8 digits, T = 59.
	seed := "otpauth://totp/x?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&digits=8"
	if got := string(currentTOTP([]byte(seed), time.Unix(59, 0))); got != "94287082" {
		t.Errorf("RFC vector: %s", got)
	}
	for _, bad := range []string{"steam://ABC", "", "!!!", "otpauth://totp/x?secret=JBSWY3DPEHPK3PXP&algorithm=MD5"} {
		if currentTOTP([]byte(bad), at) != nil {
			t.Errorf("%q computed", bad)
		}
	}
}

func TestAppendJSONString(t *testing.T) {
	for _, s := range []string{"plain", `quo"te\back`, "tab\tnl\n\x01", "日本語パスワード", "\x7f"} {
		b := appendJSONString(nil, []byte(s))
		var back string
		if err := json.Unmarshal(b, &back); err != nil || back != s {
			t.Errorf("%q: %s %v", s, b, err)
		}
	}
}

func TestCodeErrIsAFillCoder(t *testing.T) {
	if vault.FillCode(codeErr(proto.VaultSignupForm)) != proto.VaultSignupForm || vault.FillCode(errNotSet) != "" {
		t.Fatal("codes")
	}
	if strings.Contains(codeErr(proto.VaultNextStep).Error(), "password") {
		t.Fatal("error text")
	}
}
