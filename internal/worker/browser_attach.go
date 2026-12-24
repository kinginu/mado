package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/axtree"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/proto"
)

// Connecting to a running instance (DESIGN §36.4, §36.20). Owned by the cdp-view
// track: attach dials the endpoint, pins one page target as the tab every part works
// on, subscribes to navigation, target, dialog, download, permission, auth and
// certificate events (forwarded as browser_event), builds the parts and registers
// the filler (browser_fill.go); detach undoes it. Call both without in.mu held.

// instanceView is the cdp-view state of an attached instance.
type instanceView struct {
	conn cdp.Conn
	// ids are the short tab ids ("t1") the model, the panel and the log share.
	ids  *browser.TabIDs
	cast *browser.Cast
	in   *browser.Input
	dl   *browser.Keeper
	// Capture guards what the model can capture (masked during a fill).
	capture browser.ModelCapture

	mu       sync.Mutex
	pinned   string            // the tab's target id
	sessions map[string]string // flat session -> page target id
	pages    map[string]cdp.TargetInfo
	known    map[string]bool // page targets that existed at attach (not "opened")
	titles   map[string]string
	dialogs  []DialogInfo                  // the newest last, at most maxDialogs
	open     map[string]*DialogInfo        // a dialog waiting for the person, by session
	seen     map[string]time.Time          // rate limits of repeated events
	docs     map[string]string             // network request id -> document URL (bounded)
	castSeq  int64                         // the newest browser_cast applied
	inSeq    int64                         // the newest browser_input queued
	inHeld   map[int64]*proto.BrowserInput // frames that arrived before their predecessor
	inTimer  *time.Timer
	inQ      chan []proto.InputEvent
	lease    time.Time // the hub's last browser_cast on
	// crashSent: this connection's loss was reported (one crash event per loss).
	crashSent atomic.Bool
	navAt     time.Time // the pinned tab's main frame last started loading, or the pin moved
	budget    *eventBudget
	unsub     []func()
	stop      chan struct{}
	stopOnce  sync.Once
}

// DialogInfo is one JavaScript dialog or HTTP auth prompt. Message is page text: the
// actions track wraps it as untrusted before the model sees it.
type DialogInfo struct {
	ID      int64     `json:"id"`
	Type    string    `json:"type"` // alert, confirm, prompt, beforeunload, http_auth
	Message string    `json:"message,omitempty"`
	Default string    `json:"default,omitempty"` // a prompt's default answer (page text)
	Host    string    `json:"host,omitempty"`
	Action  string    `json:"action"` // accepted, dismissed, pending (the person answers), cancelled (auth)
	At      time.Time `json:"at"`
	sid     string
}

const (
	maxDialogs     = 20
	maxDialogText  = 500
	dialogWaitStep = 500 * time.Millisecond
)

var errNoPage = errors.New("browser: no page target")

// attach connects the instance's parts.
func (m *browserManager) attach(ctx context.Context, in *browserInstance, ep browser.Endpoint) error {
	if ep.Dial == nil && m.dial == nil {
		return errors.New("browser: no endpoint")
	}
	var conn cdp.Conn
	var err error
	if m.dial != nil {
		conn, err = m.dial(ctx, ep)
	} else {
		conn, err = cdp.Dial(ctx, ep.Dial, ep.WSPath)
	}
	if err != nil {
		return err
	}
	if err := m.attachConn(ctx, in, ep, conn); err != nil {
		_ = conn.Close()
		return err
	}
	return nil
}

