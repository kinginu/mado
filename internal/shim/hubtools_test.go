package shim

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/approve"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/toolname"
)

// M31 (DESIGN §35): the shim keeps the hub's tool list for the MCP server, replaces it
// on a refresh, stores a tool call's card before its result, and sends user messages
// with their own content, echo and note mark.

func toolDef(name string) proto.ToolDef {
	return proto.ToolDef{Name: name, Description: name, InputSchema: json.RawMessage(`{"type":"object"}`), TimeoutMS: 30000}
}

func TestHubToolsWatchAndRefresh(t *testing.T) {
	dir := sockDir(t)
	sid := proto.NewID()
	ctx, cancel := context.WithCancelCause(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, Config{SessionID: sid, RuntimeDir: dir}) }()
	defer func() { cancel(nil); <-done }()
	d := dialDaemon(t, SockPath(dir, sid), 0)
	d.lc.Write(proto.Local{T: proto.LStart, Spawn: &proto.Spawn{ClaudeBin: "/bin/cat", CWD: dir,
		HubTools: []proto.ToolDef{toolDef(toolname.RecordAdd), toolDef(toolname.RecordQuery)}}})
	d.until("idle", func(m proto.Local) bool { return m.T == proto.LState && m.State == proto.StateIdle })

	wctx, wcancel := context.WithCancel(context.Background())
	defer wcancel()
	w := approve.SocketToolWatch(wctx, SockPath(dir, sid))
	names := func() string {
		t.Helper()
		select {
		case defs := <-w:
			var n []string
			for _, d := range defs {
				n = append(n, d.Name)
			}
			return strings.Join(n, ",")
		case <-time.After(5 * time.Second):
			t.Fatal("no list from the shim")
		}
		return ""
	}
	if got := names(); got != "record_add,record_query" {
		t.Fatalf("initial list %q", got)
	}
	d.lc.Write(proto.Local{T: proto.LTools, Tools: []proto.ToolDef{toolDef(toolname.WebSearch)}})
	if got := names(); got != toolname.WebSearch {
		t.Fatalf("refreshed list %q", got)
	}
	d.lc.Write(proto.Local{T: proto.LTools})
	if got := names(); got != "" {
		t.Fatalf("emptied list %q", got)
	}
}

func TestToolResultEventAndUserContent(t *testing.T) {
	dir := sockDir(t)
	sid := proto.NewID()
	d, cancel, done := startCat(t, Config{SessionID: sid, RuntimeDir: dir})
	defer func() { cancel(nil); <-done }()
	sock := SockPath(dir, sid)

	// The card goes into the transcript before the caller gets the result.
	got := make(chan string, 1)
	go func() {
		text, _ := approve.SocketToolCaller(sock, 5*time.Second)(context.Background(), toolname.DemoApproval, json.RawMessage(`{"text":"x"}`))
		got <- text
	}()
	frames := d.until("tool_call", func(m proto.Local) bool { return m.T == proto.LToolCall })
	call := frames[len(frames)-1]
	card := `{"type":"system","subtype":"mado_approval","approval_id":"a1","title":"Write a line"}`
	d.lc.Write(proto.Local{T: proto.LToolResult, CallID: call.CallID, Text: "approval_id: a1 waits", Raw: json.RawMessage(card)})
	ev := d.until("card", func(m proto.Local) bool {
		return m.T == proto.LEvent && strings.Contains(string(m.Raw), "mado_approval")
	})
	if string(ev[len(ev)-1].Raw) != card {
		t.Fatalf("card %s", ev[len(ev)-1].Raw)
	}
	if text := <-got; text != "approval_id: a1 waits" {
		t.Fatalf("result %q", text)
	}

	// Content goes to claude (cat prints it back), the echo stores Echo and the mark.
	content := `[{"type":"text","text":"<context>Today is 2026-12-01</context>"},{"type":"text","text":"hi"}]`
	echo := `[{"type":"text","text":"hi"}]`
	d.lc.Write(proto.Local{T: proto.LUserMessage, Text: "hi", Content: json.RawMessage(content), Echo: json.RawMessage(echo)})
	evs := d.until("cat's copy", func(m proto.Local) bool {
		return m.T == proto.LEvent && strings.Contains(string(m.Raw), "Today is") && !strings.Contains(string(m.Raw), `"mado":"echo"`)
	})
	var stored string
	for _, e := range evs {
		if strings.Contains(string(e.Raw), `"mado":"echo"`) {
			stored = string(e.Raw)
		}
	}
	if !strings.Contains(stored, `"content":[{"type":"text","text":"hi"}]`) || strings.Contains(stored, "Today is") {
		t.Fatalf("echo %s", stored)
	}
	d.lc.Write(proto.Local{T: proto.LUserMessage, Text: "Approval a1: the owner approved it.", EchoNote: "approval"})
	evs = d.until("note echo", func(m proto.Local) bool {
		return m.T == proto.LEvent && strings.Contains(string(m.Raw), `"mado_note":"approval"`)
	})
	if e := string(evs[len(evs)-1].Raw); !strings.Contains(e, `"mado":"echo"`) || !strings.Contains(e, "the owner approved") {
		t.Fatalf("note echo %s", e)
	}
}
