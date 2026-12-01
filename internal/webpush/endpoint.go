package webpush

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strings"
)

// DefaultHosts are the browsers' push services: FCM, Mozilla autopush, Apple and
// WNS. A leading "*." matches any subdomain.
var DefaultHosts = []string{
	"fcm.googleapis.com",
	"android.googleapis.com",
	"updates.push.services.mozilla.com",
	"push.services.mozilla.com",
	"web.push.apple.com",
	"*.push.apple.com",
	"*.notify.windows.com",
}

// MaxEndpoint bounds the endpoint URL.
const MaxEndpoint = 2048

// ValidateEndpoint checks a browser-supplied endpoint before any call (DESIGN §31.9);
// the resolved addresses are checked again when the connection is dialled.
func ValidateEndpoint(raw string, hosts []string, anyHost bool) error {
	if len(raw) > MaxEndpoint {
		return errors.New("endpoint too long")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("endpoint is not a URL")
	}
	if u.Scheme != "https" {
		return errors.New("endpoint must be https")
	}
	if u.User != nil {
		return errors.New("endpoint must not carry credentials")
	}
	if p := u.Port(); p != "" && p != "443" {
		return errors.New("endpoint must use port 443")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if _, err := netip.ParseAddr(host); err == nil || net.ParseIP(host) != nil {
		return errors.New("endpoint must name a host, not an address")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || !strings.Contains(host, ".") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".ts.net") {
		return errors.New("endpoint host is not public")
	}
	if anyHost || HostAllowed(host, hosts) {
		return nil
	}
	return errors.New("endpoint host " + host + " is not a known push service")
}

// HostAllowed matches host against the list ("*.example.com" matches subdomains).
func HostAllowed(host string, hosts []string) bool {
	host = strings.ToLower(host)
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if rest, ok := strings.CutPrefix(h, "*."); ok {
			if strings.HasSuffix(host, "."+rest) {
				return true
			}
		} else if host == h {
			return true
		}
	}
	return false
}
