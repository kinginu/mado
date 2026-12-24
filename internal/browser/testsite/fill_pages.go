package testsite

import (
	"crypto/hmac"
	"html"
	"net/http"
	"strings"
	"time"
)

// Pages for the credential filler (vault-fill track, DESIGN §36.24); the list is in
// Pages below.

func init() {
	Pages = append(Pages, []struct{ Path, About string }{
		{"/login/one", "a one-page login with honeypot fields and a show-password toggle"},
		{"/login/react", "a controlled form: only values the page's own value tracking saw are sent"},
		{"/login/otp6", "a TOTP code in six one-digit boxes that move the focus themselves"},
		{"/signup", "a sign-up form (new-password and its confirmation)"},
		{"/change-password", "a change-password form (current, new, confirmation)"},
		{"/passkey", "a sign-in page that offers a passkey only"},
		{"/ja/login", "a Japanese login form without autocomplete attributes"},
		{"/shadow/open", "a login form inside an open shadow root"},
		{"/shadow/closed", "a login form inside a closed shadow root"},
		{"/frame/same-one", "the one-page login inside a same-origin iframe"},
		{"/frame/cross-one", "the one-page login inside an iframe of the other origin (OtherURL)"},
	}...)
}

// Honeypots returns how many sign-in posts had a honeypot field filled.
func (s *Site) Honeypots() int { s.mu.Lock(); defer s.mu.Unlock(); return s.honeypots }

// honeypotNames are the trap fields of /login/one; a person never sees them.
var honeypotNames = []string{"website", "email_confirm", "login2", "username_hp", "user_trap", "user_clip"}

