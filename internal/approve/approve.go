// Package approve is the stdio MCP server that Claude Code calls as
// --permission-prompt-tool mcp__mado__approve. It is hand-rolled JSON-RPC 2.0
// over newline-delimited stdio. Besides approve it offers the hub's tools, whose
// calls go to the hub through the shim and the worker daemon: since M31 the list and
// the definitions come from the hub (DESIGN §35); an older hub's names (web_search,
// fetch_url, §17.12; propose_task, §23.6) map to built-in definitions.
//
// Contract (docs/claude-code-facts.md §3): tools/call arguments are
// {"tool_name":..., "input":{...}, "tool_use_id":...}; the result is one text
// content block holding {"behavior":"allow","updatedInput":{...}} or
// {"behavior":"deny","message":"..."}.
package approve

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/inbox"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/tools"
)

const (
	ServerName = "mado"
	// PromptTool is the value for --permission-prompt-tool.
	PromptTool = "mcp__" + ServerName + "__" + toolname.Approve
)

// Legacy names (before M31): a hub that sends only tool names, no definitions, gets
// these. A newer hub sends the definitions itself (DESIGN §35), so new tools need no
// change here.

// JobTools are the names an old hub may give a job session (DESIGN §23.6).
var JobTools = []string{toolname.ProposeTask}

// LegacyCodeTools are the names an old hub may give a code session (DESIGN §17.12).
var LegacyCodeTools = []string{toolname.WebSearch, toolname.FetchURL}

// LegacyToolDef is the definition of a name an old hub sends, and whether it is one.
func LegacyToolDef(name string) (messages.Tool, bool) {
	switch {
	case slices.Contains(LegacyCodeTools, name):
		return tools.Definition(name, nil), true
	case name == toolname.ProposeTask:
		return inbox.ProposeTaskDef(), true
	}
	return messages.Tool{}, false
}

// LegacyDefs turns an old hub's names into definitions with the old 30 s wait;
// web_search ran without claude's prompt, every other name asked.
func LegacyDefs(names []string) []proto.ToolDef {
	var out []proto.ToolDef
	seen := map[string]bool{}
	for _, n := range names {
		d, ok := LegacyToolDef(n)
		if !ok || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, proto.ToolDef{Name: d.Name, Description: d.Description, InputSchema: d.InputSchema,
			TimeoutMS: (ToolTimeout - proto.ToolMargin).Milliseconds(), Ask: n != toolname.WebSearch && n != toolname.ProposeTask})
	}
	return out
}

// MCPToolName is the name claude knows one of this server's tools by.
func MCPToolName(tool string) string { return "mcp__" + ServerName + "__" + tool }

