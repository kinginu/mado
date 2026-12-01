package transcripts

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"time"
)

// Synthetic transcripts for tests, size measurements and UI smoke runs. They follow
// the shapes this repository knows of (DESIGN §14, §34.2): user and assistant lines
// with a message, tool_use and tool_result blocks, a toolUseResult copy of a tool's
// output, file-history-snapshot and custom-title lines, and the fields the ingestion
// assumes (uuid, parentUuid, timestamp, sessionId, cwd). No real transcript was looked at.

// SynthOptions shape one synthetic conversation.
type SynthOptions struct {
	Seed      int64
	SessionID string
	CWD       string
	Start     time.Time
	Turns     int
	Model     string // default claude-opus-synthetic
	Title     string // "" = no custom-title line
	Files     int    // distinct source files the conversation reads (default 8)
}

var synthWords = strings.Fields(`config handler request response buffer index cache retry token session record
	worker hub stream frame batch offset reader writer parse encode decode value result error status
	client server path file line count limit window state event queue table query store blob hash`)

func synthIdent(r *rand.Rand) string {
	a, b := synthWords[r.Intn(len(synthWords))], synthWords[r.Intn(len(synthWords))]
	return a + strings.ToUpper(b[:1]) + b[1:]
}

// synthCode is plausible Go source of about n bytes (compresses like real code, ~4x).
func synthCode(r *rand.Rand, n int) string {
	var b strings.Builder
	b.WriteString("package " + synthWords[r.Intn(len(synthWords))] + "\n\nimport (\n\t\"errors\"\n\t\"fmt\"\n)\n\n")
	for b.Len() < n {
		fn := synthIdent(r)
		fmt.Fprintf(&b, "// %s %s the %s of a %s.\nfunc %s(%s %s, %s int) (%s, error) {\n", fn,
			synthWords[r.Intn(len(synthWords))]+"s", synthWords[r.Intn(len(synthWords))], synthWords[r.Intn(len(synthWords))],
			fn, synthWords[r.Intn(len(synthWords))], synthIdent(r), synthWords[r.Intn(len(synthWords))], synthIdent(r))
		for i := 0; i < 3+r.Intn(8); i++ {
			switch r.Intn(4) {
			case 0:
				fmt.Fprintf(&b, "\tif %s > %d {\n\t\treturn nil, fmt.Errorf(\"%s: %%w\", errors.New(\"%s %d\"))\n\t}\n",
					synthWords[r.Intn(len(synthWords))], r.Intn(1000), synthIdent(r), synthWords[r.Intn(len(synthWords))], r.Intn(100))
			case 1:
				fmt.Fprintf(&b, "\t%s := %s(%s, %d)\n", synthIdent(r), synthIdent(r), synthWords[r.Intn(len(synthWords))], r.Intn(64))
			case 2:
				fmt.Fprintf(&b, "\tfor i := 0; i < len(%s); i++ {\n\t\t%s[i] = %s(i)\n\t}\n", synthWords[r.Intn(len(synthWords))],
					synthWords[r.Intn(len(synthWords))], synthIdent(r))
			default:
				fmt.Fprintf(&b, "\t// %s %s before the %s\n", synthWords[r.Intn(len(synthWords))], synthWords[r.Intn(len(synthWords))],
					synthWords[r.Intn(len(synthWords))])
			}
		}
		b.WriteString("\treturn nil, nil\n}\n\n")
	}
	return b.String()
}

// synthLog is test or build output of about n bytes.
func synthLog(r *rand.Rand, n int) string {
	var b strings.Builder
	for b.Len() < n {
		switch r.Intn(5) {
		case 0:
			fmt.Fprintf(&b, "--- FAIL: Test%s (%d.%02ds)\n    %s_test.go:%d: got %d, want %d\n", synthIdent(r), r.Intn(9), r.Intn(100),
				synthWords[r.Intn(len(synthWords))], r.Intn(900), r.Intn(50), r.Intn(50))
		default:
			fmt.Fprintf(&b, "=== RUN   Test%s/%s\n--- PASS: Test%s (0.%02ds)\n", synthIdent(r), synthWords[r.Intn(len(synthWords))],
				synthIdent(r), r.Intn(100))
		}
	}
	return b.String()
}

