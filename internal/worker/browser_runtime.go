package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/egress"
	"github.com/kinginu/mado/internal/proto"
)

// The instance lifecycle on the worker (DESIGN §36.3, §36.6, §36.19). Owned by the
// runtime track: start runs the runtime, attaches (browser_attach.go) and pins the
// session; stop detaches and stops; query answers status and destinations; the
// runtime's own events (idle stop, crash, restart, blocked) become frames.

// Fixed worker texts for browser_result.message (never page content).
const (
	msgStartFailed  = "the browser could not start; see the worker's log"
	msgAttachFailed = "the browser started but the worker could not connect to it"
	msgStopFailed   = "the browser could not be stopped cleanly; see the worker's log"
	msgOverQuota    = "the browser's profile or downloads are over their size cap; clear the profile in the browser settings"
)

// bindRuntime routes the runtime's events to this manager (idempotent).
func (m *browserManager) bindRuntime() {
	if s, ok := m.rt.(interface {
		SetEventHandler(func(browser.RuntimeEvent))
	}); ok {
		s.SetEventHandler(m.onRuntimeEvent)
	}
}

// rulesFor is the proxy's rules for a session: the worker's [browser.proxy], the
// policy of browser_start, the host of hub_url and the hub's own names from the policy.
func (m *browserManager) rulesFor(p proto.BrowserPolicy) egress.Rules {
	hub := m.hubHosts()
	for _, h := range p.HubHosts {
		if len(hub) < 16 && !slices.Contains(hub, h) {
			hub = append(hub, h)
		}
	}
	return egress.Rules{Config: m.cfg.RuntimeConfig().Proxy, Allow: p.Allow, Deny: p.Deny, SessionAllow: p.SessionAllow,
		HubHosts: hub}
}

// hubHosts are the hub's names the browser may never reach.
func (m *browserManager) hubHosts() []string {
	if m.d == nil || m.d.cfg == nil || m.d.cfg.HubURL == "" {
		return nil
	}
	u, err := url.Parse(m.d.cfg.HubURL)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	return []string{u.Hostname()}
}

// touch records activity on the instance (the idle stop waits IdleTimeout from now).
func (m *browserManager) touch(in *browserInstance) {
	if m.rt != nil {
		m.rt.Touch(in.key)
	}
}

// endSession forgets what the gate kept for a browser session that ended here.
func (m *browserManager) endSession(bsid string) {
	if bsid != "" {
		m.safety().gate.Forget(bsid)
	}
}

// start answers browser_start: start or resume the instance, then attach it to the
// hub's browser session (a different session replaces the attachment).
func (m *browserManager) start(ctx context.Context, f *proto.BrowserStart) *proto.BrowserResult {
	m.bindRuntime()
	in := m.instance(f.User)
	control := f.Control
	if !proto.ValidControl(control) {
		control = proto.ControlAgent
	}
	in.mu.Lock()
	old, attached := in.bsid, in.conn != nil
	in.mu.Unlock()
	if old != "" && old != f.BrowserSessionID {
		m.detach(in)
		m.endSession(old)
		m.sendEvent(&proto.BrowserEvent{BrowserSessionID: old, Kind: proto.EvStopped, Detail: reasonDetail("replaced")})
		attached = false
	}
	in.mu.Lock()
	in.state, in.lastError = proto.BrowserStarting, ""
	in.mu.Unlock()
	ep, err := m.rt.Start(ctx, in.key, m.rulesFor(f.Policy))
	if err != nil {
		m.log.Error("browser: start failed", "user", f.User, "err", err)
		code, msg := proto.BrowserInternal, msgStartFailed
		if errors.Is(err, browser.ErrOverQuota) {
			code, msg = proto.BrowserLimit, msgOverQuota
		}
		in.mu.Lock()
		in.state, in.lastError, in.bsid = proto.BrowserError, msg, ""
		in.mu.Unlock()
		r := result(f.RequestID, code)
		r.Message = msg
		return r
	}
	in.mu.Lock()
	in.bsid, in.sessionID, in.control, in.policy = f.BrowserSessionID, f.SessionID, control, f.Policy
	in.mu.Unlock()
	if !attached {
		if err := m.attach(ctx, in, ep); err != nil && !errors.Is(err, browser.ErrNotImplemented) {
			m.log.Error("browser: attach failed", "user", f.User, "err", err)
			m.detach(in)
			in.mu.Lock()
			in.state, in.lastError, in.bsid = proto.BrowserError, msgAttachFailed, ""
			in.mu.Unlock()
			r := result(f.RequestID, proto.BrowserInternal)
			r.Message = msgAttachFailed
			return r
		}
	}
	in.mu.Lock()
	in.ep = ep
	in.state = proto.BrowserRunning
	in.mu.Unlock()
	r := result(f.RequestID, proto.BrowserOK)
	r.Data, _ = json.Marshal(map[string]any{"state": proto.BrowserRunning, "started": ep.Started.UnixMilli()})
	return r
}

