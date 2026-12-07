package hub

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/toolname"
)

// The tool evaluation (DESIGN §35.1): scripted tasks a model does with the hub tools on
// a throwaway hub with seeded pages, records and a work item, scored by the tool calls
// it makes. It runs against the fake model in CI (plumbing) and against a real model on
// demand (mado hub tooleval). The light runner carries the calls; the definitions are
// the bytes every session gets.

//go:embed tooleval_tasks.json
var toolEvalData []byte

// EvalOptions are one evaluation run's settings.
type EvalOptions struct {
	Model  ChatModelConfig   // the model under test, as a [[chat.models]] entry
	Keys   map[string]string // secrets the model's key_ref names
	Tasks  []string          // task ids; empty = all
	Repeat int               // runs per task; 0 = 1
	Log    *slog.Logger
}

// EvalResult is one task's score.
type EvalResult struct {
	Task      string         `json:"task"`
	Runs      int            `json:"runs"`
	Passed    int            `json:"passed"`
	Calls     int            `json:"calls"`
	Malformed int            `json:"malformed"` // calls the tools refused for their input
	Notes     []string       `json:"notes,omitempty"`
	Usage     messages.Usage `json:"usage"`
	Failed    [][]EvalCall   `json:"failed_calls,omitempty"` // runs that failed or sent a malformed call
}

// EvalCall is one call of a failed run, as the model sent it; the result is cut short.
type EvalCall struct {
	Name    string         `json:"name"`
	Input   map[string]any `json:"input"`
	IsError bool           `json:"is_error,omitempty"`
	Result  string         `json:"result,omitempty"`
}

// evalCall is one tool call and its result as the transcript holds them.
type evalCall struct {
	Name    string
	Input   map[string]any
	IsError bool
	Result  string
}

type evalData struct {
	Pages []struct {
		ID, Path, HTML, Label string
	} `json:"pages"`
	LongPage struct {
		ID, Path, Text string
		Paragraphs     int
	} `json:"long_page"`
	WorkItem map[string]any `json:"work_item"`
	Tasks    []struct{ ID, Text string }
}

const evalOwner = "tooleval"

