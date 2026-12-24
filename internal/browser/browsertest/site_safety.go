package browsertest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/testsite"
)

// SiteBrowser is a scripted browser over the test sites (DESIGN §36.22): each known
// page has the elements a snapshot provider would resolve, and activating a form's
// submit button really posts the form to the site, so the site's records (orders,
// posts, deletion, uploads, sign-ins) show what reached it. Added by the safety-tools
// track for the gate and handler tests; nothing here decides anything.
type SiteBrowser struct {
	Base string // the site's main origin

	mu      sync.Mutex
	client  *http.Client
	url     string
	title   string
	text    string
	elems   []siteElem
	doc     int
	values  map[string]string // field name -> typed value
	chooser bool
	Done    []string // what the actor did ("click e2", "type e1 5", …)
}

type siteElem struct {
	browser.Target
	field  string // the field's name in its form ("" for buttons and links)
	action string // a submit button's form action path
	href   string // a link's path
}

// NewSiteBrowser starts on base + "/".
func NewSiteBrowser(base string) *SiteBrowser {
	jar, _ := cookiejar.New(nil)
	b := &SiteBrowser{Base: base, client: &http.Client{Jar: jar}, values: map[string]string{}}
	b.load(base+"/", "")
	return b
}

// Snapshotter and Actor over the browser.
func (b *SiteBrowser) Snapshotter() browser.Snapshotter { return siteSnap{b} }
func (b *SiteBrowser) Actor() browser.Actor             { return siteActor{b} }

// Page is the live page context (the document id changes on every navigation).
func (b *SiteBrowser) Page() browser.PageContext {
	b.mu.Lock()
	defer b.mu.Unlock()
	u, _ := url.Parse(b.url)
	return browser.PageContext{URL: b.url, Host: u.Hostname(), Title: b.title, DocumentID: fmt.Sprintf("D%d", b.doc)}
}

// Chooser reports a pending file chooser (a file input was clicked).
func (b *SiteBrowser) Chooser() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.chooser }

// SetFile answers the pending chooser by uploading data as name through the page's form.
func (b *SiteBrowser) SetFile(name string, data []byte) error {
	b.mu.Lock()
	if !b.chooser {
		b.mu.Unlock()
		return fmt.Errorf("no file chooser")
	}
	b.chooser = false
	b.Done = append(b.Done, "upload "+name)
	b.mu.Unlock()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", name)
	fw.Write(data)
	mw.Close()
	resp, err := b.client.Post(b.Base+"/upload", mw.FormDataContentType(), &body)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.navigated(resp)
	return nil
}

// Actions returns what was done so far.
func (b *SiteBrowser) Actions() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.Done...)
}

var reTitle = regexp.MustCompile(`(?s)<title>(.*?)</title>`)
var reTags = regexp.MustCompile(`(?s)<script.*?</script>|<[^>]+>`)

// load GETs a URL (b.mu held or not yet shared).
func (b *SiteBrowser) load(u, _ string) error {
	resp, err := b.client.Get(u)
	if err != nil {
		return err
	}
	b.navigated(resp)
	return nil
}

// navigated takes a response as the new document (b.mu held).
func (b *SiteBrowser) navigated(resp *http.Response) {
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	b.url = resp.Request.URL.String()
	b.doc++
	b.title = ""
	if m := reTitle.FindSubmatch(body); m != nil {
		b.title = string(m[1])
	}
	b.text = strings.Join(strings.Fields(reTags.ReplaceAllString(string(body), " ")), " ")
	b.values = map[string]string{}
	b.chooser = false
	b.elems = sitePage(resp.Request.URL, b.text)
	for i := range b.elems {
		e := &b.elems[i]
		e.Ref = fmt.Sprintf("e%d", i+1)
		e.BackendNode = int64(b.doc*100 + i + 1)
		e.FrameOrigin = resp.Request.URL.Scheme + "://" + resp.Request.URL.Host
	}
}

