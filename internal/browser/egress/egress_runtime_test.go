package egress

import (
	"net/netip"
	"testing"
)

func addrs(ss ...string) []netip.Addr {
	var out []netip.Addr
	for _, s := range ss {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

func TestPublicRanges(t *testing.T) {
	private := []string{
		"0.0.0.0", "0.1.2.3", "10.0.0.1", "10.255.255.255", "100.64.0.1", "100.100.100.200", "100.127.255.255",
		"127.0.0.1", "127.255.255.254", "169.254.0.1", "169.254.169.254", "172.16.0.1", "172.31.255.255",
		"192.0.0.1", "192.0.0.170", "192.0.2.1", "192.31.196.1", "192.52.193.1", "192.88.99.1", "192.168.0.1", "192.168.255.255",
		"192.175.48.1", "198.18.0.1", "198.19.255.255", "198.51.100.1", "203.0.113.1", "224.0.0.1", "239.255.255.250",
		"240.0.0.1", "255.255.255.255",
		"::", "::1", "::127.0.0.1", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "::ffff:169.254.169.254", "::ffff:0:1.1.1.1",
		"fc00::1", "fd00:ec2::254", "fd7a:115c:a1e0::1", "fe80::1", "fec0::1", "ff02::1", "ff0e::1",
		"64:ff9b::7f00:1", "64:ff9b::a00:1", "64:ff9b:1::1", "100::1",
		"2001::1", "2001:2::1", "2001:10::1", "2001:db8::1", "2002:7f00:1::1", "2002:a00:1::", "2002:c0a8:101::1",
		"3fff::1", "2620:4f:8000::1", "4000::1", "8000::1",
	}
	public := []string{
		"1.1.1.1", "8.8.8.8", "93.184.215.14", "100.63.255.255", "100.128.0.0", "172.15.255.255", "172.32.0.0",
		"192.0.1.1", "192.169.0.1", "198.17.255.255", "198.20.0.0", "223.255.255.255", "169.253.255.255",
		"::ffff:1.1.1.1", "2606:4700:4700::1111", "2001:4860:4860::8888", "2a00:1450:4001::1", "64:ff9b::808:808",
		"2002:808:808::1", "2001:200::1",
	}
	for _, s := range private {
		if Public(netip.MustParseAddr(s)) {
			t.Errorf("%s: public, want refused", s)
		}
	}
	for _, s := range public {
		if !Public(netip.MustParseAddr(s)) {
			t.Errorf("%s: refused, want public", s)
		}
	}
	if Public(netip.Addr{}) || Public(netip.MustParseAddr("2606:4700::1%eth0")) {
		t.Error("an invalid or zoned address is public")
	}
}

func TestNormalizeHost(t *testing.T) {
	cases := []struct {
		in, want string
		lit      bool
		ok       bool
	}{
		{"Example.COM", "example.com", false, true},
		{"example.com.", "example.com", false, true},
		{"EXAMPLE.com.", "example.com", false, true},
		{"bücher.example", "xn--bcher-kva.example", false, true},
		{"BÜCHER.example", "xn--bcher-kva.example", false, true},
		{"例え.テスト", "xn--r8jz45g.xn--zckzah", false, true},
		{"xn--bcher-kva.example", "xn--bcher-kva.example", false, true},
		{"_dmarc.example.com", "_dmarc.example.com", false, true},
		{"127.0.0.1", "127.0.0.1", true, true},
		{"127.0.0.1.", "127.0.0.1", true, true},
		{"2130706433", "127.0.0.1", true, true},
		{"0x7f000001", "127.0.0.1", true, true},
		{"0X7F.1", "127.0.0.1", true, true},
		{"0177.0.0.1", "127.0.0.1", true, true},
		{"017700000001", "127.0.0.1", true, true},
		{"127.1", "127.0.0.1", true, true},
		{"10.1", "10.0.0.1", true, true},
		{"192.168.257", "192.168.1.1", true, true},
		{"0xa9.0xfe.0xa9.0xfe", "169.254.169.254", true, true},
		{"0251.0376.0251.0376", "169.254.169.254", true, true},
		{"2852039166", "169.254.169.254", true, true},
		{"１２７．０．０．１", "127.0.0.1", true, true},
		{"127。0。0。1", "127.0.0.1", true, true},
		{"0x", "0.0.0.0", true, true},
		{"256.0.0.1", "", false, false},
		{"1.2.3.4.5", "", false, false},
		{"4294967296", "", false, false},
		{"09.0.0.1", "", false, false},
		{"example.123", "", false, false},
		{"[::1]", "::1", true, true},
		{"[::ffff:127.0.0.1]", "127.0.0.1", true, true},
		{"[fe80::1%25eth0]", "", false, false},
		{"fe80::1%eth0", "", false, false},
		{"::1", "::1", true, true},
		{"", "", false, false},
		{".", "", false, false},
		{"a..b", "", false, false},
		{"user@example.com", "", false, false},
		{"exa mple.com", "", false, false},
		{"example.com/x", "", false, false},
		{"[1.2.3.4]", "", false, false},
	}
	for _, c := range cases {
		h, lit, ok := NormalizeHost(c.in)
		if ok != c.ok || h != c.want || lit.IsValid() != c.lit {
			t.Errorf("NormalizeHost(%q) = %q, %v, %v; want %q, lit %v, %v", c.in, h, lit, ok, c.want, c.lit, c.ok)
		}
	}
}

func TestMatch(t *testing.T) {
	cases := []struct {
		host, pat string
		want      bool
	}{
		{"example.com", "example.com", true},
		{"www.example.com", "example.com", true},
		{"a.b.example.com", "Example.COM.", true},
		{"badexample.com", "example.com", false},
		{"example.com", "*.example.com", false},
		{"www.example.com", "*.example.com", true},
		{"xn--bcher-kva.example", "bücher.example", true},
		{"example.org", "example.com", false},
		{"com", "example.com", false},
	}
	for _, c := range cases {
		if got := Match(c.host, c.pat); got != c.want {
			t.Errorf("Match(%q, %q) = %v", c.host, c.pat, got)
		}
	}
}

func TestCheck(t *testing.T) {
	pub := addrs("93.184.215.14")
	base := Rules{HubHosts: []string{"hub.tail1234.ts.net"}, Config: Config{DenyHosts: []string{"vault.example.net"}}}
	cases := []struct {
		name   string
		rules  Rules
		host   string
		port   int
		addrs  []netip.Addr
		ok     bool
		reason string
		addr   string
	}{
		{"public", base, "example.com", 443, pub, true, "", "93.184.215.14"},
		{"public http", base, "example.com", 80, pub, true, "", "93.184.215.14"},
		{"port 22", base, "example.com", 22, pub, false, ReasonPort, ""},
		{"port 8080 default", base, "example.com", 8080, pub, false, ReasonPort, ""},
		{"port 0", base, "example.com", 0, pub, false, ReasonPort, ""},
		{"port 8443 allowed", Rules{Config: Config{Ports: []int{443, 8443}}}, "example.com", 8443, pub, true, "", "93.184.215.14"},
		{"bad host", base, "", 443, pub, false, ReasonBadHost, ""},
		{"userinfo", base, "u@example.com", 443, pub, false, ReasonBadHost, ""},
		{"hub", base, "hub.tail1234.ts.net", 443, pub, false, ReasonHub, ""},
		{"hub upper trailing dot", base, "HUB.tail1234.ts.net.", 443, pub, false, ReasonHub, ""},
		{"deny_hosts", base, "vault.example.net", 443, pub, false, ReasonHub, ""},
		{"user deny", Rules{Deny: []string{"evil.example"}}, "www.evil.example", 443, pub, false, ReasonDenied, ""},
		{"user deny idn", Rules{Deny: []string{"bücher.example"}}, "BÜCHER.example", 443, pub, false, ReasonDenied, ""},
		{"allow list miss", Rules{Allow: []string{"example.org"}}, "example.com", 443, pub, false, ReasonNotAllowed, ""},
		{"allow list hit", Rules{Allow: []string{"example.com"}}, "www.example.com", 443, pub, true, "", "93.184.215.14"},
		{"deny beats allow", Rules{Allow: []string{"example.com"}, Deny: []string{"www.example.com"}}, "www.example.com", 443, pub, false, ReasonDenied, ""},
		{"session allow miss", Rules{SessionAllow: []string{"*.example.org"}}, "example.org", 443, pub, false, ReasonNotAllowed, ""},
		{"session allow hit", Rules{SessionAllow: []string{"*.example.org"}}, "a.example.org", 443, pub, true, "", "93.184.215.14"},
		{"both lists", Rules{Allow: []string{"example.com"}, SessionAllow: []string{"example.org"}}, "example.com", 443, pub, false, ReasonNotAllowed, ""},
		{"no address", base, "example.com", 443, nil, false, ReasonDNS, ""},
		{"loopback answer", base, "rebind.example", 443, addrs("127.0.0.1"), false, ReasonPrivate, ""},
		{"mixed A one private", base, "mixed.example", 443, addrs("93.184.215.14", "10.0.0.5"), false, ReasonPrivate, ""},
		{"mixed AAAA one private", base, "mixed.example", 443, addrs("2606:4700::1", "fd00::1"), false, ReasonPrivate, ""},
		{"mixed A public AAAA private", base, "mixed.example", 443, addrs("1.1.1.1", "::1"), false, ReasonPrivate, ""},
		{"all public", base, "dual.example", 443, addrs("2606:4700::1", "1.1.1.1"), true, "", "2606:4700::1"},
		{"mapped answer", base, "m.example", 443, addrs("::ffff:192.168.1.1"), false, ReasonPrivate, ""},
		{"mapped public unmapped", base, "m.example", 443, addrs("::ffff:1.1.1.1"), true, "", "1.1.1.1"},
		{"zoned answer", base, "z.example", 443, addrs("fe80::1%eth0"), false, ReasonPrivate, ""},
		{"metadata literal", base, "169.254.169.254", 80, nil, false, ReasonPrivate, ""},
		{"metadata hex", base, "0xa9fea9fe", 80, nil, false, ReasonPrivate, ""},
		{"metadata name", base, "metadata.google.internal", 80, addrs("169.254.169.254"), false, ReasonPrivate, ""},
		{"loopback decimal", base, "2130706433", 443, nil, false, ReasonPrivate, ""},
		{"loopback octal", base, "0177.0.0.1", 443, nil, false, ReasonPrivate, ""},
		{"loopback short", base, "127.1", 443, nil, false, ReasonPrivate, ""},
		{"literal ignores answers", base, "127.0.0.1", 443, pub, false, ReasonPrivate, ""},
		{"ipv6 loopback", base, "[::1]", 443, nil, false, ReasonPrivate, ""},
		{"ipv6 zone", base, "[fe80::1%25lo]", 443, nil, false, ReasonBadHost, ""},
		{"tailnet", base, "100.101.102.103", 443, nil, false, ReasonPrivate, ""},
		{"tailnet v6", base, "[fd7a:115c:a1e0::1]", 443, nil, false, ReasonPrivate, ""},
		{"docker bridge", base, "172.17.0.1", 443, nil, false, ReasonPrivate, ""},
		{"public literal", base, "1.1.1.1", 443, nil, true, "", "1.1.1.1"},
		{"public v6 literal", base, "[2606:4700:4700::1111]", 443, nil, true, "", "2606:4700:4700::1111"},
		{"allow list for ip", Rules{Allow: []string{"example.com"}}, "1.1.1.1", 443, nil, false, ReasonNotAllowed, ""},
	}
	for _, c := range cases {
		d := c.rules.Check(c.host, c.port, c.addrs)
		if d.OK != c.ok || d.Reason != c.reason || (c.addr != "" && d.Addr.String() != c.addr) {
			t.Errorf("%s: Check(%q, %d) = %+v; want ok %v reason %q addr %s", c.name, c.host, c.port, d, c.ok, c.reason, c.addr)
		}
	}
}

func TestCheckTestAllow(t *testing.T) {
	r := Rules{Config: Config{TestAllow: []string{"127.0.0.1:8781"}, Ports: []int{80, 443, 8781}}}
	t.Setenv(TestEnv, "")
	if d := r.Check("127.0.0.1", 8781, nil); d.OK {
		t.Fatal("test_allow honoured without MADO_BROWSER_TEST=1")
	}
	t.Setenv(TestEnv, "1")
	if d := r.Check("127.0.0.1", 8781, nil); !d.OK || !d.Test {
		t.Fatalf("test_allow with the variable: %+v", d)
	}
	if d := r.Check("localhost", 8781, addrs("127.0.0.1")); !d.OK {
		t.Fatalf("a name resolving to the listed address: %+v", d)
	}
	for _, c := range []struct {
		host string
		port int
	}{{"127.0.0.1", 8782}, {"127.0.0.2", 8781}, {"[::1]", 8781}} {
		if d := r.Check(c.host, c.port, nil); d.OK {
			t.Errorf("%s:%d let through: only the exact pair may pass", c.host, c.port)
		}
	}
	// the list alone is not enough for the port: ports still apply
	r.Config.Ports = nil
	if d := r.Check("127.0.0.1", 8781, nil); d.OK || d.Reason != ReasonPort {
		t.Errorf("ports ignored: %+v", d)
	}
}