// attachConn is attach over an open connection (the fake CDP in unit tests).
func (m *browserManager) attachConn(ctx context.Context, in *browserInstance, ep browser.Endpoint, conn cdp.Conn) error {
	m.detach(in)
	v := &instanceView{conn: conn, ids: &browser.TabIDs{}, sessions: map[string]string{}, pages: map[string]cdp.TargetInfo{}, known: map[string]bool{},
		titles: map[string]string{}, open: map[string]*DialogInfo{}, seen: map[string]time.Time{}, docs: map[string]string{},
		inHeld: map[int64]*proto.BrowserInput{}, inQ: make(chan []proto.InputEvent, 64), stop: make(chan struct{})}
	v.budget = newEventBudget(func(ev *proto.BrowserEvent) { m.viewEventNow(in, ev) })
	targets, err := conn.Targets(ctx)
	if err != nil {
		return err
	}
	var tab *cdp.TargetInfo
	for i, t := range targets {
		if t.Type != "page" {
			continue
		}
		v.known[t.TargetID], v.pages[t.TargetID] = true, t
		if tab == nil && !strings.HasPrefix(t.URL, "devtools://") && !strings.HasPrefix(t.URL, "chrome-extension://") {
			tab = &targets[i]
		}
	}
	if tab == nil {
		id, err := cdp.CreateTarget(ctx, conn, "about:blank")
		if err != nil {
			return errNoPage
		}
		tab = &cdp.TargetInfo{TargetID: id, Type: "page", URL: "about:blank"}
		v.known[id], v.pages[id] = true, *tab
	}
	v.pinned = tab.TargetID
	m.viewSubscribe(in, v)
	if err := cdp.Discover(ctx, conn); err != nil {
		v.close()
		return err
	}
	m.denyPermissions(ctx, conn)
	if err := m.setupPage(ctx, v, tab.TargetID); err != nil {
		v.close()
		return err
	}
	btab := browser.Tab{ID: tab.TargetID, Host: hostOnly(tab.URL), Title: tab.Title, Active: true}
	v.cast = browser.NewCast(conn, btab)
	v.in = browser.NewInput(conn, btab, browser.InputOptions{Control: in.viewControl})
	m.clearUploads(in, ep.UploadsDir) // files an earlier attachment staged
	maxBytes := int64(m.cfg.DownloadMaxMB) << 20
	v.dl = browser.NewKeeper(conn, browser.DownloadOptions{Dir: ep.DownloadsDir, Quarantine: ep.QuarantineDir,
		MaxTotal:   int64(m.cfg.DownloadsTotalMB) << 20,
		UploadsDir: browserUploads, MaxBytes: maxBytes,
		OnEvent: func(d browser.Download) { m.downloadEvent(in, d) },
		OnChooser: func(fc browser.FileChooser) {
			m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvFileChooser, TabID: v.pinnedID(), Host: fc.Host, Detail: jsonOf(fc)})
		}})
	in.mu.Lock()
	bsid := in.bsid
	in.mu.Unlock()
	if bsid != "" && ep.DownloadsDir != "" {
		if err := v.dl.Start(ctx, bsid, btab); err != nil {
			m.log.Warn("browser downloads", "err", err)
		}
	}
	go m.inputLoop(in, v)
	go m.watchConn(in, v)
	// The actions provider on the same connection and tab: cdp-view answers dialogs,
	// and a switch the model makes moves every part (pin without the provider).
	browser.ConfigureProvider(conn, tab.TargetID, browser.ProviderOptions{TabIDs: v.ids, OnSwitch: func(id string) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := m.pin(ctx, in, id, false); err != nil {
			m.log.Debug("browser tab switch", "err", err)
		}
	}, Secrets: func(target string) []browser.SecretNode {
		in.mu.Lock()
		fl := in.filler
		in.mu.Unlock()
		if fl == nil {
			return nil
		}
		return browser.SecretNodesOf(fl)(target)
	}})
	in.mu.Lock()
	in.ep, in.conn, in.tab, in.view = ep, conn, btab, v
	in.cast, in.input, in.dl = v.cast, v.in, v.dl
	in.snap = browser.NewSnapshotter(conn, btab, m.cfg.AgentBrowser)
	in.act = browser.NewActor(conn, btab, m.cfg.AgentBrowser)
	in.filler = &browser.FillerImpl{Conn: conn, Tab: btab}
	in.mu.Unlock()
	m.attachFiller(in)
	return nil
}

// crashGrace is how long a lost DevTools connection waits for the runtime's own
// event (stop, idle stop, crash) before it is reported as a crash.
const crashGrace = 3 * time.Second

func (m *browserManager) crashWait() time.Duration {
	if m.crashGrace > 0 {
		return m.crashGrace
	}
	return crashGrace
}

// watchConn reports a DevTools connection that closed without a detach, once; a
// stop in progress or the runtime's crash event reports it instead.
func (m *browserManager) watchConn(in *browserInstance, v *instanceView) {
	select {
	case <-v.conn.Done():
	case <-v.stop:
		return
	}
	if m.rt != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		st, err := m.rt.Status(ctx, in.key)
		cancel()
		if err == nil && (st.State == proto.BrowserStopping || st.State == proto.BrowserStopped) {
			return
		}
	}
	select {
	case <-v.stop:
		return
	case <-time.After(m.crashWait()):
	}
	if v.crashSent.CompareAndSwap(false, true) {
		m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvCrashed, Detail: jsonOf(map[string]string{"reason": "devtools_closed"})})
	}
}

// detach closes the parts in order: waits aborted, the filler unregistered (its
// window zeroed), the cast stopped, downloads closed, then the connection; safe to
// call twice.
func (m *browserManager) detach(in *browserInstance) {
	m.abortWaits(in)
	in.mu.Lock()
	v := in.view
	in.view = nil
	in.conn, in.cast, in.input, in.dl, in.snap, in.act = nil, nil, nil, nil, nil, nil
	hadFiller := in.filler != nil
	in.mu.Unlock()
	if hadFiller {
		m.detachFiller(in)
		in.mu.Lock()
		in.filler = nil
		in.mu.Unlock()
	}
	in.mu.Lock()
	uploads := in.ep.UploadsDir
	in.mu.Unlock()
	m.clearUploads(in, uploads)
	if v == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if v.cast != nil {
		_ = v.cast.Stop(ctx)
	}
	if v.dl != nil {
		v.dl.Close()
	}
	v.close()
	_ = v.conn.Close()
}