// SynthUUID is a random UUIDv4-shaped id from r.
func SynthUUID(r *rand.Rand) string {
	return fmt.Sprintf("%08x-%04x-4%03x-a%03x-%012x", r.Uint32(), r.Intn(1<<16), r.Intn(1<<12), r.Intn(1<<12), r.Int63n(1<<48))
}

// SyntheticLines builds one conversation's transcript lines (without newlines).
func SyntheticLines(o SynthOptions) []string {
	r := rand.New(rand.NewSource(o.Seed))
	if o.Model == "" {
		o.Model = "claude-opus-synthetic"
	}
	if o.Files <= 0 {
		o.Files = 8
	}
	files := make([]string, o.Files)
	paths := make([]string, o.Files)
	for i := range files {
		files[i] = synthCode(r, 3000+r.Intn(30000))
		paths[i] = fmt.Sprintf("%s/internal/%s/%s.go", o.CWD, synthWords[r.Intn(len(synthWords))], synthWords[r.Intn(len(synthWords))])
	}
	t := o.Start
	parent := ""
	var out []string
	add := func(m map[string]any) {
		t = t.Add(time.Duration(2+r.Intn(40)) * time.Second)
		id := SynthUUID(r)
		m["uuid"], m["timestamp"], m["sessionId"], m["cwd"], m["version"] = id, t.UTC().Format(time.RFC3339Nano), o.SessionID, o.CWD, "2.1.302"
		if parent != "" {
			m["parentUuid"] = parent
		} else {
			m["parentUuid"] = nil
		}
		parent = id
		b, _ := json.Marshal(m)
		out = append(out, string(b))
	}
	out = append(out, fmt.Sprintf(`{"type":"permission-mode","permissionMode":"default","sessionId":%q}`, o.SessionID))
	for turn := 0; turn < o.Turns; turn++ {
		prompt := fmt.Sprintf("Turn %d: please look at the %s handling in %s and fix the %s bug; the %s should not %s twice.",
			turn+1, synthWords[r.Intn(len(synthWords))], synthWords[r.Intn(len(synthWords))], synthWords[r.Intn(len(synthWords))],
			synthWords[r.Intn(len(synthWords))], synthWords[r.Intn(len(synthWords))])
		add(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": prompt}})
		for step := 0; step < 1+r.Intn(4); step++ {
			id := "toolu_" + SynthUUID(r)[:18]
			var name string
			var input map[string]any
			var result string
			var structured map[string]any
			switch r.Intn(3) {
			case 0, 1:
				k := r.Intn(o.Files)
				name, input, result = "Read", map[string]any{"file_path": paths[k]}, files[k]
				structured = map[string]any{"type": "text", "file": map[string]any{"filePath": paths[k], "content": files[k]}}
			default:
				name, input = "Bash", map[string]any{"command": "go test ./internal/...", "description": "Run the tests"}
				result = synthLog(r, 1500+r.Intn(20000))
				structured = map[string]any{"stdout": result, "stderr": "", "interrupted": false}
			}
			add(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "model": o.Model, "id": "msg_" + SynthUUID(r)[:12],
				"content": []any{map[string]any{"type": "text", "text": "Let me check " + synthWords[r.Intn(len(synthWords))] + "."},
					map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}},
				"usage": map[string]any{"input_tokens": 1200 + r.Intn(9000), "output_tokens": 40 + r.Intn(400)}}})
			add(map[string]any{"type": "user", "message": map[string]any{"role": "user",
				"content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": result}}},
				"toolUseResult": structured})
		}
		answer := strings.Repeat("The "+synthWords[r.Intn(len(synthWords))]+" now "+synthWords[r.Intn(len(synthWords))]+"s once. ", 5+r.Intn(30))
		add(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "model": o.Model,
			"content": []any{map[string]any{"type": "text", "text": answer}}}})
		if turn%4 == 0 {
			out = append(out, fmt.Sprintf(`{"type":"file-history-snapshot","messageId":%q,"snapshot":{"trackedFileBackups":{}},"isSnapshotUpdate":false}`, SynthUUID(r)))
		}
	}
	if o.Title != "" {
		out = append(out, fmt.Sprintf(`{"type":"custom-title","customTitle":%q,"sessionId":%q}`, o.Title, o.SessionID))
	}
	return out
}
