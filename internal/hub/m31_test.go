package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/tools"
)

// M31 (DESIGN §35): one registry of hub tools, the frames and their version skew,
// timeouts, approvals and records from Claude Code sessions, scopes and Claude Code
// chats, against a hub with a fake worker.

var allCaps = []string{proto.CapHubTools, proto.CapChat, proto.CapChatSubscription, proto.CapFS}

type m31 struct {
	*chatHub
	fw  *fakeWorker
	tok string
	mID string
}

func dialWorker(t *testing.T, base, tok string) *fakeWorker {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(base, "http") + "/ws/worker"
	wc, _, err := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + tok}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { wc.CloseNow() })
	fw := &fakeWorker{t: t, c: wc, ch: make(chan proto.Frame, 64)}
	go func() {
		for {
			_, b, err := wc.Read(context.Background())
			if err != nil {
				return
			}
			if f, err := proto.Decode(b); err == nil {
				fw.ch <- f
			}
		}
	}()
	return fw
}

// newM31 is a chat hub with a router profile "r", the demo tool and one worker that
// says hello with caps (nil: an old worker).
func newM31(t *testing.T, caps []string) *m31 {
	x := &m31{chatHub: newChatHub(t)}
	x.h.secrets.Keys["k"] = "the-key"
	if err := x.store.PutProfile(proto.Profile{Name: "r", Kind: proto.KindRouter, Main: "oc-a",
		Upstreams: map[string]proto.Upstream{"oc-a": {BaseURL: "http://up:1", Model: "org/A", KeyRef: "k"}}}); err != nil {
		t.Fatal(err)
	}
	x.h.cfg.Chat.Tools.DemoApproval.Enabled = true
	x.h.cfg.Chat.Tools.DemoApproval.Risk = "other"
	x.h.tools = &tools.Registry{Search: fakeSearch{}, Fetcher: &tools.Fetcher{MaxChars: 20000}}
	code, _ := x.store.CreateEnrollCode("box", time.Minute)
	x.tok, _ = x.store.Enroll("box", code)
	x.connect(t, caps)
	ms, _ := x.store.Machines()
	x.mID = ms[0].ID
	return x
}

func (x *m31) connect(t *testing.T, caps []string) {
	x.fw = dialWorker(t, x.srv.URL, x.tok)
	x.fw.send(&proto.Hello{Machine: "box", Projects: []string{"/proj/a"}, Capabilities: caps})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ms, _ := x.store.Machines(); len(ms) == 1 && x.h.worker(ms[0].ID) != nil && x.h.hasCap(x.h.worker(ms[0].ID), proto.CapFS) == slices.Contains(caps, proto.CapFS) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("worker not online")
}

type fakeSearch struct{}

func (fakeSearch) Search(_ context.Context, q string) ([]tools.SearchResult, error) {
	return []tools.SearchResult{{Title: "Sea otter", URL: "https://example.org/otter", Snippet: q}}, nil
}

// createChat creates a Claude Code chat, answering its start_session.
func (x *m31) createChat(t *testing.T, body map[string]any) (string, *proto.StartSession) {
	t.Helper()
	type res struct {
		st  int
		out map[string]any
	}
	done := make(chan res, 1)
	go func() {
		var out map[string]any
		st := x.do(t, "POST", "/api/sessions", body, &out)
		done <- res{st, out}
	}()
	var r res
	var sf *proto.StartSession
	for sf == nil {
		select {
		case f := <-x.fw.ch:
			s, ok := f.(*proto.StartSession)
			if !ok {
				t.Fatalf("frame %T", f)
			}
			sf = s
		case r = <-done:
			if body["kind"] != "code" { // a code session is answered without waiting for the worker's ack
				t.Fatalf("create answered without a start: %d %v", r.st, r.out)
			}
			done = nil
		}
	}
	x.fw.send(&proto.Ack{Ref: sf.ID, OK: true})
	if done != nil {
		r = <-done
	}
	if r.st != 201 {
		t.Fatalf("create %d %v", r.st, r.out)
	}
	id := r.out["id"].(string)
	x.h.store.UpdateSessionState(x.mID, &proto.SessionState{SessionID: id, State: proto.StateIdle, ClaudeSessionID: "0b5c3c1e-5a4f-4c8e-9a51-1c1f3f2c9d10"})
	return id, sf
}

