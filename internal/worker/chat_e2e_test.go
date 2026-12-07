package worker

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/hub"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/toolname"
)

// M31 (DESIGN §35): a Claude Code chat end to end with the real hub, daemon, tmux
// window, shim and mado MCP server, and a fake claude.

// fakeChatClaude is a `claude -p` for a chat: it logs its argv, cwd, environment and
// the MCP server's tool list, and answers each user message; "record …" calls
// record_write, "demo …" calls demo_approval, anything else (a note too) gets a reply.
func fakeChatClaude() int {
	args := os.Args[1:]
	argAt := func(flag string) string {
		for i, a := range args {
			if a == flag && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	sid := argAt("--resume")
	if sid == "" {
		sid = proto.NewID()
	}
	emit := func(v map[string]any) {
		v["session_id"] = sid
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
	}
	var cfg struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if json.Unmarshal([]byte(argAt("--mcp-config")), &cfg) != nil {
		return 3
	}
	srv := cfg.MCPServers["mado"]
	mcp := exec.Command(srv.Command, srv.Args...)
	min, _ := mcp.StdinPipe()
	mout, _ := mcp.StdoutPipe()
	if err := mcp.Start(); err != nil {
		return 4
	}
	defer func() { min.Close(); mcp.Wait() }()
	var mu sync.Mutex
	waiting := map[float64]chan map[string]any{}
	go func() {
		sc := bufio.NewScanner(mout)
		sc.Buffer(make([]byte, 64*1024), 16<<20)
		for sc.Scan() {
			var m map[string]any
			json.Unmarshal(sc.Bytes(), &m)
			id, _ := m["id"].(float64)
			mu.Lock()
			ch := waiting[id]
			mu.Unlock()
			if ch != nil {
				ch <- m
			}
		}
	}()
	call := func(id int, method string, params any) map[string]any {
		ch := make(chan map[string]any, 1)
		mu.Lock()
		waiting[float64(id)] = ch
		mu.Unlock()
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		min.Write(append(b, '\n'))
		select {
		case m := <-ch:
			return m
		case <-time.After(20 * time.Second):
			return nil
		}
	}
	call(1, "initialize", map[string]any{"protocolVersion": "2025-11-25"})
	var tools []string
	if l := call(2, "tools/list", map[string]any{}); l != nil {
		res, _ := l["result"].(map[string]any)
		ts, _ := res["tools"].([]any)
		for _, x := range ts {
			tools = append(tools, x.(map[string]any)["name"].(string))
		}
	}
	cwd, _ := os.Getwd()
	if f, err := os.OpenFile(os.Getenv("MADO_FAKE_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		b, _ := json.Marshal(map[string]any{"args": args, "cwd": cwd, "tools": tools, "env": map[string]string{
			"CLAUDE_CONFIG_DIR":               os.Getenv("CLAUDE_CONFIG_DIR"),
			"CLAUDE_CODE_DISABLE_CLAUDE_MDS":  os.Getenv("CLAUDE_CODE_DISABLE_CLAUDE_MDS"),
			"CLAUDE_CODE_DISABLE_AUTO_MEMORY": os.Getenv("CLAUDE_CODE_DISABLE_AUTO_MEMORY")}})
		fmt.Fprintln(f, string(b))
		f.Close()
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64*1024), 32<<20)
	n := 10
	for in.Scan() {
		var msg struct {
			Message struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(in.Bytes(), &msg) != nil || len(msg.Message.Content) == 0 {
			continue
		}
		text, context, images := "", false, 0
		for _, c := range msg.Message.Content {
			switch {
			case c.Type == "image":
				images++
			case strings.HasPrefix(c.Text, "<context>"):
				context = true
			case c.Type == "text":
				text = c.Text
			}
		}
		n++
		emit(map[string]any{"type": "system", "subtype": "init", "model": argAt("--model"), "tools": tools, "context": context, "images": images})
		var tool string
		var input map[string]any
		switch {
		case strings.HasPrefix(text, "record "):
			tool, input = toolname.RecordWrite, map[string]any{"op": "add", "type": "weight", "data": map[string]any{"kg": 70.5}}
		case strings.HasPrefix(text, "demo "):
			tool, input = toolname.DemoApproval, map[string]any{"text": strings.TrimPrefix(text, "demo ")}
		}
		toolText := ""
		if tool != "" {
			emit(map[string]any{"type": "assistant", "message": map[string]any{"id": fmt.Sprintf("msg_%d_a", n), "model": "claude-sonnet-4-5", "role": "assistant",
				"content": []any{map[string]any{"type": "tool_use", "id": fmt.Sprintf("tu_%d", n), "name": "mcp__mado__" + tool, "input": input}},
				"usage":   map[string]any{"input_tokens": 100, "output_tokens": 0}}})
			resp := call(100+n, "tools/call", map[string]any{"name": tool, "arguments": input})
			res, _ := resp["result"].(map[string]any)
			content, _ := res["content"].([]any)
			if len(content) > 0 {
				toolText, _ = content[0].(map[string]any)["text"].(string)
			}
			emit(map[string]any{"type": "user", "message": map[string]any{"role": "user",
				"content": []any{map[string]any{"type": "tool_result", "tool_use_id": fmt.Sprintf("tu_%d", n), "content": toolText}}}})
		}
		reply := "reply to " + strings.SplitN(text, "\n", 2)[0]
		if toolText != "" {
			reply += " (tool: " + strings.SplitN(toolText, "\n", 2)[0] + ")"
		}
		emit(map[string]any{"type": "assistant", "message": map[string]any{"id": fmt.Sprintf("msg_%d_b", n), "model": "claude-sonnet-4-5", "role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": reply}}, "usage": map[string]any{"input_tokens": 120, "output_tokens": 0}}})
		emit(map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": reply, "num_turns": 1,
			"modelUsage": map[string]any{"claude-sonnet-4-5": map[string]any{"inputTokens": 220 * (n - 10), "outputTokens": 30 * (n - 10)}}})
	}
	return 0
}