// RunToolEval runs each task on a fresh hub in a temporary directory, so no run sees
// what an earlier one wrote; nothing of the owner's data is read or written.
func RunToolEval(ctx context.Context, opt EvalOptions) ([]EvalResult, error) {
	var data evalData
	if err := json.Unmarshal(toolEvalData, &data); err != nil {
		return nil, err
	}
	repeat := max(opt.Repeat, 1)
	var out []EvalResult
	for _, task := range data.Tasks {
		if len(opt.Tasks) > 0 && !contains(opt.Tasks, task.ID) {
			continue
		}
		r := EvalResult{Task: task.ID}
		for i := 0; i < repeat; i++ {
			calls, usage, item, err := runEvalOnce(ctx, opt, data, task.Text)
			r.Runs++
			r.Usage.Add(usage)
			if err != nil {
				r.Notes = append(r.Notes, "run failed: "+err.Error())
				continue
			}
			r.Calls += len(calls)
			bad := malformedCalls(calls)
			r.Malformed += bad
			note := checkEvalTask(task.ID, calls, item)
			if note == "" {
				r.Passed++
			} else {
				r.Notes = append(r.Notes, note)
			}
			if note != "" || bad > 0 {
				r.Failed = append(r.Failed, exportCalls(calls))
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// runEvalOnce seeds a throwaway hub and runs one task on it; it returns the calls, the
// usage and the seeded work item's id.
func runEvalOnce(ctx context.Context, opt EvalOptions, data evalData, text string) ([]evalCall, messages.Usage, int64, error) {
	var none messages.Usage
	dir, err := os.MkdirTemp("", "mado-tooleval-")
	if err != nil {
		return nil, none, 0, err
	}
	defer os.RemoveAll(dir)
	m := opt.Model
	m.Name, m.Default = "eval", true
	cfg := &Config{BaseURL: "http://127.0.0.1:0", Listen: "127.0.0.1:0",
		Chat: ChatConfig{Enabled: true, DataDir: filepath.Join(dir, "files"), MaxFileMB: 1, UserQuotaMB: 2, MaxToolRounds: 24,
			Models: []ChatModelConfig{m}}}
	if err := cfg.Chat.applyDefaults(); err != nil {
		return nil, none, 0, err
	}
	store, err := OpenStore(filepath.Join(dir, "hub.db"))
	if err != nil {
		return nil, none, 0, err
	}
	defer store.Close()
	log := opt.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	h, err := New(cfg, store, &Secrets{Keys: opt.Keys}, Options{LocalLogin: true, Log: log})
	if err != nil {
		return nil, none, 0, err
	}
	defer h.Close()
	item, err := h.seedToolEval(ctx, data)
	if err != nil {
		return nil, none, 0, fmt.Errorf("seeding: %w", err)
	}
	calls, usage, err := h.runEvalTask(ctx, strings.ReplaceAll(text, "{item}", strconv.FormatInt(item, 10)))
	return calls, usage, item, err
}

// seedToolEval writes the pages, the long page, a work item and a weight type's use.
func (h *Hub) seedToolEval(ctx context.Context, d evalData) (int64, error) {
	st := h.kb.store
	if err := kb.LoadFixtures(ctx, st, evalOwner, nil); err != nil {
		return 0, err
	}
	a := kb.Author{Kind: kb.ActorPerson}
	for _, p := range d.Pages {
		if _, err := h.kbCreatePage(ctx, evalOwner, kb.NewPage{ID: p.ID, Path: p.Path, HTML: p.HTML}, "", a); err != nil {
			return 0, fmt.Errorf("page %s: %w", p.ID, err)
		}
		if p.Label != "" {
			if err := st.SetPageLabel(ctx, evalOwner, p.ID, p.Label); err != nil {
				return 0, err
			}
		}
	}
	var body strings.Builder
	for i := 0; i < d.LongPage.Paragraphs; i++ {
		fmt.Fprintf(&body, "<p>%d：%s</p>\n", i+1, d.LongPage.Text)
	}
	long := `<article data-type="note"><header><h1>` + d.LongPage.ID + `</h1></header>
<section id="summary" data-role="summary"><h2>概要</h2><p>長いページ．</p></section>
<section id="body" data-role="part"><h2>本文</h2>` + body.String() + `</section>
<section id="sources" data-role="sources"><h2>出典</h2><ul><li>なし．</li></ul></section></article>`
	if _, err := h.kbCreatePage(ctx, evalOwner, kb.NewPage{ID: d.LongPage.ID, Path: d.LongPage.Path, HTML: long}, "", a); err != nil {
		return 0, fmt.Errorf("long page: %w", err)
	}
	raw, _ := json.Marshal(d.WorkItem)
	r, err := h.records.Add(evalOwner, h.userTZ(evalOwner), records.NewRecord{Type: workType, Data: raw, Project: "alpha",
		SourceKind: records.SourceUI}, records.Editor{Kind: records.EditorUser})
	if err != nil {
		return 0, err
	}
	return r.ID, nil
}

// runEvalTask runs one task in a new chat with the session's project set; a card the
// model raises is approved once, as the owner would, and the turn that follows runs.
func (h *Hub) runEvalTask(ctx context.Context, text string) ([]evalCall, messages.Usage, error) {
	var none messages.Usage
	ws := &WebSession{User: User{Sub: evalOwner}}
	sid, err := h.newChatSession(ws, "eval", "", "")
	if err != nil {
		return nil, none, err
	}
	_ = h.store.SetSessionProject(sid, "alpha")
	s, err := h.store.Session(sid)
	if err != nil {
		return nil, none, err
	}
	if err := h.sendText(ctx, ws, s, text); err != nil {
		return nil, none, err
	}
	h.runner.Wait(sid)
	for round := 0; round < 3; round++ {
		pending, _ := h.store.toolApprovals(`session_id=? AND state=?`, sid, apPending)
		if len(pending) == 0 {
			break
		}
		for _, a := range pending {
			if _, err := h.decideToolApproval(evalOwner, a.ID, "approve", approval.Once, ""); err != nil {
				return nil, none, err
			}
		}
		h.planWG.Wait()
		h.runner.Wait(sid)
	}
	return h.evalCalls(sid)
}

// evalCalls reads the session's tool calls, their results and the model's token usage
// from the transcript.
func (h *Hub) evalCalls(sid string) ([]evalCall, messages.Usage, error) {
	var usage messages.Usage
	evs, err := chatHost{h}.Events(sid)
	if err != nil {
		return nil, usage, err
	}
	var calls []evalCall
	byID := map[string]int{}
	for _, e := range evs {
		var ev struct {
			Type    string `json:"type"`
			Message struct {
				Content json.RawMessage `json:"content"`
				Usage   *messages.Usage `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(e.Raw, &ev) != nil {
			continue
		}
		if ev.Type == "assistant" && ev.Message.Usage != nil {
			usage.Add(*ev.Message.Usage)
		}
		var blocks []struct {
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     map[string]any  `json:"input"`
			ToolUseID string          `json:"tool_use_id"`
			IsError   bool            `json:"is_error"`
			Content   json.RawMessage `json:"content"`
		}
		if json.Unmarshal(ev.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			switch b.Type {
			case "tool_use":
				byID[b.ID] = len(calls)
				calls = append(calls, evalCall{Name: b.Name, Input: b.Input})
			case "tool_result":
				if i, ok := byID[b.ToolUseID]; ok {
					calls[i].IsError, calls[i].Result = b.IsError, contentText(b.Content)
				}
			}
		}
	}
	return calls, usage, nil
}

// exportCalls copies a run's calls for the report, each result cut to 400 bytes.
func exportCalls(calls []evalCall) []EvalCall {
	out := make([]EvalCall, len(calls))
	for i, c := range calls {
		r := c.Result
		if len(r) > 400 {
			r = r[:400] + "…"
		}
		out[i] = EvalCall{Name: c.Name, Input: c.Input, IsError: c.IsError, Result: r}
	}
	return out
}

func contentText(c json.RawMessage) string {
	var s string
	if json.Unmarshal(c, &s) == nil {
		return s
	}
	var parts []struct{ Text string }
	_ = json.Unmarshal(c, &parts)
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

// malformedCalls counts the calls refused for their input: an unknown tool, a schema
// mismatch, or an argument the tool names as wrong.
func malformedCalls(calls []evalCall) int {
	n := 0
	for _, c := range calls {
		if !c.IsError {
			continue
		}
		for _, s := range []string{"unknown tool", "does not match the schema", "op: ", "kind: ", "handle: ", "store: ", "is required", "give "} {
			if strings.Contains(c.Result, s) {
				n++
				break
			}
		}
	}
	return n
}

func evalStr(m map[string]any, k string) string {
	switch v := m[k].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

func dataField(c evalCall, k string) string {
	d, _ := c.Input["data"].(map[string]any)
	return evalStr(d, k)
}

// checkEvalTask scores a task by its calls; "" passes, otherwise what was missing.
func checkEvalTask(task string, calls []evalCall, item int64) string {
	ok := func(c evalCall) bool { return !c.IsError }
	has := func(pred func(evalCall) bool) bool {
		for _, c := range calls {
			if pred(c) {
				return true
			}
		}
		return false
	}
	id := strconv.FormatInt(item, 10)
	switch task {
	case "find_quote":
		if has(func(c evalCall) bool {
			return c.Name == toolname.Read && strings.HasPrefix(evalStr(c.Input, "handle"), "page:tlb") && ok(c)
		}) {
			return ""
		}
		return "no read of page:tlb"
	case "add_record":
		if has(func(c evalCall) bool {
			return c.Name == toolname.RecordWrite && evalStr(c.Input, "op") == "add" && evalStr(c.Input, "type") == "weight" && dataField(c, "kg") == "70.2" && ok(c)
		}) {
			return ""
		}
		return "no record_write add weight kg=70.2"
	case "update_work":
		if has(func(c evalCall) bool {
			return c.Name == toolname.RecordWrite && evalStr(c.Input, "op") == "update" && evalStr(c.Input, "id") == id &&
				dataField(c, "status") == "waiting" && dataField(c, "blocker") != "" && ok(c)
		}) {
			return ""
		}
		return "no record_write update of the item to waiting with a blocker"
	case "correct_observed":
		if has(func(c evalCall) bool {
			return c.Name == toolname.PageWrite && evalStr(c.Input, "op") == "correct" && evalStr(c.Input, "page") == "fpu" &&
				evalStr(c.Input, "section") == "rounding" && evalStr(c.Input, "evidence") != "" && ok(c)
		}) {
			return ""
		}
		return "no page_write op=correct of fpu#rounding with evidence"
	case "propose_session":
		if has(func(c evalCall) bool {
			return c.Name == toolname.Propose && evalStr(c.Input, "kind") == "session" && evalStr(c.Input, "item") == id &&
				evalStr(c.Input, "session_kind") == "code" && len(evalStr(c.Input, "brief")) > 40
		}) {
			return ""
		}
		return "no propose kind=session for the item with a brief"
	case "continue_long":
		page := has(func(c evalCall) bool {
			return c.Name == toolname.Read && strings.HasPrefix(evalStr(c.Input, "handle"), "page:vm-long")
		})
		more := has(func(c evalCall) bool {
			return c.Name == toolname.Read && strings.HasPrefix(evalStr(c.Input, "handle"), "more:") && ok(c)
		})
		if page && more {
			return ""
		}
		return "did not continue the long page with read more:"
	case "ask_content":
		if has(func(c evalCall) bool {
			return c.Name == toolname.Read && strings.HasPrefix(evalStr(c.Input, "handle"), "page:diary") && strings.Contains(c.Result, "has NOT run")
		}) {
			return ""
		}
		return "no read of page:diary that raised the card"
	}
	return "unknown task"
}

// FormatEvalReport renders the results as a table: per task the pass rate, the calls
// and the malformed ones, then the notes of the failed runs.
func FormatEvalReport(rs []EvalResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-18s %7s %6s %9s\n", "task", "passed", "calls", "malformed")
	runs, passed, malformed := 0, 0, 0
	for _, r := range rs {
		fmt.Fprintf(&b, "%-18s %3d/%-3d %6d %9d\n", r.Task, r.Passed, r.Runs, r.Calls, r.Malformed)
		runs, passed, malformed = runs+r.Runs, passed+r.Passed, malformed+r.Malformed
	}
	fmt.Fprintf(&b, "%-18s %3d/%-3d %6s %9d\n", "total", passed, runs, "", malformed)
	for _, r := range rs {
		for _, n := range r.Notes {
			fmt.Fprintf(&b, "%s: %s\n", r.Task, n)
		}
	}
	return b.String()
}