func names(defs []proto.ToolDef) string {
	var n []string
	for _, d := range defs {
		n = append(n, d.Name)
	}
	return strings.Join(n, ",")
}

// The tool sets by name, for the expected lists of the registry tests.
var conciergeToolNames = []string{toolname.Inspect, toolname.Propose, toolname.Read, toolname.Search}

// sortedTools is the registry's list of the tools in groups: sorted by name, joined by commas.
func sortedTools(groups ...[]string) string {
	var all []string
	for _, g := range groups {
		all = append(all, g...)
	}
	slices.Sort(all)
	return strings.Join(all, ",")
}

func TestRegistryPerKindProfileAndScope(t *testing.T) {
	x := newM31(t, allCaps)
	h := x.h
	sess := func(kind string, concierge bool) *Session {
		return &Session{ID: proto.NewID(), OwnerSub: "local", Kind: kind, Concierge: concierge, ProfileName: "subscription", MachineID: "m"}
	}
	list := func(c toolCtx) string { return names(h.toolsFor(c).ToolDefs()) }
	web := []string{toolname.FetchURL, toolname.WebSearch}
	full := sortedTools([]string{toolname.DemoApproval}, web, hubToolNames)
	if got := list(toolCtx{S: sess(KindChat, false), Kind: tkChat, Scope: Scope{Mode: ScopeNormal}}); got != full {
		t.Errorf("light chat: %s", got)
	}
	if got := list(toolCtx{S: sess(KindChat, true), Kind: tkConcierge}); got != sortedTools(conciergeToolNames) {
		t.Errorf("concierge: %s", got)
	}
	cc := toolCtx{S: sess(KindClaudeChat, false), Kind: tkClaudeChat, ProfileKind: proto.KindSubscription, Scope: Scope{Mode: ScopeNormal}}
	if got := list(cc); got != full {
		t.Errorf("claude chat: %s", got)
	}
	code := h.toolsFor(toolCtx{S: sess(KindCode, false), Kind: tkCode, ProfileKind: proto.KindRouter})
	if got := names(code.ToolDefs()); got != sortedTools([]string{toolname.FetchURL}, hubToolNames) {
		t.Errorf("code: %s", got)
	}
	for _, d := range code.ToolDefs() {
		if d.Ask != (d.Name == toolname.FetchURL) {
			t.Errorf("code %s ask %v", d.Name, d.Ask)
		}
	}
	if got := list(toolCtx{S: sess(KindDigest, false), Kind: tkJob}); got != "" {
		t.Errorf("job without a running digest: %s", got)
	}
	for _, mode := range []string{ScopeNone, ScopeUnrecorded} {
		c := cc
		c.Scope = Scope{Mode: mode}
		if got := list(c); got != sortedTools([]string{toolname.DemoApproval}, web) {
			t.Errorf("%s: %s", mode, got)
		}
	}
	// A restricted scope keeps the same definitions; what it reaches is decided per call.
	c := cc
	c.Scope = Scope{Mode: ScopeRestricted, RecordTypes: []string{"weight"}}
	ra, _ := json.Marshal(h.toolsFor(c).ToolDefs())
	rb, _ := json.Marshal(h.toolsFor(cc).ToolDefs())
	if string(ra) != string(rb) {
		t.Error("a restricted scope changed the definitions")
	}
	// Classes reach the definitions; the same session gets the same bytes again.
	for _, d := range h.toolsFor(cc).ToolDefs() {
		want := map[string]time.Duration{toolname.WebSearch: 30 * time.Second, toolname.FetchURL: 2 * time.Minute, toolname.DemoApproval: 2 * time.Minute,
			toolname.Propose: 2 * time.Minute, toolname.Read: 2 * time.Minute, toolname.Search: 2 * time.Minute, toolname.PageWrite: 2 * time.Minute,
			toolname.MapWrite: 2 * time.Minute}[d.Name]
		if want == 0 {
			want = 30 * time.Second
		}
		if d.Timeout() != want {
			t.Errorf("%s timeout %s", d.Name, d.Timeout())
		}
	}
	a, _ := json.Marshal(h.toolsFor(cc).ToolDefs())
	b, _ := json.Marshal(h.toolsFor(cc).ToolDefs())
	if string(a) != string(b) || strings.Contains(string(a), time.Now().Format("2006-01-02")) {
		t.Error("the list is not byte-stable")
	}
	// Profile kinds narrow a provider; knowledge follows the scope.
	p := toolProvider{kinds: []string{tkClaudeChat}, profileKinds: []string{proto.KindRouter}, knowledge: true}
	if p.applies(cc) {
		t.Error("router-only provider offered on the subscription")
	}
	cc.ProfileKind = proto.KindRouter
	if !p.applies(cc) {
		t.Error("router-only provider not offered on a router profile")
	}
	cc.Scope = Scope{Mode: ScopeUnrecorded}
	if p.applies(cc) {
		t.Error("knowledge offered to an unrecorded session")
	}
}

