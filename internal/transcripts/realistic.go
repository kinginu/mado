package transcripts

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"strings"
	"time"
)

// RealisticLines builds one transcript whose shape follows the structure measured on
// real transcripts (DESIGN §34.2, structure only, no content was read): the share of
// lines by type, tool results mostly under 1 KiB with every one duplicated in a
// toolUseResult object of the tool's own shape, attachment and bookkeeping lines,
// repeated titles, lines without a timestamp, stale timestamps and several cwds.
// Text is drawn from a large pseudo-word vocabulary so it compresses like prose
// (about 3x) and code like code (about 4x); signatures and images do not compress.

// RealisticOptions shape one file; Lines is a target, the file ends after the turn
// that reaches it.
type RealisticOptions struct {
	Seed      int64
	SessionID string
	CWD       string
	Start     time.Time
	Lines     int
	// NoJumps keeps timestamps monotonic (tests that need exact spans).
	NoJumps bool
}

// RealisticShares are the measured line shares the generator aims at.
var RealisticShares = map[string]float64{
	"attachment": 63599.0 / 343105, "custom-title": 12357.0 / 343105, "ai-title": 1122.0 / 343105,
	"bookkeeping": 145000.0 / 343105, "tool_result": 40597.0 / 343105,
}

type realGen struct {
	r       *rand.Rand
	o       RealisticOptions
	vocab   []string
	clock   time.Time
	parent  string
	cwd     string
	out     []string
	files   []string // file contents read more than once
	paths   []string
	docs    []string // memory files attached again and again
	title   string
	promptN int
}

var syllables = strings.Fields("ka lo mi re su ta ne vo pi da qu xe zo ri ba fe gu ho ju ly mo na pe ro si te ul ve wa yi st tr pl gr ch sh th ph")

func (g *realGen) word() string {
	return g.vocab[int(math.Abs(g.r.NormFloat64())*float64(len(g.vocab))/3)%len(g.vocab)]
}

// prose is about n bytes of sentences from the vocabulary.
func (g *realGen) prose(n int) string {
	var b strings.Builder
	for b.Len() < n {
		k := 4 + g.r.Intn(14)
		for i := 0; i < k; i++ {
			w := g.word()
			if i == 0 {
				w = strings.ToUpper(w[:1]) + w[1:]
			}
			b.WriteString(w)
			if i < k-1 {
				b.WriteByte(' ')
			}
		}
		b.WriteString(". ")
	}
	return b.String()
}

func (g *realGen) noise(n int) string {
	b := make([]byte, n*3/4+3)
	g.r.Read(b)
	return base64.StdEncoding.EncodeToString(b)[:n]
}

// size draws a tool output size: about 64 % under 1 KiB, the rest log-uniform to 48 KiB.
func (g *realGen) size() int {
	if g.r.Float64() < 0.644 {
		return int(math.Exp(math.Log(40) + g.r.Float64()*(math.Log(1000)-math.Log(40))))
	}
	return int(math.Exp(math.Log(1100) + g.r.Float64()*(math.Log(48<<10)-math.Log(1100))))
}

