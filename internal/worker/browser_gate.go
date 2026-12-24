package worker

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/proto"
)

// The worker's safety gate (DESIGN §36.8, §36.9, §36.22). Owned by the safety-tools
// track: control applies the hub's control state (aborting a running wait when it
// leaves agent); gate is the one check between a browser_action and the Actor: the
// control state, secret fields, the classifier (m.cls), an approval's fingerprint
// against the live page, the session's action cap, and the log line. The actions
// track calls gate for every action, mutating or not, with the target it just
// resolved, and runs a wait under waitContext.

// gateState is the manager's gate and the cancel functions of running waits.
type gateState struct {
	gate  *browser.Gate
	mu    sync.Mutex
	waits map[*browserInstance]map[int]context.CancelFunc
	next  int
}

func newGateState() *gateState {
	return &gateState{gate: browser.NewGate(), waits: map[*browserInstance]map[int]context.CancelFunc{}}
}

func (m *browserManager) safety() *gateState { return m.safe }

// control answers browser_control: records the state; leaving agent aborts a running
// wait (an action already in flight completes).
func (m *browserManager) control(ctx context.Context, in *browserInstance, f *proto.BrowserControl) {
	if !proto.ValidControl(f.Control) {
		return
	}
	in.mu.Lock()
	prev := in.control
	in.control = f.Control
	in.mu.Unlock()
	if f.Control != proto.ControlAgent {
		m.abortWaits(in)
	}
	if prev != f.Control && m.log != nil {
		m.log.Info("browser control", "user_key", in.key, "browser_session", f.BrowserSessionID, "control", f.Control)
	}
}

// waitContext is the context of a wait: cancelled when control leaves agent.
func (m *browserManager) waitContext(ctx context.Context, in *browserInstance) (context.Context, context.CancelFunc) {
	st := m.safety()
	wctx, cancel := context.WithCancel(ctx)
	st.mu.Lock()
	st.next++
	id := st.next
	if st.waits[in] == nil {
		st.waits[in] = map[int]context.CancelFunc{}
	}
	st.waits[in][id] = cancel
	st.mu.Unlock()
	in.mu.Lock()
	agent := in.control == proto.ControlAgent && in.busy == ""
	in.mu.Unlock()
	if !agent {
		cancel()
	}
	return wctx, func() {
		cancel()
		st.mu.Lock()
		delete(st.waits[in], id)
		st.mu.Unlock()
	}
}

func (m *browserManager) abortWaits(in *browserInstance) {
	st := m.safety()
	st.mu.Lock()
	var cs []context.CancelFunc
	for _, c := range st.waits[in] {
		cs = append(cs, c)
	}
	st.mu.Unlock()
	for _, c := range cs {
		c()
	}
}

// gate decides one action before it runs: nil lets it run, else the result to send
// (owner_has_control, paused, limit, secret_field, needs_approval with Pending and the
// crop, navigated, stale_ref, refused for a used approval).
func (m *browserManager) gate(ctx context.Context, in *browserInstance, a browser.Action, t *browser.Target,
	p browser.PageContext, approved *proto.BrowserApproved, requestID string) *proto.BrowserResult {
	in.mu.Lock()
	gi := browser.GateInput{BrowserSessionID: in.bsid, TabID: in.tab.ID, Control: in.control, Busy: in.busy, Action: a,
		Target: t, Focus: browser.FocusOf(ctx), Page: p, Approved: approved,
		Lists:      browser.DomainLists{Allow: in.policy.Allow, Deny: in.policy.Deny, SessionAllow: in.policy.SessionAllow},
		MaxActions: in.policy.MaxActions, AskNewSites: in.policy.AskNewSites, Sites: browser.Sites(in.policy.Sites)}
	act := in.act
	in.mu.Unlock()
	gi.AfterUpload = in.uploadCovers(p)
	d := m.safety().gate.Check(m.cls, gi)
	if d.Run && d.Verdict.Reason == browser.ReasonAfterUpload {
		in.mu.Lock()
		in.uploaded = nil // one submission per approved upload
		in.mu.Unlock()
	}
	if d.Run {
		return nil // action writes the action's one log line after it ran
	}
	m.logGate(in, gi, d)
	r := result(requestID, d.Code)
	r.Message = d.Message
	r.Host = p.Host
	if d.Pending != nil {
		in.mu.Lock()
		if in.pendingAt == nil {
			in.pendingAt = map[string]time.Time{}
		}
		for len(in.pendingAt) >= 64 { // drop the oldest, keep the rest
			old, at := "", time.Time{}
			for k, t := range in.pendingAt {
				if old == "" || t.Before(at) {
					old, at = k, t
				}
			}
			delete(in.pendingAt, old)
		}
		in.pendingAt[d.Pending.Fingerprint] = time.Now()
		in.mu.Unlock()
		r.Pending = d.Pending
		if t != nil && act != nil && !m.captureBlocked(in) {
			if crop, err := act.Crop(ctx, *t); err == nil && len(crop) <= maxCrop {
				r.Pending.Crop = crop
			}
		}
	}
	return r
}

