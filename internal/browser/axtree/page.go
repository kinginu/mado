// Package axtree is the snapshot and action provider of the browser the model
// drives (DESIGN §36.21): the tree comes from Accessibility.getFullAXTree and
// DOM.getDocument of every frame (out-of-process frames through flat sessions), refs
// are mado's own and map to backend node ids, and actions go through DOM and Input
// commands. It works on one pinned page target over any cdp.Conn and does not import
// package browser (which adapts it to the Snapshotter and Actor seams).
package axtree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/net/idna"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/browser/cdp"
)

// Errors the provider returns; the browser package maps them to result codes.
var (
	ErrStaleRef    = errors.New("axtree: stale element ref")
	ErrSecretField = errors.New("axtree: secret field")
	ErrTimeout     = errors.New("axtree: timed out")
	ErrBadURL      = errors.New("axtree: only http and https URLs can be opened")
	ErrNotVisible  = errors.New("axtree: the element is not visible")
	ErrDisabled    = errors.New("axtree: the element is disabled")
	ErrNoOption    = errors.New("axtree: no option matches")
	ErrNoTab       = errors.New("axtree: no such tab")
	ErrBadKey      = errors.New("axtree: unknown key")
	ErrBadScope    = errors.New("axtree: the scope matches nothing")
)

// CoveredError says another element would receive the click; Cover describes it
// (page content: the caller treats it as untrusted).
type CoveredError struct{ Cover string }

func (e *CoveredError) Error() string { return "axtree: the element is covered by another element" }

// NavError is a failed navigation with Chromium's fixed net error code.
type NavError struct{ Code string }

func (e *NavError) Error() string { return "axtree: navigation failed: " + e.Code }

// Options tune a Page; zero values take the defaults.
type Options struct {
	CallTimeout   time.Duration // one CDP call (default 10 s)
	LoadTimeout   time.Duration // a navigation's load (default 15 s)
	SettleTime    time.Duration // after an action, how long to watch for a navigation to start (default 250 ms)
	HandleDialogs bool          // accept alerts, dismiss confirm/prompt/beforeunload (when nobody else does)
	// OnSwitch is called after the pinned tab changes (the tabs action's switch, new or close).
	OnSwitch func(targetID string)
	// Secrets lists a tab's filled secret elements: their values are hidden and
	// scrubbed from snapshots and reads, and typing into them is refused.
	Secrets func(targetID string) []SecretNode
	// TabIDs, when set, is the short-id registry shared with the rest of the worker.
	TabIDs *TabIDs
}

// Page is the provider over one browser connection and its pinned tab. One command
// runs at a time (mu); refs stay valid while their document lives.
type Page struct {
	conn cdp.Conn
	opt  Options

	mu      sync.Mutex // one command at a time
	target  string     // the pinned tab's target id
	session string     // our flat session on it

	// Event state, guarded by ev.
	ev        sync.Mutex
	children  map[string]string           // OOPIF frame id -> session id
	childOf   map[string]string           // session id -> frame id
	loads     int                         // load events of the main frame seen
	navStart  int                         // navigations of the main frame requested/started
	stops     int                         // the main frame stopped loading
	mainFrame string                      // the main frame's id as of the last mark
	newTabs   []string                    // target ids of pages opened since the last action
	dialogs   []string                    // dialog types since the last action
	downs     []string                    // download file names since the last action
	dlSeen    map[string]bool             // download guids reported
	idle      map[string]bool             // loader id -> networkIdle seen
	pressing  chan struct{}               // open while a press is armed: new frames wait to start
	pressPeek func(context.Context) error // while armed: whether the key may go on
	unsubs    []func()

	// Refs, guarded by mu.
	refs    map[string]*refEntry
	byNode  map[nodeKey]string // the same element keeps its ref across snapshots
	nextRef int
	tabIDs  map[string]string // target id -> short tab id ("t1")
	tabRev  map[string]string
	nextTab int
	lastSet map[nodeKey]bool // interactive elements of the last snapshot or scan
	snapDoc string           // the document of the last full snapshot, guarded by mu
	// Secret values seen in the document stickyDoc (SecretValues), guarded by mu.
	sticky    []string
	stickyDoc string
}

