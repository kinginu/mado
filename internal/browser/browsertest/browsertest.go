// Package browsertest has fakes of the browser seams for unit tests without Docker or
// Chrome (DESIGN §36.15), and DockerReady for integration tests that skip cleanly.
package browsertest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/egress"
	"github.com/kinginu/mado/internal/proto"
)

// DockerReady reports whether the docker CLI answers and image exists locally; ""
// when ready, else why not. MADO_BROWSER_IMAGE overrides image when set.
func DockerReady(image string) string {
	if v := os.Getenv("MADO_BROWSER_IMAGE"); v != "" {
		image = v
	}
	bin, err := exec.LookPath("docker")
	if err != nil {
		return "docker not found"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, bin, "version", "--format", "{{.Server.Version}}").CombinedOutput(); err != nil {
		return "docker daemon not reachable: " + strings.TrimSpace(string(out))
	}
	if image == "" {
		return ""
	}
	if err := exec.CommandContext(ctx, bin, "image", "inspect", image).Run(); err != nil {
		return "image " + image + " not built (mado browser build-image)"
	}
	return ""
}

// RequireDocker skips the test unless Docker and image are ready.
func RequireDocker(t testing.TB, image string) {
	t.Helper()
	if why := DockerReady(image); why != "" {
		t.Skip("browser integration test: " + why)
	}
}

// --- Runtime

// Runtime is a fake browser.Runtime: instances are states in a map; Start returns
// Endpoint (set it to a FakeCDP's listener, or leave Dial nil).
type Runtime struct {
	mu       sync.Mutex
	State    map[browser.UserKey]string
	Rules    map[browser.UserKey]egress.Rules
	Starts   int
	Stops    int
	Cleared  []browser.UserKey
	Endpoint browser.Endpoint
	StartErr error
	Dests    []egress.LogEntry
	Touches  int
}

// NewRuntime returns an empty fake runtime.
func NewRuntime() *Runtime {
	return &Runtime{State: map[browser.UserKey]string{}, Rules: map[browser.UserKey]egress.Rules{}}
}

var _ browser.Runtime = (*Runtime)(nil)

func (r *Runtime) Start(_ context.Context, u browser.UserKey, rules egress.Rules) (browser.Endpoint, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Starts++
	if r.StartErr != nil {
		r.State[u] = proto.BrowserError
		return browser.Endpoint{}, r.StartErr
	}
	r.State[u], r.Rules[u] = proto.BrowserRunning, rules
	ep := r.Endpoint
	ep.Started = time.Now()
	return ep, nil
}

func (r *Runtime) Stop(_ context.Context, u browser.UserKey, clear bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Stops++
	r.State[u] = proto.BrowserStopped
	if clear {
		r.Cleared = append(r.Cleared, u)
	}
	return nil
}

func (r *Runtime) Status(_ context.Context, u browser.UserKey) (browser.InstanceStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.State[u]
	if st == "" {
		st = proto.BrowserStopped
	}
	return browser.InstanceStatus{State: st}, nil
}

func (r *Runtime) SetRules(u browser.UserKey, rules egress.Rules) {
	r.mu.Lock()
	r.Rules[u] = rules
	r.mu.Unlock()
}

func (r *Runtime) Destinations(browser.UserKey, int) []egress.LogEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]egress.LogEntry(nil), r.Dests...)
}

// Touch counts the activity (Touches).
func (r *Runtime) Touch(u browser.UserKey) {
	r.mu.Lock()
	r.Touches++
	r.mu.Unlock()
}

// SetState sets an instance's state (what Status reports).
func (r *Runtime) SetState(u browser.UserKey, st string) {
	r.mu.Lock()
	r.State[u] = st
	r.mu.Unlock()
}

// TouchCount is Touches under the lock.
func (r *Runtime) TouchCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.Touches
}
func (r *Runtime) Close() error { return nil }

// --- CDP

// Call is one recorded CDP call.
type Call struct {
	SessionID, Method string
	Params            json.RawMessage
}

