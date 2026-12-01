package vault

import (
	"errors"
	"net"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"

	"github.com/kinginu/mado/internal/proto"
)

// URI matching after Bitwarden's match types, a little stricter (the rules are listed
// in DESIGN §32.7).

var (
	errNoMatch          = errors.New("the page does not match the item's URIs")
	errMatchUnsupported = errors.New("only a regular-expression URI could match")
)

// itemURI parses a saved URI; one without a scheme is taken as https.
func itemURI(s string) *url.URL {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return nil
	}
	return u
}

// baseDomain is the registrable domain (example.co.uk); an address or a single
// label is its own base.
func baseDomain(host string) string {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if net.ParseIP(host) != nil || !strings.Contains(host, ".") {
		return host
	}
	b, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return host
	}
	return b
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "http" {
		return "80"
	}
	return "443"
}

// Matches checks the page's top-frame URL against the item's URIs.
func Matches(pageURL string, uris []URI) error {
	page, err := url.Parse(pageURL)
	if err != nil || (page.Scheme != "https" && page.Scheme != "http") || page.Hostname() == "" || page.User != nil {
		return errNoMatch
	}
	pageOrigin := proto.CanonicalOrigin(pageURL)
	unsupported := false
	for _, u := range uris {
		m := MatchDomain
		if u.Match != nil {
			m = *u.Match
		}
		if m == MatchNever {
			continue
		}
		if m == MatchRegex {
			unsupported = true
			continue
		}
		iu := itemURI(u.URI)
		if iu == nil || (page.Scheme == "http" && iu.Scheme != "http") {
			continue
		}
		ph, ih := strings.ToLower(page.Hostname()), strings.ToLower(iu.Hostname())
		switch m {
		case MatchDomain:
			if baseDomain(ph) == baseDomain(ih) {
				return nil
			}
		case MatchHost:
			if ph == ih && effectivePort(page) == effectivePort(iu) {
				return nil
			}
		case MatchStartsWith:
			if strings.Contains(u.URI, "://") && proto.CanonicalOrigin(u.URI) == pageOrigin && strings.HasPrefix(pageURL, u.URI) {
				return nil
			}
		case MatchExact:
			if pageURL == u.URI {
				return nil
			}
		}
	}
	if unsupported {
		return errMatchUnsupported
	}
	return errNoMatch
}

// MatchesOrigin is Matches for an origin alone (the listing): starts-with and exact
// URIs count when their origin is the origin.
func MatchesOrigin(origin string, uris []URI) bool {
	o := proto.CanonicalOrigin(origin)
	if o == "" {
		return false
	}
	var loose []URI
	for _, u := range uris {
		if u.Match != nil && (*u.Match == MatchStartsWith || *u.Match == MatchExact) {
			if proto.CanonicalOrigin(u.URI) == o && strings.Contains(u.URI, "://") {
				return true
			}
			continue
		}
		loose = append(loose, u)
	}
	return Matches(o+"/", loose) == nil
}

// Origins are the origins an item's URIs name, for the listing (never URIs excluded).
func Origins(uris []URI) []string {
	var out []string
	for _, u := range uris {
		if u.Match != nil && *u.Match == MatchNever {
			continue
		}
		iu := itemURI(u.URI)
		if iu == nil {
			continue
		}
		if o := proto.CanonicalOrigin(iu.Scheme + "://" + iu.Host); o != "" && !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}