type nodeKey struct {
	frame   string
	backend int64
}

type refEntry struct {
	Ref      string
	Backend  int64
	Frame    string
	Session  string
	Loader   string
	Role     string
	Name     string
	FrameURL string
}

// New attaches to the target and returns its provider.
func New(ctx context.Context, conn cdp.Conn, targetID string, opt Options) (*Page, error) {
	if opt.CallTimeout <= 0 {
		opt.CallTimeout = 10 * time.Second
	}
	if opt.LoadTimeout <= 0 {
		opt.LoadTimeout = 15 * time.Second
	}
	if opt.SettleTime <= 0 {
		opt.SettleTime = 250 * time.Millisecond
	}
	p := &Page{conn: conn, opt: opt, children: map[string]string{}, childOf: map[string]string{}, idle: map[string]bool{}, dlSeen: map[string]bool{},
		refs: map[string]*refEntry{}, byNode: map[nodeKey]string{}, tabIDs: map[string]string{}, tabRev: map[string]string{}}
	p.subscribe()
	_ = p.call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}, nil)
	if err := p.pin(ctx, targetID); err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

// Close drops the subscriptions; the connection stays open (its owner closes it).
func (p *Page) Close() {
	p.ev.Lock()
	defer p.ev.Unlock()
	for _, u := range p.unsubs {
		u()
	}
	p.unsubs = nil
}

// TargetID is the pinned tab.
func (p *Page) TargetID() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.target
}

// Repin makes targetID the tab (the caller's own switch: OnSwitch is not called).
func (p *Page) Repin(ctx context.Context, targetID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.target == targetID {
		return nil
	}
	return p.pin(ctx, targetID)
}

