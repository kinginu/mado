package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	brw "github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/media"
	"github.com/kinginu/mado/internal/proto"
)

// The browser's hub side (M33, DESIGN §36): config, the workers' browser users, the
// request/answer plumbing, the media fan-out and the session option. The tracks'
// code lives in browser_tools.go, browser_events.go, browser_api.go,
// browser_settings_api.go, browser_live.go and browser_downloads.go.

func init() { shellRoutes = append(shellRoutes, "GET /browser") } // the settings page (DESIGN §36.13)

// BrowserConfig is [browser] in hub.toml (DESIGN §36.11). Optional.
type BrowserConfig struct {
	// Enabled defaults to true: the tools appear in chats with the browser on while a
	// browser worker is online for the owner.
	Enabled *bool `toml:"enabled"`
	// Machine names the workers whose browsers the hub uses (a name or a list of names).
	// Required with enabled = true; unset, a browser is used only while exactly one
	// machine is enrolled, so no other enrolled machine can claim the owner's browser.
	Machine machineNames `toml:"machine"`
	// Deny are domain patterns refused for every user (besides the hub's own name).
	Deny []string `toml:"deny"`
	// Limits; 0 = brw.DefaultLimits.
	MaxActionsPerTurn    int `toml:"max_actions_per_turn"`
	MaxActionsPerSession int `toml:"max_actions_per_session"`
	MaxToolRounds        int `toml:"max_tool_rounds"`
	// The live view's defaults: JPEG quality (default 60) and the largest frame side
	// (default 1280).
	Quality  int `toml:"quality"`
	MaxWidth int `toml:"max_width"`
	// The cast's caps per browser session, for slow links between the hub and the
	// browser's machine: frames per second (default 10) and KiB per second (default 64).
	CastFPS  int `toml:"cast_fps"`
	CastKiBs int `toml:"cast_kib_per_sec"`
}

func (c BrowserConfig) on() bool { return c.Enabled == nil || *c.Enabled }

// machineNames is `machine = "box"` or `machine = ["box", "vm"]`.
type machineNames []string

func (m *machineNames) UnmarshalTOML(v any) error {
	switch x := v.(type) {
	case string:
		*m = nil
		if x != "" {
			*m = machineNames{x}
		}
	case []any:
		*m = nil
		for _, e := range x {
			s, ok := e.(string)
			if !ok || s == "" {
				return errors.New("[browser] machine: a worker name or a list of names")
			}
			*m = append(*m, s)
		}
	default:
		return errors.New("[browser] machine: a worker name or a list of names")
	}
	return nil
}

func (c BrowserConfig) validate() error {
	if c.Enabled != nil && *c.Enabled && len(c.Machine) == 0 {
		return errors.New("[browser] enabled = true needs machine: the name (or names) of the workers whose browsers the hub uses")
	}
	for _, p := range c.Deny {
		if _, err := brw.NormalizePattern(p); err != nil {
			return fmt.Errorf("[browser] deny: %v", err)
		}
	}
	for name, v := range map[string]int{"max_actions_per_turn": c.MaxActionsPerTurn, "max_actions_per_session": c.MaxActionsPerSession,
		"max_tool_rounds": c.MaxToolRounds} {
		if v < 0 || v > 10000 {
			return fmt.Errorf("[browser] %s: 0..10000", name)
		}
	}
	if c.Quality < 0 || c.Quality > 100 || c.MaxWidth < 0 || c.MaxWidth > 4096 {
		return errors.New("[browser] quality 0..100, max_width 0..4096")
	}
	if c.CastFPS < 0 || c.CastFPS > 60 || c.CastKiBs < 0 || c.CastKiBs > 1<<20 {
		return errors.New("[browser] cast_fps 0..60, cast_kib_per_sec 0..1048576")
	}
	return nil
}

