package approve

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/toolname"
)

// M31 (DESIGN §35): the list comes from the shim, can change, and each tool has the
// hub's timeout plus the margin.

type mcpClient struct {
	t   *testing.T
	in  *io.PipeWriter
	out chan map[string]any
}

func startServer(t *testing.T, o Options) *mcpClient {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &mcpClient{t: t, in: inW, out: make(chan map[string]any, 32)}
	go func() {
		ServeWith(context.Background(), inR, outW, o)
		outW.Close()
	}()
	go func() {
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			var m map[string]any
			json.Unmarshal(sc.Bytes(), &m)
			c.out <- m
		}
		close(c.out)
	}()
	t.Cleanup(func() { inW.Close() })
	return c
}

func (c *mcpClient) send(id int, method string, params any) {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	c.in.Write(append(b, '\n'))
}

func (c *mcpClient) next() map[string]any {
	c.t.Helper()
	select {
	case m := <-c.out:
		return m
	case <-time.After(5 * time.Second):
		c.t.Fatal("no message from the server")
	}
	return nil
}

func listNames(m map[string]any) []string {
	var out []string
	res, _ := m["result"].(map[string]any)
	ts, _ := res["tools"].([]any)
	for _, x := range ts {
		out = append(out, x.(map[string]any)["name"].(string))
	}
	return out
}

func def(name string, timeout time.Duration) proto.ToolDef {
	return proto.ToolDef{Name: name, Description: "the " + name + " tool", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		TimeoutMS: timeout.Milliseconds()}
}

func TestServeWatchedList(t *testing.T) {
	watch := make(chan []proto.ToolDef, 2)
	deadlines := make(chan time.Duration, 4)
	call := func(ctx context.Context, name string, _ json.RawMessage) (string, bool) {
		dl, _ := ctx.Deadline()
		deadlines <- time.Until(dl)
		return "ran " + name, false
	}
	c := startServer(t, Options{Decide: func(context.Context, Request) Decision { return Decision{} }, Watch: watch, Call: call})
	c.send(0, "initialize", map[string]any{"protocolVersion": "2025-11-25"})
	init := c.next()
	caps := init["result"].(map[string]any)["capabilities"].(map[string]any)["tools"].(map[string]any)
	if caps["listChanged"] != true {
		t.Fatalf("listChanged not advertised: %v", init)
	}
	watch <- []proto.ToolDef{def(toolname.RecordAdd, 30*time.Second), def("slow_one", 10*time.Minute)}
	c.send(1, "tools/list", map[string]any{})
	if got := strings.Join(listNames(c.next()), ","); got != "approve,record_add,slow_one" {
		t.Fatalf("list %s", got)
	}
	c.send(2, "tools/call", map[string]any{"name": "slow_one", "arguments": map[string]any{}})
	if r := c.next(); !strings.Contains(mustJSON(r), "ran slow_one") {
		t.Fatalf("call %v", r)
	}
	if d := <-deadlines; d < 10*time.Minute+proto.ToolMargin-time.Second || d > 10*time.Minute+proto.ToolMargin {
		t.Fatalf("slow tool wait %s", d)
	}
	c.send(3, "tools/call", map[string]any{"name": toolname.RecordAdd, "arguments": map[string]any{}})
	c.next()
	if d := <-deadlines; d > 30*time.Second+proto.ToolMargin || d < 30*time.Second {
		t.Fatalf("fast tool wait %s", d)
	}

	// A refresh replaces the list and tells claude.
	watch <- []proto.ToolDef{def(toolname.RecordAdd, 30*time.Second)}
	if n := c.next(); n["method"] != "notifications/tools/list_changed" || n["id"] != nil {
		t.Fatalf("no list_changed: %v", n)
	}
	c.send(4, "tools/list", map[string]any{})
	if got := strings.Join(listNames(c.next()), ","); got != "approve,record_add" {
		t.Fatalf("list after refresh %s", got)
	}
	c.send(5, "tools/call", map[string]any{"name": "slow_one", "arguments": map[string]any{}})
	if r := c.next(); !strings.Contains(mustJSON(r), "not offered to this session") {
		t.Fatalf("removed tool ran: %v", r)
	}
}

// An old shim never sends a list: tools/list answers with approve alone after the wait.
func TestServeWatchWithoutShimList(t *testing.T) {
	old := watchWait
	watchWait = 100 * time.Millisecond
	defer func() { watchWait = old }()
	c := startServer(t, Options{Decide: func(context.Context, Request) Decision { return Decision{} }, Watch: make(chan []proto.ToolDef),
		Call: func(context.Context, string, json.RawMessage) (string, bool) { return "", false }})
	c.send(1, "tools/list", map[string]any{})
	if got := strings.Join(listNames(c.next()), ","); got != "approve" {
		t.Fatalf("list %s", got)
	}
}

// An old hub's names map to the built-in definitions with the old 30 s wait; only
// web_search and propose_task ran without claude's prompt.
func TestLegacyDefs(t *testing.T) {
	ds := LegacyDefs([]string{"web_search", "fetch_url", "record_add", "web_search", "propose_task"})
	var names []string
	for _, d := range ds {
		names = append(names, d.Name)
		if d.Timeout()+proto.ToolMargin != ToolTimeout {
			t.Errorf("%s wait %s", d.Name, d.Timeout()+proto.ToolMargin)
		}
		if d.Ask != (d.Name == "fetch_url") {
			t.Errorf("%s ask %v", d.Name, d.Ask)
		}
	}
	if strings.Join(names, ",") != "web_search,fetch_url,propose_task" {
		t.Fatalf("legacy %v", names)
	}
	if err := proto.ValidateToolDefs(ds); err != nil {
		t.Fatal(err)
	}
}

func TestMCPConfigTimeout(t *testing.T) {
	s := MCPConfigTimeout([]string{"/m", "approve-tool", "--hub-tools"}, 930000)
	if !strings.Contains(s, `"timeout":930000`) || strings.Contains(MCPConfig([]string{"/m"}), "timeout") {
		t.Fatal(s)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
