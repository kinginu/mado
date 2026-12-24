package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/media"
	"github.com/kinginu/mado/internal/proto"
)

// The worker side of the browser (M33, DESIGN §36): one instance per configured
// user, the frames routed to one handler file per track. This file is the shared
// plumbing; browser_runtime.go, browser_attach.go, browser_media.go,
// browser_actions.go, browser_gate.go and browser_fill.go hold the tracks' handlers.

// browserManager owns the instances of this worker.
type browserManager struct {
	d     *Daemon // nil in unit tests that drive the manager alone
	cfg   BrowserConfig
	rt    browser.Runtime
	log   *slog.Logger
	media *media.Sender
	cls   browser.Classifier
	safe  *gateState // the gate and the running waits (browser_gate.go)

	mu   sync.Mutex
	inst map[string]*browserInstance // by the [browser] users entry

	// dial opens the DevTools connection of an endpoint; nil is cdp.Dial (tests with
	// a fake runtime give the fake CDP).
	dial       func(ctx context.Context, ep browser.Endpoint) (cdp.Conn, error)
	crashGrace time.Duration // tests shorten crashGrace
	// gateFn replaces m.gate (tests inject a gate here); nil is the real gate.
	gateFn func(ctx context.Context, in *browserInstance, a browser.Action, t *browser.Target, p browser.PageContext,
		approved *proto.BrowserApproved, requestID string) *proto.BrowserResult

	// running are the actions in progress by request id, for browser_cancel.
	running map[string]context.CancelFunc
}

// browserInstance is one user's browser and, while attached, its hub session.
type browserInstance struct {
	user string
	key  browser.UserKey

	mu        sync.Mutex
	state     string // proto.BrowserStopped, …
	lastError string
	bsid      string // the hub's browser session attached now, "" = none
	sessionID string
	control   string // the hub's control state
	busy      string // "credential" while a fill runs
	unmask    func() // releases the capture mask a fill holds
	policy    proto.BrowserPolicy
	uploads   []*staged // staged upload files (browser_upload.go)
	// pendingAt is when the gate asked for the approval of a fingerprint (bounded).
	pendingAt map[string]time.Time
	// blocked is the last top-level navigation the navigation rule stopped.
	blocked *blockedNav
	// uploaded is the last approved upload (its form's submission needs no card).
	uploaded *uploadMark
	// personAt is the person's last click, Enter or tab choice in the live view;
	// personSites the sites of their navigations not yet echoed in an action's set.
	personAt    time.Time
	personSites map[string]time.Time

	// The parts, set by attach (browser_attach.go) and cleared by detach.
	ep     browser.Endpoint
	conn   cdp.Conn
	tab    browser.Tab
	snap   browser.Snapshotter
	act    browser.Actor
	cast   browser.Screencast
	input  browser.InputSink
	dl     browser.Downloads
	filler *browser.FillerImpl
	// view is the cdp-view track's state (browser_attach.go, browser_media.go).
	view *instanceView
}

// newBrowserManager builds the manager over a runtime; d may be nil in tests.
func newBrowserManager(d *Daemon, cfg BrowserConfig, rt browser.Runtime, log *slog.Logger) *browserManager {
	m := &browserManager{d: d, cfg: cfg, rt: rt, log: log, cls: browser.NewClassifier(), inst: map[string]*browserInstance{},
		safe: newGateState()}
	for _, u := range cfg.Users {
		key := cfg.keys[u]
		if key == "" {
			key = UserKeyOf(u)
		}
		m.inst[u] = &browserInstance{user: u, key: key, state: proto.BrowserStopped, control: proto.ControlAgent}
	}
	if d != nil {
		m.media = media.NewSender(d.writeMedia, log)
	}
	return m
}

// UserKeyOf is the old, derivable instance key (16 hex digits of SHA-256 over the
// entry); the worker now uses the random keys of BrowserKeys and adopts these once.
func UserKeyOf(user string) browser.UserKey {
	sum := sha256.Sum256([]byte(user))
	return browser.UserKey(hex.EncodeToString(sum[:8]))
}

// setupBrowser starts the manager when [browser] is on, valid and ready; otherwise
// the feature stays off with a log line and no capability.
func (d *Daemon) setupBrowser() {
	b := &d.cfg.Browser
	if !b.Enabled {
		return
	}
	if err := b.validate(); err != nil {
		d.log.Error("browser feature off", "err", err)
		return
	}
	if err := browserReady(b); err != nil {
		d.log.Error("browser feature off", "err", err)
		return
	}
	keys, err := BrowserKeys(b.StateDir, b.Users, true)
	if err != nil {
		d.log.Error("browser feature off", "err", err)
		return
	}
	b.keys = keys
	rt, err := browser.NewDockerRuntime(b.RuntimeConfig())
	if err != nil {
		d.log.Error("browser feature off", "err", err)
		return
	}
	d.browser = newBrowserManager(d, *b, rt, d.log)
}

// instance is the user's instance, nil when the user is not served here.
func (m *browserManager) instance(user string) *browserInstance {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inst[user]
}