type blk struct {
	Kind       string `json:"kind"`
	ApprovalID string `json:"approval_id"`
}

func TestClaudeChatThroughWorker(t *testing.T) {
	up := newUpstream(t)
	data, err := os.MkdirTemp("", "mado-cc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(data) })
	r := newRigWith(t, up, func(c *hub.Config) {
		c.Chat.Enabled, c.Chat.DataDir = true, filepath.Join(data, "files")
		c.Chat.Tools.DemoApproval.Enabled = true
	})
	t.Setenv("MADO_FAKE", "chatclaude")
	chatDir := filepath.Join(data, "chat")
	r.cfg.Chat, r.cfg.ChatDir = true, chatDir
	os.MkdirAll(ChatConfigDir(chatDir, "subscription"), 0o700)
	os.WriteFile(filepath.Join(ChatConfigDir(chatDir, "subscription"), ".credentials.json"), []byte("{}"), 0o600) // a login, as far as the worker checks
	r.startDaemon()

	// Start-up latency with the fake CLI: the harness alone, no model.
	t0 := time.Now()
	code, out := r.api("POST", "/api/sessions", map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription", "main_model": "sonnet"})
	var created struct{ ID string }
	json.Unmarshal(out, &created)
	if code != http.StatusCreated || created.ID == "" {
		t.Fatalf("create %d %s", code, out)
	}
	tCreate := time.Since(t0)
	t1 := time.Now()
	id := created.ID
	r.say(id, "hello")
	r.waitFor("first reply", func() bool { return strings.Contains(r.events(id), "reply to hello") })
	tFirst, tSend := time.Since(t0), time.Since(t1)
	t.Logf("start-up with the fake CLI: create (tmux window, shim, claude, MCP server) %s, send to first assistant event %s, total %s",
		tCreate.Round(time.Millisecond), tSend.Round(time.Millisecond), tFirst.Round(time.Millisecond))

	evs := r.events(id)
	if !strings.Contains(evs, `"context":true`) || !strings.Contains(evs, `"mado":"echo"`) || strings.Contains(evs, "Today's date") {
		t.Errorf("first turn: the context block reached claude only? %s", evs)
	}

	// A record tool from the chat lands in the records store.
	r.say(id, "record my weight")
	r.waitFor("record reply", func() bool { return strings.Contains(r.events(id), "reply to record my weight (tool: {") })
	if _, b := r.api("GET", "/api/records?type=weight", nil); !strings.Contains(string(b), `"kg":70.5`) || !strings.Contains(string(b), id) {
		t.Fatalf("records %s", b)
	}

	// An approval-gated tool: the card in the transcript, the decision, and the note
	// as a user message claude answers.
	r.say(id, "demo hello card")
	var aid string
	r.waitFor("card", func() bool {
		m := regexp.MustCompile(`"subtype":"mado_approval","approval_id":"([0-9a-f-]+)"`).FindStringSubmatch(r.events(id))
		if m == nil {
			m = regexp.MustCompile(`"approval_id":"([0-9a-f-]+)"`).FindStringSubmatch(r.events(id))
		}
		if m != nil {
			aid = m[1]
		}
		return aid != "" && strings.Contains(r.events(id), "has NOT run")
	})
	if c, b := r.api("POST", "/api/approvals/"+aid, map[string]any{"decision": "approve"}); c != 200 {
		t.Fatalf("approve %d %s", c, b)
	}
	r.waitFor("note turn", func() bool { return strings.Contains(r.events(id), "reply to Approval "+aid+": the owner approved") })
	evs = r.events(id)
	if !strings.Contains(evs, `"mado_note":"approval"`) || !strings.Contains(evs, "Wrote line #1 to the demo table: hello card") {
		t.Fatalf("note %s", evs)
	}
	var blocks struct {
		Blocks []blk
	}
	_, b := r.api("GET", "/api/sessions/"+id+"/blocks", nil)
	json.Unmarshal(b, &blocks)
	if !slices.ContainsFunc(blocks.Blocks, func(x blk) bool { return x.Kind == "tool_approval" && x.ApprovalID == aid }) ||
		!slices.ContainsFunc(blocks.Blocks, func(x blk) bool { return x.Kind == "note" }) {
		t.Errorf("blocks %s", b)
	}

	// A scope change reaches the running MCP server (session_tools through the daemon
	// and the shim): the records tools are gone for claude at once.
	if c, b := r.api("PATCH", "/api/sessions/"+id, map[string]any{"scope": map[string]any{"mode": "none"}}); c != 200 {
		t.Fatalf("scope %d %s", c, b)
	}
	time.Sleep(300 * time.Millisecond)
	r.say(id, "record again")
	r.waitFor("refused record", func() bool {
		return strings.Contains(r.events(id), "reply to record again (tool: mado: the tool record_write is not offered to this session)")
	})

	// What the CLI was given: no local tools, the isolated config dir, the neutral cwd.
	log, _ := os.ReadFile(r.fakeLog)
	var run struct {
		Args  []string
		CWD   string
		Tools []string
		Env   map[string]string
	}
	json.Unmarshal([]byte(strings.SplitN(strings.TrimSpace(string(log)), "\n", 2)[0]), &run)
	if v, _ := argAfter(run.Args, "--tools"); v != "" || !slices.Contains(run.Args, "--disable-slash-commands") {
		t.Errorf("argv %q", run.Args)
	}
	if run.Env["CLAUDE_CONFIG_DIR"] != ChatConfigDir(chatDir, "subscription") || run.Env["CLAUDE_CODE_DISABLE_CLAUDE_MDS"] != "1" ||
		run.Env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" {
		t.Errorf("env %v", run.Env)
	}
	if filepath.Dir(run.CWD) != filepath.Join(chatDir, "home") {
		t.Errorf("cwd %s", run.CWD)
	}
	if !slices.Contains(run.Tools, toolname.RecordWrite) || !slices.Contains(run.Tools, toolname.DemoApproval) || !slices.Contains(run.Tools, "approve") {
		t.Errorf("MCP tools %v", run.Tools)
	}
	if s, _ := r.store.Session(id); s.Kind != hub.KindClaudeChat || s.Title != "hello" {
		t.Errorf("session %+v", s)
	}
}
