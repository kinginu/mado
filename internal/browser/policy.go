package browser

import (
	"net"
	"net/netip"
	"net/url"
	"strings"

	"golang.org/x/net/idna"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/toolname"
)

// Policy is the hub's navigation and budget rule for a browser session (DESIGN §36.8
// rules 1 and 7): it is asked before an open and before every action, and the
// same lists go to the worker in browser_start. Pure over its inputs. Owned by the
// safety-tools track.
type Policy interface {
	// Navigate says whether the session may open rawURL: http(s) only, the global
	// deny list, the user's deny and allow lists, the session's allowlist. reason is
	// a fixed code ("scheme", "denied_domain", "not_allowed", "hub", "bad_url",
	// "credentials").
	Navigate(rawURL string, lists DomainLists) (ok bool, reason string)
	// Action says whether one more action fits the limits given the counts so far
	// ("turn_limit", "session_limit").
	Action(l Limits, turnCount, sessionCount int) (ok bool, reason string)
}

// DomainLists are the patterns that apply to one session. A pattern is a domain
// ("example.com" also covers its subdomains) or "*.example.com" (subdomains only).
type DomainLists struct {
	GlobalDeny   []string // hub config
	Deny, Allow  []string // the user's lists
	SessionAllow []string // the session's optional allowlist
	HubHosts     []string // the hub's own names, always refused
}

// Navigation refusal codes.
const (
	NavScheme      = "scheme"
	NavBadURL      = "bad_url"
	NavCredentials = "credentials"
	NavHub         = "hub"
	NavDenied      = "denied_domain"
	NavNotAllowed  = "not_allowed"
	LimitTurn      = "turn_limit"
	LimitSession   = "session_limit"
)

// NewPolicy is the default policy (DESIGN §36.22).
func NewPolicy() Policy { return rulePolicy{} }

type rulePolicy struct{}

func (rulePolicy) Navigate(rawURL string, l DomainLists) (bool, string) {
	host, reason := NavigationHost(rawURL)
	if reason != "" {
		return false, reason
	}
	for _, h := range l.HubHosts {
		if hh, err := NormalizeHost(stripPort(h)); err == nil && hh == host {
			return false, NavHub
		}
	}
	if anyMatch(l.GlobalDeny, host) || anyMatch(l.Deny, host) {
		return false, NavDenied
	}
	if len(l.Allow) > 0 && !anyMatch(l.Allow, host) {
		return false, NavNotAllowed
	}
	if len(l.SessionAllow) > 0 && !anyMatch(l.SessionAllow, host) {
		return false, NavNotAllowed
	}
	return true, ""
}

func (rulePolicy) Action(l Limits, turn, session int) (bool, string) {
	if l.ActionsPerTurn > 0 && turn >= l.ActionsPerTurn {
		return false, LimitTurn
	}
	if l.ActionsPerSession > 0 && session >= l.ActionsPerSession {
		return false, LimitSession
	}
	return true, ""
}

// NavigationHost checks a URL the model wants opened and returns its host in ASCII
// lower case (IP literals as is, without brackets), or the refusal code.
func NavigationHost(rawURL string) (host, reason string) {
	raw := strings.TrimSpace(rawURL)
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, "\x00\r\n\t") {
		return "", NavBadURL
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", NavBadURL
	}
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
		return "", NavScheme
	}
	if u.User != nil || strings.Contains(u.Host, "@") {
		return "", NavCredentials
	}
	h := u.Hostname()
	if h == "" {
		return "", NavBadURL
	}
	host, err = NormalizeHost(h)
	if err != nil {
		return "", NavBadURL
	}
	return host, ""
}

// NormalizeHost is a host name in IDNA ASCII lower case without a final dot; an IP
// literal is returned in its canonical form.
func NormalizeHost(h string) (string, error) {
	h = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(h), "]"), "["), ".")
	if a, err := netip.ParseAddr(h); err == nil {
		return a.Unmap().String(), nil
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.String(), nil
	}
	a, err := idna.Lookup.ToASCII(h)
	if err != nil || a == "" {
		return "", Error("bad host")
	}
	return strings.ToLower(a), nil
}

func stripPort(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		return host
	}
	return h
}

func anyMatch(patterns []string, host string) bool {
	for _, p := range patterns {
		if MatchDomain(p, host) {
			return true
		}
	}
	return false
}

// MatchDomain applies one pattern of §36.8 rule 1 to a normalised host: "example.com"
// matches it and its subdomains, "*.example.com" only the subdomains. IP literals
// match only an identical pattern.
func MatchDomain(pattern, host string) bool {
	p, err := NormalizePattern(pattern)
	if err != nil {
		p = strings.ToLower(strings.TrimSpace(pattern))
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" || p == "" {
		return false
	}
	if rest, ok := strings.CutPrefix(p, "*."); ok {
		return strings.HasSuffix(host, "."+rest)
	}
	return host == p || strings.HasSuffix(host, "."+p)
}

// ToolAllowed is the control-state rule of DESIGN §36.9 for one tool of the model:
// with control human every browser tool but the handoff answers
// owner_has_control, with control paused (or a credential fill busy) paused.
func ToolAllowed(tool, control, busy string) (ok bool, code string) {
	if tool == toolname.BrowserHandoff {
		return true, ""
	}
	switch {
	case control == proto.ControlHuman:
		return false, proto.BrowserOwnerControl
	case control == proto.ControlPaused || busy != "":
		return false, proto.BrowserPaused
	}
	return true, ""
}
