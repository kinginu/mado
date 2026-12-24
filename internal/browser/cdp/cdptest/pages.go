package cdptest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser/cdp"
)

// Pages are the cdp-view track's own test pages, beside the foundation's test site:
// the four kinds of text field, a button that changes the picture, a long page, an
// animation, dialogs, a permission request and an HTTP auth prompt.
func Pages() http.Handler {
	mux := http.NewServeMux()
	page := func(path, title, body string) {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!doctype html><html lang="ja"><head><meta charset="utf-8"><title>%s</title>
<style>body{margin:0;font:16px sans-serif} input,textarea,[contenteditable]{display:block;margin:12px;width:400px;height:32px;font-size:18px;border:1px solid #888}</style>
</head><body>%s</body></html>`, title, body)
		})
	}
	page("/fields", "Fields", `<input id="plain" autocomplete="off"><textarea id="area"></textarea>
<div id="ce" contenteditable="true"></div><input id="react" autocomplete="off"><button id="next">Next</button>
<script>
// A React-style controlled input: the shown value always follows the state, and only
// the input events the page's handler sees change the state.
window.st = {react: '', events: 0};
const r = document.getElementById('react');
r.addEventListener('input', e => { st.react = e.target.value; st.events++; });
setInterval(() => { if (r.value !== st.react) r.value = st.react; }, 20);
</script>`)
	page("/button", "Button", `<div id="box" style="width:1280px;height:800px;background:#204080"></div>
<button id="b" style="position:absolute;left:100px;top:100px;width:300px;height:120px;font-size:30px">Press</button>
<script>
window.clicks = 0;
const colors = ['#204080', '#c03020', '#20a040', '#e0c010'];
document.getElementById('b').addEventListener('click', () => {
  clicks++; document.getElementById('box').style.background = colors[clicks % 4];
  document.getElementById('b').textContent = 'Pressed ' + clicks;
});
</script>`)
	page("/long", "Long", `<div style="height:6000px;background:repeating-linear-gradient(#fff 0 40px,#36c 40px 80px)">
<p style="font-size:24px">長いページ</p></div>`)
	page("/anim", "Animation", `<style>@keyframes spin{to{transform:rotate(360deg)}}
#a{width:500px;height:500px;margin:100px;background:conic-gradient(red,yellow,lime,aqua,blue,magenta,red);animation:spin 2s linear infinite}</style>
<div id="a"></div>`)
	page("/dialogs", "Dialogs", `<script>window.res = {};</script>
<button onclick="res.alert = alert('Hello') === undefined">alert</button>
<button onclick="res.confirm = confirm('Delete it?')">confirm</button>
<button onclick="res.prompt = prompt('Your name?', 'x')">prompt</button>`)
	page("/perm", "Permissions", `<script>window.perm = 'pending';
navigator.geolocation.getCurrentPosition(() => { perm = 'granted'; }, e => { perm = 'denied:' + e.code; });</script>`)
	page("/leave", "Leave", `<script>function stay(e) { e.preventDefault(); e.returnValue = 'x'; } window.addEventListener('beforeunload', stay);</script>
<input id="x">`)
	mux.HandleFunc("GET /auth", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="staff"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
	})
	return mux
}

// Site serves Pages on the loopback for the test.
func Site(t testing.TB) string {
	srv := httptest.NewServer(Pages())
	t.Cleanup(srv.Close)
	return srv.URL
}

// Eval evaluates expr in the session and decodes the value into out.
func Eval(t testing.TB, c cdp.Conn, sid, expr string, out any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := cdp.Evaluate(ctx, c, sid, expr, out); err != nil {
		t.Fatalf("%s: %v", expr, err)
	}
}

// Goto navigates and waits until document.readyState is complete.
func Goto(t testing.TB, c cdp.Conn, sid, url string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := cdp.Navigate(ctx, c, sid, url); err != nil {
		t.Fatal(err)
	}
	WaitFor(t, c, sid, `document.readyState === 'complete' && location.href.startsWith(`+jsString(url)+`)`, 10*time.Second)
}

// WaitFor polls a boolean expression.
func WaitFor(t testing.TB, c cdp.Conn, sid, expr string, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		var ok bool
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := cdp.Evaluate(ctx, c, sid, `!!(`+expr+`)`, &ok)
		cancel()
		if err == nil && ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s (%v)", expr, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// Center is the centre of the element matching sel, in CSS pixels of the viewport.
func Center(t testing.TB, c cdp.Conn, sid, sel string) (x, y float64) {
	t.Helper()
	var r struct{ X, Y float64 }
	Eval(t, c, sid, `(() => { const b = document.querySelector(`+jsString(sel)+`).getBoundingClientRect();
return {x: b.left + b.width / 2, y: b.top + b.height / 2}; })()`, &r)
	return r.X, r.Y
}
