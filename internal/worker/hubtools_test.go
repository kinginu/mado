package worker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/toolname"
)

// M31 (DESIGN §35): hub tool definitions from the hub, the old-hub fallback, and the
// argv and environment of a Claude Code chat.

func hubDef(name string, ask bool) proto.ToolDef {
	return proto.ToolDef{Name: name, Description: "d", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`), TimeoutMS: 120000, Ask: ask}
}

func allowedTools(args []string) []string {
	var out []string
	for i, a := range args {
		if a == "--allowedTools" && i+1 < len(args) {
			out = append(out, args[i+1])
		}
	}
	return out
}

func TestBuildSpawnHubToolDefs(t *testing.T) {
	root := t.TempDir()
	p := SpawnParams{ClaudeBin: "/c", ShimBin: "/oc", SocketPath: "/run/x.sock", ClaudeConfigBase: t.TempDir()}
	f := startFrame(root, proto.Profile{Name: "subscription", Kind: proto.KindSubscription})
	f.Tools = []string{"web_search"} // what an old worker would read; ignored here
	f.ToolDefs = []proto.ToolDef{hubDef(toolname.WebSearch, false), hubDef(toolname.FetchURL, true), hubDef(toolname.RecordQuery, false)}
	sp, err := BuildSpawn(f, []string{root}, p)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := argAfter(sp.Args, "--mcp-config")
	if !strings.Contains(cfg, `"args":["approve-tool","--socket","/run/x.sock","--hub-tools"]`) || !strings.Contains(cfg, `"timeout":930000`) {
		t.Fatalf("mcp config %s", cfg)
	}
	if got := allowedTools(sp.Args); !slices.Equal(got, []string{"mcp__mado__web_search", "mcp__mado__record_query"}) {
		t.Fatalf("allowed %v", got)
	}
	if len(sp.HubTools) != 3 {
		t.Fatalf("spawn tools %v", sp.HubTools)
	}
	agents, _ := argAfter(sp.Args, "--agents")
	if !strings.Contains(agents, "mcp__mado__record_query") || !strings.Contains(agents, "mcp__mado__fetch_url") {
		t.Errorf("researcher lacks the hub tools: %s", agents)
	}

	// A new hub with no tools still gets the watching server, so a refresh can add some.
	f.ToolDefs = []proto.ToolDef{}
	sp, err = BuildSpawn(f, []string{root}, p)
	if cfg, _ := argAfter(sp.Args, "--mcp-config"); err != nil || !strings.Contains(cfg, "--hub-tools") || len(allowedTools(sp.Args)) != 0 {
		t.Fatalf("empty list: %v %s", err, cfg)
	}

	// Definitions are untrusted input.
	for name, defs := range map[string][]proto.ToolDef{
		"bad name":   {hubDef("Bad-Name", false)},
		"approve":    {hubDef("approve", false)},
		"repeated":   {hubDef("a", false), hubDef("a", false)},
		"not object": {{Name: "x", InputSchema: json.RawMessage(`[]`), TimeoutMS: 1000}},
		"no timeout": {{Name: "x", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		"too long":   {{Name: "x", InputSchema: json.RawMessage(`{"type":"object"}`), TimeoutMS: 1000, Description: strings.Repeat("x", 70000)}},
	} {
		f.ToolDefs = defs
		if _, err := BuildSpawn(f, []string{root}, p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// An old hub sends names only: the worker keeps the ones it knows with their old
// definitions, web_search without claude's prompt, fetch_url with it.
func TestBuildSpawnOldHubNames(t *testing.T) {
	root := t.TempDir()
	p := SpawnParams{ClaudeBin: "/c", ShimBin: "/oc", SocketPath: "/run/x.sock", ClaudeConfigBase: t.TempDir()}
	f := startFrame(root, proto.Profile{Name: "subscription", Kind: proto.KindSubscription})
	f.Tools = []string{"web_search", "fetch_url", "record_add", "propose_task"}
	sp, err := BuildSpawn(f, []string{root}, p)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := argAfter(sp.Args, "--mcp-config")
	if !strings.Contains(cfg, `"--tools","web_search,fetch_url"]`) || strings.Contains(cfg, "hub-tools") || strings.Contains(cfg, "timeout") {
		t.Fatalf("mcp config %s", cfg)
	}
	if got := allowedTools(sp.Args); !slices.Equal(got, []string{"mcp__mado__web_search"}) {
		t.Fatalf("allowed %v", got)
	}
}

func chatFrame(prof proto.Profile) *proto.StartSession {
	return &proto.StartSession{SessionID: proto.NewID(), Profile: prof, PermissionMode: "default", MainModel: "sonnet",
		ToolDefs: []proto.ToolDef{hubDef(toolname.RecordAdd, false), hubDef(toolname.WebSearch, false)},
		Chat:     &proto.ChatSpec{UserKey: "0123456789abcdef", System: "You are mado, in a chat."}}
}

func TestBuildSpawnChat(t *testing.T) {
	chatDir := t.TempDir()
	p := SpawnParams{ClaudeBin: "/c", ShimBin: "/oc", SocketPath: "/run/x.sock", ClaudeConfigBase: t.TempDir(), ChatDir: chatDir}
	sp, err := BuildSpawn(chatFrame(proto.Profile{Name: "subscription", Kind: proto.KindSubscription}), []string{"/nowhere"}, p)
	if err != nil {
		t.Fatal(err)
	}
	if sp.CWD != filepath.Join(chatDir, "home", "0123456789abcdef") {
		t.Errorf("cwd %s", sp.CWD)
	}
	if fi, err := os.Stat(sp.CWD); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("cwd not made private: %v", err)
	}
	if sp.Env["CLAUDE_CONFIG_DIR"] != filepath.Join(chatDir, "config", "subscription") {
		t.Errorf("config dir %s", sp.Env["CLAUDE_CONFIG_DIR"])
	}
	for k, v := range ChatEnv {
		if sp.Env[k] != v {
			t.Errorf("env %s = %q", k, sp.Env[k])
		}
	}
	a := sp.Args
	if v, ok := argAfter(a, "--tools"); !ok || v != "" {
		t.Errorf(`no --tools "": %q`, a)
	}
	for _, flag := range []string{"--disable-slash-commands", "--exclude-dynamic-system-prompt-sections", "--strict-mcp-config"} {
		if !slices.Contains(a, flag) {
			t.Errorf("no %s", flag)
		}
	}
	for _, flag := range []string{"--agents", "--settings", "--forward-subagent-text", "--resume", "--max-turns"} {
		if slices.Contains(a, flag) {
			t.Errorf("chat argv has %s", flag)
		}
	}
	want := map[string]string{"--permission-mode": "default", "--model": "sonnet", "--append-system-prompt": "You are mado, in a chat.",
		"--permission-prompt-tool": "mcp__mado__approve"}
	for k, v := range want {
		if got, _ := argAfter(a, k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if got := allowedTools(a); !slices.Equal(got, []string{"mcp__mado__record_add", "mcp__mado__web_search"}) {
		t.Errorf("allowed %v", got)
	}

	// A router chat: the router env and its own isolated config dir.
	f := chatFrame(aiandPair())
	f.MainModel = ""
	p.RouterURL, p.RouterToken = "http://127.0.0.1:8742", "tok"
	sp, err = BuildSpawn(f, nil, p)
	if err != nil {
		t.Fatal(err)
	}
	if sp.Env["CLAUDE_CONFIG_DIR"] != filepath.Join(chatDir, "config", "aiand-pair") || sp.Env["ANTHROPIC_AUTH_TOKEN"] != "tok" ||
		sp.Env["CLAUDE_CODE_DISABLE_CLAUDE_MDS"] != "1" {
		t.Errorf("router chat env %v", sp.Env)
	}
	if m, _ := argAfter(sp.Args, "--model"); m != "aiand-glm53" {
		t.Errorf("router chat model %s", m)
	}

	// Resume keeps the cwd, so claude finds its transcript again.
	f = chatFrame(proto.Profile{Name: "subscription", Kind: proto.KindSubscription})
	f.ResumeClaudeSessionID = "0b5c3c1e-5a4f-4c8e-9a51-1c1f3f2c9d10"
	if sp2, err := BuildSpawn(f, nil, p); err != nil || sp2.CWD != filepath.Join(chatDir, "home", "0123456789abcdef") ||
		func() string { v, _ := argAfter(sp2.Args, "--resume"); return v }() != f.ResumeClaudeSessionID {
		t.Fatalf("resume: %v", err)
	}

	bad := map[string]func(*proto.StartSession, *SpawnParams){
		"chats off":     func(f *proto.StartSession, p *SpawnParams) { p.ChatDir = "" },
		"bad key":       func(f *proto.StartSession, p *SpawnParams) { f.Chat.UserKey = "../../etc" },
		"empty system":  func(f *proto.StartSession, p *SpawnParams) { f.Chat.System = " " },
		"acceptEdits":   func(f *proto.StartSession, p *SpawnParams) { f.PermissionMode = "acceptEdits" },
		"extra args":    func(f *proto.StartSession, p *SpawnParams) { f.ExtraArgs = []string{"--effort", "high"} },
		"bad model":     func(f *proto.StartSession, p *SpawnParams) { f.MainModel = "--dangerously-skip-permissions" },
		"bad profile":   func(f *proto.StartSession, p *SpawnParams) { f.Profile.Name = "../x" },
		"bad resume id": func(f *proto.StartSession, p *SpawnParams) { f.ResumeClaudeSessionID = "x" },
		"bad tools":     func(f *proto.StartSession, p *SpawnParams) { f.ToolDefs = []proto.ToolDef{hubDef("X", false)} },
	}
	for name, mut := range bad {
		f, q := chatFrame(proto.Profile{Name: "subscription", Kind: proto.KindSubscription}), p
		mut(f, &q)
		if _, err := BuildSpawn(f, nil, q); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The chat prompt reaches argv unchanged, so two sessions on different days have the
// same bytes (the hub keeps dates out of it).
func TestChatSpawnPromptIsTheHubs(t *testing.T) {
	p := SpawnParams{ClaudeBin: "/c", ShimBin: "/oc", SocketPath: "/run/x.sock", ChatDir: t.TempDir()}
	a, _ := BuildSpawn(chatFrame(proto.Profile{Name: "subscription", Kind: proto.KindSubscription}), nil, p)
	b, _ := BuildSpawn(chatFrame(proto.Profile{Name: "subscription", Kind: proto.KindSubscription}), nil, p)
	if !slices.Equal(a.Args, b.Args) {
		t.Fatalf("argv differs:\n%q\n%q", a.Args, b.Args)
	}
}

func TestChatConfig(t *testing.T) {
	home := shortHome(t)
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("XDG_STATE_HOME", "")
	path := filepath.Join(home, "worker.toml")
	os.WriteFile(path, []byte("hub_url = \"ws://h/ws/worker\"\nmachine_name = \"m\"\nproject_roots = [\"/tmp\"]\nclaude_bin = \"/usr/bin/true\"\nchat = true\n"), 0o600)
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Chat || c.ChatDir != filepath.Join(home, ".local/state/mado/chat") {
		t.Fatalf("chat %v chat_dir %s", c.Chat, c.ChatDir)
	}
	if c.ChatSubscriptionReady("linux") {
		t.Error("subscription chats ready without a login in the chat config dir")
	}
	os.MkdirAll(ChatConfigDir(c.ChatDir, "subscription"), 0o700)
	os.WriteFile(filepath.Join(ChatConfigDir(c.ChatDir, "subscription"), ".credentials.json"), []byte("{}"), 0o600)
	if !c.ChatSubscriptionReady("linux") {
		t.Error("not ready with a login")
	}
	c.Chat = false
	if c.ChatSubscriptionReady("darwin") {
		t.Error("ready with chat = false")
	}
}
