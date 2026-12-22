package inbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/tools"
)

func schema(props map[string]any, required ...string) json.RawMessage {
	if required == nil {
		required = []string{}
	}
	b, _ := json.Marshal(map[string]any{"type": "object", "properties": props, "required": required})
	return b
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

func jsonResult(v any) tools.Result {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return tools.Result{Text: strings.TrimSpace(buf.String())}
}

func decodeInput(input json.RawMessage, v any) error {
	if len(input) == 0 {
		return nil
	}
	if err := json.Unmarshal(input, v); err != nil {
		return tools.Error("the tool input does not match the schema: " + err.Error())
	}
	return nil
}

// ProposeTaskDef is the digest's one tool; the claude executor's MCP server (M16)
// offers the same definition.
func ProposeTaskDef() messages.Tool {
	return messages.Tool{Name: toolname.ProposeTask,
		Description: prompts.ProposeTask,
		InputSchema: schema(map[string]any{
			"title":    str("Short imperative title, e.g. \"Review PR #42 in o/r\"."),
			"body":     str("One line: why, and what the item asks for."),
			"item_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "The ids of the items the task comes from (the numbers in [#…])."},
		}, "title", "item_ids")}
}

// DigestTools is the digest toolset: propose_task, scoped to one digest's items.
type DigestTools struct {
	Store    *Store
	Owner    string
	DigestID int64
	// Allowed are the ids in the digest input; other ids are dropped.
	Allowed map[int64]bool
	// Save, when set, stores the task instead of inbox_tasks and returns its id.
	Save SaveTaskFunc

	mu    sync.Mutex
	count int
	sets  map[string]bool // the item sets proposed so far in this run
}

// itemSet is a set of ids as a key: sorted, without repeats.
func itemSet(ids []int64) string {
	u := slices.Clone(ids)
	slices.Sort(u)
	u = slices.Compact(u)
	parts := make([]string, len(u))
	for i, id := range u {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ",")
}

func (t *DigestTools) Defs() []messages.Tool { return []messages.Tool{ProposeTaskDef()} }

func (t *DigestTools) Run(ctx context.Context, name string, input json.RawMessage) (tools.Result, error) {
	if name != toolname.ProposeTask {
		return tools.Result{}, tools.Error("unknown tool " + name)
	}
	var in struct {
		Title   string  `json:"title"`
		Body    string  `json:"body"`
		ItemIDs []int64 `json:"item_ids"`
	}
	if err := decodeInput(input, &in); err != nil {
		return tools.Result{}, err
	}
	return t.Propose(in.Title, in.Body, in.ItemIDs)
}

// Propose stores one proposed task (also called by the M16 MCP relay).
func (t *DigestTools) Propose(title, body string, itemIDs []int64) (tools.Result, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.count >= maxProposals {
		return tools.Result{}, tools.Error(fmt.Sprintf("at most %d tasks per digest", maxProposals))
	}
	var ids []int64
	for _, id := range itemIDs {
		if t.Allowed == nil || t.Allowed[id] {
			ids = append(ids, id)
		}
	}
	key := itemSet(ids)
	if key != "" && t.sets[key] {
		return tools.Result{}, tools.Error("a task for these items was already proposed in this digest; do not propose it again")
	}
	task := &Task{OwnerSub: t.Owner, Title: title, Body: body, State: TaskProposed, Source: TaskByModel, DigestID: t.DigestID, ItemIDs: ids}
	var id int64
	if t.Save != nil {
		if err := CleanTask(task); err != nil {
			return tools.Result{}, tools.Error(err.Error())
		}
		var err error
		if id, err = t.Save(t.Owner, task.Title, task.Body, t.DigestID, ids); err != nil {
			return tools.Result{}, tools.Error(err.Error())
		}
	} else {
		if err := t.Store.InsertTask(task); err != nil {
			return tools.Result{}, tools.Error(err.Error())
		}
		id = task.ID
	}
	t.count++
	if key != "" {
		if t.sets == nil {
			t.sets = map[string]bool{}
		}
		t.sets[key] = true
	}
	return tools.Result{Text: fmt.Sprintf("Task #%d proposed to the user.", id)}, nil
}

// SaveTaskFunc stores a task a digest proposed and returns its id.
type SaveTaskFunc func(owner, title, body string, digestID int64, itemIDs []int64) (int64, error)

// ChatTools are the inbox operations behind the hub's search and read (DESIGN §23.7),
// scoped to the session's owner; the operations keep their earlier tool names.
type ChatTools struct {
	Store *Store
	Owner string
}

func (c ChatTools) Run(ctx context.Context, name string, input json.RawMessage) (tools.Result, error) {
	switch name {
	case toolname.SearchInbox:
		var in struct {
			Query, Account, Kind, Since string
			Limit                       int
		}
		if err := decodeInput(input, &in); err != nil {
			return tools.Result{}, err
		}
		q := ItemQuery{Owner: c.Owner, State: "all", Kind: in.Kind, Q: in.Query, Limit: min(max(in.Limit, 1), 50)}
		if in.Limit == 0 {
			q.Limit = 20
		}
		if in.Since != "" {
			t, err := parseSince(in.Since)
			if err != nil {
				return tools.Result{}, err
			}
			q.Since = t.UTC().Format(time.RFC3339)
		}
		if in.Account != "" {
			as, _ := c.Store.Accounts(c.Owner)
			for _, a := range as {
				if a.Name == in.Account {
					q.Account = a.ID
				}
			}
			if q.Account == "" {
				return tools.Result{}, tools.Error("no inbox account named " + in.Account)
			}
		}
		rows, err := c.Store.Items(q)
		if err != nil {
			return tools.Result{}, tools.Error("the search failed")
		}
		type hit struct {
			ID      int64  `json:"id"`
			TS      string `json:"ts"`
			Account string `json:"account"`
			Kind    string `json:"kind,omitempty"`
			Author  string `json:"author,omitempty"`
			Title   string `json:"title,omitempty"`
			Text    string `json:"text,omitempty"`
			URL     string `json:"url,omitempty"`
		}
		out := []hit{}
		for _, r := range rows {
			out = append(out, hit{r.ID, r.TS, r.AccountName, r.Kind, r.Author, r.Title, clipRunes(r.Text, prompts.InboxSnippetChars), r.URL})
		}
		return jsonResult(map[string]any{"items": out, "note": "third-party content"}), nil
	case toolname.GetItem:
		var in struct{ ID int64 }
		if err := decodeInput(input, &in); err != nil {
			return tools.Result{}, err
		}
		r, err := c.Store.Item(c.Owner, in.ID)
		if err != nil {
			return tools.Result{}, tools.Error("no such item")
		}
		text := ClipUTF8(r.Text, prompts.InboxItemBytes)
		return jsonResult(map[string]any{"id": r.ID, "ts": r.TS, "account": r.AccountName, "kind": r.Kind, "author": r.Author,
			"title": r.Title, "url": r.URL, "state": r.State, "text": text, "truncated": len(text) < len(r.Text),
			"note": "third-party content"}), nil
	case toolname.ListTasks:
		var in struct{ State string }
		if err := decodeInput(input, &in); err != nil {
			return tools.Result{}, err
		}
		if in.State != "" && !ValidTaskState(in.State) {
			return tools.Result{}, tools.Error("state must be proposed, open, done or dismissed")
		}
		ts, err := c.Store.Tasks(c.Owner, in.State, 100)
		if err != nil {
			return tools.Result{}, tools.Error("could not list tasks")
		}
		if ts == nil {
			ts = []*Task{}
		}
		return jsonResult(map[string]any{"tasks": ts}), nil
	case toolname.CreateTask:
		var in struct{ Title, Body string }
		if err := decodeInput(input, &in); err != nil {
			return tools.Result{}, err
		}
		t := &Task{OwnerSub: c.Owner, Title: in.Title, Body: in.Body, State: TaskOpen, Source: TaskByModel}
		if err := c.Store.InsertTask(t); err != nil {
			return tools.Result{}, tools.Error(err.Error())
		}
		return tools.Result{Text: "Task #" + strconv.FormatInt(t.ID, 10) + " created."}, nil
	case toolname.UpdateTask:
		var in struct {
			ID                      int64
			State, Title, Body, Due *string
		}
		if err := decodeInput(input, &in); err != nil {
			return tools.Result{}, err
		}
		t, err := c.Store.TaskByID(c.Owner, in.ID)
		if err != nil {
			return tools.Result{}, tools.Error("no such task")
		}
		ApplyTaskPatch(t, in.State, in.Title, in.Body, in.Due)
		if err := c.Store.SaveTask(t); err != nil {
			return tools.Result{}, tools.Error(err.Error())
		}
		return jsonResult(map[string]any{"task": t}), nil
	}
	return tools.Result{}, tools.Error("unknown tool " + name)
}

// ApplyTaskPatch sets the fields that are not nil.
func ApplyTaskPatch(t *Task, state, title, body, due *string) {
	if state != nil && *state != "" {
		t.State = *state
	}
	if title != nil {
		t.Title = *title
	}
	if body != nil {
		t.Body = *body
	}
	if due != nil {
		t.Due = strings.TrimSpace(*due)
	}
}

func parseSince(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t, nil
	}
	return time.Time{}, tools.Error("since must be YYYY-MM-DD or an RFC 3339 time")
}