// CDP is a fake cdp.Conn: calls are recorded and answered by handlers per method
// (an unknown method answers {}); Emit delivers an event to subscribers.
type CDP struct {
	mu       sync.Mutex
	Calls    []Call
	handlers map[string]func(sessionID string, params json.RawMessage) (any, error)
	subs     map[string]map[int]func(string, json.RawMessage)
	nextSub  int
	TargetsV []cdp.TargetInfo
	done     chan struct{}
	closed   bool
}

// NewCDP returns a fake connection with one page target "T1".
func NewCDP() *CDP {
	return &CDP{handlers: map[string]func(string, json.RawMessage) (any, error){},
		subs:     map[string]map[int]func(string, json.RawMessage){},
		TargetsV: []cdp.TargetInfo{{TargetID: "T1", Type: "page", Title: "Blank", URL: "about:blank"}},
		done:     make(chan struct{})}
}

var _ cdp.Conn = (*CDP)(nil)

// Handle answers method with fn.
func (c *CDP) Handle(method string, fn func(sessionID string, params json.RawMessage) (any, error)) {
	c.mu.Lock()
	c.handlers[method] = fn
	c.mu.Unlock()
}

// Emit sends an event to the subscribers of method.
func (c *CDP) Emit(method, sessionID string, params any) {
	b, _ := json.Marshal(params)
	c.mu.Lock()
	var fns []func(string, json.RawMessage)
	for _, fn := range c.subs[method] {
		fns = append(fns, fn)
	}
	c.mu.Unlock()
	for _, fn := range fns {
		fn(sessionID, b)
	}
}

// Methods lists the methods called so far, in order.
func (c *CDP) Methods() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, k := range c.Calls {
		out = append(out, k.Method)
	}
	return out
}

// AddTarget adds a target under the lock (added by the cdp-view track).
func (c *CDP) AddTarget(t cdp.TargetInfo) {
	c.mu.Lock()
	c.TargetsV = append(c.TargetsV, t)
	c.mu.Unlock()
}

// Recorded returns a copy of the calls so far (added by the cdp-view track).
func (c *CDP) Recorded() []Call {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Call(nil), c.Calls...)
}

func (c *CDP) Call(ctx context.Context, sessionID, method string, params, result any) error {
	b, _ := json.Marshal(params)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return cdp.ErrClosed
	}
	c.Calls = append(c.Calls, Call{SessionID: sessionID, Method: method, Params: b})
	h := c.handlers[method]
	c.mu.Unlock()
	var out any = map[string]any{}
	if h != nil {
		var err error
		if out, err = h(sessionID, b); err != nil {
			return err
		}
	}
	if result == nil {
		return nil
	}
	rb, _ := json.Marshal(out)
	return json.Unmarshal(rb, result)
}

func (c *CDP) Subscribe(method string, fn func(string, json.RawMessage)) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.subs[method] == nil {
		c.subs[method] = map[int]func(string, json.RawMessage){}
	}
	c.nextSub++
	id := c.nextSub
	c.subs[method][id] = fn
	return func() { c.mu.Lock(); delete(c.subs[method], id); c.mu.Unlock() }
}

func (c *CDP) Targets(context.Context) ([]cdp.TargetInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]cdp.TargetInfo(nil), c.TargetsV...), nil
}

func (c *CDP) Attach(_ context.Context, targetID string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.TargetsV {
		if t.TargetID == targetID {
			return "S-" + targetID, nil
		}
	}
	return "", &cdp.Error{Code: -32000, Message: "No target with given id found"}
}

func (c *CDP) Done() <-chan struct{} { return c.done }
func (c *CDP) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return cdp.ErrClosed
	}
	return nil
}

func (c *CDP) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed = true
		close(c.done)
	}
	return nil
}

// NoDial is an Endpoint.Dial that always fails (for tests that never connect).
func NoDial(context.Context) (net.Conn, error) { return nil, errors.New("browsertest: no transport") }

// --- a scripted page for Snapshotter and Actor fakes

// Page is a scripted page: its URL, title, elements and main text.
type Page struct {
	mu       sync.Mutex
	URL      string
	Title    string
	Elements []browser.Target
	Text     string
	// Done records the actions performed ("click e3", "type e2", …); typed text is
	// recorded as its length only.
	Done []string
}

// Snapshotter returns a fake Snapshotter over the page.
func (p *Page) Snapshotter() browser.Snapshotter { return pageSnap{p} }