// limits are the effective limits.
func (c BrowserConfig) limits() brw.Limits {
	l := brw.DefaultLimits
	if c.MaxActionsPerTurn > 0 {
		l.ActionsPerTurn = c.MaxActionsPerTurn
	}
	if c.MaxActionsPerSession > 0 {
		l.ActionsPerSession = c.MaxActionsPerSession
	}
	if c.MaxToolRounds > 0 {
		l.MaxToolRounds = c.MaxToolRounds
	}
	return l
}

// browserHub is the hub's browser state.
type browserHub struct {
	store *brw.Store
	fan   media.Fanout // live viewers by browser session id

	mu       sync.Mutex
	waits    map[string]browserWaiter // request id -> its waiter
	blobs    map[string]browserBlob   // download query id -> chunks
	machines map[string]string        // live browser session -> machine (media routing cache)
	turns    map[string]int           // chat session -> actions in the running turn (safety-tools)

	live liveState // the live viewers' sessions (browser_live.go, cdp-view track)
}

type browserWaiter struct {
	machineID string
	ch        chan *proto.BrowserResult
}

func (h *Hub) setupBrowser() error {
	if err := brw.Migrate(h.store.db); err != nil {
		return err
	}
	h.br = &browserHub{store: brw.NewStore(h.store.db), waits: map[string]browserWaiter{},
		blobs: map[string]browserBlob{}, machines: map[string]string{}, turns: map[string]int{}}
	h.br.fan.OnViewers = h.browserViewers
	h.setupBrowserTools()
	return nil
}

// --- workers

// onBrowserStatus keeps the worker's browser users; only a worker with the capability.
func (h *Hub) onBrowserStatus(wc *workerConn, m *proto.BrowserStatus) {
	var users []proto.BrowserUser
	for _, u := range m.Users {
		if u.User != "" && len(u.User) <= 320 && utf8.ValidString(u.User) && len(users) < 100 && len(u.Error) <= 500 {
			users = append(users, u)
		}
	}
	h.mu.Lock()
	ok := slices.Contains(wc.caps, proto.CapBrowser)
	if ok {
		wc.browserUsers = users
	}
	h.mu.Unlock()
	if ok {
		h.browserStatusChanged(wc.machineID, users)
	}
}

// browserTarget is the worker and [browser] users entry that serve a mado user.
type browserTarget struct {
	machineID, machine, user string
	state, bsid              string
}

// browserTargetFor finds the online browser worker that serves the owner (by sub, or by
// a verified e-mail): one of the [browser] machines, the first by name, else the only one enrolled.
func (h *Hub) browserTargetFor(sub string) *browserTarget {
	if h.br == nil || !h.cfg.Browser.on() {
		return nil
	}
	email := h.store.VerifiedEmail(sub) // a worker names a user by sub, or by an e-mail the IdP verified
	ms, _ := h.store.Machines()
	names := map[string]string{}
	for _, m := range ms {
		names[m.ID] = m.Name
	}
	pinned := h.cfg.Browser.Machine
	if len(pinned) == 0 && len(ms) != 1 {
		return nil // unpinned: only a hub with a single enrolled machine uses its browser
	}
	var best *browserTarget
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, wc := range h.workers {
		if !slices.Contains(wc.caps, proto.CapBrowser) || (len(pinned) > 0 && !slices.Contains(pinned, names[id])) {
			continue
		}
		for _, bu := range wc.browserUsers {
			if bu.User != sub && (email == "" || !strings.EqualFold(bu.User, email)) {
				continue
			}
			t := &browserTarget{machineID: id, machine: names[id], user: bu.User, state: bu.State, bsid: bu.BrowserSessionID}
			if best == nil || t.machine < best.machine {
				best = t
			}
		}
	}
	return best
}

// browserOffered: the session's owner switched the browser on for it and a browser
// worker is online for the owner (DESIGN §36.7).
func (h *Hub) browserOffered(c toolCtx) bool {
	return h.br != nil && h.cfg.Browser.on() && h.store.SessionBrowser(c.S.ID).On && h.browserTargetFor(c.S.OwnerSub) != nil
}