func (v *instanceView) close() {
	v.stopOnce.Do(func() {
		close(v.stop)
		if v.budget != nil {
			v.budget.close()
		}
		v.mu.Lock()
		unsub := v.unsub
		v.unsub = nil
		if v.inTimer != nil {
			v.inTimer.Stop()
		}
		v.mu.Unlock()
		for _, u := range unsub {
			u()
		}
	})
}

func (v *instanceView) pinnedID() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.pinned
}

// viewControl is the effective control state: paused while a credential is filled.
func (in *browserInstance) viewControl() string {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.busy != "" {
		return proto.ControlPaused
	}
	return in.control
}

// viewOf is the instance's view, nil when detached.
func (in *browserInstance) viewOf() *instanceView {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.view
}

// tabNum orders short tab ids by their number.
func tabNum(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "t"))
	return n
}

// viewEvent sends a browser_event of the attached browser session within the
// attachment's event bounds (browser_bounds.go), tabs named by their short ids.
func (m *browserManager) viewEvent(in *browserInstance, ev *proto.BrowserEvent) {
	if ev.Kind == proto.EvNavigated && ev.Host != "" {
		// The page's own host and the chat's sanctioned sites go first at the proxy's
		// connection cap.
		if p, ok := m.rt.(interface {
			SetPriority(browser.UserKey, []string)
		}); ok {
			in.mu.Lock()
			hosts := append([]string{ev.Host}, in.policy.Sites...)
			in.mu.Unlock()
			p.SetPriority(in.key, hosts)
		}
	}
	if v := in.viewOf(); v != nil && v.budget != nil && !v.budget.admit(ev) {
		return
	}
	m.viewEventNow(in, ev)
}

// viewEventNow sends a browser_event of the attached browser session.
func (m *browserManager) viewEventNow(in *browserInstance, ev *proto.BrowserEvent) {
	in.mu.Lock()
	ev.BrowserSessionID = in.bsid
	v := in.view
	in.mu.Unlock()
	if v != nil && ev.TabID != "" {
		ev.TabID = v.ids.ID(ev.TabID)
	}
	if ev.BrowserSessionID == "" {
		return
	}
	m.sendEvent(ev)
}

// once reports whether key was not seen within d (rate-limits repeated events).
func (v *instanceView) once(key string, d time.Duration) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if time.Since(v.seen[key]) < d {
		return false
	}
	if len(v.seen) > 1000 {
		v.seen = map[string]time.Time{}
	}
	v.seen[key] = time.Now()
	return true
}

func (v *instanceView) targetOf(sid string) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.sessions[sid]
}

// setupPage attaches to a page target and turns on what the events need: Page,
// Network (certificate errors), Fetch for HTTP auth on documents, and the
// permission reporter.
func (m *browserManager) setupPage(ctx context.Context, v *instanceView, targetID string) error {
	sid, err := v.conn.Attach(ctx, targetID)
	if err != nil {
		return err
	}
	v.mu.Lock()
	v.sessions[sid] = targetID
	v.mu.Unlock()
	calls := []struct {
		method string
		params any
	}{
		// The interception first: a paused popup's first request must meet it.
		{"Fetch.enable", map[string]any{"handleAuthRequests": true,
			"patterns": []map[string]any{{"urlPattern": "*", "resourceType": "Document", "requestStage": "Request"}}}},
		{"Page.enable", nil},
		{"Runtime.enable", nil},
		{"Network.enable", map[string]any{"maxTotalBufferSize": 1 << 20, "maxResourceBufferSize": 1 << 16}},
		{"Runtime.addBinding", map[string]any{"name": permBinding}},
		{"Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": permScript}},
	}
	for _, c := range calls {
		if err = v.conn.Call(ctx, sid, c.method, c.params, nil); err != nil {
			return err // not resumed: the caller closes a new tab whose set-up failed
		}
	}
	// A window.open popup starts paused for a debugger, and its opener with it: resume
	// it once everything is set up, and before the evaluation, which would wait for it.
	_ = v.conn.Call(ctx, sid, "Runtime.runIfWaitingForDebugger", nil, nil)
	_ = cdp.Evaluate(ctx, v.conn, sid, permScript, nil)
	return nil
}

// Permissions denied for every origin (DESIGN §36.20); an attempt is reported.
var deniedPermissions = []string{"geolocation", "notifications", "camera", "microphone", "clipboard-read"}

func (m *browserManager) denyPermissions(ctx context.Context, conn cdp.Conn) {
	for _, p := range deniedPermissions {
		if err := conn.Call(ctx, "", "Browser.setPermission", map[string]any{"permission": map[string]any{"name": p},
			"setting": "denied"}, nil); err != nil {
			m.log.Warn("browser permission", "name", p, "err", err)
		}
	}
}

const permBinding = "__madoPermission"