// With a search backend, web_search goes to both chat kinds; a code session keeps
// fetch_url only, as Claude Code has its own WebSearch.
func TestWebSearchIsChatOnly(t *testing.T) {
	h := newM31(t, allCaps).h
	if h.tools == nil || h.tools.Search == nil {
		t.Fatal("no search backend configured")
	}
	for _, c := range []struct {
		kind, tk string
		search   bool
	}{{KindChat, tkChat, true}, {KindClaudeChat, tkClaudeChat, true}, {KindCode, tkCode, false}} {
		s := &Session{ID: proto.NewID(), OwnerSub: "local", Kind: c.kind, ProfileName: "subscription", MachineID: "m"}
		o := h.toolsFor(toolCtx{S: s, Kind: c.tk, ProfileKind: proto.KindSubscription, Scope: Scope{Mode: ScopeNormal}})
		if o.has(toolname.WebSearch) != c.search || !o.has(toolname.FetchURL) {
			t.Errorf("%s: %s", c.tk, names(o.ToolDefs()))
		}
	}
}

// slowSet blocks until its call's deadline and reports how long it had.
type slowSet struct{ got chan time.Duration }

func (s slowSet) Defs() []messages.Tool {
	return []messages.Tool{{Name: "slow_one", InputSchema: json.RawMessage(`{"type":"object"}`)}, {Name: "fast_one", InputSchema: json.RawMessage(`{"type":"object"}`)}}
}

func (s slowSet) Run(ctx context.Context, name string, _ json.RawMessage) (tools.Result, error) {
	dl, _ := ctx.Deadline()
	s.got <- time.Until(dl)
	return tools.Result{Text: name}, nil
}

func TestTimeoutClasses(t *testing.T) {
	s := slowSet{got: make(chan time.Duration, 2)}
	o := &offeredTools{sets: []chat.ToolSet{s}, defs: s.Defs(), set: map[string]int{"slow_one": 0, "fast_one": 0},
		class: map[string]timeoutClass{"slow_one": classSlow, "fast_one": classFast}, ask: map[string]bool{}}
	o.Run(context.Background(), "slow_one", nil)
	if d := <-s.got; d < 9*time.Minute || d > 10*time.Minute {
		t.Errorf("slow %s", d)
	}
	o.Run(context.Background(), "fast_one", nil)
	if d := <-s.got; d < 29*time.Second || d > 30*time.Second {
		t.Errorf("fast %s", d)
	}
	defs := o.ToolDefs()
	if defs[0].TimeoutMS != 600000 || defs[1].TimeoutMS != 30000 {
		t.Errorf("defs %+v", defs)
	}
}