// bySession is the instance attached to a browser session, nil when none is.
func (m *browserManager) bySession(user, bsid string) *browserInstance {
	in := m.instance(user)
	if in == nil {
		return nil
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.bsid == "" || in.bsid != bsid {
		return nil
	}
	return in
}

// statusFrame is browser_status for every user, in config order.
func (m *browserManager) statusFrame() *proto.BrowserStatus {
	f := &proto.BrowserStatus{Users: []proto.BrowserUser{}, Image: m.cfg.Image}
	for _, u := range m.cfg.Users {
		in := m.instance(u)
		if in == nil {
			continue
		}
		in.mu.Lock()
		f.Users = append(f.Users, proto.BrowserUser{User: u, State: in.state, BrowserSessionID: in.bsid, Error: in.lastError})
		in.mu.Unlock()
	}
	return f
}

// sendStatus tells the hub the instances' states.
func (m *browserManager) sendStatus() {
	if m.d != nil {
		_ = m.d.send(m.statusFrame())
	}
}

// sendTabs repeats each attached instance's tab list: a hub that restarted lost it.
func (m *browserManager) sendTabs() {
	for _, u := range m.cfg.Users {
		if in := m.instance(u); in != nil {
			if v := in.viewOf(); v != nil {
				m.viewTabs(in, v)
			}
		}
	}
}

// sendEvent forwards a browser event to the hub.
func (m *browserManager) sendEvent(ev *proto.BrowserEvent) {
	if m.d != nil {
		_ = m.d.send(ev)
	}
}

// result builds a browser_result with a code.
func result(requestID, code string) *proto.BrowserResult {
	return &proto.BrowserResult{RequestID: requestID, OK: code == proto.BrowserOK, Code: code}
}

// browserFrame routes a hub frame to its track's handler. Requests always get a
// browser_result; control, cast and input frames get none.
func (d *Daemon) browserFrame(ctx context.Context, f proto.Frame) {
	m := d.browser
	switch x := f.(type) {
	case *proto.BrowserStart:
		if m == nil || m.instance(x.User) == nil {
			_ = d.send(result(x.RequestID, proto.BrowserNotConfigured))
			return
		}
		_ = d.send(m.start(ctx, x))
		m.sendStatus()
	case *proto.BrowserStop:
		if m == nil || m.instance(x.User) == nil {
			_ = d.send(result(x.RequestID, proto.BrowserNotConfigured))
			return
		}
		_ = d.send(m.stop(ctx, x))
		m.sendStatus()
	case *proto.BrowserAction:
		if m == nil || m.instance(x.User) == nil {
			_ = d.send(result(x.RequestID, proto.BrowserNotConfigured))
			return
		}
		in := m.bySession(x.User, x.BrowserSessionID)
		if in == nil {
			_ = d.send(result(x.RequestID, proto.BrowserNotRunning))
			return
		}
		if r := m.fillAction(ctx, in, x); r != nil { // the credential filler's probe and step (browser_fill.go)
			_ = d.send(r)
			return
		}
		_ = d.send(m.action(ctx, in, x))
	case *proto.BrowserQuery:
		if m == nil || m.instance(x.User) == nil {
			_ = d.send(result(x.RequestID, proto.BrowserNotConfigured))
			return
		}
		switch x.Kind {
		case proto.QueryStatus, proto.QueryDestinations:
			_ = d.send(m.query(ctx, x))
		case proto.QueryDownloads, proto.QueryDownload:
			_ = d.send(m.downloadsQuery(ctx, x))
		default:
			_ = d.send(result(x.RequestID, proto.BrowserBadRequest))
		}
	case *proto.BrowserControl:
		if in := m.sessionOf(x.User, x.BrowserSessionID); in != nil {
			m.control(ctx, in, x)
		}
	case *proto.BrowserCast:
		if in := m.sessionOf(x.User, x.BrowserSessionID); in != nil {
			m.castFrame(ctx, in, x)
		}
	case *proto.BrowserCancel:
		if m != nil {
			m.cancelAction(x.RequestID)
		}
	case *proto.BrowserInput:
		if in := m.sessionOf(x.User, x.BrowserSessionID); in != nil {
			m.inputFrame(ctx, in, x)
		}
	}
}

// sessionOf is bySession on a possibly nil manager.
func (m *browserManager) sessionOf(user, bsid string) *browserInstance {
	if m == nil {
		return nil
	}
	return m.bySession(user, bsid)
}

// close stops every instance (worker shutdown): each attached instance is detached
// first (filler unregistered, cast stopped), then the runtime stops the containers.
func (m *browserManager) close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	list := make([]*browserInstance, 0, len(m.inst))
	for _, in := range m.inst {
		list = append(list, in)
	}
	m.mu.Unlock()
	for _, in := range list {
		m.detach(in)
		in.mu.Lock()
		bsid := in.bsid
		in.mu.Unlock()
		m.endSession(bsid)
	}
	if m.rt != nil {
		_ = m.rt.Close()
	}
}
