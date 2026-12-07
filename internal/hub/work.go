package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/tools"
)

// Work items and attempts (DESIGN §39): project-scoped records the sessions read and
// update, so the state of the work lives in records and not in chats. The hub stamps
// sessions, models and dates; a session writes only its own attempt's summary.

const (
	workType    = "work"
	attemptType = "attempt"
)

// Attempt states; a session may set the first and the last, a person any.
const (
	attemptOngoing      = "ongoing"
	attemptAdopted      = "adopted"
	attemptDropped      = "dropped"
	attemptInconclusive = "inconclusive"
)

func strList(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}

// workTools is the work operations of one session, under their earlier tool names.
type workTools struct {
	h *Hub
	c toolCtx
}

// workToolSet is the session's work operations: off without records and in a scope
// that does not allow the work types.
func (h *Hub) workToolSet(c toolCtx) *workTools {
	if h.records == nil || c.S == nil || c.S.Concierge {
		return nil
	}
	if c.Scope.Mode == ScopeRestricted && !slices.Contains(c.Scope.RecordTypes, workType) {
		return nil
	}
	return &workTools{h: h, c: c}
}

func (w *workTools) owner() string { return w.c.S.OwnerSub }

func (w *workTools) Run(ctx context.Context, name string, input json.RawMessage) (tools.Result, error) {
	if err := w.access(ctx); err != nil {
		return tools.Result{}, err
	}
	var res tools.Result
	var err error
	switch name {
	case toolname.WorkItems:
		res, err = w.items(input)
	case toolname.WorkItem:
		res, err = w.item(input)
	case toolname.WorkSave:
		res, err = w.save(input)
	case toolname.AttemptUpdate:
		res, err = w.attemptUpdate(input)
	case toolname.SessionStart:
		res, err = w.sessionStart(input)
	case toolname.SessionStatus:
		res, err = w.sessionStatus(input)
	default:
		return tools.Result{}, tools.Error("unknown tool " + name)
	}
	if err != nil {
		var te tools.Error
		var re records.Error
		switch {
		case errors.As(err, &te):
			return tools.Result{}, te
		case errors.As(err, &re), errors.Is(err, records.ErrNotFound):
			return tools.Result{}, tools.Error(err.Error())
		}
		w.h.log.Warn("work tool", "tool", name, "err", err)
		return tools.Result{}, tools.Error("the work records failed")
	}
	return res, nil
}

// access applies the owner's access labels on the work types (DESIGN §33.9).
func (w *workTools) access(ctx context.Context) error {
	if w.h.kb == nil {
		return nil
	}
	v, err := kb.NewAccessView(ctx, w.h.kb.store, w.h.kb.access, w.h.kbReader(w.c))
	if err != nil {
		return err
	}
	for _, t := range []string{workType, attemptType} {
		d, err := v.RecordType(ctx, t)
		if err != nil {
			return err
		}
		if d.Verdict != kb.Allow {
			return tools.Error("the work records are not available to this session")
		}
	}
	return nil
}

// --- helpers on records

type recData = map[string]any

func dataOf(r *records.Record) recData {
	m := recData{}
	_ = json.Unmarshal(r.Data, &m)
	return m
}

func sOf(m recData, k string) string {
	s, _ := m[k].(string)
	return s
}

func iOf(m recData, k string) int64 {
	f, _ := m[k].(float64)
	return int64(f)
}

// workItem is one of the owner's live work records.
func (h *Hub) workItem(owner string, id int64) (*records.Record, error) {
	r, err := h.records.Get(owner, id)
	if err != nil || r.DeletedAt != 0 || r.Type != workType {
		return nil, tools.Error(fmt.Sprintf("not found: no work item %d", id))
	}
	return r, nil
}

// itemAttempts are the attempts on an item, oldest first.
func (h *Hub) itemAttempts(owner string, item *records.Record) ([]*records.Record, error) {
	recs, _, err := h.records.Find(owner, records.Query{Types: []string{attemptType}, Project: item.Project, Asc: true, Limit: 5000})
	if err != nil {
		return nil, err
	}
	out := recs[:0:0]
	for _, r := range recs {
		if iOf(dataOf(r), "item") == item.ID {
			out = append(out, r)
		}
	}
	return out, nil
}

