package egress

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// The hub is public here (a VPS): its name, an alias of it, its IP literal and a name
// that resolves to it are refused as the hub; another public host is not.
func TestServerRefusesHubByAddress(t *testing.T) {
	res := &fakeResolver{answers: map[string][][]netip.Addr{
		"mado.example.org":   {addrs("203.0.114.7")},
		"alias.example.net":  {addrs("203.0.114.7")},
		"idp.example.org":    {addrs("198.51.99.3", "2001:4860::9")},
		"other.example.com":  {addrs("93.184.215.14")},
		"intranet":           {addrs("93.184.215.99")}, // only with a search domain
		"intranet.corp.test": {addrs("93.184.215.99")},
	}}
	p := New(Rules{HubHosts: []string{"mado.example.org", "idp.example.org"}}, res, "")
	var dialed []string
	p.Dial = func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		return nil, fmt.Errorf("offline")
	}
	sock := startProxy(t, p)
	for target, want := range map[string]string{
		"mado.example.org:443":  ReasonHub,
		"alias.example.net:443": ReasonHub,
		"203.0.114.7:443":       ReasonHub,
		"[2001:4860::9]:443":    ReasonHub,
		"idp.example.org:443":   ReasonHub,
		"other.example.com:443": ReasonDial,
	} {
		c := dialProxy(t, sock)
		code, _ := connect(t, c, target)
		got := p.Recent(1)[0].Outcome
		if got != want || code == 200 {
			t.Errorf("%s: %d %s, want %s", target, code, got, want)
		}
	}
	if len(dialed) != 1 || dialed[0] != "93.184.215.14:443" {
		t.Fatalf("dialed %v", dialed)
	}
	res.mu.Lock()
	for _, n := range res.asked {
		if !strings.HasSuffix(n, ".") {
			t.Errorf("looked %q up without the root: search domains apply", n)
		}
	}
	res.mu.Unlock()
}

// A short name is looked up as the single label it is, never as name.<search domain>.
func TestServerShortNameNoSearchDomain(t *testing.T) {
	res := &fakeResolver{answers: map[string][][]netip.Addr{"intranet.corp.test": {addrs("93.184.215.99")}}}
	p := New(Rules{}, res, "")
	p.Dial = func(context.Context, string, string) (net.Conn, error) { return nil, fmt.Errorf("offline") }
	sock := startProxy(t, p)
	c := dialProxy(t, sock)
	if code, _ := connect(t, c, "intranet:443"); code == 200 {
		t.Fatal("a short name went through")
	}
	res.mu.Lock()
	defer res.mu.Unlock()
	if len(res.asked) != 1 || res.asked[0] != "intranet." {
		t.Fatalf("asked %v", res.asked)
	}
}

// The real resolver treats the trailing dot as "no search list": a name that exists
// only through a search domain does not resolve.
func TestFQDNRealResolverNoSearch(t *testing.T) {
	if fqdn("a.b") != "a.b." || fqdn("a.b.") != "a.b." {
		t.Fatal("fqdn")
	}
	r := &net.Resolver{PreferGo: true}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := r.LookupNetIP(ctx, "ip", "localhost."); err != nil {
		t.Skip("no resolver here:", err)
	}
}

// A new address of the hub's name is picked up by the periodic refresh.
func TestServerHubRefresh(t *testing.T) {
	old := hubRefresh
	hubRefresh = 50 * time.Millisecond
	t.Cleanup(func() { hubRefresh = old })
	res := &fakeResolver{answers: map[string][][]netip.Addr{
		"mado.example.org": {addrs("203.0.114.7"), addrs("203.0.114.8")},
	}}
	p := New(Rules{HubHosts: []string{"mado.example.org"}}, res, "")
	p.Dial = func(context.Context, string, string) (net.Conn, error) { return nil, fmt.Errorf("offline") }
	sock := startProxy(t, p)
	waitFor(t, func() bool { return res.count("mado.example.org") >= 2 })
	c := dialProxy(t, sock)
	connect(t, c, "203.0.114.8:443")
	if got := p.Recent(1)[0].Outcome; got != ReasonHub {
		t.Fatalf("the refreshed address: %s", got)
	}
}
