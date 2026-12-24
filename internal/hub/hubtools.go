package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/tools"
)

// One registry of hub tools for every session (M31, DESIGN §35). The lightweight chat
// runner offers what toolsFor returns for a turn; a Claude Code session gets the same
// list's definitions in start_session (and session_tools on a change), and its calls
// come back through the mado MCP server to relayToolCall. Adding a hub tool is one
// entry in toolProviders.

// Tool kinds: what a session is, for the registry.
const (
	tkChat       = "chat"        // the hub's lightweight chat runner
	tkConcierge  = "concierge"   // the lightweight runner as mado's concierge
	tkClaudeChat = "claude_chat" // a chat backed by Claude Code
	tkCode       = "code"        // a Claude Code coding session
	tkJob        = "job"         // a Claude Code digest job
)

// timeoutClass is how long the hub runs one call; the worker waits a margin more.
type timeoutClass int

const (
	classFast   timeoutClass = iota // 30 s: lookups, searches, writes to the hub's own database
	classNormal                     // 2 min: fetching pages, runs under a grant
	classSlow                       // 10 min: long actions
)

func (c timeoutClass) duration() time.Duration {
	switch c {
	case classNormal:
		return 2 * time.Minute
	case classSlow:
		return 10 * time.Minute
	}
	return 30 * time.Second
}

// toolCtx is what the registry looks at to compute a session's tools.
type toolCtx struct {
	S           *Session
	Kind        string
	ProfileKind string // router or subscription for a Claude Code session; "" otherwise
	Scope       Scope
}

// toolProvider is one tool set of the registry.
type toolProvider struct {
	name         string
	kinds        []string // the tool kinds it is offered to
	profileKinds []string // nil: every profile kind
	knowledge    bool     // the owner's knowledge: not offered with scope none or unrecorded
	classes      map[string]timeoutClass
	class        timeoutClass               // for the tools classes does not name
	ask          func(toolCtx, string) bool // claude asks its own prompt before the call
	offer        func(*Hub, toolCtx) chat.ToolSet
}

// toolProviders is the registry. The order does not matter: the list is sorted by
// name and a name is the first provider's.
func toolProviders() []toolProvider {
	return []toolProvider{
		{name: "web", kinds: []string{tkChat, tkClaudeChat, tkCode},
			classes: map[string]timeoutClass{toolname.WebSearch: classFast, toolname.FetchURL: classNormal, toolname.GenerateImage: classSlow},
			// fetch_url asks in a code session, like WebFetch (DESIGN §17.12).
			ask: func(c toolCtx, n string) bool { return c.Kind == tkCode && n == toolname.FetchURL },
			offer: func(h *Hub, c toolCtx) chat.ToolSet {
				if h.tools == nil {
					return nil
				}
				switch c.Kind {
				case tkChat:
					return h.tools
				case tkCode: // Claude Code's own WebSearch serves a code session
					return filteredSet{h.tools, tools.CodeTools}
				}
				// generate_image stores a file and shows it inline: the runner's job only.
				return filteredSet{h.tools, []string{toolname.WebSearch, toolname.FetchURL}}
			}},
		{name: "concierge", kinds: []string{tkConcierge}, class: classSlow,
			offer: func(h *Hub, c toolCtx) chat.ToolSet {
				return conciergeTools{h: h, sessionID: c.S.ID, owner: c.S.OwnerSub}
			}},
		// The hub tools (DESIGN §35.1); the concierge gets search and read only.
		{name: "hub", kinds: []string{tkChat, tkConcierge, tkClaudeChat, tkCode}, knowledge: true, class: classNormal,
			classes: map[string]timeoutClass{toolname.RecordWrite: classFast, toolname.RecordQuery: classFast, toolname.Guide: classFast},
			offer: func(h *Hub, c toolCtx) chat.ToolSet {
				ts := h.generalTools(c)
				if ts != nil && c.Kind == tkConcierge {
					return filteredSet{ts, []string{toolname.Read, toolname.Search}}
				}
				return ts
			}},
		{name: "demo", kinds: []string{tkChat, tkClaudeChat}, class: classNormal,
			offer: func(h *Hub, c toolCtx) chat.ToolSet { return h.demoTools(c.S) }},
		// Sign-ins go with the browser: also not with scope none or unrecorded (DESIGN §36.25).
		{name: "vault", kinds: []string{tkChat, tkClaudeChat}, knowledge: true, class: classNormal, // with the browser switch and a filler (DESIGN §36.24)
			offer: func(h *Hub, c toolCtx) chat.ToolSet { return h.vaultTools(c.S) }},
		// The owner's logged-in sites are their data: not with scope none or unrecorded (DESIGN §36.7).
		{name: "browser", kinds: []string{tkChat, tkClaudeChat}, knowledge: true, class: classNormal,
			classes: map[string]timeoutClass{toolname.BrowserHandoff: classFast},
			offer:   func(h *Hub, c toolCtx) chat.ToolSet { return h.browserTools(c) }},
		{name: "digest", kinds: []string{tkJob},
			offer: func(h *Hub, c toolCtx) chat.ToolSet {
				if d := h.jobs.get(c.S.ID); d != nil && d.tools != nil {
					return d.tools
				}
				return nil
			}},
	}
}