// permScript reports the permission APIs a page calls, then lets the call go on to
// its denial; the binding is removed from the page's global object first.
const permScript = `(() => {
  const b = globalThis.__madoPermission;
  if (typeof b !== 'function') return;
  try { delete globalThis.__madoPermission; } catch (e) {}
  const report = (n) => { try { b(n); } catch (e) {} };
  const wrap = (obj, name, perm) => {
    if (!obj || typeof obj[name] !== 'function') return;
    const f = obj[name];
    obj[name] = function (...a) { report(typeof perm === 'function' ? perm(a) : perm); return f.apply(this, a); };
  };
  if (globalThis.Geolocation) { wrap(Geolocation.prototype, 'getCurrentPosition', 'geolocation'); wrap(Geolocation.prototype, 'watchPosition', 'geolocation'); }
  if (globalThis.Notification) wrap(Notification, 'requestPermission', 'notifications');
  if (globalThis.MediaDevices) wrap(MediaDevices.prototype, 'getUserMedia', (a) => (a[0] && a[0].video) ? 'camera' : 'microphone');
  if (globalThis.Clipboard) { wrap(Clipboard.prototype, 'readText', 'clipboard-read'); wrap(Clipboard.prototype, 'read', 'clipboard-read'); }
})()`

// viewSubscribe wires the events of every page to browser_event.
func (m *browserManager) viewSubscribe(in *browserInstance, v *instanceView) {
	sub := func(method string, fn func(sid string, p json.RawMessage)) {
		v.unsub = append(v.unsub, v.conn.Subscribe(method, fn))
	}
	sub("Target.targetCreated", func(_ string, p json.RawMessage) {
		var e struct {
			TargetInfo cdp.TargetInfo `json:"targetInfo"`
		}
		if json.Unmarshal(p, &e) != nil || e.TargetInfo.Type != "page" {
			return
		}
		t := e.TargetInfo
		v.mu.Lock()
		known := v.known[t.TargetID]
		v.known[t.TargetID], v.pages[t.TargetID] = true, t
		open := len(v.pages)
		if len(v.known) > 10000 {
			v.known = map[string]bool{t.TargetID: true}
		}
		v.mu.Unlock()
		if known {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if open > maxTabs { // a page that opens tabs in a loop: the new one is closed
			_ = v.conn.Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": t.TargetID}, nil)
			m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvBlocked, TabID: t.TargetID, Host: hostOnly(t.URL),
				Detail: jsonOf(map[string]any{"reason": "tabs", "max": maxTabs})})
			return
		}
		if err := m.setupPage(ctx, v, t.TargetID); err != nil {
			// Fail closed: a tab whose interception could not be set up is closed, not
			// left to load what it was opened with.
			m.log.Warn("browser new tab setup failed: closing it", "err", err)
			_ = cdp.CloseTarget(ctx, v.conn, t.TargetID)
			return
		}
		m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvTabOpened, TabID: t.TargetID, Host: hostOnly(t.URL), Title: capText(eventTitle(t.URL, t.Title), 200)})
		m.viewTabs(in, v)
	})
	sub("Target.targetInfoChanged", func(_ string, p json.RawMessage) {
		var e struct {
			TargetInfo cdp.TargetInfo `json:"targetInfo"`
		}
		if json.Unmarshal(p, &e) != nil || e.TargetInfo.Type != "page" {
			return
		}
		t := e.TargetInfo
		v.mu.Lock()
		old := v.pages[t.TargetID]
		v.pages[t.TargetID] = t
		pinned := t.TargetID == v.pinned
		changed := v.titles[t.TargetID] != t.Title
		v.titles[t.TargetID] = t.Title
		v.mu.Unlock()
		if pinned && changed && t.Title != "" {
			m.viewEvent(in, navEvent(t.TargetID, t.URL, t.Title))
		}
		if changed || hostOnly(old.URL) != hostOnly(t.URL) {
			m.viewTabs(in, v)
		}
	})
	sub("Target.targetDestroyed", func(_ string, p json.RawMessage) {
		var e struct {
			TargetID string `json:"targetId"`
		}
		if json.Unmarshal(p, &e) != nil {
			return
		}
		v.mu.Lock()
		_, page := v.pages[e.TargetID]
		delete(v.pages, e.TargetID)
		delete(v.titles, e.TargetID)
		pinned := e.TargetID == v.pinned
		next := ""
		for id, t := range v.pages {
			if !strings.HasPrefix(t.URL, "devtools://") {
				next = id
			}
		}
		v.mu.Unlock()
		if !page {
			return
		}
		m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvTabClosed, TabID: e.TargetID})
		if !pinned {
			m.viewTabs(in, v)
		}
		if pinned {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			// The model's own tab close moved the provider already: follow it.
			if cur := m.providerTarget(in); cur != "" && cur != e.TargetID && v.hasPage(cur) {
				next = cur
			}
			if next == "" {
				id, err := cdp.CreateTarget(ctx, v.conn, "about:blank")
				if err != nil {
					return
				}
				next = id
			}
			_ = m.pinTab(ctx, in, next)
		}
	})
	crashed := func(target, status string) {
		if target == "" || !v.once("crash:"+target, 2*time.Second) {
			return
		}
		m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvCrashed, TabID: target, Detail: jsonOf(map[string]string{"status": capText(status, 50)})})
	}
	sub("Target.targetCrashed", func(_ string, p json.RawMessage) {
		var e struct {
			TargetID string `json:"targetId"`
			Status   string `json:"status"`
		}
		if json.Unmarshal(p, &e) == nil {
			v.mu.Lock()
			_, page := v.pages[e.TargetID]
			v.mu.Unlock()
			if page {
				crashed(e.TargetID, e.Status)
			}
		}
	})
	sub("Inspector.targetCrashed", func(sid string, _ json.RawMessage) { crashed(v.targetOf(sid), "crashed") })
	// Chromium sends no targetInfoChanged for a title set while the page loads, so
	// the tab list rereads a tab's info once it loaded.
	sub("Page.loadEventFired", func(sid string, _ json.RawMessage) {
		target := v.targetOf(sid)
		if target == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var r struct {
			TargetInfo cdp.TargetInfo `json:"targetInfo"`
		}
		if v.conn.Call(ctx, "", "Target.getTargetInfo", map[string]any{"targetId": target}, &r) != nil || r.TargetInfo.Type != "page" {
			return
		}
		t := r.TargetInfo
		v.mu.Lock()
		_, live := v.pages[target]
		changed := live && v.titles[target] != t.Title
		if changed {
			v.pages[target], v.titles[target] = t, t.Title
		}
		pinned := target == v.pinned
		v.mu.Unlock()
		if !changed {
			return
		}
		if pinned && t.Title != "" {
			m.viewEvent(in, navEvent(target, t.URL, t.Title))
		}
		m.viewTabs(in, v)
	})
	sub("Page.frameNavigated", func(sid string, p json.RawMessage) {
		var e struct {
			Frame struct {
				ID       string `json:"id"`
				ParentID string `json:"parentId"`
				URL      string `json:"url"`
			} `json:"frame"`
		}
		if json.Unmarshal(p, &e) != nil || e.Frame.ParentID != "" {
			return
		}
		target := v.targetOf(sid)
		if target == "" || target != v.pinnedID() {
			return
		}
		v.mu.Lock()
		title := v.titles[target]
		v.mu.Unlock()
		ev := navEvent(target, e.Frame.URL, title)
		if in.personNavigating() { // the hub sanctions the site of the person's own navigation only
			ev.Detail = jsonOf(map[string]any{"path": navPath(e.Frame.URL), "person": true})
		}
		m.viewEvent(in, ev)
	})
	loading := func(sid string, p json.RawMessage, busy bool) {
		var e struct {
			FrameID string `json:"frameId"`
		}
		target := v.targetOf(sid)
		if json.Unmarshal(p, &e) != nil || target == "" || e.FrameID != target || target != v.pinnedID() {
			return
		}
		if busy {
			v.mu.Lock()
			v.navAt = time.Now()
			v.mu.Unlock()
		}
		m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvLoading, TabID: target, Detail: jsonOf(map[string]bool{"loading": busy})})
	}
	sub("Page.frameStartedLoading", func(sid string, p json.RawMessage) { loading(sid, p, true) })
	sub("Page.frameStoppedLoading", func(sid string, p json.RawMessage) { loading(sid, p, false) })
	sub("Page.javascriptDialogOpening", func(sid string, p json.RawMessage) { m.dialogOpened(in, v, sid, p) })
	sub("Page.javascriptDialogClosed", func(sid string, _ json.RawMessage) {
		v.mu.Lock()
		delete(v.open, sid)
		v.mu.Unlock()
	})
	sub("Runtime.bindingCalled", func(sid string, p json.RawMessage) {
		var e struct {
			Name    string `json:"name"`
			Payload string `json:"payload"`
		}
		if json.Unmarshal(p, &e) != nil || e.Name != permBinding {
			return
		}
		perm := ""
		for _, d := range append(deniedPermissions, "media") {
			if e.Payload == d {
				perm = d
			}
		}
		target := v.targetOf(sid)
		if perm == "" || target == "" || !v.once("perm:"+target+perm, 5*time.Second) {
			return
		}
		v.mu.Lock()
		host := hostOnly(v.pages[target].URL)
		v.mu.Unlock()
		m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvBlocked, TabID: target, Host: host,
			Detail: jsonOf(map[string]string{"reason": "permission", "permission": perm})})
	})
	sub("Fetch.requestPaused", func(sid string, p json.RawMessage) {
		var e struct {
			RequestID    string `json:"requestId"`
			FrameID      string `json:"frameId"`
			ResourceType string `json:"resourceType"`
			Request      struct {
				URL    string `json:"url"`
				Method string `json:"method"`
			} `json:"request"`
		}
		if json.Unmarshal(p, &e) != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// The navigation rule: a tab's top-level document for an unsanctioned site
		// (a redirect, a script or a popup) is stopped before its request leaves.
		target := v.targetOf(sid)
		if e.ResourceType == "Document" && target != "" && e.FrameID == target && m.stopNavigation(in, e.Request.URL, e.Request.Method) {
			_ = v.conn.Call(ctx, sid, "Fetch.failRequest", map[string]any{"requestId": e.RequestID, "errorReason": "BlockedByClient"}, nil)
			m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvBlocked, TabID: target, Host: hostOnly(e.Request.URL),
				Detail: jsonOf(map[string]string{"reason": "new_site"})})
			return
		}
		_ = v.conn.Call(ctx, sid, "Fetch.continueRequest", map[string]any{"requestId": e.RequestID}, nil)
	})
	sub("Fetch.authRequired", func(sid string, p json.RawMessage) {
		var e struct {
			RequestID string `json:"requestId"`
			Request   struct {
				URL string `json:"url"`
			} `json:"request"`
			AuthChallenge struct {
				Source string `json:"source"`
				Realm  string `json:"realm"`
				Scheme string `json:"scheme"`
			} `json:"authChallenge"`
		}
		if json.Unmarshal(p, &e) != nil {
			return
		}
		// Never filled: the prompt is cancelled and reported.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = v.conn.Call(ctx, sid, "Fetch.continueWithAuth", map[string]any{"requestId": e.RequestID,
			"authChallengeResponse": map[string]any{"response": "CancelAuth"}}, nil)
		cancel()
		d := v.record(DialogInfo{Type: "http_auth", Message: capText(e.AuthChallenge.Realm, maxDialogText),
			Host: hostOnly(e.Request.URL), Action: "cancelled", sid: sid})
		m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvDialog, TabID: v.targetOf(sid), Host: d.Host, Detail: jsonOf(d)})
	})
	sub("Network.requestWillBeSent", func(_ string, p json.RawMessage) {
		var e struct {
			RequestID string `json:"requestId"`
			Type      string `json:"type"`
			Request   struct {
				URL string `json:"url"`
			} `json:"request"`
		}
		if json.Unmarshal(p, &e) == nil && e.Type == "Document" {
			v.mu.Lock()
			if len(v.docs) > 200 {
				v.docs = map[string]string{}
			}
			v.docs[e.RequestID] = e.Request.URL
			v.mu.Unlock()
		}
	})
	sub("Network.loadingFailed", func(sid string, p json.RawMessage) {
		var e struct {
			RequestID string `json:"requestId"`
			Type      string `json:"type"`
			ErrorText string `json:"errorText"`
		}
		if json.Unmarshal(p, &e) != nil || e.Type != "Document" {
			return
		}
		v.mu.Lock()
		u := v.docs[e.RequestID]
		delete(v.docs, e.RequestID)
		v.mu.Unlock()
		if strings.HasPrefix(e.ErrorText, "net::ERR_CERT") || strings.HasPrefix(e.ErrorText, "net::ERR_SSL") {
			// Never bypassed: Chromium shows its error page; the hub is told.
			m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvBlocked, TabID: v.targetOf(sid), Host: hostOnly(u),
				Detail: jsonOf(map[string]string{"reason": "certificate", "error": capText(e.ErrorText, 100)})})
		}
	})
}