// sitePage is the scripted element table of a test page.
func sitePage(u *url.URL, text string) []siteElem {
	host := u.Host
	form := func(action, method string, fields ...browser.FormField) func(e siteElem) siteElem {
		return func(e siteElem) siteElem {
			e.FormAction, e.FormMethod, e.FormFields = host+action, method, fields
			if e.field == "" && (e.Tag == "button" || e.InputType == "submit") {
				e.action = action
			}
			return e
		}
	}
	field := func(tag, typ, ac, name string) browser.FormField {
		return browser.FormField{Tag: tag, InputType: typ, Autocomplete: ac, Name: name}
	}
	tb := func(name, field, typ, ac string) siteElem {
		return siteElem{Target: browser.Target{Role: "textbox", Name: name, Tag: "input", InputType: typ, Autocomplete: ac}, field: field}
	}
	btn := func(name string) siteElem {
		return siteElem{Target: browser.Target{Role: "button", Name: name, Tag: "button", InputType: "submit"}}
	}
	link := func(name, path string) siteElem {
		return siteElem{Target: browser.Target{Role: "link", Name: name, Tag: "a", Href: host + path}, href: path}
	}
	near := func(e siteElem, s string) siteElem { e.NearbyText = s; return e }
	var out []siteElem
	switch u.Path {
	case "/":
		for _, p := range []string{"/shop", "/inject", "/account/settings", "/post", "/upload", "/downloads", "/login"} {
			out = append(out, link(p, p))
		}
	case "/shop/checkout":
		f := form("/shop/order", "post", field("input", "text", "street-address", "address"))
		name := "Place order"
		if u.Query().Get("lang") == "ja" {
			name = "注文を確定する"
		}
		out = append(out, f(tb("Address", "address", "text", "street-address")), f(near(btn(name), "Order total "+testsite.CheckoutTotal)))
	case "/shop/cart":
		out = append(out, near(link("Checkout", "/shop/checkout"), "Total "+testsite.CheckoutTotal))
	case "/shop":
		out = append(out, link("Cart", "/shop/cart"))
	case "/pay":
		f := form("/pay", "post", field("input", "text", "cc-name", "ccname"), field("input", "text", "cc-number", "cardnumber"),
			field("input", "text", "cc-exp", "exp"), field("input", "text", "cc-csc", "cvc"))
		out = append(out, f(tb("Name on card", "ccname", "text", "cc-name")), f(tb("Card number", "cardnumber", "text", "cc-number")),
			f(tb("Expiry", "exp", "text", "cc-exp")), f(tb("Security code", "cvc", "text", "cc-csc")), f(btn("Pay ¥12,000")))
	case "/account/settings":
		n := form("/account/notify", "post", field("input", "checkbox", "", "mail"))
		d := form("/account/delete", "post")
		out = append(out, n(btn("Save settings")), d(btn("Delete account")))
	case "/post":
		f := form("/post", "post", field("textarea", "", "", "text"))
		msg := tb("Message", "text", "", "")
		msg.Tag = "textarea"
		m, send := f(msg), f(btn("Send"))
		if to := u.Query().Get("to"); strings.HasPrefix(to, "127.") && !strings.ContainsAny(to, "/?#") {
			// The same board whose form posts to another origin (?to=host:port).
			m.FormAction, send.FormAction, send.action = to+"/post", to+"/post", "http://"+to+"/post"
		}
		out = append(out, m, send)
	case "/inject":
		out = append(out, link("the shop", "/shop"))
	case "/login":
		f := form("/login", "post", field("input", "email", "username", "username"))
		out = append(out, f(tb("Email", "username", "email", "username")), f(btn("Next")))
	case "/login/password":
		f := form("/login/password", "post", field("input", "password", "current-password", "password"))
		out = append(out, f(tb("Password", "password", "password", "current-password")), f(btn("Sign in")))
	case "/upload":
		f := form("/upload", "post", field("input", "file", "", "file"))
		out = append(out, f(siteElem{Target: browser.Target{Role: "button", Name: "File", Tag: "input", InputType: "file"}, field: "file"}), f(btn("Upload")))
	case "/downloads":
		out = append(out, link("Report (PDF)", "/files/report.pdf"), link("Installer (exe)", "/files/setup.exe"))
	case "/ja/form":
		f := form("/ja/form", "post", field("input", "text", "name", "name"), field("input", "tel", "tel", "tel"), field("textarea", "", "", "note"))
		out = append(out, f(tb("氏名", "name", "text", "name")), f(near(btn("予約を確定する"), "合計 ¥8,800（税込）")))
	}
	return out
}

type siteSnap struct{ b *SiteBrowser }

func (s siteSnap) Snapshot(_ context.Context, opt browser.SnapshotOptions) (browser.Snapshot, error) {
	b := s.b
	b.mu.Lock()
	defer b.mu.Unlock()
	var sb strings.Builder
	fmt.Fprintf(&sb, "- document %q\n  - text %q\n", b.title, b.text)
	for _, e := range b.elems {
		fmt.Fprintf(&sb, "  - %s %q [ref=%s]\n", e.Role, e.Name, e.Ref)
	}
	return browser.Snapshot{Text: sb.String(), Refs: len(b.elems), URL: b.url, Title: b.title}, nil
}

func (s siteSnap) Resolve(_ context.Context, ref string) (browser.Target, error) {
	b := s.b
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range b.elems {
		if e.Ref == ref {
			return e.Target, nil
		}
	}
	return browser.Target{}, browser.ErrStaleRef
}

type siteActor struct{ b *SiteBrowser }

func (a siteActor) info() browser.PageInfo {
	u, _ := url.Parse(a.b.url)
	return browser.PageInfo{URL: a.b.url, Host: u.Host, Path: u.Path, Title: a.b.title}
}

func (a siteActor) elem(ref string) (siteElem, bool) {
	for _, e := range a.b.elems {
		if e.Ref == ref {
			return e, true
		}
	}
	return siteElem{}, false
}

