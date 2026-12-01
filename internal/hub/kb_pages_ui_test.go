package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/kb"
)

// The page views' extra routes (DESIGN §33.18): the widget host, bulk unread counts and
// the page head.

func TestKBWidgetHost(t *testing.T) {
	x, _ := newKBHub(t)
	// a client without any cookie: the document needs no session
	resp, err := http.Get(x.srv.URL + "/kb/widget-host")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	want := map[string]string{
		"Content-Security-Policy": kbWidgetHostCSP,
		"X-Frame-Options":         "SAMEORIGIN",
		"Referrer-Policy":         "no-referrer",
		"Content-Type":            "text/html; charset=utf-8",
		"X-Content-Type-Options":  "nosniff",
	}
	for k, v := range want {
		if got := resp.Header.Values(k); len(got) != 1 || got[0] != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	csp := resp.Header.Get("Content-Security-Policy")
	for _, d := range []string{"sandbox allow-scripts;", "default-src 'none'", "connect-src 'none'", "frame-src 'none'",
		"img-src data:;", "form-action 'none'", "frame-ancestors 'self'"} {
		if !strings.Contains(csp, d) {
			t.Errorf("CSP lacks %q", d)
		}
	}
	if strings.Contains(csp, "allow-same-origin") || strings.Contains(csp, "'self' ") && !strings.HasSuffix(csp, "frame-ancestors 'self'") {
		t.Errorf("CSP too wide: %s", csp)
	}
	if c := resp.Header.Values("Set-Cookie"); len(c) != 0 {
		t.Errorf("sets cookies: %q", c)
	}
	if !strings.Contains(string(body), `"mado-widget-load"`) || !strings.Contains(string(body), "e.source !== parent") {
		t.Errorf("body: %s", body)
	}
	// the logged-in client gets the same constant document and no cookie either
	resp, err = x.c.Get(x.srv.URL + "/kb/widget-host")
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b2) != string(body) || len(resp.Header.Values("Set-Cookie")) != 0 {
		t.Errorf("logged-in answer differs or sets a cookie")
	}
	if r, _ := http.Post(x.srv.URL+"/kb/widget-host", "text/plain", nil); r == nil || r.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST answered %v", r)
	}

	// the app shell may frame same-origin documents only, and may not be framed itself
	resp, err = x.c.Get(x.srv.URL + "/kb")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	shell := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(shell, "frame-src 'self'") || !strings.Contains(shell, "frame-ancestors 'none'") ||
		!strings.Contains(shell, "script-src 'self';") || resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("shell headers: %s / %s", shell, resp.Header.Get("X-Frame-Options"))
	}
}

func TestKBUnreadCounts(t *testing.T) {
	x, sub := newPagesHub(t)
	type counts struct {
		Pages []kb.PageUnread
	}
	get := func(q string) map[string]kb.PageUnread {
		t.Helper()
		var c counts
		if st := x.getJSON(t, "/api/kb/marks/unread"+q, &c); st != 200 {
			t.Fatalf("unread%s: %d", q, st)
		}
		out := map[string]kb.PageUnread{}
		for _, p := range c.Pages {
			out[p.PageID] = p
		}
		return out
	}
	all := get("")
	tlb := all["tlb2"]
	// the person's own save marked every section read
	if len(all) < 5 || tlb.Total == 0 || tlb.Unread != 0 || tlb.Changed != 0 || len(tlb.Sections) != 0 {
		t.Fatalf("initial %d pages, tlb2 %+v", len(all), tlb)
	}
	sum := x.section(t, "tlb2", "summary")
	why := x.section(t, "tlb2", "why")
	marks := map[string]any{"read": []map[string]any{
		{"page_id": "tlb2", "section_id": "summary", "version": sum.Version, "state": "unread", "at": 2_000_000_000_000},
	}}
	if st := x.do(t, "POST", "/api/kb/marks", marks, nil); st != 200 {
		t.Fatalf("marks %d", st)
	}
	// a model edits "why": read at an older version is changed
	if _, err := x.h.kbCorrectText(context.Background(), sub, "tlb2", "why", why.Version, "たとえば AMAT が", "例えば AMAT が", kb.Author{Kind: kb.ActorModel, Model: "m"}); err != nil {
		t.Fatal(err)
	}
	tlb = get("?prefix=" + "講義/CS6290/仮想記憶&sections=1")["tlb2"]
	if tlb.Unread != 2 || tlb.Changed != 1 || len(tlb.Sections) != tlb.Total {
		t.Fatalf("after marks %+v", tlb)
	}
	st := map[string]string{}
	for _, s := range tlb.Sections {
		st[s.ID] = s.State
	}
	if st["summary"] != "unread" || st["why"] != "changed" || st["lookup"] != "read" || tlb.Sections[0].Heading == "" {
		t.Errorf("states %v", st)
	}
	if got := get("?prefix=nowhere"); len(got) != 0 {
		t.Errorf("prefix nowhere: %v", got)
	}
	// another user sees nothing
	other := x.loginAs(t, "someone-else", false)
	resp, err := other.Get(x.srv.URL + "/api/kb/marks/unread")
	if err != nil {
		t.Fatal(err)
	}
	var c counts
	json.NewDecoder(resp.Body).Decode(&c)
	resp.Body.Close()
	if len(c.Pages) != 0 {
		t.Errorf("leak: %d pages", len(c.Pages))
	}
	resp, _ = other.Get(x.srv.URL + "/api/kb/pages/tlb2/head")
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("other user's head: %d", resp.StatusCode)
	}

	var head kb.PageHead
	if code := x.getJSON(t, "/api/kb/pages/tlb2/head", &head); code != 200 || head.Version < 2 || head.Path == "" || head.Title == "" {
		t.Errorf("head %d %+v", code, head)
	}
	if code := x.getJSON(t, "/api/kb/pages/nope/head", nil); code != 404 {
		t.Errorf("missing head %d", code)
	}
}

// The widget host named by the UI version may be kept by the browser (a sandboxed frame
// bypasses the service worker, so this is what runs a widget offline); unnamed, it is not.
func TestKBWidgetHostVersionedCache(t *testing.T) {
	x, _ := newKBHub(t)
	for q, want := range map[string]string{"": "no-cache", "?v=old": "no-cache", "?v=" + uiVersion: "immutable"} {
		resp, err := http.Get(x.srv.URL + "/kb/widget-host" + q)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, want) || resp.Header.Get("Content-Security-Policy") == "" {
			t.Errorf("%q: Cache-Control %q", q, cc)
		}
	}
}