// sessionAttempt is the attempt a session works on, nil when none.
func (h *Hub) sessionAttempt(owner, sessionID string) *records.Record {
	recs, _, err := h.records.Find(owner, records.Query{Types: []string{attemptType}, SourceSessionID: sessionID, Limit: 1})
	if err != nil || len(recs) == 0 {
		return nil
	}
	return recs[0]
}

// today is the owner's local date.
func (h *Hub) today(owner string) string {
	loc, err := records.LoadZone(h.userTZ(owner))
	if err != nil {
		loc = time.UTC
	}
	return time.Now().In(loc).Format("2006-01-02")
}

func (w *workTools) editor() records.Editor {
	return records.Editor{Kind: records.EditorAssistant, SessionID: w.c.S.ID}
}

// --- the tools

func (w *workTools) items(input json.RawMessage) (tools.Result, error) {
	var in struct {
		Project string   `json:"project"`
		Kind    string   `json:"kind"`
		Status  []string `json:"status"`
		Q       string   `json:"q"`
		Limit   int      `json:"limit"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	where := map[string]any{}
	if in.Kind != "" {
		where["kind"] = in.Kind
	}
	if len(in.Status) > 0 {
		var st []any
		for _, x := range in.Status {
			st = append(st, x)
		}
		where["status"] = st
	}
	return w.list(in.Project, where, in.Q, in.Limit)
}

// list is the work items of a project ("" this session's, * every one, "-" those
// without a project), one line each, filtered by field values.
func (w *workTools) list(project string, where map[string]any, q string, limit int) (tools.Result, error) {
	if project == "" {
		project = w.h.store.SessionProject(w.c.S.ID)
	}
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 200)
	query := records.Query{Types: []string{workType}, Project: project, Q: q, Limit: 5000}
	attQ := records.Query{Types: []string{attemptType}, Project: project, Limit: 5000}
	switch project {
	case "*":
		query.Project, attQ.Project = "", ""
	case "-":
		query.Project, attQ.Project = "", ""
		query.NoProject, attQ.NoProject = true, true
	}
	items, _, err := w.h.records.Find(w.owner(), query)
	if err != nil {
		return tools.Result{}, err
	}
	atts, _, err := w.h.records.Find(w.owner(), attQ)
	if err != nil {
		return tools.Result{}, err
	}
	n, ongoing := map[int64]int{}, map[int64]int{}
	for _, a := range atts {
		d := dataOf(a)
		n[iOf(d, "item")]++
		if sOf(d, "status") == attemptOngoing {
			ongoing[iOf(d, "item")]++
		}
	}
	var b strings.Builder
	shown := 0
	for _, r := range items {
		d := dataOf(r)
		if !matchWhere(d, where) {
			continue
		}
		if shown++; shown > limit {
			fmt.Fprintf(&b, "… more; narrow with where or q\n")
			break
		}
		fmt.Fprintf(&b, "record:%d [%s] %s | %s", r.ID, sOf(d, "kind"), sOf(d, "title"), sOf(d, "status"))
		if s := sOf(d, "next_step"); s != "" {
			b.WriteString(" | next: " + s)
		}
		if s := sOf(d, "blocker"); s != "" {
			b.WriteString(" | blocked: " + s)
		}
		if s := sOf(d, "due"); s != "" {
			b.WriteString(" | due " + s)
		}
		if n[r.ID] > 0 {
			fmt.Fprintf(&b, " | attempts %d (%d ongoing)", n[r.ID], ongoing[r.ID])
		}
		if (project == "*" || project == "-") && r.Project != "" {
			b.WriteString(" | project " + r.Project)
		} else if project == "*" {
			b.WriteString(" | inbox")
		}
		b.WriteString(" | updated " + firstNonEmpty(sOf(d, "updated"), r.Date) + "\n")
	}
	if shown == 0 {
		b.WriteString("no work items\n")
	}
	return tools.Result{Text: b.String()}, nil
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

// attemptLine is an attempt's compact summary for the model.
func attemptLine(a *records.Record) map[string]any {
	d := dataOf(a)
	out := map[string]any{"id": a.ID, "started": a.Time().Format("2006-01-02"), "session": sOf(d, "session_id"),
		"kind": sOf(d, "session_kind"), "approach": sOf(d, "approach"), "status": sOf(d, "status")}
	for _, k := range []string{"outcome", "next_step", "summary_by", "machine", "model"} {
		if v := sOf(d, k); v != "" {
			out[k] = v
		}
	}
	if v, ok := d["verified"].([]any); ok && len(v) > 0 {
		out["verified"] = v
	}
	if v, ok := d["inferred"].([]any); ok && len(v) > 0 {
		out["inferred"] = v
	}
	return out
}

func (w *workTools) item(input json.RawMessage) (tools.Result, error) {
	var in struct {
		ID      int64 `json:"id"`
		Attempt int64 `json:"attempt"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	it, err := w.h.workItem(w.owner(), in.ID)
	if err != nil {
		return tools.Result{}, err
	}
	atts, err := w.h.itemAttempts(w.owner(), it)
	if err != nil {
		return tools.Result{}, err
	}
	if in.Attempt != 0 {
		for _, a := range atts {
			if a.ID == in.Attempt {
				b, _ := json.Marshal(map[string]any{"attempt": a.ID, "item": it.ID, "started": a.Time().Format(time.RFC3339), "data": a.Data})
				return tools.Result{Text: string(b)}, nil
			}
		}
		return tools.Result{}, tools.Error(fmt.Sprintf("not found: no attempt %d on item %d", in.Attempt, in.ID))
	}
	lines := make([]map[string]any, 0, len(atts))
	for _, a := range atts {
		lines = append(lines, attemptLine(a))
	}
	b, _ := json.Marshal(map[string]any{"item": map[string]any{"id": it.ID, "project": it.Project, "data": it.Data}, "attempts": lines})
	return tools.Result{Text: string(b)}, nil
}

func (w *workTools) save(input json.RawMessage) (tools.Result, error) {
	var in struct {
		ID      int64           `json:"id"`
		Project string          `json:"project"`
		Data    json.RawMessage `json:"data"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	var project *string
	if in.Project != "" {
		project = &in.Project
	}
	return w.saveItem(in.ID != 0, in.ID, project, in.Data)
}

// saveItem creates a work item or changes one; mado stamps the date. A new item
// takes this session's project unless project says otherwise ("" = the inbox).
func (w *workTools) saveItem(update bool, id int64, project *string, data json.RawMessage) (tools.Result, error) {
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &m); err != nil || m == nil {
		return tools.Result{}, tools.Error("data: expected an object")
	}
	m["updated"], _ = json.Marshal(w.h.today(w.owner()))
	data, _ = json.Marshal(m)
	var r *records.Record
	var err error
	if update {
		if _, err := w.h.workItem(w.owner(), id); err != nil {
			return tools.Result{}, err
		}
		r, err = w.h.records.Update(w.owner(), id, records.Patch{Data: data, Project: project}, w.editor())
	} else {
		p := w.h.store.SessionProject(w.c.S.ID)
		if project != nil {
			p = *project
		}
		r, err = w.h.records.Add(w.owner(), w.h.userTZ(w.owner()), records.NewRecord{Type: workType, Data: data, Project: p,
			SourceKind: records.SourceChat, SourceSessionID: w.c.S.ID}, w.editor())
	}
	if err != nil {
		return tools.Result{}, err
	}
	b, _ := json.Marshal(map[string]any{"id": r.ID, "project": r.Project, "data": r.Data})
	return tools.Result{Text: string(b)}, nil
}

// attemptFields are the summary fields a session may write on its own attempt.
var attemptFields = []string{"approach", "status", "goal", "outcome", "verified", "inferred", "changed", "dead_ends", "next_step", "artifacts"}

func (w *workTools) attemptUpdate(input json.RawMessage) (tools.Result, error) {
	var in map[string]json.RawMessage
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	var item int64
	if raw, ok := in["item"]; ok {
		if err := json.Unmarshal(raw, &item); err != nil {
			return tools.Result{}, tools.Error("item: an integer")
		}
		delete(in, "item")
	}
	if raw, ok := in["status"]; ok {
		var st string
		_ = json.Unmarshal(raw, &st)
		if st != attemptOngoing && st != attemptInconclusive {
			return tools.Result{}, tools.Error("status: ongoing or inconclusive; adopting or dropping is the person's decision")
		}
	}
	patch := map[string]json.RawMessage{}
	for k, v := range in {
		if !slices.Contains(attemptFields, k) {
			return tools.Result{}, tools.Error("unknown field " + k)
		}
		patch[k] = v
	}
	owner, s := w.owner(), w.c.S
	_, model := w.h.sessionModel(s)
	put := func(k string, v any) { patch[k], _ = json.Marshal(v) }
	put("summary_by", "session")
	put("summary_at", time.Now().UTC().Format(time.RFC3339))
	if model != "" {
		put("model", model)
	}
	a := w.h.sessionAttempt(owner, s.ID)
	if a == nil {
		if item == 0 {
			return tools.Result{}, tools.Error("this session has no attempt: give item and approach to open one")
		}
		it, err := w.h.workItem(owner, item)
		if err != nil {
			return tools.Result{}, err
		}
		put("item", it.ID)
		put("session_id", s.ID)
		put("session_kind", sessionKindOf(s))
		if _, ok := patch["status"]; !ok {
			put("status", attemptOngoing)
		}
		data, _ := json.Marshal(patch)
		r, err := w.h.records.Add(owner, w.h.userTZ(owner), records.NewRecord{Type: attemptType, Data: data, Project: it.Project,
			SourceKind: records.SourceChat, SourceSessionID: s.ID}, w.editor())
		if err != nil {
			return tools.Result{}, err
		}
		return tools.Result{Text: attemptResult(r)}, nil
	}
	if item != 0 && item != iOf(dataOf(a), "item") {
		return tools.Result{}, tools.Error(fmt.Sprintf("this session's attempt %d is on item %d", a.ID, iOf(dataOf(a), "item")))
	}
	if st := sOf(dataOf(a), "status"); st == attemptAdopted || st == attemptDropped {
		delete(patch, "status") // the person's decision stays
	}
	data, _ := json.Marshal(patch)
	r, err := w.h.records.Update(owner, a.ID, records.Patch{Data: data}, w.editor())
	if err != nil {
		return tools.Result{}, err
	}
	return tools.Result{Text: attemptResult(r)}, nil
}

func attemptResult(r *records.Record) string {
	b, _ := json.Marshal(map[string]any{"attempt": r.ID, "data": r.Data})
	return string(b)
}

func sessionKindOf(s *Session) string {
	if s.Kind == KindChat || s.Kind == KindClaudeChat {
		return "chat"
	}
	return "code"
}

func (w *workTools) sessionStatus(input json.RawMessage) (tools.Result, error) {
	var in struct {
		Session string `json:"session"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	s, err := w.h.store.Session(in.Session)
	if err != nil || s.OwnerSub != w.owner() {
		return tools.Result{}, tools.Error("not found: no session " + in.Session)
	}
	state := s.State
	if s.IsChat() && w.h.runner != nil && w.h.runner.Running(s.ID) {
		state = "running"
	}
	out := map[string]any{"session": s.ID, "kind": sessionKindOf(s), "title": s.Title, "state": state,
		"last_activity": w.h.store.sessionLastTS(s.ID)}
	if s.MachineName != "" {
		out["machine"] = s.MachineName
	}
	if a := w.h.sessionAttempt(w.owner(), s.ID); a != nil {
		line := attemptLine(a)
		line["item"] = iOf(dataOf(a), "item")
		out["attempt"] = line
	} else {
		out["attempt"] = nil
	}
	b, _ := json.Marshal(out)
	return tools.Result{Text: string(b)}, nil
}

// itoa64 formats an id.
func itoa64(n int64) string { return strconv.FormatInt(n, 10) }