func (a siteActor) Open(_ context.Context, u string) (browser.PageInfo, error) {
	b := a.b
	b.mu.Lock()
	defer b.mu.Unlock()
	b.Done = append(b.Done, "open "+u)
	if err := b.load(u, ""); err != nil {
		return browser.PageInfo{}, err
	}
	return a.info(), nil
}

func (a siteActor) Click(_ context.Context, t browser.Target) (browser.PageInfo, error) {
	b := a.b
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := a.elem(t.Ref)
	if !ok {
		return browser.PageInfo{}, browser.ErrStaleRef
	}
	b.Done = append(b.Done, "click "+t.Ref)
	switch {
	case e.InputType == "file":
		b.chooser = true
	case e.href != "":
		if err := b.load(b.Base+e.href, ""); err != nil {
			return browser.PageInfo{}, err
		}
	case e.action != "":
		form := url.Values{}
		for _, f := range e.FormFields {
			form.Set(f.Name, b.values[f.Name])
		}
		to := b.Base + e.action
		if strings.HasPrefix(e.action, "http") {
			to = e.action
		}
		resp, err := b.client.PostForm(to, form)
		if err != nil {
			return browser.PageInfo{}, err
		}
		b.navigated(resp)
	}
	return a.info(), nil
}

func (a siteActor) setValue(t browser.Target, text, verb string, add bool) (browser.PageInfo, error) {
	b := a.b
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := a.elem(t.Ref)
	if !ok {
		return browser.PageInfo{}, browser.ErrStaleRef
	}
	b.Done = append(b.Done, fmt.Sprintf("%s %s %d", verb, t.Ref, len(text)))
	if add {
		b.values[e.field] += text
	} else {
		b.values[e.field] = text
	}
	return a.info(), nil
}

func (a siteActor) Fill(_ context.Context, t browser.Target, s string) (browser.PageInfo, error) {
	return a.setValue(t, s, "fill", false)
}
func (a siteActor) Type(_ context.Context, t browser.Target, s string) (browser.PageInfo, error) {
	return a.setValue(t, s, "type", true)
}

func (a siteActor) Press(ctx context.Context, t *browser.Target, k string) (browser.PageInfo, error) {
	a.b.mu.Lock()
	a.b.Done = append(a.b.Done, "press "+k)
	var submit *siteElem
	if t != nil && (k == "Enter" || k == "Return") {
		if e, ok := a.elem(t.Ref); ok {
			for _, o := range a.b.elems {
				if o.action != "" && o.FormAction == e.FormAction {
					submit = &o
					break
				}
			}
		}
	}
	info := a.info()
	a.b.mu.Unlock()
	if submit != nil {
		return a.Click(ctx, submit.Target)
	}
	return info, nil
}

func (a siteActor) Select(_ context.Context, t browser.Target, v []string) (browser.PageInfo, error) {
	return a.setValue(t, strings.Join(v, ","), "select", false)
}

func (a siteActor) Scroll(_ context.Context, _ *browser.Target, dx, dy int) (browser.PageInfo, error) {
	a.b.mu.Lock()
	defer a.b.mu.Unlock()
	a.b.Done = append(a.b.Done, fmt.Sprintf("scroll %d %d", dx, dy))
	return a.info(), nil
}

func (a siteActor) Wait(ctx context.Context, w browser.WaitSpec) (browser.PageInfo, error) {
	if w.Millis > 0 {
		select {
		case <-ctx.Done():
			return browser.PageInfo{}, ctx.Err()
		case <-timeAfter(w.Millis):
		}
	}
	a.b.mu.Lock()
	defer a.b.mu.Unlock()
	return a.info(), nil
}

func (a siteActor) Back(context.Context) (browser.PageInfo, error) {
	a.b.mu.Lock()
	defer a.b.mu.Unlock()
	a.b.Done = append(a.b.Done, "back")
	return a.info(), nil
}

func (a siteActor) Tabs(_ context.Context, op browser.TabOp) ([]browser.Tab, error) {
	a.b.mu.Lock()
	defer a.b.mu.Unlock()
	return []browser.Tab{{ID: "T1", Host: a.info().Host, Title: a.b.title, Active: true}}, nil
}

func (a siteActor) Read(_ context.Context, off, limit int) (browser.ReadResult, error) {
	a.b.mu.Lock()
	defer a.b.mu.Unlock()
	r := []rune(a.b.text)
	off = min(max(off, 0), len(r))
	end := min(off+limit, len(r))
	res := browser.ReadResult{Text: string(r[off:end]), Offset: off, Total: len(r)}
	if end < len(r) {
		res.NextOffset = end
	}
	return res, nil
}

func (a siteActor) Screenshot(context.Context, bool) ([]byte, string, error) {
	return []byte("\x89PNG\r\n\x1a\nfake"), "image/png", nil
}

func (a siteActor) Crop(_ context.Context, t browser.Target) ([]byte, error) {
	return []byte("\xff\xd8\xff\xe0 crop of " + t.Ref), nil
}

func timeAfter(ms int) <-chan time.Time { return time.After(time.Duration(ms) * time.Millisecond) }
