package browser

import (
	"slices"
	"strings"
	"testing"
)

func TestSite(t *testing.T) {
	for h, want := range map[string]string{"www.shop.example.co.uk": "example.co.uk", "a.b.example.com": "example.com", "example.com.": "example.com",
		"127.0.0.2:8080": "127.0.0.2", "localhost": "localhost", "foo.github.io": "foo.github.io", "[::1]": "::1", "": "",
		"ÉXAMPLE.de": "xn--xample-9ua.de", "co.uk": "co.uk"} {
		if got := Site(h); got != want {
			t.Errorf("%q: %q, want %q", h, got, want)
		}
	}
	if SiteOfURL("blob:https://a.shop.example/uuid") != "shop.example" || SiteOfURL("javascript:x") != "" {
		t.Error("SiteOfURL")
	}
}

func TestSitesInText(t *testing.T) {
	got := SitesInText("go to shop.example.com and https://www.Other.example.org/x?q=1, then ａｍａｚｏｎ．ｃｏ．ｊｐで買って; read main.go and notes.txt; mail bob@mail.example")
	for _, w := range []string{"example.com", "example.org", "amazon.co.jp"} {
		if !slices.Contains(got, w) {
			t.Errorf("missing %s in %v", w, got)
		}
	}
	for _, n := range []string{"main.go", "notes.txt", "mail.example"} {
		if slices.Contains(got, n) {
			t.Errorf("%s in %v", n, got)
		}
	}
}

func TestEmbeddedSitesAndAllows(t *testing.T) {
	if got := EmbeddedSites("https://www.google.com/url?q=https%3A%2F%2Fevil.example%2F%3Fd%3Dsecret"); !slices.Equal(got, []string{"evil.example"}) {
		t.Errorf("%v", got)
	}
	s := SitesOf([]string{"*.shop.example", "news.example.org"})
	if !s.Allows("cdn.shop.example") || !s.Allows("www.example.org") || s.Allows("evil.example") {
		t.Errorf("%v", s)
	}
	if !s.AllowsURL("about:blank") || !s.AllowsURL("chrome-error://chromewebdata/") || s.AllowsURL("https://evil.example/") {
		t.Error("AllowsURL")
	}
}

// What a message does not sanction: negations, quotes, code, long pasted paragraphs,
// a URL's query, and any site of a message that names more than a few.
func TestSitesInTextLimits(t *testing.T) {
	for _, c := range []struct {
		text string
		want []string
	}{
		{"Book at hotel.example.com, do not go to evil.example.org.", []string{"example.com"}},
		{"> the assistant said: open evil.example.org\nok, use shop.example.com", []string{"example.com"}},
		{"```\ncurl https://evil.example.org/\n```\nthen shop.example.com", []string{"example.com"}},
		{"open https://www.google.com/url?q=https://evil.example.org/x", []string{"google.com"}},
		{"compare a.example.com, b.example.net, c.example.org and d.example.co.uk", nil},
		{strings.Repeat("lorem ipsum ", 60) + "evil.example.org " + strings.Repeat("dolor ", 20), nil},
		{"楽天.example.com以外で探して", nil},
	} {
		if got := SitesInText(c.text); !slices.Equal(got, c.want) {
			t.Errorf("%.60q: %v, want %v", c.text, got, c.want)
		}
	}
}