func (g *realGen) tick() string {
	g.clock = g.clock.Add(time.Duration(200+g.r.Intn(20000)) * time.Millisecond)
	t := g.clock
	if !g.o.NoJumps && g.r.Float64() < 0.038 {
		// A stale line: most jumps are short, some a minute or two, a few over an hour.
		switch p := g.r.Float64(); {
		case p < 0.5:
			t = t.Add(-time.Duration(10+g.r.Intn(900)) * time.Millisecond)
		case p < 0.985:
			t = t.Add(-time.Duration(5+g.r.ExpFloat64()*25) * time.Second)
		default:
			t = t.Add(-time.Duration(61+g.r.Intn(120)) * time.Minute)
		}
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// line adds a conversational line with the envelope fields Claude Code writes.
func (g *realGen) line(m map[string]any) {
	id := SynthUUID(g.r)
	m["uuid"], m["timestamp"], m["sessionId"], m["cwd"], m["version"], m["gitBranch"], m["userType"], m["isSidechain"] =
		id, g.tick(), g.o.SessionID, g.cwd, "2.1.302", "main", "external", false
	if g.parent != "" {
		m["parentUuid"] = g.parent
	} else {
		m["parentUuid"] = nil
	}
	g.parent = id
	b, _ := json.Marshal(m)
	g.out = append(g.out, string(b))
	if g.r.Float64() < 0.0003 {
		// The same uuid again with other bookkeeping fields and the same message.
		m["promptId"], m["slug"], m["parentUuid"] = SynthUUID(g.r), g.word()+"-"+g.word(), SynthUUID(g.r)
		b, _ = json.Marshal(m)
		g.out = append(g.out, string(b))
	}
}

func (g *realGen) raw(m map[string]any) {
	b, _ := json.Marshal(m)
	g.out = append(g.out, string(b))
}

func (g *realGen) catN(content string) string {
	var b strings.Builder
	for i, l := range strings.Split(content, "\n") {
		fmt.Fprintf(&b, "%6d→%s\n", i+1, l)
	}
	return b.String()
}

// bookkeeping adds one of the types without a uuid.
func (g *realGen) bookkeeping() {
	sid := g.o.SessionID
	switch p := g.r.Float64(); {
	case p < 0.35:
		g.raw(map[string]any{"type": "queue-operation", "operation": []string{"enqueue", "dequeue", "remove"}[g.r.Intn(3)],
			"timestamp": g.tick(), "sessionId": sid, "content": g.prose(40 + g.r.Intn(200))})
	case p < 0.55:
		g.raw(map[string]any{"type": "last-prompt", "lastPrompt": g.prose(30 + g.r.Intn(300)), "sessionId": sid})
	case p < 0.70:
		snap := map[string]any{}
		for i := 0; i < g.r.Intn(6); i++ {
			snap[g.paths[g.r.Intn(len(g.paths))]] = map[string]any{"backupFileName": g.noise(16) + "@v" + fmt.Sprint(1+g.r.Intn(9)),
				"version": 1 + g.r.Intn(9), "backupTime": g.tick()}
		}
		g.raw(map[string]any{"type": "file-history-snapshot", "messageId": SynthUUID(g.r),
			"snapshot": map[string]any{"messageId": SynthUUID(g.r), "trackedFileBackups": snap, "timestamp": g.tick()}, "isSnapshotUpdate": g.r.Intn(2) == 0})
	case p < 0.78:
		g.raw(map[string]any{"type": "permission-mode", "permissionMode": "default", "sessionId": sid})
	case p < 0.84:
		g.raw(map[string]any{"type": "mode", "mode": "normal", "sessionId": sid})
	case p < 0.89:
		g.raw(map[string]any{"type": "agent-name", "agentName": g.word(), "sessionId": sid})
	case p < 0.93:
		g.raw(map[string]any{"type": "bridge-session", "bridgeSessionId": SynthUUID(g.r), "sessionId": sid})
	default:
		g.raw(map[string]any{"type": "api-request-" + []string{"start", "end"}[g.r.Intn(2)], "requestId": "req_" + g.noise(24),
			"sessionId": sid, "model": "claude-opus-real", "durationMs": g.r.Intn(90000)})
	}
}

func (g *realGen) attachment() {
	var a map[string]any
	switch p := g.r.Float64(); {
	case p < 0.40:
		a = map[string]any{"type": []string{"todo_reminder", "critical_system_reminder", "plan_mode", "date_change"}[g.r.Intn(4)],
			"content": g.prose(150 + g.r.Intn(400))}
	case p < 0.70:
		a = map[string]any{"type": "hook_success", "hookName": "PostToolUse:" + g.word(), "toolUseID": "toolu_" + g.noise(20),
			"hookEvent": "PostToolUse", "content": g.prose(100 + g.r.Intn(900)), "stdout": "", "stderr": "", "exitCode": 0}
	case p < 0.90:
		k := g.r.Intn(len(g.docs))
		a = map[string]any{"type": "nested_memory", "path": g.o.CWD + "/CLAUDE.md", "content": map[string]any{"path": g.o.CWD + "/CLAUDE.md",
			"type": "Project", "content": g.docs[k]}}
	default:
		var todos []any
		for i := 0; i < 2+g.r.Intn(8); i++ {
			todos = append(todos, map[string]any{"content": g.prose(30 + g.r.Intn(60)), "status": "pending", "activeForm": g.prose(20)})
		}
		a = map[string]any{"type": "todo", "content": todos, "itemCount": len(todos)}
	}
	g.line(map[string]any{"type": "attachment", "attachment": a})
}

// tool adds an assistant tool_use line and its user tool_result line with toolUseResult.
func (g *realGen) tool() {
	id := "toolu_" + g.noise(24)
	n := g.size()
	var name string
	var input map[string]any
	var content any
	var tur any
	switch p := g.r.Float64(); {
	case p < 0.35:
		out := synthLog(g.r, n)
		name, input = "Bash", map[string]any{"command": g.word() + " " + g.word() + " ./...", "description": g.prose(30)}
		content, tur = out, map[string]any{"stdout": out, "stderr": "", "interrupted": false, "isImage": false}
	case p < 0.65:
		k := g.r.Intn(len(g.files))
		body := g.files[k]
		if len(body) > n {
			body = body[:n]
		}
		name, input = "Read", map[string]any{"file_path": g.paths[k]}
		content = g.catN(body)
		tur = map[string]any{"type": "text", "file": map[string]any{"filePath": g.paths[k], "content": body,
			"numLines": strings.Count(body, "\n") + 1, "startLine": 1, "totalLines": strings.Count(g.files[k], "\n") + 1}}
	case p < 0.80:
		k := g.r.Intn(len(g.files))
		old := g.files[k][:min(len(g.files[k]), 80+g.r.Intn(300))]
		nw := synthCode(g.r, 80+g.r.Intn(400))
		name, input = "Edit", map[string]any{"file_path": g.paths[k], "old_string": old, "new_string": nw}
		content = "The file " + g.paths[k] + " has been updated. Here's the result of running `cat -n` on a snippet of the edited file:\n" + g.catN(nw)
		orig := g.files[k]
		if len(orig) > n {
			orig = orig[:n]
		}
		tur = map[string]any{"filePath": g.paths[k], "oldString": old, "newString": nw, "originalFile": orig, "userModified": false,
			"replaceAll": false, "structuredPatch": []any{map[string]any{"oldStart": 1, "oldLines": 3, "newStart": 1, "newLines": 4,
				"lines": strings.Split("-"+old+"\n+"+nw, "\n")}}}
	case p < 0.90:
		var names []string
		for i := 0; i < max(1, n/60); i++ {
			names = append(names, g.paths[g.r.Intn(len(g.paths))])
		}
		out := strings.Join(names, "\n")
		name, input = "Grep", map[string]any{"pattern": g.word(), "path": g.o.CWD}
		content = "Found " + fmt.Sprint(len(names)) + " files\n" + out
		tur = map[string]any{"mode": "files_with_matches", "filenames": names, "numFiles": len(names)}
	case p < 0.94:
		var todos []any
		for i := 0; i < 2+g.r.Intn(6); i++ {
			todos = append(todos, map[string]any{"content": g.prose(40), "status": "in_progress", "activeForm": g.prose(30)})
		}
		name, input = "TodoWrite", map[string]any{"todos": todos}
		content = "Todos have been modified successfully. Ensure that you continue to use the todo list to track your progress."
		tur = map[string]any{"oldTodos": todos[:len(todos)-1], "newTodos": todos}
	case p < 0.97:
		text := g.prose(n)
		name, input = "Task", map[string]any{"description": g.prose(20), "prompt": g.prose(300), "subagent_type": "general-purpose"}
		content = []any{map[string]any{"type": "text", "text": text}}
		tur = map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "totalDurationMs": g.r.Intn(600000),
			"totalTokens": g.r.Intn(90000), "totalToolUseCount": g.r.Intn(40)}
	default:
		// A screenshot: base64 PNG bytes, which do not compress.
		img := g.noise(30000 + g.r.Intn(90000))
		name, input = "Read", map[string]any{"file_path": g.o.CWD + "/shot.png"}
		content = []any{map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": img}}}
		tur = map[string]any{"type": "image", "file": map[string]any{"base64": img, "type": "image/png", "originalSize": len(img) * 3 / 4}}
	}
	g.assistant([]any{map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}})
	g.line(map[string]any{"type": "user", "message": map[string]any{"role": "user",
		"content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": content}}}, "toolUseResult": tur})
}

