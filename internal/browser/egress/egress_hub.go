package egress

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

// hubRefresh is how often the hub's names are looked up again; a variable for tests.
var hubRefresh = 5 * time.Minute

// hubAddrs keeps the addresses of the hub's names, so an alias or an IP literal of
// the hub is refused like its name. Each lookup keeps the previous answer too, so a
// round-robin name does not slip through between two refreshes.
type hubAddrs struct {
	mu    sync.Mutex
	names []string
	cur   map[netip.Addr]bool
	prev  map[netip.Addr]bool
	ready chan struct{} // closed when the names in force were looked up once
	gen   int
}

// set starts a lookup when the names changed; it never blocks.
func (h *hubAddrs) set(p *Proxy, names []string) {
	norm := make([]string, 0, len(names))
	for _, n := range names {
		if s, _, ok := NormalizeHost(strings.TrimPrefix(n, "*.")); ok && !slices.Contains(norm, s) {
			norm = append(norm, s)
		}
	}
	slices.Sort(norm)
	h.mu.Lock()
	if h.ready != nil && slices.Equal(norm, h.names) {
		h.mu.Unlock()
		return
	}
	h.names, h.gen = norm, h.gen+1
	h.ready = make(chan struct{})
	gen, ready := h.gen, h.ready
	h.mu.Unlock()
	go h.lookup(p, norm, gen, ready)
}

// lookup resolves every name as fully qualified (no search domains).
func (h *hubAddrs) lookup(p *Proxy, names []string, gen int, ready chan struct{}) {
	got := map[netip.Addr]bool{}
	for _, n := range names {
		if a, err := netip.ParseAddr(n); err == nil {
			got[a.Unmap()] = true
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), resolveTimeout)
		as, err := p.res.LookupNetIP(ctx, "ip", fqdn(n))
		cancel()
		if err == nil {
			for _, a := range as {
				got[a.Unmap()] = true
			}
		}
	}
	h.mu.Lock()
	if h.gen == gen {
		h.prev, h.cur = h.cur, got
	}
	h.mu.Unlock()
	select {
	case <-ready:
	default:
		close(ready)
	}
}

// refresh looks the names in force up again (the proxy's ticker).
func (h *hubAddrs) refresh(p *Proxy) {
	h.mu.Lock()
	names, gen, ready := h.names, h.gen, h.ready
	h.mu.Unlock()
	if ready != nil && len(names) > 0 {
		h.lookup(p, names, gen, ready)
	}
}

// hit reports whether any address is the hub's; it waits for the first lookup of
// the names in force (at most resolveTimeout), so a start cannot race it.
func (h *hubAddrs) hit(ctx context.Context, addrs []netip.Addr) bool {
	h.mu.Lock()
	ready := h.ready
	h.mu.Unlock()
	if ready != nil {
		t := time.NewTimer(resolveTimeout)
		select {
		case <-ready:
		case <-t.C:
		case <-ctx.Done():
		}
		t.Stop()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, a := range addrs {
		if h.cur[a.Unmap()] || h.prev[a.Unmap()] {
			return true
		}
	}
	return false
}

// fqdn makes a name absolute, so the resolver applies no search domain: a short name
// must not become an internal host.
func fqdn(name string) string {
	if strings.HasSuffix(name, ".") {
		return name
	}
	return name + "."
}