// A new hub and an old worker: names for it, no chats, no session_tools.
func TestOldWorkerGetsNamesAndNoChats(t *testing.T) {
	x := newM31(t, nil)
	var created struct{ ID string }
	x.do(t, "POST", "/api/sessions", map[string]any{"kind": "code", "machine": x.mID, "cwd": "/proj/a", "profile": "subscription"}, &created)
	st := x.fw.next(proto.TStartSession).(*proto.StartSession)
	if strings.Join(st.Tools, ",") != toolname.FetchURL ||
		names(st.ToolDefs) != sortedTools([]string{toolname.FetchURL}, hubToolNames) {
		t.Fatalf("start %v %s", st.Tools, names(st.ToolDefs))
	}
	var out map[string]any
	if c := x.do(t, "POST", "/api/sessions", map[string]any{"kind": "chat", "backend": "claude", "profile": "r"}, &out); c != 400 ||
		!strings.Contains(out["error"].(string), "no worker") {
		t.Fatalf("chat on an old worker: %d %v", c, out)
	}
	s, _ := x.store.Session(created.ID)
	x.h.store.SetSessionScope(s.ID, Scope{Mode: ScopeNone})
	if x.h.refreshSessionTools(context.Background(), s) {
		t.Fatal("session_tools sent to an old worker")
	}
	var me struct {
		ClaudeChat map[string]any `json:"claude_chat"`
	}
	x.getJSON(t, "/api/me", &me)
	if me.ClaudeChat["available"] != false || me.ClaudeChat["default_backend"] != BackendLight {
		t.Fatalf("me %v", me.ClaudeChat)
	}
}