// stop answers browser_stop. A stop naming a session that is no longer attached
// leaves the instance alone, unless the profile is to be cleared.
func (m *browserManager) stop(ctx context.Context, f *proto.BrowserStop) *proto.BrowserResult {
	m.bindRuntime()
	in := m.instance(f.User)
	in.mu.Lock()
	cur := in.bsid
	in.mu.Unlock()
	if f.BrowserSessionID != "" && cur != "" && f.BrowserSessionID != cur && !f.ClearProfile {
		return result(f.RequestID, proto.BrowserOK)
	}
	m.detach(in)
	m.endSession(cur)
	in.mu.Lock()
	in.state, in.bsid, in.sessionID, in.ep = proto.BrowserStopping, "", "", browser.Endpoint{}
	in.mu.Unlock()
	err := m.rt.Stop(ctx, in.key, f.ClearProfile)
	in.mu.Lock()
	in.state, in.lastError = proto.BrowserStopped, ""
	in.mu.Unlock()
	if cur != "" {
		m.sendEvent(&proto.BrowserEvent{BrowserSessionID: cur, Kind: proto.EvStopped, Detail: reasonDetail("stopped")})
	}
	if err != nil {
		m.log.Error("browser: stop failed", "user", f.User, "err", err)
		r := result(f.RequestID, proto.BrowserInternal)
		r.Message = msgStopFailed
		return r
	}
	return result(f.RequestID, proto.BrowserOK)
}

// queryStatus is browser_query status's data.
type queryStatus struct {
	State     string `json:"state"`
	Error     string `json:"error,omitempty"`
	Since     int64  `json:"since,omitempty"`
	LastUsed  int64  `json:"last_used,omitempty"`
	ProfileMB int64  `json:"profile_mb"`
	Image     string `json:"image"`
	Attached  string `json:"browser_session_id,omitempty"`
}

// query answers browser_query status and destinations (args {"n"}, default 100).
func (m *browserManager) query(ctx context.Context, f *proto.BrowserQuery) *proto.BrowserResult {
	m.bindRuntime()
	in := m.instance(f.User)
	r := result(f.RequestID, proto.BrowserOK)
	switch f.Kind {
	case proto.QueryStatus:
		st, err := m.rt.Status(ctx, in.key)
		if err != nil {
			return result(f.RequestID, proto.BrowserInternal)
		}
		in.mu.Lock()
		q := queryStatus{State: st.State, Error: in.lastError, ProfileMB: st.ProfileMB, Image: m.cfg.Image, Attached: in.bsid}
		in.mu.Unlock()
		if q.Error == "" && st.State == proto.BrowserError {
			q.Error = msgStartFailed
		}
		if q.Error == "" && m.cfg.Sandbox == "off" { // the settings page shows it with the status
			q.Error = msgSandboxOff
		}
		if !st.Since.IsZero() {
			q.Since = st.Since.UnixMilli()
		}
		if !st.LastUsed.IsZero() {
			q.LastUsed = st.LastUsed.UnixMilli()
		}
		r.Data, _ = json.Marshal(q)
	case proto.QueryDestinations:
		var a struct {
			N int `json:"n"`
		}
		if len(f.Args) > 0 && json.Unmarshal(f.Args, &a) != nil {
			return result(f.RequestID, proto.BrowserBadRequest)
		}
		if a.N <= 0 || a.N > 500 {
			a.N = 100
		}
		list := m.rt.Destinations(in.key, a.N)
		if list == nil {
			list = []egress.LogEntry{}
		}
		r.Data, _ = json.Marshal(map[string]any{"destinations": list})
		for len(r.Data) > proto.MaxBrowserData && len(list) > 1 {
			list = list[:len(list)/2]
			r.Data, _ = json.Marshal(map[string]any{"destinations": list})
		}
	default:
		return result(f.RequestID, proto.BrowserBadRequest)
	}
	return r
}