// navEvent is a navigated event: host, secure and title; the path without query or
// fragment in Detail. The full URL travels only in the media headers (the panel).
func navEvent(target, raw, title string) *proto.BrowserEvent {
	ev := &proto.BrowserEvent{Kind: proto.EvNavigated, TabID: target, Title: capText(eventTitle(raw, title), 200)}
	if u, err := url.Parse(raw); err == nil {
		ev.Host, ev.Secure = u.Hostname(), u.Scheme == "https"
		path := u.EscapedPath()
		if u.Scheme == "about" || u.Scheme == "data" || u.Scheme == "blob" || u.Scheme == "chrome-error" {
			ev.Host, path = "", u.Scheme+":"
		}
		ev.Detail = jsonOf(map[string]string{"path": capText(path, 500)})
	}
	return ev
}

// eventTitle is a page's title for an event, without the URL Chromium reports for an
// untitled page.
func eventTitle(raw, title string) string { return axtree.URLFreeTitle(raw, title) }

// navPath is the path navEvent reports (no query, no fragment).
func navPath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if u.Scheme == "about" || u.Scheme == "data" || u.Scheme == "blob" || u.Scheme == "chrome-error" {
		return u.Scheme + ":"
	}
	return capText(u.EscapedPath(), 500)
}

func hostOnly(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func capText(s string, n int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// jsonInto decodes raw into v and reports success.
func jsonInto(raw json.RawMessage, v any) bool { return len(raw) > 0 && json.Unmarshal(raw, v) == nil }

func jsonOf(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// --- dialogs

// record appends a dialog to the instance's recent dialogs.
func (v *instanceView) record(d DialogInfo) DialogInfo {
	v.mu.Lock()
	defer v.mu.Unlock()
	var last int64
	if n := len(v.dialogs); n > 0 {
		last = v.dialogs[n-1].ID
	}
	d.ID, d.At = last+1, time.Now()
	v.dialogs = append(v.dialogs, d)
	if len(v.dialogs) > maxDialogs {
		v.dialogs = v.dialogs[len(v.dialogs)-maxDialogs:]
	}
	return d
}

func (v *instanceView) setAction(id int64, action string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for i := range v.dialogs {
		if v.dialogs[i].ID == id {
			v.dialogs[i].Action = action
		}
	}
}

// dialogOpened applies the dialog policy: with the person in control the dialog
// waits for the panel's answer; otherwise alert is accepted (its only button),
// confirm, prompt and beforeunload are dismissed, and nothing is ever auto-accepted
// that asks a question. Each dialog is reported and kept for the action's result.
func (m *browserManager) dialogOpened(in *browserInstance, v *instanceView, sid string, p json.RawMessage) {
	var e struct {
		URL           string `json:"url"`
		Message       string `json:"message"`
		Type          string `json:"type"`
		DefaultPrompt string `json:"defaultPrompt"`
	}
	if json.Unmarshal(p, &e) != nil {
		return
	}
	d := v.record(DialogInfo{Type: e.Type, Message: capText(e.Message, maxDialogText), Default: capText(e.DefaultPrompt, maxDialogText),
		Host: hostOnly(e.URL), sid: sid})
	if in.viewControl() == proto.ControlHuman && e.Type != "beforeunload" {
		d.Action = "pending"
		v.setAction(d.ID, d.Action)
		v.mu.Lock()
		v.open[sid] = &d
		v.mu.Unlock()
		m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvDialog, TabID: v.targetOf(sid), Host: d.Host, Detail: jsonOf(d)})
		go m.dialogWatch(in, v, sid, d.ID)
		return
	}
	m.dialogDefault(in, v, sid, d)
}

func (m *browserManager) dialogDefault(in *browserInstance, v *instanceView, sid string, d DialogInfo) {
	accept := d.Type == "alert"
	d.Action = "dismissed"
	if accept {
		d.Action = "accepted"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = v.conn.Call(ctx, sid, "Page.handleJavaScriptDialog", map[string]any{"accept": accept}, nil)
	cancel()
	v.setAction(d.ID, d.Action)
	v.mu.Lock()
	delete(v.open, sid)
	v.mu.Unlock()
	m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvDialog, TabID: v.targetOf(sid), Host: d.Host, Detail: jsonOf(d)})
}

