// Package egress is the browser's only way out (DESIGN §36.5): an HTTP and CONNECT
// forward proxy in the worker, one listener per user instance on a Unix socket the
// container reaches through its in-container bridge. It resolves names itself,
// refuses non-public addresses, the hub's own name and the user's denied domains, dials
// the vetted address (no second lookup), logs destination hosts and caps connections.
// Owned by the runtime track.
package egress

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/idna"
)

// ErrNotImplemented is kept for callers that matched the stub's error.
var ErrNotImplemented = errors.New("egress: not implemented yet")

// TestEnv is the environment variable that must be "1" for Config.TestAllow to count.
const TestEnv = "MADO_BROWSER_TEST"

// Config is [browser.proxy] in worker.toml.
type Config struct {
	MaxConns     int           // active upstream connections per instance (default 256; idle tunnels do not count)
	ConnsPerHost int           // upstream connections per destination host (default 12)
	IdleTimeout  time.Duration // a tunnel without traffic either way is closed (default 1 min)
	DenyHosts    []string      // always refused (the hub's public name is added by the worker)
	Ports        []int         // destination ports allowed (default 80, 443)
	// ConnRate and RequestRate cap new client connections and requests per second
	// (default 50 and 100, bursts of four times that); beyond them callers wait.
	ConnRate    int
	RequestRate int
	// TestAllow lets exactly these address:port pairs through although they are not
	// public (the local test sites). Refused unless the worker runs with
	// MADO_BROWSER_TEST=1, so a production config cannot open the LAN by mistake.
	TestAllow []string
}

// Defaults are the values Config's zero fields stand for.
var Defaults = Config{MaxConns: 256, ConnsPerHost: 12, IdleTimeout: time.Minute, Ports: []int{80, 443}, ConnRate: 50,
	RequestRate: 100}

// WithDefaults fills the zero fields in.
func (c Config) WithDefaults() Config {
	if c.MaxConns <= 0 {
		c.MaxConns = Defaults.MaxConns
	}
	if c.ConnsPerHost <= 0 {
		c.ConnsPerHost = Defaults.ConnsPerHost
	}
	if c.IdleTimeout <= 0 {
		c.IdleTimeout = Defaults.IdleTimeout
	}
	if len(c.Ports) == 0 {
		c.Ports = Defaults.Ports
	}
	if c.ConnRate <= 0 {
		c.ConnRate = Defaults.ConnRate
	}
	if c.RequestRate <= 0 {
		c.RequestRate = Defaults.RequestRate
	}
	return c
}

// TestMode reports whether the process runs with MADO_BROWSER_TEST=1.
func TestMode() bool { return os.Getenv(TestEnv) == "1" }

// Rules are one instance's effective rules: the worker's config plus the user's and
// the session's domain lists from browser_start.
type Rules struct {
	Config       Config
	Allow        []string // non-empty: only these domains (and their subdomains)
	Deny         []string
	SessionAllow []string // non-empty: also only these
	HubHosts     []string // the hub's names, always refused
}

// Refusal reasons (Decision.Reason and LogEntry.Outcome).
const (
	ReasonBadHost      = "bad_host"
	ReasonPort         = "port"
	ReasonHub          = "hub"
	ReasonDenied       = "denied_domain"
	ReasonNotAllowed   = "not_allowed"
	ReasonPrivate      = "private_address"
	ReasonDNS          = "dns"         // the name did not resolve
	ReasonMethod       = "method"      // a method or scheme the proxy does not carry
	ReasonLimit        = "limit"       // max_conns or conns_per_host reached
	ReasonDial         = "dial_failed" // the vetted address did not answer
	OutcomeOK          = "ok"
	OutcomeTestAllowed = "test_allow" // let through by test_allow (MADO_BROWSER_TEST=1)
)

// Decision is the outcome of Check.
type Decision struct {
	OK     bool
	Reason string     // one of the Reason constants when !OK
	Addr   netip.Addr // the vetted address to dial when OK
	// Addrs are all vetted addresses in resolver order (Addr first); the server tries
	// them in turn and never looks the name up again.
	Addrs []netip.Addr
	// Test is set when test_allow let a non-public address through.
	Test bool
}

// Check decides one destination after resolution: host as the client named it, port,
// and the resolved addresses (in order). An IP literal host is checked as itself and
// addrs are ignored. Pure but for reading MADO_BROWSER_TEST for test_allow.
func (r *Rules) Check(host string, port int, addrs []netip.Addr) Decision {
	cfg := r.Config.WithDefaults()
	_, lit, reason := r.CheckName(host, port)
	if reason != "" {
		return Decision{Reason: reason}
	}
	if lit.IsValid() {
		addrs = []netip.Addr{lit}
	}
	if len(addrs) == 0 {
		return Decision{Reason: ReasonDNS}
	}
	test := false
	for _, a := range addrs {
		if !a.IsValid() || a.Zone() != "" {
			return Decision{Reason: ReasonPrivate}
		}
		if Public(a) {
			continue
		}
		if !testAllowed(cfg.TestAllow, a, port) {
			return Decision{Reason: ReasonPrivate}
		}
		test = true
	}
	out := make([]netip.Addr, len(addrs))
	for i, a := range addrs {
		out[i] = a.Unmap()
	}
	return Decision{OK: true, Addr: out[0], Addrs: out, Test: test}
}