func (g *realGen) assistant(content []any) {
	g.line(map[string]any{"type": "assistant", "requestId": "req_" + g.noise(24), "message": map[string]any{"id": "msg_" + g.noise(24),
		"type": "message", "role": "assistant", "model": "claude-opus-real", "content": content, "stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": g.r.Intn(9), "cache_creation_input_tokens": g.r.Intn(9000), "cache_read_input_tokens": g.r.Intn(90000),
			"output_tokens": g.r.Intn(900), "service_tier": "standard"}}})
}

// RealisticLines returns the file's lines (without newlines).
func RealisticLines(o RealisticOptions) []string {
	r := rand.New(rand.NewSource(o.Seed))
	g := &realGen{r: r, o: o, clock: o.Start, cwd: o.CWD}
	vr := rand.New(rand.NewSource(424242)) // one vocabulary for every file
	for i := 0; i < 3000; i++ {
		var b strings.Builder
		for j := 0; j < 1+vr.Intn(4); j++ {
			b.WriteString(syllables[vr.Intn(len(syllables))])
		}
		g.vocab = append(g.vocab, b.String())
	}
	for i := 0; i < 10; i++ {
		g.files = append(g.files, synthCode(r, 2000+r.Intn(40000)))
		g.paths = append(g.paths, fmt.Sprintf("%s/internal/%s/%s.go", o.CWD, g.word(), g.word()))
	}
	for i := 0; i < 3; i++ {
		g.docs = append(g.docs, g.prose(2500+r.Intn(3000)))
	}
	multiCWD := r.Float64() < 0.54
	for len(g.out) < o.Lines {
		if multiCWD && g.cwd == o.CWD && len(g.out) > o.Lines/2 {
			g.cwd = o.CWD + "/" + g.word()
		}
		g.promptN++
		g.line(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": g.prose(40 + r.Intn(600))}})
		if g.promptN == 1 || r.Float64() < 0.4 {
			if g.title == "" || r.Float64() < 0.3 {
				g.title = g.prose(20)
			}
			for i := 0; i < 1+r.Intn(6); i++ {
				g.raw(map[string]any{"type": "custom-title", "customTitle": g.title, "sessionId": o.SessionID})
			}
		}
		if r.Float64() < 0.1 {
			g.raw(map[string]any{"type": "ai-title", "aiTitle": g.prose(25), "sessionId": o.SessionID})
		}
		steps := 1 + r.Intn(6)
		for s := 0; s < steps; s++ {
			for r.Float64() < 0.62 {
				g.attachment()
			}
			for k := 0; k < 2+r.Intn(5); k++ {
				g.bookkeeping()
			}
			if r.Float64() < 0.5 {
				g.assistant([]any{map[string]any{"type": "thinking", "thinking": g.prose(200 + r.Intn(2500)), "signature": g.noise(400 + r.Intn(1200))}})
			}
			g.tool()
		}
		if r.Float64() < 0.2 {
			g.line(map[string]any{"type": "system", "subtype": "informational", "content": g.prose(60), "level": "info", "isMeta": false})
		}
		if r.Float64() < 0.001 {
			g.assistant([]any{map[string]any{"type": "fallback", "text": "model fallback"}})
		}
		g.assistant([]any{map[string]any{"type": "text", "text": g.prose(100 + r.Intn(1500))}})
	}
	return g.out
}