// dialogWatch applies the default once the person no longer has control.
func (m *browserManager) dialogWatch(in *browserInstance, v *instanceView, sid string, id int64) {
	t := time.NewTicker(dialogWaitStep)
	defer t.Stop()
	for {
		select {
		case <-v.stop:
			return
		case <-t.C:
		}
		v.mu.Lock()
		d := v.open[sid]
		v.mu.Unlock()
		if d == nil || d.ID != id {
			return
		}
		if in.viewControl() != proto.ControlHuman {
			m.dialogDefault(in, v, sid, *d)
			return
		}
	}
}

// dialogAnswer applies the person's answer (an InDialog input event) to the dialog
// it names, or to the newest open one when it names none.
func (m *browserManager) dialogAnswer(ctx context.Context, in *browserInstance, v *instanceView, ev proto.InputEvent) {
	v.mu.Lock()
	var d *DialogInfo
	for _, x := range v.open {
		if ev.ID != 0 && x.ID != ev.ID {
			continue
		}
		if d == nil || x.ID > d.ID {
			d = x
		}
	}
	if d != nil {
		delete(v.open, d.sid)
	}
	v.mu.Unlock()
	if d == nil {
		return
	}
	accept := ev.Type == "accept"
	p := map[string]any{"accept": accept}
	if accept && d.Type == "prompt" {
		p["promptText"] = capText(ev.Text, proto.MaxInputText)
	}
	_ = v.conn.Call(ctx, d.sid, "Page.handleJavaScriptDialog", p, nil)
	act := "dismissed"
	if accept {
		act = "accepted"
	}
	v.setAction(d.ID, act)
	out := *d
	out.Action = act
	m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvDialog, TabID: v.targetOf(d.sid), Host: d.Host, Detail: jsonOf(out)})
}

