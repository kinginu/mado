package egress

import (
	"net"
	"strings"
	"sync/atomic"
	"time"
)

// Upstream slots, sized for real pages (a heavy page opens 150 connections to 60
// hosts within seconds, most of them idle afterwards):
//
//   - only an active slot counts toward max_conns: a plain request in flight or a
//     tunnel with traffic within activeWindow; Chromium's own background hosts
//     (component updates) never count;
//   - a host has at most conns_per_host slots (a browser opens 6 per host);
//   - when a limit is reached the longest-idle tunnel (of that host for the host
//     limit) is closed to make room: browsers reopen idle connections transparently;
//   - the top-level page's host and the session's allowed sites may go maxConns/4
//     beyond max_conns;
//   - hardSlots() bounds all slots, idle or not, whatever the page does.
var activeWindow = 10 * time.Second

// backgroundHosts are Chromium's own update and safety hosts (DESIGN §36.19).
var backgroundHosts = []string{"update.googleapis.com", "gvt1.com", "clients2.google.com", "clients2.googleusercontent.com",
	"edgedl.me.gvt1.com", "dl.google.com", "redirector.gvt1.com", "safebrowsing.googleapis.com"}

func isBackground(host string) bool {
	for _, b := range backgroundHosts {
		if host == b || strings.HasSuffix(host, "."+b) {
			return true
		}
	}
	return false
}

// hardSlots bounds every upstream connection of one instance.
func hardSlots(cfg Config) int { return 4 * cfg.MaxConns }

// slot is one upstream connection's place.
type slot struct {
	p          *Proxy
	host       string
	background bool
	plain      bool         // a plain request: active until released
	last       atomic.Int64 // unix nanos of the last byte either way
	conns      []net.Conn   // a tunnel's two ends, closed on eviction
	done       bool         // released (p.mu)
}

func (s *slot) touch() { s.last.Store(time.Now().UnixNano()) }

func (s *slot) idle(now time.Time) time.Duration { return now.Sub(time.Unix(0, s.last.Load())) }

// tunnel records a tunnel's two ends, so an eviction can close them.
func (s *slot) tunnel(a, b net.Conn) {
	s.p.mu.Lock()
	s.conns = []net.Conn{a, b}
	s.p.mu.Unlock()
}

// release frees the slot; safe to call twice.
func (s *slot) release() {
	s.p.mu.Lock()
	s.p.dropLocked(s)
	s.p.mu.Unlock()
}

func (p *Proxy) dropLocked(s *slot) {
	if s.done {
		return
	}
	s.done = true
	delete(p.slots, s)
	if p.perHost[s.host]--; p.perHost[s.host] <= 0 {
		delete(p.perHost, s.host)
	}
}

// SetPriority names the hosts whose connections go before others at the cap: the
// top-level page's host, given by the worker from the browser's navigations.
func (p *Proxy) SetPriority(hosts []string) {
	m := map[string]bool{}
	for _, h := range hosts {
		if n, _, ok := NormalizeHost(h); ok {
			m[n] = true
		}
	}
	p.mu.Lock()
	p.priority = m
	p.mu.Unlock()
}

// prioritized: the host or a domain it belongs to is on the priority list (the
// page's host and the chat's sanctioned sites). Called with p.mu held.
func (p *Proxy) prioritized(host string) bool {
	for h := host; h != ""; {
		if p.priority[h] {
			return true
		}
		i := strings.IndexByte(h, '.')
		if i < 0 {
			break
		}
		h = h[i+1:]
	}
	return false
}

// acquire takes an upstream slot for host, closing idle tunnels to make room; false
// when the instance is at capacity (ReasonLimit).
func (p *Proxy) acquire(host string, r *Rules, plain bool) (*slot, bool) {
	cfg := r.Config
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.slots == nil {
		p.slots = map[*slot]struct{}{}
	}
	s := &slot{p: p, host: host, background: isBackground(host), plain: plain}
	s.touch()
	// The host's own limit: make room by closing its longest-idle tunnel.
	if p.perHost[host] >= cfg.ConnsPerHost && !p.evictLocked(now, func(o *slot) bool { return o.host == host }) {
		return nil, false
	}
	if len(p.slots) >= hardSlots(cfg) && !p.evictLocked(now, nil) {
		return nil, false
	}
	if !s.background {
		active := 0
		for o := range p.slots {
			if !o.background && (o.plain || o.idle(now) < activeWindow) {
				active++
			}
		}
		limit := cfg.MaxConns
		if p.prioritized(host) || matchAny(host, r.SessionAllow) {
			limit += cfg.MaxConns / 4
		}
		if active >= limit {
			return nil, false
		}
	}
	p.slots[s] = struct{}{}
	p.perHost[host]++
	return s, true
}

// evictLocked closes the longest-idle tunnel that matches (idle beyond
// activeWindow) and frees its slot; false when there is none.
func (p *Proxy) evictLocked(now time.Time, match func(*slot) bool) bool {
	var victim *slot
	for o := range p.slots {
		if o.plain || len(o.conns) == 0 || o.idle(now) < activeWindow || (match != nil && !match(o)) {
			continue
		}
		if victim == nil || o.last.Load() < victim.last.Load() {
			victim = o
		}
	}
	if victim == nil {
		return false
	}
	for _, c := range victim.conns {
		c.Close()
	}
	p.dropLocked(victim)
	p.evicted.Add(1)
	return true
}

// Stats are the proxy's slot counts (tests, measurements).
type Stats struct {
	Slots, Active, Evicted int
}

func (p *Proxy) Stats() Stats {
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	st := Stats{Slots: len(p.slots), Evicted: int(p.evicted.Load())}
	for o := range p.slots {
		if o.plain || o.idle(now) < activeWindow {
			st.Active++
		}
	}
	return st
}
