package hub

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/inbox"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/policy"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/roles"
	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/tools"
)

// TestDumpModelTexts writes every tool definition and the system prompts of each
// session kind to $MADO_PROMPT_DUMP, so a refactor can be compared byte for byte.
// Without the variable it only checks that the dump builds.
func TestDumpModelTexts(t *testing.T) {
	out := map[string]any{}
	var defs []messages.Tool
	for _, n := range []string{toolname.WebSearch, toolname.FetchURL, toolname.GenerateImage} {
		defs = append(defs, tools.Definition(n, nil))
	}
	defs = append(defs, tools.Definition(toolname.GenerateImage, []string{"1024x1024"}))
	defs = append(defs, conciergeTools{}.Defs()...)
	defs = append(defs, (&inbox.DigestTools{}).Defs()...)
	defs = append(defs, demoTools{}.Defs()...)
	defs = append(defs, vaultTools{}.Defs()...)
	defs = append(defs, browserToolDefs...)
	defs = append(defs, hubToolDefs...)
	out["tools"] = defs
	sizes := map[string]int{}
	for kind, d := range sessionToolDefs() {
		sizes[kind] = defBytes(d)
	}
	out["sizes"] = sizes

	loc, _ := time.LoadLocation("Asia/Tokyo")
	now := time.Date(2026, 12, 4, 9, 30, 0, 0, loc)
	sys := map[string]string{}
	sys["chat_none"] = chat.DefaultSystem(nil)
	sys["chat_tools"] = chat.DefaultSystem([]string{toolname.FetchURL, toolname.Read, toolname.WebSearch})
	sys["concierge"] = chat.ConciergeSystem()
	sys["claude_chat"] = chat.ClaudeSystemFor(nil)
	sys["claude_chat_kb"] = chat.ClaudeSystemFor([]string{toolname.Read})
	sys["chat_browser"] = chat.DefaultSystem([]string{toolname.BrowserOpen, toolname.Read})
	sys["claude_chat_browser"] = chat.ClaudeSystemFor([]string{toolname.BrowserOpen, toolname.Read})
	sys["roles_prompt"] = roles.SystemPrompt(nil)
	sys["roles_agents"] = roles.AgentsJSON(nil)
	sys["roles_deny_edit"] = roles.DenyMessage("Edit", "edits")
	sys["roles_deny_bash"] = roles.DenyMessage("Bash", "all")
	sys["inbox_digest"] = inbox.DigestPrompt("ja", now, loc)
	sys["chat_digest"] = ChatDigestPrompt
	sys["classifier"] = policy.SystemPrompt
	sys["attempt_draft"] = prompts.AttemptDraft
	sys["session_title"] = prompts.SessionTitle
	sys["context_note"] = contextNote([]ContextRef{{Kind: "page", ID: "p", Title: "P"}, {Kind: "section", ID: "p#s", Title: "S"},
		{Kind: "folder", ID: "A/B"}, {Kind: "map", ID: "m", Title: "M"}, {Kind: "attempt", ID: "3/7", Title: "T"}})
	for _, topic := range append([]string{""}, kb.GuideTopics()...) {
		g, _ := kb.Guide(topic)
		sys["guide:"+topic] = g
	}
	sys["guide:work"] = prompts.GuideWork
	sys["guide:define-record-type"] = prompts.GuideDefineRecordType
	sys["guide:map-changes"] = prompts.GuideMapChanges
	out["system"] = sys
	b, err := json.MarshalIndent(out, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if p := os.Getenv("MADO_PROMPT_DUMP"); p != "" {
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// sessionToolDefs are the definitions each session kind is offered with everything on
// (the browser's tools and sign-ins aside: TestBrowserToolDefinitionBudget).
func sessionToolDefs() map[string][]messages.Tool {
	web := []messages.Tool{tools.Definition(toolname.FetchURL, nil), tools.Definition(toolname.WebSearch, nil)}
	chatDefs := append(append(append(slices.Clone(web), tools.Definition(toolname.GenerateImage, nil)), demoTools{}.Defs()...), hubToolDefs...)
	var hubRead []messages.Tool
	for _, d := range hubToolDefs {
		if d.Name == toolname.Read || d.Name == toolname.Search {
			hubRead = append(hubRead, d)
		}
	}
	return map[string][]messages.Tool{
		"chat":      chatDefs,
		"code":      append([]messages.Tool{tools.Definition(toolname.FetchURL, nil)}, hubToolDefs...),
		"concierge": append(conciergeTools{}.Defs(), hubRead...),
	}
}

func defBytes(d []messages.Tool) int {
	b, _ := json.Marshal(d)
	return len(b)
}

// The definitions stay within their budgets: a chat with everything on at most 18 KB, a
// code session at most 12 KB (DESIGN §35.1).
func TestToolDefinitionBudget(t *testing.T) {
	budget := map[string]int{"chat": 18 << 10, "code": 12 << 10, "concierge": 8 << 10}
	for kind, d := range sessionToolDefs() {
		n := defBytes(d)
		t.Logf("%s: %d tools, %d bytes", kind, len(d), n)
		if n > budget[kind] {
			t.Errorf("%s: %d bytes of definitions, budget %d", kind, n, budget[kind])
		}
		checkSchemas(t, d)
	}
}

// A chat with the browser and its sign-ins on top of everything else (DESIGN §36.7) stays
// within the chat budget with room for one more optional parameter on the browser tools.
func TestBrowserToolDefinitionBudget(t *testing.T) {
	const room = 400
	d := append(append(slices.Clone(sessionToolDefs()["chat"]), vaultTools{}.Defs()...), browserToolDefs...)
	n, budget := defBytes(d), 18<<10
	t.Logf("chat with the browser: %d tools, %d bytes (browser %d, vault %d), budget %d",
		len(d), n, defBytes(browserToolDefs), defBytes(vaultTools{}.Defs()), budget)
	checkSchemas(t, d)
	if n+room > budget {
		t.Errorf("%d bytes of definitions: over the chat budget %d less %d bytes of room", n, budget, room)
	}
}

func checkSchemas(t *testing.T, d []messages.Tool) {
	t.Helper()
	for _, x := range d {
		var schema map[string]any
		if json.Unmarshal(x.InputSchema, &schema) != nil || schema["type"] != "object" {
			t.Errorf("%s: the schema is not an object", x.Name)
		}
		for _, k := range []string{"oneOf", "anyOf", "allOf"} {
			if _, ok := schema[k]; ok {
				t.Errorf("%s: %s at the top level is refused by the providers", x.Name, k)
			}
		}
	}
}