// viewDialogsSince returns the dialogs since t, oldest first: the actions track puts
// them into the result of the action that caused them (the message wrapped as
// untrusted page content).
func (m *browserManager) viewDialogsSince(in *browserInstance, t time.Time) []DialogInfo {
	v := in.viewOf()
	if v == nil {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	var out []DialogInfo
	for _, d := range v.dialogs {
		if !d.At.Before(t) {
			out = append(out, d)
		}
	}
	return out
}

// viewCapture is the instance's guard of model-facing captures (screenshots, crops):
// the vault-fill track masks it during a fill, the actions track checks it.
func (m *browserManager) viewCapture(in *browserInstance) *browser.ModelCapture {
	v := in.viewOf()
	if v == nil {
		return nil
	}
	return &v.capture
}

// --- tabs and downloads

// pinTab makes another page the tab: the screencast, input, file chooser, filler and
// actions provider follow it and it is brought to the front. The person's choice
// arrives as an InTab input event; the pinned tab closing pins another.
func (m *browserManager) pinTab(ctx context.Context, in *browserInstance, targetID string) error {
	return m.pin(ctx, in, targetID, true)
}

// pin is pinTab; provider false when the provider made the switch itself (OnSwitch).
func (m *browserManager) pin(ctx context.Context, in *browserInstance, targetID string, provider bool) error {
	v := in.viewOf()
	if v == nil {
		return errNoPage
	}
	v.mu.Lock()
	t, ok := v.pages[targetID]
	v.mu.Unlock()
	if !ok {
		ts, err := v.conn.Targets(ctx)
		if err != nil {
			return err
		}
		for _, x := range ts {
			if x.TargetID == targetID && x.Type == "page" {
				t, ok = x, true
			}
		}
		if !ok {
			return errNoPage
		}
	}
	if v.targetSession(targetID) == "" {
		if err := m.setupPage(ctx, v, targetID); err != nil {
			return err
		}
	}
	v.mu.Lock()
	if v.pinned != targetID {
		v.navAt = time.Now()
	}
	v.pinned = targetID
	v.mu.Unlock()
	tab := browser.Tab{ID: targetID, Host: hostOnly(t.URL), Title: t.Title, Active: true}
	_ = cdp.ActivateTarget(ctx, v.conn, targetID)
	if err := v.cast.SetTab(ctx, tab); err != nil {
		return err
	}
	v.in.SetTab(tab)
	_ = v.dl.SetTab(ctx, tab)
	in.mu.Lock()
	in.tab = tab
	snap, fl := in.snap, in.filler
	in.mu.Unlock()
	if fl != nil {
		fl.SetTab(tab, "")
	}
	if rp, ok := snap.(browser.Repinner); ok && provider {
		if err := rp.Repin(ctx, targetID); err != nil {
			return err
		}
	}
	m.viewEvent(in, navEvent(targetID, t.URL, t.Title))
	m.viewTabs(in, v)
	return nil
}

// viewTabs reports the tab list to the person's panel (an EvTabs event); called after
// every change of the pages, their titles or the pinned tab.
func (m *browserManager) viewTabs(in *browserInstance, v *instanceView) {
	type tab struct {
		ID     string `json:"id"`
		Host   string `json:"host"`
		Title  string `json:"title"`
		Active bool   `json:"active"`
	}
	v.mu.Lock()
	tabs := make([]tab, 0, len(v.pages))
	for id, t := range v.pages {
		if strings.HasPrefix(t.URL, "devtools://") || strings.HasPrefix(t.URL, "chrome-extension://") {
			continue
		}
		tabs = append(tabs, tab{ID: v.ids.ID(id), Host: hostOnly(t.URL), Title: capText(eventTitle(t.URL, t.Title), 200), Active: id == v.pinned})
	}
	v.mu.Unlock()
	sort.Slice(tabs, func(i, j int) bool { return tabNum(tabs[i].ID) < tabNum(tabs[j].ID) })
	m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvTabs, Detail: jsonOf(map[string]any{"tabs": tabs})})
}