// CheckName is steps 1 to 3 of DESIGN §36.5 (host, port, the hub, the domain lists),
// so the server refuses a denied name before it looks it up. h is the normalised
// host, lit the address of an IP literal; reason is "" when the name may proceed.
func (r *Rules) CheckName(host string, port int) (h string, lit netip.Addr, reason string) {
	cfg := r.Config.WithDefaults()
	h, lit, ok := NormalizeHost(host)
	if !ok {
		return "", netip.Addr{}, ReasonBadHost
	}
	if port <= 0 || port > 65535 || !slices.Contains(cfg.Ports, port) {
		return h, lit, ReasonPort
	}
	for _, list := range [][]string{r.HubHosts, cfg.DenyHosts} {
		if matchAny(h, list) {
			return h, lit, ReasonHub
		}
	}
	if matchAny(h, r.Deny) {
		return h, lit, ReasonDenied
	}
	if len(r.Allow) > 0 && !matchAny(h, r.Allow) {
		return h, lit, ReasonNotAllowed
	}
	if len(r.SessionAllow) > 0 && !matchAny(h, r.SessionAllow) {
		return h, lit, ReasonNotAllowed
	}
	return h, lit, ""
}

// testAllowed: the exact address:port is listed and the process runs in test mode.
func testAllowed(list []string, a netip.Addr, port int) bool {
	if len(list) == 0 || !TestMode() {
		return false
	}
	want := netip.AddrPortFrom(a.Unmap(), uint16(port))
	for _, e := range list {
		if ap, err := netip.ParseAddrPort(strings.TrimSpace(e)); err == nil && ap.Addr().Unmap() == want.Addr() && ap.Port() == want.Port() {
			return true
		}
	}
	return false
}

// NormalizeHost canonicalises a host as a browser would: lower case, no trailing dot,
// IDNA to ASCII, IPv4 in the WHATWG numeric forms (decimal, octal, hex, fewer parts)
// and bracketed IPv6. lit is set for an IP literal. Zone ids and userinfo are refused.
func NormalizeHost(host string) (h string, lit netip.Addr, ok bool) {
	host = strings.TrimSpace(host)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
		a, err := netip.ParseAddr(host)
		if err != nil || !a.Is6() || a.Zone() != "" {
			return "", netip.Addr{}, false
		}
		return a.Unmap().String(), a.Unmap(), true
	}
	if host == "" || len(host) > 253 || strings.ContainsAny(host, "@%/\\ \t\r\n?#[]") {
		return "", netip.Addr{}, false
	}
	if strings.Contains(host, ":") { // an unbracketed IPv6 literal
		a, err := netip.ParseAddr(host)
		if err != nil || a.Zone() != "" {
			return "", netip.Addr{}, false
		}
		return a.Unmap().String(), a.Unmap(), true
	}
	low := strings.ToLower(host)
	if !isASCII(low) { // IDNA mapping first, as browsers do (fullwidth digits, 。)
		m, err := idna.Lookup.ToASCII(low)
		if err != nil || m == "" {
			return "", netip.Addr{}, false
		}
		low = m
	}
	if endsInNumber(low) {
		a, ok := parseWHATWGIPv4(low)
		if !ok {
			return "", netip.Addr{}, false
		}
		return a.String(), a, true
	}
	a := strings.TrimSuffix(low, ".")
	if a == "" || len(a) > 253 {
		return "", netip.Addr{}, false
	}
	for _, l := range strings.Split(a, ".") {
		if l == "" || len(l) > 63 {
			return "", netip.Addr{}, false
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return "", netip.Addr{}, false
			}
		}
	}
	return a, netip.Addr{}, true
}

// normPattern canonicalises a domain pattern the way browser.NormalizePattern does.
func normPattern(p string) (base string, wild bool) {
	p = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(p), "."))
	wild = strings.HasPrefix(p, "*.")
	p = strings.TrimPrefix(p, "*.")
	if a, err := idna.Lookup.ToASCII(p); err == nil {
		p = a
	}
	return p, wild
}

// Match reports whether host (normalised) matches a pattern: "example.com" covers the
// host and its subdomains, "*.example.com" only the subdomains (DESIGN §36.8 rule 1).
func Match(host, pattern string) bool {
	base, wild := normPattern(pattern)
	if base == "" {
		return false
	}
	if host == base {
		return !wild
	}
	return strings.HasSuffix(host, "."+base)
}

func matchAny(host string, patterns []string) bool {
	for _, p := range patterns {
		if Match(host, p) {
			return true
		}
	}
	return false
}

// LogEntry is one line of the destination log (JSON lines, DESIGN §36.5).
type LogEntry struct {
	Time    time.Time `json:"time"`
	Host    string    `json:"host"` // the host only, never a path or a query
	Port    int       `json:"port"`
	Addr    string    `json:"addr,omitempty"`
	Outcome string    `json:"outcome"` // "ok", "test_allow" or a Decision.Reason
	Bytes   int64     `json:"bytes,omitempty"`
}

// Resolver looks names up (net.DefaultResolver in production, a fake in tests).
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Server is one instance's proxy.
type Server interface {
	// Serve accepts on ln until ctx ends or Close.
	Serve(ctx context.Context, ln net.Listener) error
	// SetRules replaces the rules (a new browser_start, a changed domain list).
	SetRules(r Rules)
	// Recent returns the newest log entries, newest first.
	Recent(n int) []LogEntry
	Close() error
}

// NewServer builds a proxy; res nil = net.DefaultResolver, logPath "" = no log file.
func NewServer(r Rules, res Resolver, logPath string) Server { return New(r, res, logPath) }
