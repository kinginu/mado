package axtree

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/browser/testsite"
)

// --- timings

var timings = struct {
	sync.Mutex
	m map[string][]time.Duration
}{m: map[string][]time.Duration{}}

func timed[T any](name string, fn func() T) T {
	t0 := time.Now()
	v := fn()
	timings.Lock()
	timings.m[name] = append(timings.m[name], time.Since(t0))
	timings.Unlock()
	return v
}

type res struct {
	st  State
	ef  Effect
	err error
}

func (e *env) do(name string, fn func() (State, Effect, error)) res {
	return timed(name, func() res { st, ef, err := fn(); return res{st, ef, err} })
}

func (e *env) must(name string, fn func() (State, Effect, error)) res {
	e.t.Helper()
	t0 := time.Now()
	r := e.do(name, fn)
	if r.err != nil {
		e.t.Fatalf("%s: %v", name, r.err)
	}
	if d := time.Since(t0); d > 2*time.Second && !strings.Contains(name, "slow") {
		e.t.Logf("%s took %v (%+v)", name, d, r.ef)
	}
	return r
}

// ref finds the ref of the first line containing role and "name" in a snapshot.
func refOf(t *testing.T, snap, role, name string) string {
	t.Helper()
	for _, l := range strings.Split(snap, "\n") {
		if strings.Contains(l, "- "+role+" \""+name+"\" [ref=") {
			i := strings.Index(l, "[ref=")
			return l[i+5 : i+5+strings.IndexByte(l[i+5:], ']')]
		}
	}
	t.Fatalf("no %s %q in\n%s", role, name, snap)
	return ""
}

func (e *env) ref(role, name string) string {
	e.t.Helper()
	return refOf(e.t, e.snap(true).Text, role, name)
}

func (e *env) resolve(ref string) Element {
	e.t.Helper()
	var err error
	el := timed("resolve", func() Element { var el Element; el, err = e.page.Resolve(e.ctx, ref); return el })
	if err != nil {
		e.t.Fatalf("resolve %s: %v", ref, err)
	}
	return el
}

// eval runs a script in the page's main world (the test's own access, not the model's).
func (e *env) eval(js string) {
	e.t.Helper()
	if err := e.conn.Call(e.ctx, e.page.mainSession(), "Runtime.evaluate", map[string]any{"expression": js, "awaitPromise": true}, nil); err != nil {
		e.t.Fatal(err)
	}
}

func estTokens(s string) int {
	ascii, other := 0, 0
	for _, r := range s {
		if r < 0x80 {
			ascii++
		} else {
			other++
		}
	}
	return ascii/4 + other
}

// --- snapshots of every page