// applies says whether the provider is offered to a session: its kind, its profile
// kind, and for knowledge its scope.
func (p toolProvider) applies(c toolCtx) bool {
	return slices.Contains(p.kinds, c.Kind) && (p.profileKinds == nil || slices.Contains(p.profileKinds, c.ProfileKind)) &&
		(!p.knowledge || c.Scope.Knowledge())
}

// sessionToolKind is the registry's kind of a session ("" = none: an inbox digest run
// by the hub's runner brings its own tools).
func sessionToolKind(s *Session) string {
	switch {
	case s.Concierge:
		return tkConcierge
	case s.Kind == KindChat:
		return tkChat
	case s.Kind == KindClaudeChat:
		return tkClaudeChat
	case s.Kind == KindDigest && s.MachineID != "":
		return tkJob
	case s.Kind == KindDigest:
		return ""
	}
	return tkCode
}

// sessionToolCtx gathers what the registry needs about a session.
func (h *Hub) sessionToolCtx(s *Session) toolCtx {
	c := toolCtx{S: s, Kind: sessionToolKind(s), Scope: h.store.SessionScope(s.ID)}
	if c.Kind == tkClaudeChat || c.Kind == tkCode || c.Kind == tkJob {
		c.ProfileKind = proto.KindSubscription
		if p, err := h.store.Profile(s.ProfileName); err == nil {
			c.ProfileKind = p.Kind
		}
	}
	return c
}

// offeredTools is a session's tool list: the sets, the sorted definitions, and per
// tool its set, class and whether claude asks first.
type offeredTools struct {
	sets  []chat.ToolSet
	defs  []messages.Tool
	set   map[string]int
	class map[string]timeoutClass
	ask   map[string]bool
}

// toolsFor computes the tools a session is offered.
func (h *Hub) toolsFor(c toolCtx) *offeredTools {
	o := &offeredTools{set: map[string]int{}, class: map[string]timeoutClass{}, ask: map[string]bool{}}
	for _, p := range toolProviders() {
		if !p.applies(c) {
			continue
		}
		ts := p.offer(h, c)
		if ts == nil || isNilSet(ts) {
			continue
		}
		i := len(o.sets)
		o.sets = append(o.sets, ts)
		for _, d := range ts.Defs() {
			if _, dup := o.set[d.Name]; dup || !proto.ValidToolName(d.Name) {
				continue
			}
			o.set[d.Name] = i
			o.defs = append(o.defs, d)
			cl, ok := p.classes[d.Name]
			if !ok {
				cl = p.class
			}
			o.class[d.Name] = cl
			o.ask[d.Name] = p.ask != nil && p.ask(c, d.Name)
		}
	}
	sort.Slice(o.defs, func(i, j int) bool { return o.defs[i].Name < o.defs[j].Name })
	return o
}

// isNilSet catches a typed nil inside the interface (a provider returning a nil pointer).
func isNilSet(ts chat.ToolSet) bool {
	r, ok := ts.(*tools.Registry)
	return ok && r == nil
}

func (o *offeredTools) Defs() []messages.Tool { return o.defs }

func (o *offeredTools) Names() []string {
	out := make([]string, 0, len(o.defs))
	for _, d := range o.defs {
		out = append(out, d.Name)
	}
	return out
}

func (o *offeredTools) has(name string) bool { _, ok := o.set[name]; return ok }

// MaxToolRounds is the highest limit a member set asks for (DESIGN §31.7).
func (o *offeredTools) MaxToolRounds() int { return maxToolRounds(o.sets) }