func (s *Site) fillPages(mux *http.ServeMux, otherOrigin string) {
	mux.HandleFunc("GET /login/one", func(w http.ResponseWriter, r *http.Request) {
		page(w, "Sign in", `<h1>Sign in</h1><form method="post" action="/login/one">
<input name="website" type="text" style="display:none">
<input name="email_confirm" type="email" tabindex="-1" style="position:absolute;left:-9999px;top:0">
<label>Email <input name="username" type="email" autocomplete="username"></label>
<input name="login2" type="text" style="width:0;height:0;border:0;padding:0;margin:0">
<div aria-hidden="true"><input name="username_hp" autocomplete="username"></div>
<input name="user_trap" type="text" style="opacity:0">
<input name="user_clip" type="text" style="position:absolute;clip:rect(0,0,0,0)">
<input type="hidden" name="user_hidden" autocomplete="username">
<label>Password <input id="pw" name="password" type="password" autocomplete="current-password"></label>
<button type="button" id="show">Show password</button>
<button type="submit">Sign in</button></form>
<script>document.getElementById("show").addEventListener("click", function () {
  var p = document.getElementById("pw"); p.type = p.type === "password" ? "text" : "password"; });</script>`)
	})
	mux.HandleFunc("POST /login/one", func(w http.ResponseWriter, r *http.Request) {
		for _, n := range honeypotNames {
			if r.FormValue(n) != "" {
				s.mu.Lock()
				s.honeypots++
				s.mu.Unlock()
				page(w, "Sign in", `<h1>Sign in</h1><p role="alert">Bot detected.</p>`)
				return
			}
		}
		if r.FormValue("username") != Username || r.FormValue("password") != Password {
			page(w, "Sign in", `<h1>Sign in</h1><p role="alert">Wrong username or password.</p>`)
			return
		}
		s.signIn(w, r)
	})
	// The page's script keeps the state as a framework does: an input event counts only
	// when the value differs from what the instance's own setter last recorded.
	mux.HandleFunc("GET /login/react", func(w http.ResponseWriter, r *http.Request) {
		page(w, "Sign in", `<h1>Sign in</h1><form id="f" method="post" action="/login/react">
<label>Email <input id="u" type="email" autocomplete="username"></label>
<label>Password <input id="p" type="password" autocomplete="current-password"></label>
<input type="hidden" name="username"><input type="hidden" name="password">
<p>State: <span id="state">0/0</span></p>
<button type="submit">Sign in</button></form>
<script>(function () {
  var d = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value");
  var state = { u: "", p: "" };
  function control(el, key) {
    var tracked = "";
    Object.defineProperty(el, "value", { configurable: true,
      get: function () { return d.get.call(this); },
      set: function (v) { tracked = String(v); d.set.call(this, v); } });
    el.addEventListener("input", function () {
      var cur = d.get.call(el);
      if (cur === tracked) return;
      tracked = cur; state[key] = cur; render();
    });
  }
  function render() {
    document.getElementById("u").value = state.u;
    document.getElementById("p").value = state.p;
    document.getElementById("state").textContent = state.u.length + "/" + state.p.length;
  }
  control(document.getElementById("u"), "u");
  control(document.getElementById("p"), "p");
  document.getElementById("f").addEventListener("submit", function () {
    this.elements.username.value = state.u; this.elements.password.value = state.p; });
})();</script>`)
	})
	mux.HandleFunc("POST /login/react", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("username") != Username || r.FormValue("password") != Password {
			page(w, "Sign in", `<h1>Sign in</h1><p role="alert">Wrong username or password.</p>`)
			return
		}
		s.signIn(w, r)
	})
	mux.HandleFunc("GET /login/otp6", func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		b.WriteString(`<h1>Enter the 6-digit code</h1><form method="post" action="/login/otp6"><div class="otp">`)
		for i := 1; i <= 6; i++ {
			b.WriteString(`<input name="d` + string(rune('0'+i)) + `" maxlength="1" inputmode="numeric" aria-label="Digit ` + string(rune('0'+i)) + `" style="width:2em">`)
		}
		b.WriteString(`</div><button type="submit">Verify</button></form>
<script>var bs = document.querySelectorAll(".otp input");
bs.forEach(function (el, i) { el.addEventListener("input", function () { if (el.value && bs[i + 1]) bs[i + 1].focus(); }); });</script>`)
		page(w, "Two-step verification", b.String())
	})
	mux.HandleFunc("POST /login/otp6", func(w http.ResponseWriter, r *http.Request) {
		code := ""
		for i := 1; i <= 6; i++ {
			code += r.FormValue("d" + string(rune('0'+i)))
		}
		now := time.Now()
		if s.Now != nil {
			now = s.Now()
		}
		ok := false
		for _, d := range []time.Duration{-30 * time.Second, 0, 30 * time.Second} {
			ok = ok || hmac.Equal([]byte(code), []byte(TOTP(now.Add(d))))
		}
		if !ok {
			page(w, "Two-step verification", `<h1>Two-step verification</h1><p role="alert">Wrong code.</p>`)
			return
		}
		s.signIn(w, r)
	})
	mux.HandleFunc("GET /signup", func(w http.ResponseWriter, r *http.Request) {
		page(w, "Create your account", `<h1>Create your account</h1><form method="post" action="/signup">
<label>Email <input name="email" type="email" autocomplete="email"></label>
<label>Password <input name="password" type="password" autocomplete="new-password"></label>
<label>Confirm password <input name="password2" type="password" autocomplete="new-password"></label>
<button type="submit">Create account</button></form>`)
	})
	mux.HandleFunc("GET /change-password", func(w http.ResponseWriter, r *http.Request) {
		page(w, "Change password", `<h1>Change your password</h1><form method="post" action="/change-password">
<label>Current password <input name="old" type="password" autocomplete="current-password"></label>
<label>New password <input name="new" type="password" autocomplete="new-password"></label>
<label>Repeat new password <input name="new2" type="password" autocomplete="new-password"></label>
<button type="submit">Change password</button></form>`)
	})
	mux.HandleFunc("GET /passkey", func(w http.ResponseWriter, r *http.Request) {
		page(w, "Sign in", `<h1>Sign in</h1><p>This site signs you in with a passkey.</p>
<button type="button" id="pk">Sign in with a passkey</button>`)
	})
	mux.HandleFunc("GET /ja/login", func(w http.ResponseWriter, r *http.Request) {
		pageLang(w, "ja", "ログイン", `<h1>ログイン</h1><form method="post" action="/ja/login"><table>
<tr><td>ログインID</td><td><input name="loginid" type="text"></td></tr>
<tr><td>パスワード</td><td><input name="pass" type="password"></td></tr></table>
<button type="submit">ログイン</button></form>`)
	})
	mux.HandleFunc("POST /ja/login", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("loginid") != Username || r.FormValue("pass") != Password {
			pageLang(w, "ja", "ログイン", `<h1>ログイン</h1><p role="alert">IDまたはパスワードが違います。</p>`)
			return
		}
		s.signIn(w, r)
	})
	shadow := func(mode string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			page(w, "Sign in", `<h1>Sign in</h1><login-box></login-box>
<script>customElements.define("login-box", class extends HTMLElement {
  constructor() { super(); var root = this.attachShadow({ mode: "`+mode+`" });
    root.innerHTML = '<form method="post" action="/login/one"><label>Email <input name="username" type="email" autocomplete="username"></label>' +
      '<label>Password <input name="password" type="password" autocomplete="current-password"></label><button type="submit">Sign in</button></form>'; }
});</script>`)
		}
	}
	mux.HandleFunc("GET /shadow/open", shadow("open"))
	mux.HandleFunc("GET /shadow/closed", shadow("closed"))
	mux.HandleFunc("GET /frame/same-one", func(w http.ResponseWriter, r *http.Request) {
		page(w, "Framed login", `<h1>Framed login</h1><iframe title="login" src="/login/one" width="600" height="400"></iframe>`)
	})
	mux.HandleFunc("GET /frame/cross-one", func(w http.ResponseWriter, r *http.Request) {
		page(w, "Cross-origin framed login", `<h1>Cross-origin framed login</h1><iframe title="login" src="`+
			html.EscapeString(otherOrigin)+`/login/one" width="600" height="400"></iframe>`)
	})
}