// pin attaches a session to targetID and makes it the tab; refs are dropped.
func (p *Page) pin(ctx context.Context, targetID string) error {
	sid, err := p.conn.Attach(ctx, targetID)
	if err != nil {
		return err
	}
	for _, m := range []string{"Page.enable", "DOM.enable", "Accessibility.enable"} {
		if err := p.call(ctx, sid, m, nil, nil); err != nil {
			return fmt.Errorf("%s: %w", m, err)
		}
	}
	_ = p.call(ctx, sid, "Page.setLifecycleEventsEnabled", map[string]any{"enabled": true}, nil)
	// A page that opened a popup is backgrounded and its input acks then stall 5 s.
	_ = p.call(ctx, sid, "Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true}, nil)
	if err := p.installGuard(ctx, sid); err != nil {
		return fmt.Errorf("key guard: %w", err)
	}
	// Frames start paused, so their guard is in place before their scripts run.
	_ = p.call(ctx, sid, "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil)
	p.ev.Lock()
	old := p.session
	for f, s := range p.children {
		delete(p.childOf, s)
		delete(p.children, f)
	}
	p.ev.Unlock()
	if old != "" {
		_ = p.call(ctx, "", "Target.detachFromTarget", map[string]any{"sessionId": old}, nil)
	}
	p.ev.Lock()
	p.target, p.session = targetID, sid
	p.ev.Unlock()
	p.tabID(targetID)
	p.refs, p.byNode, p.lastSet = map[string]*refEntry{}, map[nodeKey]string{}, nil
	return nil
}

// afterPress waits for an armed press to end: a frame that starts meanwhile would have
// an unarmed guard. The press itself is bounded (key), and its disarm closes the channel
// only once every guard it armed is disarmed.
func (p *Page) afterPress() {
	p.ev.Lock()
	ch := p.pressing
	p.ev.Unlock()
	if ch != nil {
		<-ch
	}
}

func (p *Page) subscribe() {
	on := func(m string, fn func(string, json.RawMessage)) { p.unsubs = append(p.unsubs, p.conn.Subscribe(m, fn)) }
	on("Target.attachedToTarget", func(sid string, raw json.RawMessage) {
		var e struct {
			SessionID  string `json:"sessionId"`
			TargetInfo struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
			} `json:"targetInfo"`
			Waiting bool `json:"waitingForDebugger"`
		}
		if json.Unmarshal(raw, &e) != nil || !p.ours(sid) {
			return
		}
		resume := func() {
			if e.Waiting {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = p.conn.Call(ctx, e.SessionID, "Runtime.runIfWaitingForDebugger", nil, nil)
				cancel()
			}
		}
		if e.TargetInfo.Type != "iframe" {
			go resume() // a worker of the page: nothing to set up
			return
		}
		p.ev.Lock()
		p.children[e.TargetInfo.TargetID] = e.SessionID
		p.childOf[e.SessionID] = e.TargetInfo.TargetID
		p.ev.Unlock()
		go func() {
			defer resume()
			defer p.afterPress()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for _, m := range []string{"Page.enable", "DOM.enable", "Accessibility.enable"} {
				_ = p.conn.Call(ctx, e.SessionID, m, nil, nil)
			}
			_ = p.conn.Call(ctx, e.SessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": keyGuardJS,
				"worldName": isolatedWorld, "runImmediately": true}, nil)
			_ = p.conn.Call(ctx, e.SessionID, "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil)
		}()
	})
	on("Target.detachedFromTarget", func(_ string, raw json.RawMessage) {
		var e struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(raw, &e) != nil {
			return
		}
		p.ev.Lock()
		if f, ok := p.childOf[e.SessionID]; ok {
			delete(p.children, f)
			delete(p.childOf, e.SessionID)
		}
		p.ev.Unlock()
	})
	on("Page.loadEventFired", func(sid string, _ json.RawMessage) {
		if p.isMain(sid) {
			p.ev.Lock()
			p.loads++
			p.ev.Unlock()
		}
	})
	on("Page.frameRequestedNavigation", func(sid string, raw json.RawMessage) { p.noteNav(sid, raw) })
	on("Page.frameStoppedLoading", func(sid string, raw json.RawMessage) { p.noteStop(sid, raw) })
	on("Page.frameStartedNavigating", func(sid string, raw json.RawMessage) { p.noteNav(sid, raw) })
	on("Page.lifecycleEvent", func(sid string, raw json.RawMessage) {
		var e struct {
			LoaderID string `json:"loaderId"`
			Name     string `json:"name"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Name == "networkIdle" && p.isMain(sid) {
			p.ev.Lock()
			p.idle[e.LoaderID] = true
			p.ev.Unlock()
		}
	})
	on("Target.targetCreated", func(_ string, raw json.RawMessage) {
		var e struct {
			TargetInfo cdp.TargetInfo `json:"targetInfo"`
		}
		if json.Unmarshal(raw, &e) != nil || e.TargetInfo.Type != "page" {
			return
		}
		p.ev.Lock()
		p.newTabs = append(p.newTabs, e.TargetInfo.TargetID)
		p.ev.Unlock()
	})
	on("Page.javascriptDialogOpening", func(sid string, raw json.RawMessage) {
		var e struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &e) != nil || !p.ours(sid) {
			return
		}
		p.ev.Lock()
		p.dialogs = append(p.dialogs, e.Type)
		p.ev.Unlock()
		if p.opt.HandleDialogs {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = p.conn.Call(ctx, sid, "Page.handleJavaScriptDialog", map[string]any{"accept": e.Type == "alert"}, nil)
			}()
		}
	})
	dl := func(_ string, raw json.RawMessage) {
		var e struct {
			GUID              string `json:"guid"`
			SuggestedFilename string `json:"suggestedFilename"`
		}
		if json.Unmarshal(raw, &e) == nil {
			p.ev.Lock()
			// Browser.* and the older Page.* event both report a download: once per guid.
			if !p.dlSeen[e.GUID] {
				if len(p.dlSeen) > 1000 {
					p.dlSeen = map[string]bool{}
				}
				p.dlSeen[e.GUID] = true
				p.downs = append(p.downs, safeName(e.SuggestedFilename))
			}
			p.ev.Unlock()
		}
	}
	on("Browser.downloadWillBegin", dl)
	on("Page.downloadWillBegin", dl)
}

func (p *Page) noteNav(sid string, raw json.RawMessage) {
	var e struct {
		FrameID     string `json:"frameId"`
		Disposition string `json:"disposition"`
	}
	if json.Unmarshal(raw, &e) != nil || !p.isMain(sid) || (e.Disposition != "" && e.Disposition != "currentTab") {
		return
	}
	p.ev.Lock()
	if e.FrameID == p.mainFrame || p.mainFrame == "" {
		p.navStart++
	}
	p.ev.Unlock()
}

// noteStop counts the main frame's stopped loads (a navigation that became a
// download stops without a load event).
func (p *Page) noteStop(sid string, raw json.RawMessage) {
	var e struct {
		FrameID string `json:"frameId"`
	}
	if json.Unmarshal(raw, &e) != nil || !p.isMain(sid) {
		return
	}
	p.ev.Lock()
	if e.FrameID == p.mainFrame {
		p.stops++
	}
	p.ev.Unlock()
}

func (p *Page) mainSession() string {
	p.ev.Lock()
	defer p.ev.Unlock()
	return p.session
}

// isMain reports whether sid is our session on the tab. p.session is written only
// under p.mu and p.ev both, so reading it under ev is safe.
func (p *Page) isMain(sid string) bool { return sid != "" && sid == p.mainSession() }

func (p *Page) ours(sid string) bool {
	p.ev.Lock()
	defer p.ev.Unlock()
	_, child := p.childOf[sid]
	return sid != "" && (sid == p.session || child)
}

// call runs one CDP call with the call timeout; a call on a page session that times
// out terminates the page's running script, so a runaway script cannot wedge the tab.
func (p *Page) call(ctx context.Context, sid, method string, params, result any) error {
	cctx, cancel := context.WithTimeout(ctx, p.opt.CallTimeout)
	defer cancel()
	err := p.conn.Call(cctx, sid, method, params, result)
	if err != nil && errors.Is(cctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		if sid != "" {
			tctx, tcancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = p.conn.Call(tctx, sid, "Runtime.terminateExecution", nil, nil)
			tcancel()
		}
		return fmt.Errorf("%w: %s", ErrTimeout, method)
	}
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("%w: %s", ErrTimeout, method)
	}
	return err
}

// --- page state

// State is the pinned tab's page as the model may see it (host and path only) plus
// the worker's full URL.
type State struct {
	URL      string
	Host     string
	Path     string
	Title    string
	Lang     string
	Loader   string // the main frame's loader id (the document)
	FrameID  string
	Loading  bool
	Secure   bool
	Language string
}

// HostPath splits a URL into the model's view: host and path, never the query.
func HostPath(raw string) (host, path string) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		if strings.HasPrefix(raw, "about:") {
			if i := strings.IndexAny(raw, "?#"); i >= 0 {
				raw = raw[:i]
			}
			return "", raw
		}
		return "", ""
	}
	path = u.EscapedPath()
	if path == "" {
		path = "/"
	}
	return u.Host, path
}

// URLFreeTitle is a tab's title without its URL: until a page names itself Chromium
// reports its URL (in any of its spellings) as the title, and the query and fragment
// must not leave; such a title becomes host and path.
func URLFreeTitle(raw, title string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.RawQuery == "" && u.Fragment == "" && !u.ForceQuery) {
		return title
	}
	bare := strings.TrimPrefix(strings.TrimPrefix(raw, u.Scheme+"://"), u.Scheme+":")
	cands := []string{raw, bare}
	if u.RawQuery != "" {
		cands = append(cands, u.RawQuery)
		if q, err := url.QueryUnescape(u.RawQuery); err == nil {
			cands = append(cands, q)
		}
		if q, err := url.PathUnescape(u.RawQuery); err == nil {
			cands = append(cands, q)
		}
	}
	if u.Fragment != "" {
		cands = append(cands, "#"+u.EscapedFragment(), "#"+u.Fragment)
	}
	hit := false
	for _, c := range cands {
		hit = hit || c != "" && strings.Contains(title, c)
	}
	if !hit && strings.ContainsAny(title, "?#") {
		h := u.Hostname()
		uh, _ := idna.ToUnicode(h)
		hit = h != "" && (strings.Contains(title, h) || uh != "" && strings.Contains(title, uh))
	}
	if hit || u.ForceQuery && strings.Contains(title, bare) {
		return u.Host + u.EscapedPath()
	}
	return title
}

type frameInfo struct {
	ID       string
	Parent   string
	URL      string
	Origin   string
	Loader   string
	Session  string
	Name     string
	OOPIF    bool
	children []string
}

type frameTreeJSON struct {
	Frame struct {
		ID             string `json:"id"`
		ParentID       string `json:"parentId"`
		LoaderID       string `json:"loaderId"`
		URL            string `json:"url"`
		SecurityOrigin string `json:"securityOrigin"`
		Name           string `json:"name"`
	} `json:"frame"`
	ChildFrames []frameTreeJSON `json:"childFrames"`
}

// frames returns every frame of the tab: the main frame first, then children,
// including out-of-process frames from their own sessions.
func (p *Page) frames(ctx context.Context) (map[string]*frameInfo, string, error) {
	out := map[string]*frameInfo{}
	var walk func(t frameTreeJSON, sid string, oop bool)
	walk = func(t frameTreeJSON, sid string, oop bool) {
		f := &frameInfo{ID: t.Frame.ID, Parent: t.Frame.ParentID, URL: t.Frame.URL, Origin: t.Frame.SecurityOrigin,
			Loader: t.Frame.LoaderID, Session: sid, Name: t.Frame.Name, OOPIF: oop}
		out[f.ID] = f
		for _, c := range t.ChildFrames {
			f.children = append(f.children, c.Frame.ID)
			walk(c, sid, false)
		}
	}
	var r struct {
		FrameTree frameTreeJSON `json:"frameTree"`
	}
	if err := p.call(ctx, p.session, "Page.getFrameTree", nil, &r); err != nil {
		return nil, "", err
	}
	walk(r.FrameTree, p.session, false)
	main := r.FrameTree.Frame.ID
	seen := map[string]bool{}
	for {
		p.ev.Lock()
		var todo [][2]string
		for f, s := range p.children {
			if !seen[s] {
				todo = append(todo, [2]string{f, s})
			}
		}
		p.ev.Unlock()
		if len(todo) == 0 {
			break
		}
		for _, fs := range todo {
			seen[fs[1]] = true
			var cr struct {
				FrameTree frameTreeJSON `json:"frameTree"`
			}
			if p.call(ctx, fs[1], "Page.getFrameTree", nil, &cr) != nil {
				continue
			}
			walk(cr.FrameTree, fs[1], true)
			if f := out[cr.FrameTree.Frame.ID]; f != nil && f.Parent == "" {
				// An OOPIF's own tree has no parent id; the parent comes from the owner.
				f.Parent = "?"
			}
		}
	}
	return out, main, nil
}

// state reads the main frame's URL, title and loader.
func (p *Page) state(ctx context.Context) (State, error) {
	var r struct {
		FrameTree frameTreeJSON `json:"frameTree"`
	}
	if err := p.call(ctx, p.session, "Page.getFrameTree", nil, &r); err != nil {
		return State{}, err
	}
	s := State{URL: r.FrameTree.Frame.URL, Loader: r.FrameTree.Frame.LoaderID, FrameID: r.FrameTree.Frame.ID}
	s.Host, s.Path = HostPath(s.URL)
	s.Secure = strings.HasPrefix(s.URL, "https:")
	var ev struct {
		Result struct {
			Value struct {
				Title string `json:"title"`
				Lang  string `json:"lang"`
				Ready string `json:"ready"`
			} `json:"value"`
		} `json:"result"`
	}
	if err := p.call(ctx, p.session, "Runtime.evaluate", map[string]any{
		"expression":    `({title: document.title, lang: document.documentElement ? document.documentElement.lang : "", ready: document.readyState})`,
		"returnByValue": true, "silent": true,
	}, &ev); err == nil {
		s.Title, s.Lang = capRunes(ev.Result.Value.Title, 200), capRunes(ev.Result.Value.Lang, 20)
		s.Loading = ev.Result.Value.Ready == "loading"
	}
	return s, nil
}

// State reports the pinned tab's page.
func (p *Page) State(ctx context.Context) (State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state(ctx)
}

// --- helpers

func capRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// safeName keeps a download's suggested name to a harmless short form.
func safeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
		if b.Len() >= 80 {
			break
		}
	}
	return b.String()
}