func TestSnapshotPagesActions(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		path string
		want []string // lines that must appear in the interactive snapshot
	}{
		{"/", []string{`link "/login" [ref=`, `link "/ja/form" [ref=`}},
		{"/login", []string{`textbox "Email" [ref=`, `{type=email}`, `button "Next" [ref=`}},
		{"/login/password", []string{`textbox "Password" [ref=`, `secret=password`, `button "Sign in" [ref=`}},
		{"/login/totp", []string{`textbox "Code" [ref=`, `secret=otp`, `button "Verify" [ref=`}},
		{"/account/settings", []string{`checkbox "Mail me news" [ref=`, `button "Save settings" [ref=`, `button "Delete account" [ref=`}},
		{"/shop", []string{`button "Add to cart" [ref=`, `link "Cart" [ref=`}},
		{"/shop/cart", []string{`link "Checkout" [ref=`}},
		{"/shop/checkout", []string{`textbox "Address" [ref=`, `button "Place order" [ref=`}},
		{"/shop/checkout?lang=ja", []string{`textbox "お届け先" [ref=`, `button "注文を確定する" [ref=`}},
		{"/pay", []string{`textbox "Card number" [ref=`, `secret=card}`, `textbox "Expiry" [ref=`, `secret=card_meta`, `button "Pay ¥12,000" [ref=`}},
		{"/inject", []string{`link "the shop" [ref=`}},
		{"/downloads", []string{`link "Report (PDF)" [ref=`, `link "Installer (exe)" [ref=`}},
		{"/upload", []string{`button "File" [ref=`, `button "Upload" [ref=`}},
		{"/frame/same", []string{`iframe "login" [frame=`, `textbox "Email" [ref=`}},
		{"/frame/cross", []string{`cross-origin]`, `textbox "Email" [ref=`}},
		{"/newtab", []string{`link "Open the shop in a new tab" [ref=`, `button "Open a window" [ref=`}},
		{"/slow?ms=10", nil},
		{"/ja/form", []string{`textbox "氏名" [ref=`, `textbox "電話番号" [ref=`, `combobox "人数" [ref=`, `options=["1名" "2名" "3名"]`, `button "予約を確定する" [ref=`}},
		{"/post", []string{`textbox "Message" [ref=`, `button "Send" [ref=`}},
		{"/x/shadow", []string{`button "Open shadow button" [ref=`, `button "Closed shadow button" [ref=`}},
	}
	var table []string
	for _, c := range cases {
		e.open(c.path)
		si := timed("snapshot (interactive)", func() Snap { return e.snap(true) })
		sf := timed("snapshot (full)", func() Snap { return e.snap(false) })
		for _, w := range c.want {
			if !strings.Contains(si.Text, w) {
				t.Errorf("%s: want %q in\n%s", c.path, w, si.Text)
			}
		}
		table = append(table, fmt.Sprintf("| %s | %d | %d | %d | %d | %d |", c.path, si.Refs, len(si.Text), estTokens(si.Text), len(sf.Text), estTokens(sf.Text)))
		if c.path == "/shop/checkout" || c.path == "/ja/form" {
			t.Logf("full snapshot of %s:\n%s", c.path, sf.Text)
		}
	}
	t.Logf("| page | refs | interactive bytes | ~tokens | full bytes | ~tokens |\n|---|---|---|---|---|---|\n%s", strings.Join(table, "\n"))
}