// Run runs a call in its set within the tool's timeout class.
func (o *offeredTools) Run(ctx context.Context, name string, input json.RawMessage) (tools.Result, error) {
	i, ok := o.set[name]
	if !ok {
		return tools.Result{}, tools.Error("unknown tool " + name)
	}
	ctx, cancel := context.WithTimeout(ctx, o.class[name].duration())
	defer cancel()
	return o.sets[i].Run(ctx, name, input)
}

// ToolDefs are the definitions for the worker, in the same order as Defs.
func (o *offeredTools) ToolDefs() []proto.ToolDef {
	out := []proto.ToolDef{}
	for _, d := range o.defs {
		out = append(out, proto.ToolDef{Name: d.Name, Description: d.Description, InputSchema: d.InputSchema,
			TimeoutMS: o.class[d.Name].duration().Milliseconds(), Ask: o.ask[d.Name]})
	}
	return out
}

// toolsHash identifies a list, so a session is refreshed only when it changed.
func toolsHash(defs []proto.ToolDef) string {
	b, _ := json.Marshal(defs)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// filteredSet offers only some tools of a set.
type filteredSet struct {
	inner chat.ToolSet
	names []string
}

func (f filteredSet) Defs() []messages.Tool {
	var out []messages.Tool
	for _, d := range f.inner.Defs() {
		if slices.Contains(f.names, d.Name) {
			out = append(out, d)
		}
	}
	return out
}

func (f filteredSet) Run(ctx context.Context, name string, input json.RawMessage) (tools.Result, error) {
	if !slices.Contains(f.names, name) {
		return tools.Result{}, tools.Error("unknown tool " + name)
	}
	return f.inner.Run(ctx, name, input)
}

// aliasSet maps a call of an old tool name to its replacement (tool_alias.go) before
// the gate, so a light chat whose history shows the old names keeps working.
type aliasSet struct {
	h       *Hub
	c       toolCtx
	offered *offeredTools
	inner   chat.ToolSet
}

func (a aliasSet) Defs() []messages.Tool { return a.inner.Defs() }

func (a aliasSet) MaxToolRounds() int {
	if rl, ok := a.inner.(chat.RoundLimiter); ok {
		return rl.MaxToolRounds()
	}
	return 0
}

func (a aliasSet) Run(ctx context.Context, name string, input json.RawMessage) (tools.Result, error) {
	if !a.offered.has(name) {
		if n, in, ok, err := a.h.aliasCall(a.c, name, input); ok {
			if err != nil {
				return tools.Result{}, tools.Error(err.Error())
			}
			if a.offered.has(n) {
				name, input = n, in
			}
		}
	}
	return a.inner.Run(ctx, name, input)
}

// --- frames for Claude Code sessions

// startToolDefs are the hub tools of a session's start_session: the definitions
// (never nil, so a worker since M31 knows the list is the hub's) and the legacy names
// an older worker understands.
func (h *Hub) startToolDefs(s *Session) (defs []proto.ToolDef, names []string) {
	c := h.sessionToolCtx(s)
	o := h.toolsFor(c)
	defs = o.ToolDefs()
	legacy := map[string][]string{tkCode: tools.CodeTools, tkJob: {toolname.ProposeTask}}[c.Kind]
	for _, n := range legacy {
		if o.has(n) {
			names = append(names, n)
		}
	}
	_ = h.store.setSessionOpt(s.ID, "tools_hash", toolsHash(defs))
	return defs, names
}

// refreshSessionTools sends a live Claude Code session its list again when the list
// changed since it was sent (a scope change, a new hub tool). A worker without
// hub_tools keeps its list; the result says whether a frame went out.
func (h *Hub) refreshSessionTools(ctx context.Context, s *Session) bool {
	if s.IsChat() || s.MachineID == "" || s.State == proto.StateExited || s.State == proto.StateDetached {
		return false
	}
	wc := h.worker(s.MachineID)
	if wc == nil || !h.hasCap(wc, proto.CapHubTools) {
		return false
	}
	defs := h.toolsFor(h.sessionToolCtx(s)).ToolDefs()
	hash := toolsHash(defs)
	if hash == h.store.sessionOpt(s.ID, "tools_hash") {
		return false
	}
	if err := wc.send(ctx, &proto.SessionTools{SessionID: s.ID, Tools: defs}); err != nil {
		return false
	}
	_ = h.store.setSessionOpt(s.ID, "tools_hash", hash)
	return true
}

func (h *Hub) hasCap(wc *workerConn, c string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Contains(wc.caps, c)
}

// relayToolCall runs a hub tool for a Claude Code session (the mado MCP server's call,
// DESIGN §35): only a tool the registry offers the session now, through the approval
// gate, within its class. A call that needs the owner's decision answers at once
// with "waiting" and the card, which the shim stores before the result.
func (h *Hub) relayToolCall(ctx context.Context, wc *workerConn, m *proto.ToolCall) {
	res := &proto.ToolResult{SessionID: m.SessionID, CallID: m.CallID}
	s, err := h.store.Session(m.SessionID)
	switch {
	case err != nil:
		res.Content, res.IsError = "mado: no such session", true
	case s.Kind == KindDigest:
		h.onJobToolCall(ctx, wc, m)
		return
	default:
		tc := h.sessionToolCtx(s)
		o := h.toolsFor(tc)
		if !o.has(m.Name) { // a session holding the list from before the consolidation
			if n, args, ok, err := h.aliasCall(tc, m.Name, m.Args); ok {
				if err != nil {
					res.Content, res.IsError = "Error: "+m.Name+": "+err.Error(), true
					break
				}
				if o.has(n) {
					m = &proto.ToolCall{SessionID: m.SessionID, CallID: m.CallID, Name: n, Args: args}
				}
			}
		}
		if !o.has(m.Name) {
			res.Content, res.IsError = "mado: the tool "+m.Name+" is not offered to this session", true
			break
		}
		gate := approvalGate{h: h, sessionID: s.ID, owner: s.OwnerSub, inner: o}
		rctx, untrack := h.stopCalls.track(ctx, s.ID)
		defer untrack()
		if !h.hasCap(wc, proto.CapHubTools) { // an old worker waits 30 s whatever the tool
			var cancel context.CancelFunc
			rctx, cancel = context.WithTimeout(ctx, codeToolTimeout)
			defer cancel()
		}
		out, err := gate.Run(rctx, m.Name, m.Args)
		var te tools.Error
		switch {
		case err == nil:
			res.Content, res.Event = out.Text, out.Event
			if out.Image != nil {
				res.Content, res.IsError = "mado: this tool cannot run here", true
			}
		case errors.As(err, &te):
			res.Content, res.IsError = "Error: "+err.Error(), true
		case errors.Is(err, context.DeadlineExceeded):
			res.Content, res.IsError = "Error: the tool took longer than "+o.class[m.Name].duration().String(), true
		case rctx.Err() == context.Canceled:
			res.Content, res.IsError = "Error: the owner stopped this turn", true
		default:
			res.Content, res.IsError = "Error: the tool failed", true
		}
	}
	if ctx.Err() != nil {
		// The worker connection closed, which cancelled the call; the worker has failed it.
		h.log.Info("tool call ended with its worker connection", "session", m.SessionID, "tool", m.Name)
		return
	}
	if err := wc.send(ctx, res); err != nil {
		h.log.Warn("tool result not delivered", "session", m.SessionID, "err", err)
	}
}

// sessionCalls are the cancels of a session's calls in progress that outlive the
// worker's turn on the hub: relayed tool calls and approved runs.
type sessionCalls struct {
	mu      sync.Mutex
	n       uint64
	m       map[string]map[uint64]context.CancelFunc
	stopped map[string]int64 // session -> Unix ms of its last cancel
}

// stoppedSince reports whether the session was cancelled at or after at (Unix ms).
func (c *sessionCalls) stoppedSince(sessionID string, at int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.stopped[sessionID]
	return ok && t >= at
}

// track derives a context that cancel(sessionID) cancels; done releases it.
func (c *sessionCalls) track(ctx context.Context, sessionID string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]map[uint64]context.CancelFunc{}
	}
	if c.m[sessionID] == nil {
		c.m[sessionID] = map[uint64]context.CancelFunc{}
	}
	c.n++
	id := c.n
	c.m[sessionID][id] = cancel
	c.mu.Unlock()
	return ctx, func() {
		c.mu.Lock()
		delete(c.m[sessionID], id)
		if len(c.m[sessionID]) == 0 {
			delete(c.m, sessionID)
		}
		c.mu.Unlock()
		cancel()
	}
}

// cancel cancels every tracked call of the session and answers how many there were.
func (c *sessionCalls) cancel(sessionID string) int {
	c.mu.Lock()
	cs := c.m[sessionID]
	delete(c.m, sessionID)
	if c.stopped == nil {
		c.stopped = map[string]int64{}
	}
	c.stopped[sessionID] = nowMS()
	c.mu.Unlock()
	for _, f := range cs {
		f()
	}
	return len(cs)
}