func TestClaudeChatStartSendAndScope(t *testing.T) {
	x := newM31(t, allCaps)
	var me struct {
		ClaudeChat map[string]any `json:"claude_chat"`
	}
	x.getJSON(t, "/api/me", &me)
	if me.ClaudeChat["available"] != true || me.ClaudeChat["default_backend"] != BackendClaude {
		t.Fatalf("me %v", me.ClaudeChat)
	}
	id, st := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription", "main_model": "sonnet"})
	if st.Chat == nil || st.Chat.System != chat.ClaudeSystem+"\n"+chat.KBLine || st.Chat.UserKey != chatUserKey("local") || st.PermissionMode != "default" ||
		st.CWD != "" || len(st.Tools) != 0 {
		t.Fatalf("start %+v %+v", st, st.Chat)
	}
	if !strings.Contains(names(st.ToolDefs), toolname.RecordWrite) || strings.Contains(st.Chat.System, time.Now().Format("2006")) {
		t.Fatalf("defs %s", names(st.ToolDefs))
	}
	// A second chat has the same prompt bytes and tool list.
	_, st2 := x.createChat(t, map[string]any{"kind": "claude_chat", "profile": "subscription"})
	a, _ := json.Marshal(st.ToolDefs)
	b, _ := json.Marshal(st2.ToolDefs)
	if st2.Chat.System != st.Chat.System || string(a) != string(b) {
		t.Fatal("two chats differ in prompt or tools")
	}
	// Without the knowledge tools the prompt has no knowledge base line.
	_, st3 := x.createChat(t, map[string]any{"kind": "claude_chat", "profile": "subscription", "scope": map[string]any{"mode": ScopeNone}})
	if st3.Chat.System != chat.ClaudeSystem || strings.Contains(names(st3.ToolDefs), toolname.Read) {
		t.Fatalf("no-knowledge chat %q %s", st3.Chat.System, names(st3.ToolDefs))
	}

	// The first message carries the date in a context block claude sees and the
	// transcript does not; the second, the same day, does not repeat it.
	if c := x.do(t, "POST", "/api/sessions/"+id+"/send", map[string]any{"text": "hello there"}, nil); c != 202 {
		t.Fatalf("send %d", c)
	}
	um := x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if !strings.Contains(string(um.Content), "context\\u003e\\nToday's date is ") || strings.Contains(string(um.Echo), "context") ||
		!strings.Contains(string(um.Echo), "hello there") {
		t.Fatalf("first message %s / %s", um.Content, um.Echo)
	}
	x.do(t, "POST", "/api/sessions/"+id+"/send", map[string]any{"text": "again"}, nil)
	um = x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if strings.Contains(string(um.Content), "context") {
		t.Fatalf("date repeated: %s", um.Content)
	}
	if s, _ := x.store.Session(id); s.Title != "hello there" || s.Kind != KindClaudeChat {
		t.Fatalf("session %+v", s)
	}

	// Uploads: an image goes as an image block, a text file as a document block.
	_, up := x.upload(t, id, "otter.png", pngData(t))
	_, doc := x.upload(t, id, "notes.txt", []byte("the otter notes"))
	if c := x.do(t, "POST", "/api/sessions/"+id+"/send", map[string]any{"text": "look", "file_ids": []string{up["id"].(string), doc["id"].(string)}}, nil); c != 202 {
		t.Fatalf("send with files %d", c)
	}
	um = x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if !strings.Contains(string(um.Content), `"type":"image"`) || !strings.Contains(string(um.Content), `document name=\"notes.txt\"\u003e\nthe otter notes`) ||
		!strings.Contains(string(um.Echo), `"type":"mado_file"`) || strings.Contains(string(um.Echo), "base64") {
		t.Fatalf("files %s / %s", um.Content, um.Echo)
	}

	// The panel shows backend, scope and tools; a scope change refreshes the list.
	var detail struct {
		Session apiSessionView
		Tools   []string
	}
	x.getJSON(t, "/api/sessions/"+id, &detail)
	if detail.Session.Backend != BackendClaude || detail.Session.Scope.Mode != ScopeNormal || !slices.Contains(detail.Tools, toolname.RecordWrite) {
		t.Fatalf("detail %+v %v", detail.Session, detail.Tools)
	}
	if c := x.do(t, "PATCH", "/api/sessions/"+id, map[string]any{"scope": map[string]any{"mode": "none"}}, nil); c != 200 {
		t.Fatalf("scope %d", c)
	}
	tf := x.fw.next(proto.TSessionTools).(*proto.SessionTools)
	if tf.SessionID != id || strings.Contains(names(tf.Tools), "record") || !strings.Contains(names(tf.Tools), toolname.WebSearch) {
		t.Fatalf("session_tools %s", names(tf.Tools))
	}
	// Unchanged: nothing is sent again, not on a reconnect either.
	if c := x.do(t, "PATCH", "/api/sessions/"+id, map[string]any{"scope": map[string]any{"mode": "none"}}, nil); c != 200 {
		t.Fatal(c)
	}
	x.fw.quiet(200 * time.Millisecond)
	if c := x.do(t, "PATCH", "/api/sessions/"+id, map[string]any{"scope": map[string]any{"mode": "bogus"}}, nil); c != 400 {
		t.Fatalf("bad scope %d", c)
	}
	// A subscription chat needs a worker with the login in its chat config dir.
	x.connect(t, []string{proto.CapHubTools, proto.CapChat})
	var out map[string]any
	if c := x.do(t, "POST", "/api/sessions", map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription"}, &out); c != 400 ||
		!strings.Contains(out["error"].(string), "subscription login") {
		t.Fatalf("subscription chat without a login: %d %v", c, out)
	}
}

// The relay: a record tool and an approval-gated tool from a Claude Code chat, with
// the card, the note as a user message, a grant, a rejection and an expiry.
func TestClaudeChatRelayRecordsAndApprovals(t *testing.T) {
	x := newM31(t, allCaps)
	id, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	call := func(callID, name, args string) *proto.ToolResult {
		t.Helper()
		x.fw.send(&proto.ToolCall{SessionID: id, CallID: callID, Name: name, Args: json.RawMessage(args)})
		for {
			if r := x.fw.next(proto.TToolResult).(*proto.ToolResult); r.CallID == callID {
				return r
			}
		}
	}
	r := call("c1", toolname.RecordAdd, `{"type":"weight","data":{"kg":71.5}}`)
	if r.IsError || !strings.Contains(r.Content, `"summary":"71.5 kg"`) {
		t.Fatalf("record_add %+v", r)
	}
	recs, _, _ := x.h.records.Find("local", records.Query{Types: []string{"weight"}})
	if len(recs) != 1 || recs[0].SourceSessionID != id {
		t.Fatalf("records %+v", recs)
	}

	r = call("c2", toolname.DemoApproval, `{"text":"first line"}`)
	var card struct {
		ApprovalID string `json:"approval_id"`
	}
	json.Unmarshal(r.Event, &card)
	if r.IsError || !strings.Contains(r.Content, "has NOT run") || !strings.Contains(string(r.Event), `"subtype":"mado_approval"`) || card.ApprovalID == "" {
		t.Fatalf("demo %+v %s", r, r.Event)
	}
	var a map[string]any
	if c := x.do(t, "POST", "/api/approvals/"+card.ApprovalID, map[string]any{"decision": "approve", "scope": "session"}, &a); c != 200 {
		t.Fatalf("approve %d %v", c, a)
	}
	um := x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if um.SessionID != id || um.EchoNote != "approval" || !strings.Contains(um.Text, "Wrote line #1 to the demo table: first line") {
		t.Fatalf("note %+v", um)
	}
	// Under the session grant the second call runs at once, without a card.
	r = call("c3", toolname.DemoApproval, `{"text":"second line"}`)
	if r.IsError || len(r.Event) > 0 || !strings.Contains(r.Content, "Wrote line #2") {
		t.Fatalf("granted %+v", r)
	}
	if got := x.store.demoLines(id); strings.Join(got, "|") != "first line|second line" {
		t.Fatalf("lines %v", got)
	}

	// Rejection on a fresh chat: a note and a turn (a user message).
	id2, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	x.fw.send(&proto.ToolCall{SessionID: id2, CallID: "d1", Name: toolname.DemoApproval, Args: json.RawMessage(`{"text":"no"}`)})
	r = x.fw.next(proto.TToolResult).(*proto.ToolResult)
	json.Unmarshal(r.Event, &card)
	x.do(t, "POST", "/api/approvals/"+card.ApprovalID, map[string]any{"decision": "reject", "reason": "not now"}, nil)
	um = x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if um.SessionID != id2 || !strings.Contains(um.Text, "rejected") || !strings.Contains(um.Text, "not now") {
		t.Fatalf("reject note %+v", um)
	}
	// Expiry: stored as a note claude does not see, no turn.
	x.fw.send(&proto.ToolCall{SessionID: id2, CallID: "d2", Name: toolname.DemoApproval, Args: json.RawMessage(`{"text":"late"}`)})
	r = x.fw.next(proto.TToolResult).(*proto.ToolResult)
	json.Unmarshal(r.Event, &card)
	x.store.db.Exec(`UPDATE tool_approvals SET expires_at=? WHERE id=?`, nowMS()-1, card.ApprovalID)
	x.h.expireToolApprovals(time.Now())
	n := x.fw.next(proto.TAppendNote).(*proto.AppendNote)
	if n.SessionID != id2 || n.Note != "approval" || !strings.Contains(n.Text, "expired") {
		t.Fatalf("expiry note %+v", n)
	}

	// Scopes: none hides the records tools from the relay too; restricted narrows.
	x.h.store.SetSessionScope(id, Scope{Mode: ScopeNone})
	if r := call("c4", toolname.RecordQuery, `{}`); !r.IsError || !strings.Contains(r.Content, "not offered") {
		t.Fatalf("none %+v", r)
	}
	x.h.store.SetSessionScope(id, Scope{Mode: ScopeRestricted, RecordTypes: []string{"meal"}})
	if r := call("c5", toolname.RecordQuery, `{"type":"weight"}`); !r.IsError {
		t.Fatalf("restricted read weight %+v", r)
	}
	if r := call("c6", toolname.WebSearch, `{"query":"otters"}`); r.IsError || !strings.Contains(r.Content, "Sea otter") {
		t.Fatalf("web_search %+v", r)
	}
	// A tool of another session kind, and a session of another machine's.
	if r := call("c7", toolname.GenerateImage, `{"prompt":"x"}`); !r.IsError {
		t.Fatalf("generate_image %+v", r)
	}
}

// claude's permission prompt for an offered hub tool is answered by the hub (a tool a
// refresh added after claude started); other tools still ask the user.
func TestHubToolPermissionPromptAllowed(t *testing.T) {
	x := newM31(t, allCaps)
	id, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	x.fw.send(&proto.ApprovalRequest{SessionID: id, RequestID: "p1", ToolName: "mcp__mado__record_add", Input: json.RawMessage(`{}`)})
	if r := x.fw.next(proto.TApprovalResponse).(*proto.ApprovalResponse); r.RequestID != "p1" || r.Decision != proto.DecisionAllow {
		t.Fatalf("response %+v", r)
	}
	x.fw.send(&proto.ApprovalRequest{SessionID: id, RequestID: "p2", ToolName: "mcp__mado__generate_image", Input: json.RawMessage(`{}`)})
	x.fw.quiet(300 * time.Millisecond)
}

// A note for a chat whose machine is offline waits and goes out once it reconnects.
func TestNoteWaitsForTheMachine(t *testing.T) {
	x := newM31(t, allCaps)
	id, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	x.fw.send(&proto.ToolCall{SessionID: id, CallID: "c1", Name: toolname.DemoApproval, Args: json.RawMessage(`{"text":"x"}`)})
	r := x.fw.next(proto.TToolResult).(*proto.ToolResult)
	var card struct {
		ApprovalID string `json:"approval_id"`
	}
	json.Unmarshal(r.Event, &card)
	x.fw.c.CloseNow()
	for i := 0; i < 100 && x.h.online(x.mID); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	x.do(t, "POST", "/api/approvals/"+card.ApprovalID, map[string]any{"decision": "approve"}, nil)
	for i := 0; i < 100 && len(x.store.notesOut(id)) == 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if len(x.store.notesOut(id)) != 1 {
		t.Fatal("the note was not queued")
	}
	x.connect(t, allCaps)
	x.fw.send(&proto.Sessions{Sessions: []proto.SessionInfo{{SessionID: id, State: proto.StateIdle}}})
	um := x.fw.next(proto.TUserMessage).(*proto.UserMessage)
	if um.SessionID != id || !strings.Contains(um.Text, "Wrote line #1") {
		t.Fatalf("note %+v", um)
	}
	if len(x.store.notesOut(id)) != 0 {
		t.Fatal("the note stayed queued")
	}
}

// Digests treat a Claude Code chat as a chat and leave unrecorded sessions out;
// unrecorded sessions are listed for the knowledge search to skip.
func TestDigestsAndUnrecorded(t *testing.T) {
	x := newM31(t, allCaps)
	idA, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	idB, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r", "scope": map[string]any{"mode": "unrecorded"}})
	idC := x.newChat(t, "glm-5.3", "")
	x.do(t, "PATCH", "/api/sessions/"+idC, map[string]any{"scope": map[string]any{"mode": "unrecorded"}}, nil)
	d := &chatDigester{h: x.h, db: x.store.db, cfg: &RecordsDigestConfig{Model: "glm-5.3"}}
	d.cfg.applyDefaults()
	x.store.db.Exec(chatDigestSchema)
	sA, _ := x.store.Session(idA)
	sB, _ := x.store.Session(idB)
	sC, _ := x.store.Session(idC)
	if err := d.eligible(sA); err != nil {
		t.Errorf("claude chat not digested: %v", err)
	}
	for _, s := range []*Session{sB, sC} {
		if err := d.eligible(s); err == nil || !strings.Contains(err.Error(), "unrecorded") {
			t.Errorf("%s eligible: %v", s.Kind, err)
		}
	}
	for _, id := range []string{idA, idB, idC} {
		x.store.InsertEvent(id, 1, json.RawMessage(`{"type":"user","mado":"echo","message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`))
	}
	cs, err := d.candidates("")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range cs {
		got = append(got, c.SessionID)
	}
	if !slices.Contains(got, idA) || slices.Contains(got, idB) || slices.Contains(got, idC) {
		t.Fatalf("candidates %v (A %s B %s C %s)", got, idA, idB, idC)
	}
	if u := x.store.UnrecordedSessions("local"); !u[idB] || !u[idC] || u[idA] {
		t.Fatalf("unrecorded %v", u)
	}
	msg := chatDigestMessage(sA, sA.MainModel, "2026-12-01", time.UTC, false, "x")
	if !strings.HasPrefix(msg, "Conversation: a chat with the model oc-a") {
		t.Fatalf("digest header %q", msg)
	}
	var list struct{ Sessions []apiSessionView }
	x.getJSON(t, "/api/sessions", &list)
	for _, s := range list.Sessions {
		if s.ID == idB && (s.Scope == nil || s.Scope.Mode != ScopeUnrecorded) {
			t.Errorf("list scope %+v", s.Scope)
		}
	}
}

// Resume continues a stopped Claude Code chat on its machine, with its scope.
func TestClaudeChatResume(t *testing.T) {
	x := newM31(t, allCaps)
	id, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r", "scope": map[string]any{"mode": "none"}})
	x.h.store.UpdateSessionState(x.mID, &proto.SessionState{SessionID: id, State: proto.StateExited, ClaudeSessionID: "0b5c3c1e-5a4f-4c8e-9a51-1c1f3f2c9d10"})
	type res struct {
		st  int
		out map[string]any
	}
	done := make(chan res, 1)
	go func() {
		var out map[string]any
		st := x.do(t, "POST", "/api/sessions/"+id+"/resume", nil, &out)
		done <- res{st, out}
	}()
	st := x.fw.next(proto.TStartSession).(*proto.StartSession)
	x.fw.send(&proto.Ack{Ref: st.ID, OK: true})
	r := <-done
	if r.st != 201 || st.Chat == nil || st.ResumeClaudeSessionID != "0b5c3c1e-5a4f-4c8e-9a51-1c1f3f2c9d10" || strings.Contains(names(st.ToolDefs), "record") {
		t.Fatalf("resume %d %v %+v", r.st, r.out, st)
	}
	nid := r.out["id"].(string)
	if s, _ := x.store.Session(nid); s.Kind != KindClaudeChat || s.ResumedFrom != id || x.store.SessionScope(nid).Mode != ScopeNone {
		t.Fatalf("resumed session %+v", s)
	}
}

// blockingSearch waits until its call is cancelled.
type blockingSearch struct{ started, cancelled chan struct{} }

func (b blockingSearch) Search(ctx context.Context, _ string) ([]tools.SearchResult, error) {
	b.started <- struct{}{}
	<-ctx.Done()
	b.cancelled <- struct{}{}
	return nil, ctx.Err()
}

// A call in flight when its worker connection closes is cancelled on the hub, and
// its result is not sent to the worker's next connection (the worker has failed it).
func TestToolCallCancelledWhenWorkerLeaves(t *testing.T) {
	x := newM31(t, allCaps)
	id, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	bs := blockingSearch{started: make(chan struct{}, 1), cancelled: make(chan struct{}, 1)}
	x.h.tools.Search = bs
	x.fw.send(&proto.ToolCall{SessionID: id, CallID: "c1", Name: toolname.WebSearch, Args: json.RawMessage(`{"query":"x"}`)})
	select {
	case <-bs.started:
	case <-time.After(5 * time.Second):
		t.Fatal("tool did not start")
	}
	x.fw.c.CloseNow()
	select {
	case <-bs.cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("tool not cancelled when the worker left")
	}
	x.connect(t, allCaps)
	x.fw.quiet(300 * time.Millisecond)
}