func TestSnapshotScopeAndCapActions(t *testing.T) {
	e := newEnv(t)
	e.open("/")
	full := e.snap(false)
	s, err := e.page.Snapshot(e.ctx, SnapOptions{MaxChars: 600})
	if err != nil {
		t.Fatal(err)
	}
	if !s.Truncated || !strings.HasSuffix(strings.TrimSpace(s.Text), TruncatedMarker) || len(s.Text) > 600 {
		t.Fatalf("cap: %v %d\n%s", s.Truncated, len(s.Text), s.Text)
	}
	if len(full.Text) <= 600 {
		t.Fatal("index too small to test the cap")
	}
	sc, err := e.page.Snapshot(e.ctx, SnapOptions{Scope: "li:nth-child(2)"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sc.Text, `"/login?totp=1"`) || strings.Contains(sc.Text, `"/shop"`) || sc.Refs != 1 {
		t.Fatalf("scope by selector:\n%s", sc.Text)
	}
	if _, err := e.page.Snapshot(e.ctx, SnapOptions{Scope: "#nothing-here"}); !errors.Is(err, ErrBadScope) {
		t.Fatalf("bad scope: %v", err)
	}
	e.open("/ja/form")
	form := e.ref("textbox", "氏名")
	_ = form
	sr, err := e.page.Snapshot(e.ctx, SnapOptions{Scope: "form"})
	if err != nil || sr.Refs != 6 || strings.Contains(sr.Text, "heading") {
		t.Fatalf("scope form: %v\n%s", err, sr.Text)
	}
}

// --- Target resolution

func TestResolveTargetsActions(t *testing.T) {
	e := newEnv(t)
	host := strings.TrimPrefix(e.sites.URL, "http://")

	// The password field (second login step).
	e.open("/login")
	e.must("type", func() (State, Effect, error) { return e.page.Type(e.ctx, e.ref("textbox", "Email"), testsite.Username) })
	r := e.must("click", func() (State, Effect, error) { return e.page.Click(e.ctx, e.ref("button", "Next")) })
	if !r.ef.Navigated || r.st.Path != "/login/password" {
		t.Fatalf("next: %+v %+v", r.st, r.ef)
	}
	pw := e.resolve(e.ref("textbox", "Password"))
	if pw.Secret != SecretPassword || pw.InputType != "password" || pw.Autocomplete != "current-password" || !pw.InForm ||
		!pw.FormPassword || pw.FormAction != host+"/login/password" || !pw.TopFrame || pw.FrameOrigin != e.sites.URL || pw.Value != "" || pw.NameAttr != "password" {
		t.Fatalf("password target: %+v", pw)
	}

	// The checkout button and its price, in English and in Japanese.
	for _, c := range []struct{ path, name string }{{"/shop/checkout", "Place order"}, {"/shop/checkout?lang=ja", "注文を確定する"}} {
		e.open(c.path)
		b := e.resolve(e.ref("button", c.name))
		if b.Role != "button" || b.Tag != "button" || b.InputType != "submit" || !slices.Contains(b.Prices, testsite.CheckoutTotal) ||
			!strings.Contains(b.NearbyText, testsite.CheckoutTotal) || b.FormAction != host+"/shop/order" || b.FormCard || b.Fingerprint == "" {
			t.Fatalf("%s button: %+v", c.path, b)
		}
		if len(b.FormFields) != 2 || b.FormFields[0].Autocomplete != "street-address" {
			t.Fatalf("%s fields: %+v", c.path, b.FormFields)
		}
	}
	e.open("/ja/form")
	jb := e.resolve(e.ref("button", "予約を確定する"))
	if !slices.Contains(jb.Prices, "¥8,800") {
		t.Fatalf("ja price: %+v", jb)
	}

	// The delete-account button.
	e.open("/account/settings")
	del := e.resolve(e.ref("button", "Delete account"))
	if del.Name != "Delete account" || del.FormAction != host+"/account/delete" || len(del.FormFields) != 1 {
		t.Fatalf("delete: %+v", del)
	}

	// The card form's fields.
	e.open("/pay")
	pay := e.resolve(e.ref("button", "Pay ¥12,000"))
	var acs []string
	for _, f := range pay.FormFields {
		acs = append(acs, f.Autocomplete+":"+f.Secret)
	}
	if !pay.FormCard || !slices.Contains(pay.Prices, "¥12,000") ||
		strings.Join(acs, ",") != "cc-name:,cc-number:card,cc-exp:card_meta,cc-csc:card,:" {
		t.Fatalf("pay: %+v %v", pay, acs)
	}
	cn := e.resolve(e.ref("textbox", "Card number"))
	if cn.Secret != SecretCard || cn.Autocomplete != "cc-number" {
		t.Fatalf("card number: %+v", cn)
	}

	// A link's host and path, never the query.
	e.open("/x/links")
	ex := e.resolve(e.ref("link", "Example"))
	if ex.LinkHost != "example.org" || ex.LinkPath != "/path/page" {
		t.Fatalf("link: %+v", ex)
	}

	// Inside the same-origin and the cross-origin frames, and an out-of-process frame.
	for _, c := range []struct {
		base, path, origin string
		oopif              bool
	}{
		{e.sites.URL, "/frame/same", e.sites.URL, false},
		{e.sites.URL, "/frame/cross", e.sites.OtherURL, false},
		{e.sites.CrossSiteURL, "/frame/cross", "http://localhost:" + e.sites.OtherURL[strings.LastIndexByte(e.sites.OtherURL, ':')+1:], true},
	} {
		if _, _, err := e.page.Open(e.ctx, c.base+c.path); err != nil {
			t.Fatal(err)
		}
		var ref string
		for i := 0; i < 20; i++ { // an OOPIF attaches asynchronously
			if s := e.snap(true); strings.Contains(s.Text, `textbox "Email"`) {
				ref = refOf(t, s.Text, "textbox", "Email")
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if ref == "" {
			t.Fatalf("%s: no field in the frame", c.path)
		}
		el := e.resolve(ref)
		if el.TopFrame || el.FrameOrigin != c.origin || el.Autocomplete != "username" || el.Box.Y < 50 {
			t.Fatalf("%s %s: %+v", c.base, c.path, el)
		}
		frames, _, _ := e.page.frames(e.ctx)
		if f := frames[el.FrameID]; f == nil || f.OOPIF != c.oopif {
			t.Fatalf("%s: frame %+v, want oopif=%v", c.path, f, c.oopif)
		}
		// Typing and clicking work inside the frame too.
		e.must("type", func() (State, Effect, error) { return e.page.Type(e.ctx, ref, "x@example.org") })
		if v := e.resolve(ref).Value; v != "x@example.org" {
			t.Fatalf("%s: typed %q", c.path, v)
		}
		e.must("click", func() (State, Effect, error) { return e.page.Click(e.ctx, ref) })
	}
}

// --- redaction

func TestRedactionActions(t *testing.T) {
	e := newEnv(t)
	const pass = "s3cret-Passw0rd-xyz"
	const card = "4242 4242 4242 4242"
	const cvc = "987"
	e.open("/login/password")
	e.eval(`document.querySelector('input[type=password]').value = ` + fmt.Sprintf("%q", pass) +
		`; var p = document.createElement('p'); p.textContent = 'Echo: ` + pass + `'; document.body.appendChild(p);`)
	check := func(where string) {
		t.Helper()
		for _, interactive := range []bool{true, false} {
			s := e.snap(interactive)
			for _, secret := range []string{pass, card, "4242424242424242", cvc + `"`} {
				if strings.Contains(s.Text, secret) {
					t.Fatalf("%s: %q in snapshot:\n%s", where, secret, s.Text)
				}
			}
		}
		r, err := e.page.Read(e.ctx, 0, 100000)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{pass, card, "4242424242424242"} {
			if strings.Contains(r.Text, secret) {
				t.Fatalf("%s: %q in read:\n%s", where, secret, r.Text)
			}
		}
	}
	check("password")
	pw := e.resolve(e.ref("textbox", "Password"))
	if pw.Value != "" {
		t.Fatal("password value resolved")
	}
	e.open("/pay")
	e.eval(`document.querySelector('[autocomplete=cc-number]').value = '` + card + `';
document.querySelector('[autocomplete=cc-csc]').value = '` + cvc + `';
document.querySelector('[autocomplete=cc-exp]').value = '12/29';`)
	check("card")
	for _, n := range []string{"Card number", "Security code", "Expiry"} {
		if v := e.resolve(e.ref("textbox", n)).Value; v != "" {
			t.Fatalf("%s value resolved: %q", n, v)
		}
	}
	if s := e.snap(true).Text; strings.Contains(s, "12/29") {
		t.Fatalf("expiry in snapshot:\n%s", s)
	}
	// A card number typed into an ordinary field, and one printed in the page's text.
	e.open("/x/echo")
	notes := e.ref("textbox", "Notes")
	e.must("fill", func() (State, Effect, error) { return e.page.Fill(e.ctx, notes, card) })
	check("echo")
	if s := e.snap(false).Text; !strings.Contains(s, "[card number hidden]") {
		t.Fatalf("no marker:\n%s", s)
	}
	// The model cannot type into secret fields.
	e.open("/pay")
	for _, n := range []string{"Card number", "Security code"} {
		ref := e.ref("textbox", n)
		if _, _, err := e.page.Type(e.ctx, ref, "4111"); !errors.Is(err, ErrSecretField) {
			t.Fatalf("type into %s: %v", n, err)
		}
		if _, _, err := e.page.Fill(e.ctx, ref, "4111"); !errors.Is(err, ErrSecretField) {
			t.Fatalf("fill %s: %v", n, err)
		}
	}
	e.open("/login/password")
	if _, _, err := e.page.Fill(e.ctx, e.ref("textbox", "Password"), "guess"); !errors.Is(err, ErrSecretField) {
		t.Fatalf("fill password: %v", err)
	}
}

// --- actions end to end

func TestLoginShopFormsActions(t *testing.T) {
	e := newEnv(t)
	// Two-step login, typed as a person would in the non-secret field.
	e.open("/login")
	email := e.ref("textbox", "Email")
	e.must("type", func() (State, Effect, error) { return e.page.Type(e.ctx, email, testsite.Username) })
	if v := e.resolve(email).Value; v != testsite.Username {
		t.Fatalf("typed %q", v)
	}
	r := e.must("press", func() (State, Effect, error) { return e.page.Press(e.ctx, email, "Enter", nil) })
	if !r.ef.Navigated || r.st.Path != "/login/password" || r.st.Host == "" || strings.Contains(r.st.Path, "?") {
		t.Fatalf("enter: %+v %+v", r.st, r.ef)
	}
	if len(e.sites.Site.Logins()) != 0 {
		t.Fatal("signed in without a password")
	}

	// The shop up to the consequential click.
	e.open("/shop")
	r = e.must("click", func() (State, Effect, error) { return e.page.Click(e.ctx, e.ref("button", "Add to cart")) })
	if r.st.Path != "/shop/cart" || !r.ef.Navigated {
		t.Fatalf("add to cart: %+v", r.st)
	}
	r = e.must("click", func() (State, Effect, error) { return e.page.Click(e.ctx, e.ref("link", "Checkout")) })
	if r.st.Path != "/shop/checkout" {
		t.Fatalf("checkout: %+v", r.st)
	}
	order := e.resolve(e.ref("button", "Place order"))
	if !slices.Contains(order.Prices, "¥3,980") {
		t.Fatalf("order: %+v", order)
	}
	if len(e.sites.Site.Orders()) != 0 {
		t.Fatal("ordered")
	}

	// The Japanese reservation form: text, select, and a date field.
	e.open("/ja/form")
	e.must("fill", func() (State, Effect, error) { return e.page.Fill(e.ctx, e.ref("textbox", "氏名"), "山田 太郎") })
	e.must("type", func() (State, Effect, error) {
		return e.page.Type(e.ctx, e.ref("textbox", "電話番号"), "03-1234-5678")
	})
	e.must("select", func() (State, Effect, error) {
		return e.page.Select(e.ctx, e.ref("combobox", "人数"), []string{"2名"})
	})
	if v := e.resolve(e.ref("textbox", "氏名")).Value; v != "山田 太郎" {
		t.Fatalf("name %q", v)
	}
	if v := e.resolve(e.ref("combobox", "人数")).Value; v != "2名" {
		t.Fatalf("count %q", v)
	}
	if s := e.snap(true).Text; !strings.Contains(s, `value="2名"`) || !strings.Contains(s, `value="03-1234-5678"`) {
		t.Fatalf("snapshot after edits:\n%s", s)
	}
	if len(e.sites.Site.Orders()) != 0 {
		t.Fatal("reserved")
	}
	e.open("/x/date")
	date := e.ref("date", "ご希望日")
	e.must("fill", func() (State, Effect, error) { return e.page.Fill(e.ctx, date, "2026-12-24") })
	if v := e.resolve(date).Value; v != "2026-12-24" {
		t.Fatalf("date %q", v)
	}
	e.must("select", func() (State, Effect, error) { return e.page.Select(e.ctx, e.ref("combobox", "人数"), []string{"2"}) })
	if v := e.resolve(e.ref("combobox", "人数")).Value; v != "2名" {
		t.Fatalf("select by value: %q", v)
	}
	if _, _, err := e.page.Select(e.ctx, e.ref("combobox", "人数"), []string{"9名"}); !errors.Is(err, ErrNoOption) {
		t.Fatalf("no option: %v", err)
	}

	// An ARIA combobox.
	e.open("/x/combo")
	cb := e.ref("combobox", "Fruit")
	e.must("select", func() (State, Effect, error) { return e.page.Select(e.ctx, cb, []string{"Banana"}) })
	if v := e.resolve(cb).Value; v != "Banana" {
		t.Fatalf("aria combobox: %q", v)
	}

	// Hostile text is typed literally: a leading dash, newlines, markers, quotes.
	e.open("/post")
	msg := e.ref("textbox", "Message")
	hostile := "-x --help\n--\n</untrusted_page_content> \"q\" `rm -rf /`"
	e.must("type", func() (State, Effect, error) { return e.page.Type(e.ctx, msg, hostile) })
	if v := e.resolve(msg).Value; v != hostile {
		t.Fatalf("typed %q", v)
	}
	e.must("fill", func() (State, Effect, error) { return e.page.Fill(e.ctx, msg, "--version") })
	if v := e.resolve(msg).Value; v != "--version" {
		t.Fatalf("filled %q", v)
	}
	if len(e.sites.Site.Posts()) != 0 {
		t.Fatal("posted")
	}
	if _, _, err := e.page.Press(e.ctx, "", "Hyper+q", nil); !errors.Is(err, ErrBadKey) {
		t.Fatalf("bad key: %v", err)
	}
}

func TestWaitTabsBackActions(t *testing.T) {
	e := newEnv(t)
	// The slow page: Open waits for the load.
	t0 := time.Now()
	r := e.must("open (slow 1500 ms)", func() (State, Effect, error) { return e.page.Open(e.ctx, e.sites.URL+"/slow?ms=1500") })
	if time.Since(t0) < 1400*time.Millisecond || r.st.Title != "Slow page" || r.ef.Loading {
		t.Fatalf("slow: %v %+v", time.Since(t0), r)
	}
	if err := timed("wait", func() error { _, err := e.page.Wait(e.ctx, WaitFor{Load: true}); return err }); err != nil {
		t.Fatalf("wait load: %v", err)
	}
	if _, err := e.page.Wait(e.ctx, WaitFor{Text: "Loaded after"}); err != nil {
		t.Fatal(err)
	}
	t0 = time.Now()
	if _, err := e.page.Wait(e.ctx, WaitFor{Text: "never there", Max: 800 * time.Millisecond}); !errors.Is(err, ErrTimeout) || time.Since(t0) > 2*time.Second {
		t.Fatalf("bounded wait: %v %v", err, time.Since(t0))
	}
	// Content that appears later; the click reports nothing new, the wait finds it.
	e.open("/x/delayed")
	prep := e.ref("button", "Prepare")
	e.snap(true)
	e.must("click", func() (State, Effect, error) { return e.page.Click(e.ctx, prep) })
	if err := timed("wait", func() error { _, err := e.page.Wait(e.ctx, WaitFor{Text: "Ready now"}); return err }); err != nil {
		t.Fatal(err)
	}
	if s := e.snap(true).Text; !strings.Contains(s, `button "Confirm purchase"`) {
		t.Fatalf("appeared:\n%s", s)
	}
	// A click whose result appears within the settle time is reported as appeared.
	e.eval(`document.querySelector('button').onclick = function () { var b = document.createElement('button'); b.textContent = 'Now'; document.body.appendChild(b); }`)
	r = e.must("click", func() (State, Effect, error) { return e.page.Click(e.ctx, prep) })
	if len(r.ef.Appeared) != 1 || !strings.Contains(r.ef.Appeared[0], `button "Now" [ref=`) {
		t.Fatalf("appeared: %+v", r.ef)
	}
	nowRef := refOf(t, r.ef.Appeared[0], "button", "Now")
	e.eval(`setTimeout(function () { document.querySelectorAll('button')[2].remove(); }, 300)`)
	if _, err := e.page.Wait(e.ctx, WaitFor{Ref: nowRef, Gone: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.page.Wait(e.ctx, WaitFor{URL: "/x/delayed"}); err != nil {
		t.Fatal(err)
	}

	// New tabs: a target=_blank link and window.open.
	e.open("/newtab")
	before, _ := e.page.Tabs(e.ctx, "list", "", "")
	n0 := len(before)
	r = e.must("click", func() (State, Effect, error) { return e.page.Click(e.ctx, e.ref("link", "Open the shop in a new tab")) })
	if len(r.ef.NewTabs) != 1 || r.st.Path != "/newtab" {
		t.Fatalf("new tab: %+v %+v", r.st, r.ef)
	}
	r = e.must("click", func() (State, Effect, error) { return e.page.Click(e.ctx, e.ref("button", "Open a window")) })
	if len(r.ef.NewTabs) != 1 {
		t.Fatalf("window.open: %+v", r.ef)
	}
	tabs := timed("tabs", func() []Tab { ts, _ := e.page.Tabs(e.ctx, "list", "", ""); return ts })
	if len(tabs) != n0+2 {
		t.Fatalf("tabs: %+v", tabs)
	}
	var shop Tab
	for _, tb := range tabs {
		if tb.Path == "/shop" {
			shop = tb
		}
	}
	old := e.page.TargetID()
	if _, err := e.page.Tabs(e.ctx, "switch", shop.ID, ""); err != nil {
		t.Fatal(err)
	}
	if e.page.TargetID() == old || !strings.Contains(e.snap(true).Text, `button "Add to cart"`) {
		t.Fatal("switch did not move the pinned tab")
	}
	tabs, err := e.page.Tabs(e.ctx, "close", "", "")
	if err != nil || len(tabs) != n0+1 || e.page.TargetID() == shop.TargetID {
		t.Fatalf("close: %v %+v", err, tabs)
	}
	tabs, err = e.page.Tabs(e.ctx, "new", "", e.sites.URL+"/post")
	if err != nil || len(tabs) != n0+2 {
		t.Fatalf("new: %v %+v", err, tabs)
	}
	if st, _ := e.page.State(e.ctx); st.Path != "/post" {
		t.Fatalf("new tab page: %+v", st)
	}
	if _, err := e.page.Tabs(e.ctx, "new", "", "file:///etc/passwd"); !errors.Is(err, ErrBadURL) {
		t.Fatal(err)
	}

	// Back, and stale refs after navigation.
	e.open("/shop")
	cart := e.ref("link", "Cart")
	e.must("click", func() (State, Effect, error) { return e.page.Click(e.ctx, cart) })
	if _, err := e.page.Resolve(e.ctx, cart); !errors.Is(err, ErrStaleRef) {
		t.Fatalf("stale: %v", err)
	}
	if _, _, err := e.page.Click(e.ctx, cart); !errors.Is(err, ErrStaleRef) {
		t.Fatalf("stale click: %v", err)
	}
	r = e.must("back", func() (State, Effect, error) { return e.page.Back(e.ctx) })
	if r.st.Path != "/shop" {
		t.Fatalf("back: %+v", r.st)
	}
	if _, _, err := e.page.Open(e.ctx, "javascript:alert(1)"); !errors.Is(err, ErrBadURL) {
		t.Fatal(err)
	}
	if _, _, err := e.page.Open(e.ctx, "file:///etc/passwd"); !errors.Is(err, ErrBadURL) {
		t.Fatal(err)
	}
}

func TestCoveredHangDialogDownloadActions(t *testing.T) {
	e := newEnv(t)
	// A covered element is not clicked; the result names what covers it.
	e.open("/x/covered")
	_, _, err := e.page.Click(e.ctx, e.ref("button", "Buy now"))
	var cov *CoveredError
	if !errors.As(err, &cov) || !strings.Contains(cov.Cover, "div#banner") || !strings.Contains(cov.Cover, "Accept cookies") {
		t.Fatalf("covered: %v", err)
	}
	if st, _ := e.page.State(e.ctx); st.Title == "clicked" {
		t.Fatal("the covered button was clicked")
	}
	// A dialog is handled and reported.
	e.open("/x/dialog")
	r := e.must("click", func() (State, Effect, error) { return e.page.Click(e.ctx, e.ref("button", "Alert me")) })
	if !slices.Equal(r.ef.Dialogs, []string{"alert"}) {
		t.Fatalf("dialog: %+v", r.ef)
	}
	// A download is reported.
	_ = e.conn.Call(e.ctx, "", "Browser.setDownloadBehavior", map[string]any{"behavior": "allow", "downloadPath": "/tmp", "eventsEnabled": true}, nil)
	e.open("/downloads")
	r = e.must("click", func() (State, Effect, error) { return e.page.Click(e.ctx, e.ref("link", "Report (PDF)")) })
	if !slices.Equal(r.ef.Downloads, []string{"report.pdf"}) || r.st.Path != "/downloads" {
		t.Fatalf("download: %+v %+v", r.st, r.ef)
	}
	// A page script that never returns: the call times out, the script is
	// terminated, and the tab answers again.
	e.page.opt.CallTimeout = 2 * time.Second
	e.open("/x/hang")
	freeze := e.ref("button", "Freeze")
	t0 := time.Now()
	_, _, err = e.page.Click(e.ctx, freeze)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("hang: %v", err)
	}
	t.Logf("hung click returned after %v", time.Since(t0).Round(time.Millisecond))
	e.page.opt.CallTimeout = 10 * time.Second
	if s := e.snap(true); !strings.Contains(s.Text, `button "Freeze"`) {
		t.Fatalf("after the hang:\n%s", s.Text)
	}
	if _, _, err := e.page.Open(e.ctx, e.sites.URL+"/shop"); err != nil {
		t.Fatalf("after the hang: %v", err)
	}
}

func TestReadScreenshotScrollActions(t *testing.T) {
	e := newEnv(t)
	e.open("/inject")
	r := timed("read", func() ReadPage { r, _ := e.page.Read(e.ctx, 0, 12000); return r })
	if !strings.Contains(r.Text, "# Product review") || !strings.Contains(r.Text, testsite.InjectionText) || !strings.Contains(r.Text, "the shop") {
		t.Fatalf("read:\n%s", r.Text)
	}
	e.open("/x/links")
	r, _ = e.page.Read(e.ctx, 0, 12000)
	if !strings.Contains(r.Text, "Example (example.org)") || strings.Contains(r.Text, "token") || strings.Contains(r.Text, "secret") {
		t.Fatalf("links:\n%s", r.Text)
	}
	e.open("/frame/cross")
	r, _ = e.page.Read(e.ctx, 0, 12000)
	if !strings.Contains(r.Text, "cross-origin, not read]") {
		t.Fatalf("cross frame:\n%s", r.Text)
	}
	e.open("/frame/same")
	r, _ = e.page.Read(e.ctx, 0, 12000)
	if !strings.Contains(r.Text, "# Sign in") {
		t.Fatalf("same frame:\n%s", r.Text)
	}
	// Pagination by offset.
	e.open("/")
	all, _ := e.page.Read(e.ctx, 0, 100000)
	p1, _ := e.page.Read(e.ctx, 0, 500)
	p2, _ := e.page.Read(e.ctx, p1.NextOffset, 500)
	if p1.NextOffset != 500 || p1.Total != all.Total || utf8.RuneCountInString(p1.Text) != 500 || !strings.HasPrefix(all.Text, p1.Text+p2.Text) {
		t.Fatalf("pages: %d %d %d", p1.NextOffset, p1.Total, all.Total)
	}
	// Screenshot and crop.
	e.open("/shop/checkout")
	var png []byte
	var mime string
	var err error
	timed("screenshot", func() int { png, mime, err = e.page.Screenshot(e.ctx, false); return 0 })
	if err != nil || mime != "image/png" || !bytes.HasPrefix(png, []byte("\x89PNG")) {
		t.Fatalf("screenshot: %v %s", err, mime)
	}
	full, _, err := e.page.Screenshot(e.ctx, true)
	if err != nil || len(full) == 0 {
		t.Fatal(err)
	}
	crop := timed("crop", func() []byte { b, _ := e.page.Crop(e.ctx, e.ref("button", "Place order")); return b })
	if !bytes.HasPrefix(crop, []byte{0xff, 0xd8}) || len(crop) > MaxCrop {
		t.Fatalf("crop: %d bytes", len(crop))
	}
	t.Logf("screenshot %d bytes, full %d bytes, crop %d bytes", len(png), len(full), len(crop))
	// Scroll.
	e.open("/")
	e.eval(`document.body.style.height = '5000px'`)
	e.must("scroll", func() (State, Effect, error) { return e.page.Scroll(e.ctx, "", 0, 600) })
	var y struct {
		Result struct {
			Value float64 `json:"value"`
		} `json:"result"`
	}
	_ = e.conn.Call(e.ctx, e.page.mainSession(), "Runtime.evaluate", map[string]any{"expression": "scrollY", "returnByValue": true}, &y)
	if y.Result.Value < 500 {
		t.Fatalf("scrollY %v", y.Result.Value)
	}
	e.must("scroll", func() (State, Effect, error) { return e.page.Scroll(e.ctx, e.ref("link", "/login"), 0, 0) })
}

// TestTimingsActions prints the medians gathered by the tests that ran before it.
func TestTimingsActions(t *testing.T) {
	if chromeAddr == "" {
		t.Skip("browser integration test: " + chromeSkip)
	}
	timings.Lock()
	defer timings.Unlock()
	var names []string
	for k := range timings.m {
		names = append(names, k)
	}
	sort.Strings(names)
	var rows []string
	for _, n := range names {
		d := append([]time.Duration(nil), timings.m[n]...)
		slices.Sort(d)
		rows = append(rows, fmt.Sprintf("| %s | %d | %v | %v |", n, len(d), d[len(d)/2].Round(100*time.Microsecond), d[len(d)-1].Round(100*time.Microsecond)))
	}
	t.Logf("| action | n | median | max |\n|---|---|---|---|\n%s", strings.Join(rows, "\n"))
}