// maxCrop is the largest crop sent with a pending action (DESIGN §36.8).
const maxCrop = 200 << 10

// logGate writes the worker's line of a refused action: never a typed value.
func (m *browserManager) logGate(in *browserInstance, gi browser.GateInput, d browser.GateDecision) {
	if m.log == nil {
		return
	}
	target := ""
	if gi.Target != nil {
		target, _ = browser.CapRunes(gi.Target.Role+" "+gi.Target.Name, 120)
	}
	outcome := d.Code
	approval := ""
	if gi.Approved != nil {
		approval = gi.Approved.ApprovalID
	}
	m.log.Info("browser action", "user_key", in.key, "browser_session", gi.BrowserSessionID, "action", string(gi.Action.Kind),
		"target", target, "host", gi.Page.Host, "control", gi.Control, "class", string(d.Verdict.Class), "reason", d.Verdict.Reason,
		"outcome", outcome, "approval", approval)
}

// --- the navigation rule (DESIGN §36.26)

// blockedNav is a top-level navigation the worker stopped before its request left.
type blockedNav struct {
	url, method string
	at          time.Time
}

// setSites takes the hub's sanctioned set as of an action (the owner may have taken
// a site back) plus the sites of the person's own recent navigations, which the hub
// may not have recorded yet.
func (in *browserInstance) setSites(hub []string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	sites := append([]string(nil), hub...)
	for s, at := range in.personSites {
		if time.Since(at) > 2*time.Minute {
			delete(in.personSites, s)
			continue
		}
		if !slices.Contains(sites, s) {
			sites = append(sites, s)
		}
	}
	in.policy.Sites = sites
}

// addSites merges sites into the instance's sanctioned set.
func (in *browserInstance) addSites(sites []string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	for _, s := range sites {
		if s != "" && !slices.Contains(in.policy.Sites, s) && len(in.policy.Sites) < 1000 {
			in.policy.Sites = append(in.policy.Sites, s)
		}
	}
}

// stopNavigation decides a top-level document request of the tab: true stops it
// (the rule is on, the model or the page drives, and the site is not sanctioned).
// The person's own navigations always run, and sanction their site locally at once.
func (m *browserManager) stopNavigation(in *browserInstance, rawURL, method string) bool {
	in.mu.Lock()
	on, control, sites := in.policy.AskNewSites, in.control, browser.Sites(in.policy.Sites)
	in.mu.Unlock()
	if !on || sites.AllowsURL(rawURL) {
		return false
	}
	if control == proto.ControlHuman {
		if in.personNavigating() { // the person's own navigation sanctions its site
			site := browser.SiteOfURL(rawURL)
			in.addSites([]string{site})
			in.mu.Lock()
			if in.personSites == nil {
				in.personSites = map[string]time.Time{}
			}
			in.personSites[site] = time.Now()
			in.mu.Unlock()
		}
		return false // never stopped while the person has control
	}
	in.mu.Lock()
	in.blocked = &blockedNav{url: rawURL, method: method, at: time.Now()}
	in.mu.Unlock()
	return true
}

// newSiteAfter turns an action's result into new_site when the tab ended on a site
// not sanctioned for the chat, or a navigation was stopped while it ran.
func (m *browserManager) newSiteAfter(ctx context.Context, in *browserInstance, snap browser.Snapshotter, r *proto.BrowserResult,
	fromHost string, start time.Time) *proto.BrowserResult {
	in.mu.Lock()
	on, sites, bl := in.policy.AskNewSites, browser.Sites(in.policy.Sites), in.blocked
	in.mu.Unlock()
	if !on {
		return r
	}
	p := &proto.BrowserPending{Class: string(browser.ClassOther), Reason: browser.ReasonNewSite, NavFrom: "redirect", NavFromHost: fromHost}
	if bl != nil && !bl.at.Before(start) {
		p.NavURL, p.NavMethod = bl.url, bl.method
	} else if pcx, ok := snap.(browser.PageContexter); ok {
		pc, err := pcx.PageContext(ctx)
		if err != nil || sites.AllowsURL(pc.URL) {
			return r
		}
		p.NavURL = pc.URL
	} else {
		return r
	}
	p.NavSite = browser.SiteOfURL(p.NavURL)
	p.Host = hostWithPort(p.NavURL)
	out := failed(r.RequestID, proto.BrowserNewSite, browser.MsgNewSite(p.Host))
	out.Host, out.Pending = p.Host, p
	return out
}

// hostWithPort is a URL's host as the card shows it (with a port when it has one).
func hostWithPort(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

// personWindow: a top-level navigation this soon after the person's click or key
// counts as theirs; one a page starts by itself (a timer, a redirect) does not.
const personWindow = 3 * time.Second

// personNavigating reports whether the person has control and gave input just now.
func (in *browserInstance) personNavigating() bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.control == proto.ControlHuman && !in.personAt.IsZero() && time.Since(in.personAt) < personWindow
}