// browserAsk sends a request frame and waits for its browser_result from the same
// machine; on failure the result is nil and code says why (offline, timeout).
func (h *Hub) browserAsk(ctx context.Context, machineID, reqID string, f proto.Frame, wait time.Duration) (*proto.BrowserResult, string) {
	wc := h.worker(machineID)
	if wc == nil {
		return nil, proto.BrowserOffline
	}
	w := browserWaiter{machineID: machineID, ch: make(chan *proto.BrowserResult, 1)}
	h.br.mu.Lock()
	h.br.waits[reqID] = w
	h.br.mu.Unlock()
	defer func() {
		h.br.mu.Lock()
		delete(h.br.waits, reqID)
		h.br.mu.Unlock()
	}()
	if err := wc.send(ctx, f); err != nil {
		return nil, proto.BrowserOffline
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case r := <-w.ch:
		return r, ""
	case <-t.C:
		return nil, proto.BrowserTimeout
	case <-ctx.Done():
	}
	act, ok := f.(*proto.BrowserAction)
	if !ok || !h.hasCap(wc, proto.CapBrowserCancel) {
		return nil, proto.BrowserTimeout
	}
	// The asker gave up: the worker drops the action or stops waiting, and its answer
	// says which.
	cctx, done := context.WithTimeout(context.WithoutCancel(ctx), browserCancelGrace)
	defer done()
	if wc.send(cctx, &proto.BrowserCancel{RequestID: reqID, User: act.User, BrowserSessionID: act.BrowserSessionID}) != nil {
		return nil, proto.BrowserCancelled
	}
	select {
	case r := <-w.ch:
		return r, ""
	case <-cctx.Done():
		return nil, proto.BrowserCancelled
	}
}

// browserCancelGrace is how long a cancelled action's real outcome is awaited.
const browserCancelGrace = 5 * time.Second

// onBrowserResult hands a result to its waiter; a result from another machine, or
// with an oversized image or data, is dropped.
func (h *Hub) onBrowserResult(wc *workerConn, m *proto.BrowserResult) {
	if len(m.Image) > proto.MaxBrowserImage || len(m.Data) > proto.MaxBrowserData ||
		(m.Pending != nil && len(m.Pending.Crop) > proto.MaxBrowserImage) {
		h.log.Warn("browser result over its limits", "machine", wc.machineID)
		return
	}
	h.br.mu.Lock()
	w, ok := h.br.waits[m.RequestID]
	h.br.mu.Unlock()
	if !ok || w.machineID != wc.machineID {
		return
	}
	select {
	case w.ch <- m:
	default:
	}
}

// --- media

// onWorkerMedia routes a binary message: a frame to the session's viewers when the
// session is live on this machine, a blob chunk to its download waiter. It never
// blocks the worker's read loop.
func (h *Hub) onWorkerMedia(wc *workerConn, b []byte) {
	if h.br == nil {
		return
	}
	kind, hd, _, err := proto.DecodeMedia(b)
	if err != nil {
		return
	}
	switch kind {
	case proto.MediaFrame:
		if h.browserMachine(hd.BrowserSessionID) != wc.machineID {
			return
		}
		h.br.fan.Publish(hd.BrowserSessionID, media.Msg{Binary: true, Data: b})
	case proto.MediaBlob:
		h.br.mu.Lock()
		bl := h.br.blobs[hd.RequestID]
		h.br.mu.Unlock()
		ch := bl.ch
		if ch == nil || bl.machineID != wc.machineID { // only the machine that was asked answers
			return
		}
		select {
		case ch <- b:
		default: // the reader fell behind: it sees the gap in Seq and fails
		}
	}
}