// Request is what Claude Code sends us.
type Request struct {
	ToolName  string          `json:"tool_name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
}

// Decision is the answer from the human (via shim, daemon and hub).
type Decision struct {
	Allow   bool
	Message string
	// UpdatedInput, when set on allow, is the input claude runs the tool with
	// instead of the original (the answers to an AskUserQuestion, DESIGN §21.1).
	UpdatedInput json.RawMessage
}

// Decider asks for a decision. It may block for a long time.
type Decider func(ctx context.Context, r Request) Decision

type rpcMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

var toolSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"tool_name":   map[string]any{"type": "string"},
		"input":       map[string]any{"type": "object"},
		"tool_use_id": map[string]any{"type": "string"},
	},
	"required": []string{"tool_name", "input"},
}

// ToolCaller runs one of the hub's tools and returns the text for claude. ctx carries
// the call's deadline.
type ToolCaller func(ctx context.Context, name string, args json.RawMessage) (text string, isError bool)

// Options configure the server: the approval decider, and the hub tools to offer
// with the function that runs them.
type Options struct {
	Decide Decider
	// Tools are an old hub's names (LegacyDefs); Defs are definitions.
	Tools []string
	Defs  []proto.ToolDef
	// Watch, when set, delivers the session's list from the shim: the first value is
	// the list, later ones replace it and claude is told (tools/list_changed).
	Watch <-chan []proto.ToolDef
	Call  ToolCaller
}

// Serve runs the MCP server with the approve tool only until in reaches EOF.
func Serve(ctx context.Context, in io.Reader, out io.Writer, decide Decider) error {
	return ServeWith(ctx, in, out, Options{Decide: decide})
}

// watchWait is how long tools/list waits for the shim's first list.
var watchWait = 5 * time.Second

// hubList is the server's current hub tools.
type hubList struct {
	mu    sync.Mutex
	defs  map[string]proto.ToolDef
	order []string
	ready chan struct{} // closed once a list is known
}

func (l *hubList) set(defs []proto.ToolDef) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.defs, l.order = map[string]proto.ToolDef{}, nil
	for _, d := range defs {
		if !proto.ValidToolName(d.Name) || l.defs[d.Name].Name != "" {
			continue
		}
		l.defs[d.Name] = d
		l.order = append(l.order, d.Name)
	}
	select {
	case <-l.ready:
	default:
		close(l.ready)
	}
}

func (l *hubList) get(name string) (proto.ToolDef, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	d, ok := l.defs[name]
	return d, ok
}

func (l *hubList) listed() []any {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []any{}
	for _, n := range l.order {
		d := l.defs[n]
		out = append(out, map[string]any{"name": d.Name, "description": d.Description, "inputSchema": d.InputSchema})
	}
	return out
}

// ServeWith runs the MCP server until in reaches EOF.
func ServeWith(ctx context.Context, in io.Reader, out io.Writer, o Options) error {
	decide := o.Decide
	approveDef := map[string]any{
		"name":        toolname.Approve,
		"description": prompts.Approve,
		"inputSchema": toolSchema,
	}
	hub := &hubList{ready: make(chan struct{})}
	switch {
	case o.Call == nil:
		hub.set(nil)
	case o.Watch == nil:
		hub.set(append(LegacyDefs(o.Tools), o.Defs...))
	}
	conn := proto.NewLineConn(struct {
		io.Reader
		io.Writer
	}{in, out})
	var wg sync.WaitGroup
	defer wg.Wait()
	reply := func(id json.RawMessage, result any, e *rpcError) {
		_ = conn.Write(rpcMsg{JSONRPC: "2.0", ID: id, Result: result, Error: e})
	}
	if o.Call != nil && o.Watch != nil {
		wctx, cancel := context.WithCancel(ctx)
		defer cancel()
		wg.Add(1)
		go func() {
			defer wg.Done()
			first := true
			for {
				select {
				case <-wctx.Done():
					return
				case defs, ok := <-o.Watch:
					if !ok {
						return
					}
					hub.set(defs)
					if !first {
						_ = conn.Write(rpcMsg{JSONRPC: "2.0", Method: "notifications/tools/list_changed"})
					}
					first = false
				}
			}
		}()
	}
	for {
		var m rpcMsg
		if err := conn.Read(&m); err != nil {
			if err == io.EOF {
				return nil
			}
			if _, ok := err.(*json.SyntaxError); ok {
				reply(json.RawMessage("null"), nil, &rpcError{-32700, "parse error"})
				continue
			}
			return err
		}
		if len(m.ID) == 0 { // notification
			continue
		}
		switch m.Method {
		case "initialize":
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(m.Params, &p)
			if p.ProtocolVersion == "" {
				p.ProtocolVersion = "2025-06-18"
			}
			tc := map[string]any{}
			if o.Watch != nil {
				tc["listChanged"] = true
			}
			reply(m.ID, map[string]any{
				"protocolVersion": p.ProtocolVersion,
				"capabilities":    map[string]any{"tools": tc},
				"serverInfo":      map[string]any{"name": ServerName, "version": "1"},
			}, nil)
		case "ping":
			reply(m.ID, map[string]any{}, nil)
		case "tools/list":
			select {
			case <-hub.ready:
			case <-time.After(watchWait):
				hub.set(nil) // an old shim never answers: no hub tools
			case <-ctx.Done():
			}
			reply(m.ID, map[string]any{"tools": append([]any{approveDef}, hub.listed()...)}, nil)
		case "tools/call":
			var tc struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if err := json.Unmarshal(m.Params, &tc); err == nil && tc.Name != toolname.Approve && o.Call != nil {
				d, ok := hub.get(tc.Name)
				if !ok {
					reply(m.ID, map[string]any{"content": []any{map[string]any{"type": "text",
						"text": "mado: the tool " + tc.Name + " is not offered to this session"}}, "isError": true}, nil)
					continue
				}
				wg.Add(1)
				go func(id json.RawMessage, name string, args json.RawMessage, wait time.Duration) {
					defer wg.Done()
					cctx, cancel := context.WithTimeout(ctx, wait)
					defer cancel()
					text, isErr := o.Call(cctx, name, args)
					reply(id, map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "isError": isErr}, nil)
				}(m.ID, tc.Name, tc.Arguments, d.Timeout()+proto.ToolMargin)
				continue
			}
			var p struct {
				Name      string  `json:"name"`
				Arguments Request `json:"arguments"`
			}
			if err := json.Unmarshal(m.Params, &p); err != nil || p.Name != toolname.Approve {
				reply(m.ID, nil, &rpcError{-32602, "unknown tool or bad arguments"})
				continue
			}
			wg.Add(1)
			go func(id json.RawMessage, r Request) {
				defer wg.Done()
				d := decide(ctx, r)
				reply(id, toolResult(r, d), nil)
			}(m.ID, p.Arguments)
		default:
			reply(m.ID, nil, &rpcError{-32601, "method not found: " + m.Method})
		}
	}
}

func toolResult(r Request, d Decision) map[string]any {
	var v map[string]any
	if d.Allow {
		input := r.Input
		if len(d.UpdatedInput) > 0 && json.Valid(d.UpdatedInput) {
			input = d.UpdatedInput
		}
		if len(input) == 0 {
			input = json.RawMessage("{}")
		}
		v = map[string]any{"behavior": "allow", "updatedInput": input}
	} else {
		msg := d.Message
		if msg == "" {
			msg = "Denied by the user in mado."
		}
		v = map[string]any{"behavior": "deny", "message": msg}
	}
	b, _ := json.Marshal(v)
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": string(b)}}}
}

// SocketDecider asks the shim over its unix socket.
func SocketDecider(sockPath string) Decider {
	return func(ctx context.Context, r Request) Decision {
		d, err := askShim(ctx, sockPath, r)
		if err != nil {
			return Decision{Allow: false, Message: "mado: approval channel failed: " + err.Error()}
		}
		return d
	}
}

func askShim(ctx context.Context, sockPath string, r Request) (Decision, error) {
	var dl net.Dialer
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	c, err := dl.DialContext(dctx, "unix", sockPath)
	cancel()
	if err != nil {
		return Decision{}, err
	}
	defer c.Close()
	go func() { <-ctx.Done(); c.Close() }()
	lc := proto.NewLineConn(c)
	if err := lc.Write(proto.Local{T: proto.LHello, Role: "approver"}); err != nil {
		return Decision{}, err
	}
	reqID := proto.NewID()
	if err := lc.Write(proto.Local{T: proto.LApprovalRequest, RequestID: reqID, ToolName: r.ToolName,
		Input: r.Input, ToolUseID: r.ToolUseID}); err != nil {
		return Decision{}, err
	}
	for {
		var resp proto.Local
		if err := lc.Read(&resp); err != nil {
			return Decision{}, err
		}
		if resp.T != proto.LApprovalResponse || resp.RequestID != reqID {
			continue
		}
		switch resp.Decision {
		case proto.DecisionAllow, proto.DecisionAllowSession:
			return Decision{Allow: true, UpdatedInput: resp.UpdatedInput}, nil
		case proto.DecisionDeny:
			return Decision{Allow: false, Message: resp.Message}, nil
		default:
			return Decision{}, fmt.Errorf("bad decision %q", resp.Decision)
		}
	}
}

// ToolTimeout is how long the MCP server waits for an old hub's tool (before M31
// every tool had this wait).
const ToolTimeout = 30 * time.Second

// SocketToolCaller relays tool calls to the hub through the shim's socket. Every
// failure, including no answer in time, is an error result for claude. timeout
// applies when ctx has no deadline of its own.
func SocketToolCaller(sockPath string, timeout time.Duration) ToolCaller {
	return func(ctx context.Context, name string, args json.RawMessage) (string, bool) {
		wait := timeout
		if dl, ok := ctx.Deadline(); ok {
			wait = time.Until(dl).Round(time.Second)
		} else {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		text, isErr, err := callShim(ctx, sockPath, name, args)
		if err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				return fmt.Sprintf("mado: the hub did not answer within %s", wait), true
			}
			return "mado: tool channel failed: " + err.Error(), true
		}
		return text, isErr
	}
}

func callShim(ctx context.Context, sockPath, name string, args json.RawMessage) (string, bool, error) {
	var dl net.Dialer
	c, err := dl.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return "", false, err
	}
	defer c.Close()
	go func() { <-ctx.Done(); c.Close() }()
	lc := proto.NewLineConn(c)
	if len(args) == 0 || !json.Valid(args) {
		args = json.RawMessage("{}")
	}
	callID := proto.NewID()
	if err := lc.Write(proto.Local{T: proto.LHello, Role: "tool"}); err != nil {
		return "", false, err
	}
	if err := lc.Write(proto.Local{T: proto.LToolCall, CallID: callID, ToolName: name, Input: args}); err != nil {
		return "", false, err
	}
	for {
		var resp proto.Local
		if err := lc.Read(&resp); err != nil {
			if ctx.Err() != nil {
				return "", false, ctx.Err()
			}
			return "", false, err
		}
		if resp.T == proto.LToolResult && resp.CallID == callID {
			return resp.Text, resp.IsError, nil
		}
	}
}

// SocketToolWatch follows the session's hub tools from the shim (role "tools"): the
// current list first, then every replacement. The channel closes with the connection.
func SocketToolWatch(ctx context.Context, sockPath string) <-chan []proto.ToolDef {
	ch := make(chan []proto.ToolDef, 4)
	go func() {
		defer close(ch)
		var dl net.Dialer
		dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		c, err := dl.DialContext(dctx, "unix", sockPath)
		cancel()
		if err != nil {
			return
		}
		defer c.Close()
		go func() { <-ctx.Done(); c.Close() }()
		lc := proto.NewLineConn(c)
		if lc.Write(proto.Local{T: proto.LHello, Role: "tools"}) != nil {
			return
		}
		for {
			var m proto.Local
			if lc.Read(&m) != nil {
				return
			}
			if m.T != proto.LTools {
				continue
			}
			select {
			case ch <- m.Tools:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch
}

// RunCLI is `mado approve-tool`: --socket, --tools (an old hub's names) or
// --hub-tools (the list from the shim).
func RunCLI(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("approve-tool", flag.ContinueOnError)
	sock := fs.String("socket", "", "shim socket")
	toolList := fs.String("tools", "", "an old hub's tools, comma separated (web_search,fetch_url|propose_task)")
	hubTools := fs.Bool("hub-tools", false, "offer the hub's tool list from the shim (M31)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *sock == "" {
		return errors.New("--socket is required")
	}
	o := Options{Decide: SocketDecider(*sock)}
	if *toolList != "" || *hubTools {
		o.Call = SocketToolCaller(*sock, ToolTimeout)
	}
	if *toolList != "" {
		o.Tools = strings.Split(*toolList, ",")
	}
	if *hubTools {
		o.Watch = SocketToolWatch(ctx, *sock)
	}
	return ServeWith(ctx, in, out, o)
}

// MCPConfig returns the inline --mcp-config JSON for a stdio server running argv.
// timeout (ms, 0 = claude's default) is claude's wait for one call of this server.
func MCPConfig(argv []string) string { return MCPConfigTimeout(argv, 0) }

// MCPConfigTimeout is MCPConfig with claude's per-call wait for the server.
func MCPConfigTimeout(argv []string, timeoutMS int64) string {
	srv := map[string]any{"type": "stdio", "command": argv[0], "args": argv[1:]}
	if timeoutMS > 0 {
		srv["timeout"] = timeoutMS
	}
	b, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{ServerName: srv}})
	return string(b)
}
