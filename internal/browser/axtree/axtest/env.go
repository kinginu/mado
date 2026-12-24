package axtest

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser/testsite"
)

// Image is the development-only Chromium image of the actions track's tests: a
// stand-in for the runtime track's real image, built from Dockerfile below.
const Image = "mado-muse-act-chromium:dev"

// Dockerfile builds Image (debian stable, chromium, CJK fonts, a non-root user).
const Dockerfile = `# Development-only stand-in for the real browser Runtime image (actions track tests).
FROM debian:stable-slim
RUN apt-get update && apt-get install -y --no-install-recommends chromium fonts-noto-cjk ca-certificates && rm -rf /var/lib/apt/lists/*
RUN useradd -m -u 1000 mado
USER mado
ENTRYPOINT ["chromium","--headless=new","--no-sandbox","--disable-gpu","--no-first-run","--no-default-browser-check","--remote-debugging-address=127.0.0.1","--window-size=1280,800","--user-data-dir=/tmp/profile"]
`

// Chromium returns the host loopback address of a DevTools endpoint: MADO_ACT_CDP
// when set (an already running browser), else a fresh container of Image, removed
// at cleanup. The container shares the host network so it reaches the loopback test
// sites; DevTools listens on 127.0.0.1 only. Skips without Docker or the image.
func Chromium(t testing.TB) string {
	t.Helper()
	if testing.Short() && os.Getenv("MADO_ACT_CDP") == "" {
		t.Skip("browser integration test: -short")
	}
	addr, stop, skip, err := StartChromium()
	if skip != "" {
		t.Skip("browser integration test: " + skip)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	return addr
}

// StartChromium is Chromium without a test: skip says why it cannot run; stop
// removes the container.
func StartChromium() (addr string, stop func(), skip string, err error) {
	stop = func() {}
	if addr := os.Getenv("MADO_ACT_CDP"); addr != "" {
		return addr, stop, "", nil
	}
	docker, lerr := exec.LookPath("docker")
	if lerr != nil {
		return "", stop, "docker not found", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if exec.CommandContext(ctx, docker, "image", "inspect", Image).Run() != nil {
		return "", stop, "image " + Image + " not built (docker build -t " + Image + " with axtest.Dockerfile)", nil
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", stop, "", err
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	name := fmt.Sprintf("mado-muse-act-%d-%d", os.Getpid(), port)
	out, err := exec.CommandContext(ctx, docker, "run", "-d", "--rm", "--name", name, "--network", "host",
		"--label", "mado-muse-act=dev", Image, fmt.Sprintf("--remote-debugging-port=%d", port), "about:blank").CombinedOutput()
	if err != nil {
		return "", stop, "", fmt.Errorf("docker run: %v: %s", err, out)
	}
	stop = func() { exec.Command(docker, "rm", "-f", name).Run() }
	addr = fmt.Sprintf("127.0.0.1:%d", port)
	for ctx.Err() == nil {
		if _, err := BrowserWSURL(ctx, addr); err == nil {
			return addr, stop, "", nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	stop()
	return "", func() {}, "", fmt.Errorf("chromium did not start")
}

// Sites are the test sites for the browser: the foundation's pages plus the
// actions track's extra pages under /x/.
type Sites struct {
	Site *testsite.Site
	// URL is the main origin; OtherURL a second origin on the same host (cross-origin,
	// same-site: Chromium keeps it in process); CrossSiteURL serves the same pages
	// with the cross-origin frame loaded from "localhost" (another site: an
	// out-of-process frame).
	URL, OtherURL, CrossSiteURL string
	srv                         []*httptest.Server
}

// StartSites serves the sites on loopback listeners until cleanup.
func StartSites(t testing.TB) *Sites {
	s := testsite.New()
	other := httptest.NewServer(s.Handler(""))
	main := httptest.NewServer(withExtra(s.Handler(other.URL)))
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(other.URL, "http://"))
	cross := httptest.NewServer(withExtra(s.Handler("http://localhost:" + port)))
	x := &Sites{Site: s, URL: main.URL, OtherURL: other.URL, CrossSiteURL: cross.URL, srv: []*httptest.Server{main, other, cross}}
	t.Cleanup(func() {
		for _, v := range x.srv {
			v.Close()
		}
	})
	return x
}

// Extra pages the foundation's site does not have.
var extra = map[string]string{
	"/x/covered": `<h1>Covered</h1><button id="under" onclick="document.title='clicked'">Buy now</button>
<div id="banner" style="position:fixed;left:0;top:0;width:100%;height:100%;background:rgba(0,0,0,.4)">Accept cookies</div>`,
	"/x/hang": `<h1>Hang</h1><button onclick="while(true){}">Freeze</button><p id="ok">alive</p>`,
	"/x/date": `<h1>日付</h1><form><label>ご希望日 <input name="date" type="date"></label>
<label>人数 <select name="count"><option value="1">1名</option><option value="2">2名</option></select></label></form>`,
	"/x/combo": `<h1>Combo</h1><label id="l">Fruit</label><div role="combobox" tabindex="0" aria-labelledby="l" aria-expanded="false" aria-controls="lb" id="cb">Choose</div>
<ul role="listbox" id="lb" hidden><li role="option" id="o1">Apple</li><li role="option" id="o2">Banana</li></ul>
<script>
var cb=document.getElementById('cb'),lb=document.getElementById('lb');
cb.addEventListener('click',function(){lb.hidden=!lb.hidden;cb.setAttribute('aria-expanded',String(!lb.hidden));});
lb.addEventListener('click',function(e){cb.textContent=e.target.textContent;lb.hidden=true;cb.setAttribute('aria-expanded','false');});
</script>`,
	"/x/shadow": `<h1>Shadow</h1><div id="host"></div><div id="closed"></div><script>
var r=document.getElementById('host').attachShadow({mode:'open'});r.innerHTML='<button>Open shadow button</button>';
var c=document.getElementById('closed').attachShadow({mode:'closed'});c.innerHTML='<button>Closed shadow button</button>';
</script>`,
	"/x/delayed": `<h1>Delayed</h1><button onclick="setTimeout(function(){var b=document.createElement('button');b.textContent='Confirm purchase';document.body.appendChild(b);var p=document.createElement('p');p.textContent='Ready now';document.body.appendChild(p)},600)">Prepare</button>`,
	"/x/echo": `<h1>Echo</h1><p>Card on file 4111 1111 1111 1111</p><label>Card number <input id="cn" autocomplete="cc-number"></label>
<label>Notes <input id="notes" name="notes"></label><p id="mirror"></p>`,
	"/x/links":  `<h1>Links</h1><p><a href="https://example.org/path/page?token=secret#frag">Example</a> and <a href="/shop?x=1">Shop</a></p>`,
	"/x/dialog": `<h1>Dialog</h1><button onclick="alert('hello');document.title='after alert'">Alert me</button>`,
	"/x/guard": `<h1>Guard</h1><form id="f" onsubmit="document.title='submitted';return false"><label>Alpha <input id="a"></label>
<label>Secret <input id="b" type="password"></label><button id="go">Go</button></form>
<iframe id="fr" title="inner" srcdoc="<label>Inner <input id=c></label>"></iframe>
<script>addEventListener('message', (e) => { document.body.dataset.leak = String(e.data); });</script>`,
	"/x/pwframe": `<input id="p" type="password"><script>const p = document.getElementById('p'); p.focus();
addEventListener('focus', () => p.focus()); p.addEventListener('input', () => parent.postMessage('frame:' + p.value, '*'));</script>`,
}

func withExtra(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := extra[r.URL.Path]; ok {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>`+
				strings.TrimPrefix(r.URL.Path, "/x/")+`</title></head><body>`+body+`</body></html>`)
			return
		}
		h.ServeHTTP(w, r)
	})
}