// tabOp applies the person's tab choice: switch pins a tab, close closes one (closing
// the pinned tab pins another, see targetDestroyed), new opens a blank tab and pins it.
func (m *browserManager) tabOp(ctx context.Context, in *browserInstance, v *instanceView, ev proto.InputEvent) error {
	if t, ok := v.ids.Target(ev.Text); ok {
		ev.Text = t // the panel names tabs by their short ids
	}
	switch ev.Type {
	case "", proto.TabSwitch:
		return m.pinTab(ctx, in, ev.Text)
	case proto.TabClose:
		v.mu.Lock()
		_, ok := v.pages[ev.Text]
		v.mu.Unlock()
		if !ok {
			return errNoPage
		}
		return cdp.CloseTarget(ctx, v.conn, ev.Text)
	case proto.TabNew:
		id, err := cdp.CreateTarget(ctx, v.conn, "about:blank")
		if err != nil {
			return err
		}
		v.mu.Lock()
		v.known[id], v.pages[id] = true, cdp.TargetInfo{TargetID: id, Type: "page", URL: "about:blank"}
		v.mu.Unlock()
		return m.pinTab(ctx, in, id)
	}
	return errors.New("browser: unknown tab operation")
}

// providerTarget is the actions provider's tab once any command in flight ended.
func (m *browserManager) providerTarget(in *browserInstance) string {
	in.mu.Lock()
	snap := in.snap
	in.mu.Unlock()
	if rp, ok := snap.(browser.Repinner); ok {
		return rp.PinnedTarget()
	}
	return ""
}

func (v *instanceView) hasPage(targetID string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	_, ok := v.pages[targetID]
	return ok
}

func (v *instanceView) targetSession(targetID string) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	for s, t := range v.sessions {
		if t == targetID {
			return s
		}
	}
	return ""
}

// downloadEvent reports a download's progress to the hub.
func (m *browserManager) downloadEvent(in *browserInstance, d browser.Download) {
	m.viewEvent(in, &proto.BrowserEvent{Kind: proto.EvDownload, Host: d.Host, Detail: jsonOf(d)})
}