// Actor returns a fake Actor over the page.
func (p *Page) Actor() browser.Actor { return pageActor{p} }

// Actions returns what was done so far.
func (p *Page) Actions() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.Done...)
}

type pageSnap struct{ p *Page }

func (s pageSnap) Snapshot(_ context.Context, opt browser.SnapshotOptions) (browser.Snapshot, error) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	var b strings.Builder
	for _, e := range s.p.Elements {
		fmt.Fprintf(&b, "- %s %q [ref=%s]\n", e.Role, e.Name, e.Ref)
	}
	return browser.Snapshot{Text: b.String(), Refs: len(s.p.Elements), URL: s.p.URL, Title: s.p.Title}, nil
}

func (s pageSnap) Resolve(_ context.Context, ref string) (browser.Target, error) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	for _, e := range s.p.Elements {
		if e.Ref == ref {
			return e, nil
		}
	}
	return browser.Target{}, browser.ErrStaleRef
}

type pageActor struct{ p *Page }

func (a pageActor) do(what string) (browser.PageInfo, error) {
	a.p.mu.Lock()
	defer a.p.mu.Unlock()
	a.p.Done = append(a.p.Done, what)
	return a.info(), nil
}

func (a pageActor) info() browser.PageInfo {
	host, path := "", "/"
	if i := strings.Index(a.p.URL, "://"); i >= 0 {
		rest := a.p.URL[i+3:]
		if j := strings.IndexByte(rest, '/'); j >= 0 {
			host, path = rest[:j], rest[j:]
		} else {
			host = rest
		}
	}
	return browser.PageInfo{URL: a.p.URL, Host: host, Path: path, Title: a.p.Title}
}

func (a pageActor) Open(_ context.Context, u string) (browser.PageInfo, error) {
	a.p.mu.Lock()
	a.p.URL = u
	a.p.mu.Unlock()
	return a.do("open " + u)
}
func (a pageActor) Click(_ context.Context, t browser.Target) (browser.PageInfo, error) {
	return a.do("click " + t.Ref)
}
func (a pageActor) Fill(_ context.Context, t browser.Target, s string) (browser.PageInfo, error) {
	return a.do(fmt.Sprintf("fill %s %d", t.Ref, len(s)))
}
func (a pageActor) Type(_ context.Context, t browser.Target, s string) (browser.PageInfo, error) {
	return a.do(fmt.Sprintf("type %s %d", t.Ref, len(s)))
}
func (a pageActor) Press(_ context.Context, t *browser.Target, k string) (browser.PageInfo, error) {
	return a.do("press " + k)
}
func (a pageActor) Select(_ context.Context, t browser.Target, v []string) (browser.PageInfo, error) {
	return a.do("select " + t.Ref)
}
func (a pageActor) Scroll(_ context.Context, _ *browser.Target, dx, dy int) (browser.PageInfo, error) {
	return a.do(fmt.Sprintf("scroll %d %d", dx, dy))
}
func (a pageActor) Wait(context.Context, browser.WaitSpec) (browser.PageInfo, error) {
	return a.do("wait")
}
func (a pageActor) Back(context.Context) (browser.PageInfo, error) { return a.do("back") }
func (a pageActor) Tabs(_ context.Context, op browser.TabOp) ([]browser.Tab, error) {
	a.do("tabs " + op.Op)
	return []browser.Tab{{ID: "T1", Host: a.info().Host, Title: a.p.Title, Active: true}}, nil
}
func (a pageActor) Read(_ context.Context, off, limit int) (browser.ReadResult, error) {
	a.p.mu.Lock()
	defer a.p.mu.Unlock()
	r := []rune(a.p.Text)
	off = min(max(off, 0), len(r))
	end := min(off+limit, len(r))
	res := browser.ReadResult{Text: string(r[off:end]), Offset: off, Total: len(r)}
	if end < len(r) {
		res.NextOffset = end
	}
	return res, nil
}
func (a pageActor) Screenshot(context.Context, bool) ([]byte, string, error) {
	return []byte("\x89PNG fake"), "image/png", nil
}
func (a pageActor) Crop(context.Context, browser.Target) ([]byte, error) {
	return []byte("\xff\xd8 fake jpeg"), nil
}