// browserMachine is the machine of a live browser session ("" when none), cached.
func (h *Hub) browserMachine(bsid string) string {
	h.br.mu.Lock()
	m, ok := h.br.machines[bsid]
	h.br.mu.Unlock()
	if ok {
		return m
	}
	m, err := h.br.store.LiveMachine(bsid)
	if err != nil {
		return ""
	}
	h.br.mu.Lock()
	h.br.machines[bsid] = m
	h.br.mu.Unlock()
	return m
}

// browserForget drops a browser session from the routing cache (it ended).
func (h *Hub) browserForget(bsid string) {
	h.br.mu.Lock()
	delete(h.br.machines, bsid)
	h.br.mu.Unlock()
	h.liveForget(bsid)
}

// browserBlobs registers a download query's chunk channel; cancel removes it.
func (h *Hub) browserBlobs(reqID, machineID string) (<-chan []byte, func()) {
	ch := make(chan []byte, 64)
	h.br.mu.Lock()
	h.br.blobs[reqID] = browserBlob{ch: ch, machineID: machineID}
	h.br.mu.Unlock()
	return ch, func() {
		h.br.mu.Lock()
		delete(h.br.blobs, reqID)
		h.br.mu.Unlock()
	}
}

// browserBlob is a download query's chunk channel and the machine asked.
type browserBlob struct {
	ch        chan []byte
	machineID string
}

// browserPublish sends a JSON text message to the session's live viewers
// ({"t":"state"|"event"|"log"|"handoff"|"machine", …}, DESIGN §36.13).
func (h *Hub) browserPublish(bsid string, v any) {
	b, err := json.Marshal(v)
	if err != nil || h.br == nil {
		return
	}
	h.br.fan.Publish(bsid, media.Msg{Data: b})
}

// --- the session option

// browserView fills a chat's browser fields of the session view.
func (h *Hub) browserView(s *Session, v *apiSessionView) {
	if h.br == nil {
		return
	}
	b := h.store.SessionBrowser(s.ID)
	v.Browser = &b
	v.BrowserReady = h.browserTargetFor(s.OwnerSub) != nil
}

// setChatBrowser switches a chat's browser on or off and sets its allowlist; a live
// Claude Code chat gets its new tool list at once. Switching off stops nothing: the
// tools disappear and the instance stops when idle.
func (h *Hub) setChatBrowser(ctx context.Context, ws *WebSession, s *Session, b SessionBrowser) error {
	if !(s.Kind == KindChat && !s.Concierge) && s.Kind != KindClaudeChat {
		return userError("only a chat can use the browser")
	}
	if err := b.Normalize(); err != nil {
		return err
	}
	if err := h.store.SetSessionBrowser(s.ID, b); err != nil {
		return errors.New("could not store the browser option")
	}
	h.store.Audit(ws.User.Sub, "session_browser", fmt.Sprintf("%s on=%t allow=%d", s.ID, b.On, len(b.Allow)))
	if s.Kind == KindClaudeChat {
		h.refreshSessionTools(ctx, s)
	}
	if h.br != nil {
		if bs, err := h.br.store.LiveFor(s.OwnerSub, s.ID); err == nil && bs.EndedAt == 0 {
			h.browserPushRules(ctx, s.OwnerSub) // the proxy follows the chat's new allowlist
		}
	}
	return nil
}

// browserSessionDeleted removes the browser rows of a deleted chat.
func (h *Hub) browserSessionDeleted(s *Session) {
	if h.br == nil {
		return
	}
	h.browserChatDeleted(s) // stops a live browser first (browser_api.go)
	if list, err := h.br.store.SessionsOf(s.OwnerSub, s.ID); err == nil {
		for _, b := range list {
			h.browserForget(b.ID)
		}
	}
	_ = h.br.store.DeleteChatSession(s.OwnerSub, s.ID)
}

// browserRoutes registers the browser's routes (one file per track).
func (h *Hub) browserRoutes(mux *http.ServeMux) {
	h.browserSessionRoutes(mux)  // browser_api.go
	h.browserSettingsRoutes(mux) // browser_settings_api.go
	h.browserLiveRoutes(mux)     // browser_live.go
}
