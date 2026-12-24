package browser

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/publicsuffix"
	"golang.org/x/text/unicode/norm"
)

// The navigation rule (DESIGN §36.26): a navigation the model originates to a site
// the owner has not sanctioned for this chat needs the owner's approval, and a tab
// that lands on such a site by itself is not acted upon until the owner allows it.
// A site is a registrable domain (public-suffix aware); IP literals and single-label
// hosts are their own site.

// Site is the registrable domain of a host ("www.shop.example.co.uk" ->
// "shop.example.co.uk"); "" for an empty or invalid host.
func Site(host string) string {
	h := strings.ToLower(strings.TrimSuffix(stripPort(strings.TrimSpace(host)), "."))
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	if h == "" {
		return ""
	}
	n, err := NormalizeHost(h)
	if err != nil {
		return ""
	}
	if !strings.Contains(n, ".") || strings.Contains(n, ":") || isIPv4(n) {
		return n
	}
	s, err := publicsuffix.EffectiveTLDPlusOne(n)
	if err != nil {
		return n // a public suffix itself, or an unknown shape: exact
	}
	return s
}

func isIPv4(h string) bool {
	for _, r := range h {
		if r != '.' && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// SiteOfURL is the site of an http(s) URL ("" for other schemes or no host).
func SiteOfURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return Site(u.Hostname())
	case "blob":
		return SiteOfURL(u.Opaque) // blob:https://host/uuid: the creating origin
	}
	return ""
}

// NeutralURL: a top-level document that belongs to no site (a blank tab, an error
// page, a local scheme): landing there needs nothing.
func NeutralURL(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "about", "chrome-error", "data":
		return true
	}
	return false
}

// Sites is a sanctioned set of sites.
type Sites []string

// SitesOf turns domain patterns ("example.com", "*.example.com", hosts) into sites.
func SitesOf(patterns ...[]string) Sites {
	var out Sites
	for _, list := range patterns {
		for _, p := range list {
			p = strings.TrimPrefix(strings.TrimSpace(p), "*.")
			if s := Site(p); s != "" && !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

// Allows reports whether host's site is in the set.
func (s Sites) Allows(host string) bool {
	site := Site(host)
	return site != "" && slices.Contains(s, site)
}

// AllowsURL reports whether a top-level document at raw needs no approval: a neutral
// URL, or an http(s) URL of a sanctioned site.
func (s Sites) AllowsURL(raw string) bool {
	if NeutralURL(raw) {
		return true
	}
	site := SiteOfURL(raw)
	return site != "" && slices.Contains(s, site)
}

// EmbeddedSites are the sites of http(s) URLs carried in a URL's query or fragment
// (an open redirect: "https://allowed.example/url?q=https://evil.example/?d=…").
func EmbeddedSites(raw string) []string {
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	var out []string
	add := func(v string) {
		for i := 0; i < 3; i++ { // percent-encoded up to three times
			if d, err := url.QueryUnescape(v); err == nil {
				v = d
			}
		}
		for _, m := range reEmbedded.FindAllString(v, 8) {
			if s := SiteOfURL(m); s != "" && !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	add(u.RawQuery)
	add(u.Fragment)
	return out
}

var reEmbedded = regexp.MustCompile(`(?i)https?://[^\s"'<>&?#/]+`)

// URL and bare-domain shapes in the owner's own words.
var (
	reTextURL    = regexp.MustCompile(`(?i)\bhttps?://[^\s<>"'()（）「」『』、。]+`)
	reTextDomain = regexp.MustCompile(`(?i)(?:^|[^a-z0-9@._-])((?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{1,62})\b`)
)

// Limits on what one message sanctions: more sites than maxSitesPerMessage in one
// message sanction none (a pasted list or document; cards handle those), and
// paragraphs longer than maxSitedParagraph runes are pasted text, not instructions.
const (
	maxSitesPerMessage = 3
	maxSitedParagraph  = 600
)

// reNegation marks a sentence that names a site to avoid ("do not go to x.example").
var reNegation = regexp.MustCompile(`(?i)\b(not|don't|dont|never|avoid|without|instead of|except)\b|しない|しないで|行かない|使わない|開かない|避け|以外`)

// SitesInText are the sites a person's message names for the browser: URLs and bare
// domain names with an ICANN public suffix (after NFKC, so full-width letters count;
// "main.go" and "notes.txt" do not), but not from quoted lines, code blocks, long
// pasted paragraphs, sentences that say not to go there, or a URL's query; and none
// at all when the message names more than maxSitesPerMessage.
func SitesInText(text string) []string {
	text = norm.NFKC.String(text)
	var out []string
	add := func(host string) {
		s := Site(host)
		if s == "" || !strings.Contains(s, ".") && !isIPv4(s) {
			return
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, sent := range ownSentences(text) {
		if reNegation.MatchString(sent) {
			continue
		}
		urls := reTextURL.FindAllString(sent, 32)
		for _, m := range urls {
			if u, err := url.Parse(m); err == nil {
				add(u.Hostname())
			}
		}
		rest := reTextURL.ReplaceAllString(sent, " ") // a URL's path and query name no further site
		for _, m := range reTextDomain.FindAllStringSubmatch(rest, 64) {
			h := strings.TrimSuffix(m[1], ".")
			n, err := NormalizeHost(h)
			if err != nil {
				continue
			}
			if _, icann := publicsuffix.PublicSuffix(n); !icann {
				continue
			}
			if ps, _ := publicsuffix.PublicSuffix(n); ps == n {
				continue
			}
			add(n)
		}
	}
	if len(out) > maxSitesPerMessage {
		return nil
	}
	return out
}

// ownSentences are the person's own sentences: code blocks, quoted lines and long
// paragraphs left out.
func ownSentences(text string) []string {
	var out []string
	inCode := false
	for _, para := range strings.Split(text, "\n\n") {
		var keep []string
		for _, line := range strings.Split(para, "\n") {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "```") {
				inCode = !inCode
				continue
			}
			if inCode || strings.HasPrefix(t, ">") || strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") {
				continue
			}
			keep = append(keep, line)
		}
		p := strings.Join(keep, "\n")
		if utf8.RuneCountInString(p) > maxSitedParagraph {
			continue
		}
		out = append(out, reSentence.Split(p, -1)...)
	}
	return out
}

// reSentence splits sentences and clauses ("x.example, not y.example"); ASCII marks
// need a space after them, so a URL's "?" or "." never splits it.
var reSentence = regexp.MustCompile(`[!?.,;]\s+|[。！？、；\n]+`)