func reasonDetail(reason string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"reason": reason})
	return b
}

// byKey is the instance of a user key, nil when none.
func (m *browserManager) byKey(k browser.UserKey) *browserInstance {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, in := range m.inst {
		if in.key == k {
			return in
		}
	}
	return nil
}

// onRuntimeEvent turns what the runtime did on its own into frames.
func (m *browserManager) onRuntimeEvent(ev browser.RuntimeEvent) {
	in := m.byKey(ev.User)
	if in == nil {
		return
	}
	in.mu.Lock()
	bsid := in.bsid
	in.mu.Unlock()
	switch ev.Kind {
	case browser.RtBlocked:
		if bsid != "" && ev.Blocked != nil {
			d := reasonDetail(ev.Blocked.Outcome)
			if ev.Count > 1 || ev.Hosts > 1 { // coalesced by the runtime (browser.blockCoalescer)
				d = jsonOf(map[string]any{"reason": ev.Blocked.Outcome, "count": ev.Count, "hosts": max(ev.Hosts, 1)})
			}
			m.sendEvent(&proto.BrowserEvent{BrowserSessionID: bsid, Kind: proto.EvBlocked, Host: ev.Blocked.Host, Detail: d})
		}
		return
	case browser.RtIdleStop, browser.RtStopped:
		m.detach(in)
		m.endSession(bsid)
		in.mu.Lock()
		in.state, in.bsid, in.sessionID, in.ep = proto.BrowserStopped, "", "", browser.Endpoint{}
		in.mu.Unlock()
		if bsid != "" {
			reason := "idle"
			if ev.Kind == browser.RtStopped {
				reason = "stopped"
			}
			m.sendEvent(&proto.BrowserEvent{BrowserSessionID: bsid, Kind: proto.EvStopped, Detail: reasonDetail(reason)})
		}
	case browser.RtCrashed:
		// One crash event per loss: the connection's watcher may have sent it already.
		reported := false
		if v := in.viewOf(); v != nil {
			reported = !v.crashSent.CompareAndSwap(false, true)
		}
		m.detach(in)
		in.mu.Lock()
		in.state = proto.BrowserStarting
		in.mu.Unlock()
		if bsid != "" && !reported {
			m.sendEvent(&proto.BrowserEvent{BrowserSessionID: bsid, Kind: proto.EvCrashed, Detail: reasonDetail("restarting")})
		}
	case browser.RtRestarted:
		if bsid != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := m.attach(ctx, in, ev.Endpoint)
			cancel()
			if err != nil && !errors.Is(err, browser.ErrNotImplemented) {
				m.log.Error("browser: attach after a restart failed", "err", err)
				m.detach(in)
				in.mu.Lock()
				in.state, in.lastError = proto.BrowserError, msgAttachFailed
				in.mu.Unlock()
				m.sendStatus()
				return
			}
		}
		in.mu.Lock()
		in.state, in.ep = proto.BrowserRunning, ev.Endpoint
		in.mu.Unlock()
	case browser.RtQuota:
		m.detach(in)
		m.endSession(bsid)
		in.mu.Lock()
		in.state, in.lastError, in.bsid, in.sessionID, in.ep = proto.BrowserError, msgOverQuota, "", "", browser.Endpoint{}
		in.mu.Unlock()
		if bsid != "" {
			m.sendEvent(&proto.BrowserEvent{BrowserSessionID: bsid, Kind: proto.EvStopped, Detail: reasonDetail("quota")})
		}
	case browser.RtFailed:
		m.detach(in)
		m.endSession(bsid)
		in.mu.Lock()
		in.state, in.lastError, in.bsid, in.sessionID = proto.BrowserError, msgStartFailed, "", ""
		in.mu.Unlock()
		if bsid != "" {
			m.sendEvent(&proto.BrowserEvent{BrowserSessionID: bsid, Kind: proto.EvCrashed, Detail: reasonDetail("failed")})
		}
	default:
		return
	}
	m.sendStatus()
}
