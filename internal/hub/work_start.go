package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/tools"
)

// propose kind=session (DESIGN §39.4): a chat or code session asks the owner to start
// another session on a work item. It always raises a card: no grant, rule or auto mode covers it,
// because the request carries no grant key and the gate is the only way it runs.

// maxBrief is what an approval card can show in full.
const maxBrief = 4000

// startReq is the request's continuation: everything the start needs.
type startReq struct {
	Kind      string `json:"kind"` // chat | code
	Item      int64  `json:"item"`
	ItemTitle string `json:"item_title"`
	Project   string `json:"project"`
	Approach  string `json:"approach"`
	Brief     string `json:"brief"`
	Machine   string `json:"machine,omitempty"`
	CWD       string `json:"cwd,omitempty"`
	Backend   string `json:"backend,omitempty"` // chats: claude | light
	Profile   string `json:"profile,omitempty"`
	Model     string `json:"model,omitempty"`
	Caller    string `json:"caller,omitempty"` // the session that asked; "" from the UI
	// Folder is the session's home; "" leaves it to the item's project (event jobs set it).
	Folder string `json:"folder,omitempty"`
}

// normalize checks the request and fills the project's defaults (DESIGN §37.3).
func (h *Hub) normalizeStart(owner string, q *startReq) error {
	q.Approach, q.Brief = strings.TrimSpace(q.Approach), strings.TrimSpace(q.Brief)
	q.Machine, q.CWD = strings.TrimSpace(q.Machine), strings.TrimSpace(q.CWD)
	if q.Kind != "chat" && q.Kind != "code" {
		return userError(`kind: "chat" or "code"`)
	}
	q.Folder = strings.Trim(strings.TrimSpace(q.Folder), "/")
	if err := checkHome(q.Folder); err != nil {
		return err
	}
	if q.Approach == "" || utf8.RuneCountInString(q.Approach) > 200 {
		return userError("approach: 1 to 200 characters")
	}
	if q.Brief == "" || len(q.Brief) > maxBrief || !utf8.ValidString(q.Brief) {
		return userError(fmt.Sprintf("brief: 1 to %d bytes, so the owner sees it whole on the card", maxBrief))
	}
	it, err := h.workItem(owner, q.Item)
	if err != nil {
		return userError(err.Error())
	}
	q.Project, q.ItemTitle = it.Project, sOf(dataOf(it), "title")
	ps := h.store.ProjectSettings(owner, it.Project)
	if q.Kind == "code" {
		q.Machine, q.CWD = firstNonEmpty(q.Machine, ps.Machine), firstNonEmpty(q.CWD, ps.CWD)
		if q.Machine == "" || q.CWD == "" {
			return userError("a code session needs machine and cwd; the project has no defaults for them")
		}
		q.Profile = firstNonEmpty(q.Profile, "subscription")
		q.Backend = ""
		return nil
	}
	q.Machine, q.CWD = "", ""
	q.Backend = firstNonEmpty(q.Backend, ps.ChatBackend)
	if q.Backend == "" {
		q.Backend = BackendLight
		if info := h.claudeChatInfo(); info["available"] == true {
			q.Backend = BackendClaude
		}
	}
	q.Profile, q.Model = firstNonEmpty(q.Profile, ps.ChatProfile), firstNonEmpty(q.Model, ps.ChatModel)
	return nil
}

func (q *startReq) request() *approval.Request {
	cont, _ := json.Marshal(q)
	title := "Start a " + q.Kind + " session: " + q.Approach
	if utf8.RuneCountInString(title) > 120 {
		title = string([]rune(title)[:119]) + "…"
	}
	fields := []approval.Field{{Key: "Work item", Value: fmt.Sprintf("#%d %s", q.Item, q.ItemTitle)}, {Key: "Approach", Value: q.Approach}}
	if q.Kind == "code" {
		fields = append(fields, approval.Field{Key: "Machine", Value: q.Machine}, approval.Field{Key: "Directory", Value: q.CWD})
	} else {
		fields = append(fields, approval.Field{Key: "Backend", Value: q.Backend})
	}
	if q.Profile != "" {
		fields = append(fields, approval.Field{Key: "Profile", Value: q.Profile})
	}
	if q.Model != "" {
		fields = append(fields, approval.Field{Key: "Model", Value: q.Model})
	}
	return &approval.Request{Title: title, Detail: approval.Detail{Fields: fields, Text: q.Brief}, Risk: approval.Other,
		TTL: 24 * time.Hour, Timeout: 5 * time.Minute, Continuation: cont, NoteKind: "approval"}
}

// startsToday counts the session start requests a session made today (in the owner's
// zone) that were not turned down: propose kind=session, and session_start before it.
func (h *Hub) startsToday(owner, sessionID string) int {
	loc, err := records.LoadZone(h.userTZ(owner))
	if err != nil {
		loc = time.UTC
	}
	now := time.Now().In(loc)
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	var n int
	_ = h.store.db.QueryRow(`SELECT COUNT(*) FROM tool_approvals WHERE session_id=? AND created_at>=? AND state NOT IN (?,?)
		AND (tool=? OR (tool=? AND json_extract(req, '$.continuation.kind')=?))`,
		sessionID, day.UnixMilli(), apRejected, apExpired, toolname.SessionStart, toolname.Propose, proposeSession).Scan(&n)
	return n
}

func (w *workTools) sessionStart(input json.RawMessage) (tools.Result, error) {
	var q startReq
	var in struct {
		Kind     string `json:"kind"`
		Item     int64  `json:"item"`
		Approach string `json:"approach"`
		Brief    string `json:"brief"`
		Machine  string `json:"machine"`
		CWD      string `json:"cwd"`
		Profile  string `json:"profile"`
		Model    string `json:"model"`
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	q = startReq{Kind: in.Kind, Item: in.Item, Approach: in.Approach, Brief: in.Brief, Machine: in.Machine, CWD: in.CWD,
		Profile: in.Profile, Model: in.Model, Caller: w.c.S.ID}
	owner := w.owner()
	if max := w.h.cfg.Work.startsPerDay(); w.h.startsToday(owner, w.c.S.ID) >= max {
		return tools.Result{}, tools.Error(fmt.Sprintf(prompts.SessionStartCap, max))
	}
	if err := w.h.normalizeStart(owner, &q); err != nil {
		return tools.Result{}, tools.Error(userMessage(err, "invalid request"))
	}
	return tools.Result{Approval: q.request()}, nil
}

// --- the handler

type sessionStartHandler struct{ h *Hub }

func (sh sessionStartHandler) Resume(ctx context.Context, c approval.Call) (approval.Outcome, error) {
	var q startReq
	if err := json.Unmarshal(c.Continuation, &q); err != nil {
		return approval.Outcome{}, tools.Error("bad continuation")
	}
	sid, aid, err := sh.h.startWorkSession(ctx, c.Owner, q)
	if err != nil {
		return approval.Outcome{}, err
	}
	text := "session_id: " + sid + "\nattempt_id: " + strconv.FormatInt(aid, 10)
	return approval.Outcome{Text: text, Note: fmt.Sprintf(prompts.SessionStartApproved, q.Item, text)}, nil
}

// Edit replaces the request's fields with the owner's edit before an approval.
func (sh sessionStartHandler) Edit(owner string, cont, edit json.RawMessage) (*approval.Request, error) {
	var q startReq
	if err := json.Unmarshal(cont, &q); err != nil {
		return nil, userError("bad request")
	}
	var e struct {
		Kind, Approach, Brief, Machine, CWD, Profile, Model *string
	}
	if err := json.Unmarshal(edit, &e); err != nil {
		return nil, userError("edit: an object")
	}
	for _, p := range []struct {
		from *string
		to   *string
	}{{e.Kind, &q.Kind}, {e.Approach, &q.Approach}, {e.Brief, &q.Brief}, {e.Machine, &q.Machine}, {e.CWD, &q.CWD},
		{e.Profile, &q.Profile}, {e.Model, &q.Model}} {
		if p.from != nil {
			*p.to = *p.from
		}
	}
	if err := sh.h.normalizeStart(owner, &q); err != nil {
		return nil, err
	}
	return q.request(), nil
}

// startWorkSession creates the session, its attempt and the first message. The caller
// learns only the two ids.
func (h *Hub) startWorkSession(ctx context.Context, owner string, q startReq) (string, int64, error) {
	if err := h.normalizeStart(owner, &q); err != nil {
		return "", 0, err
	}
	ws := &WebSession{User: User{Sub: owner}}
	title := q.Approach // the item shows beside the title (the view's item), not in it
	if utf8.RuneCountInString(title) > 120 {
		title = string([]rune(title)[:120])
	}
	var id string
	var err error
	switch {
	case q.Kind == "code":
		id, err = h.startPlanSession(ctx, ws, PlanSession{Machine: q.Machine, CWD: q.CWD, Profile: q.Profile, MainModel: q.Model, Title: title})
	case q.Backend == BackendClaude:
		id, err = h.newClaudeChat(ctx, ws, claudeChatReq{Profile: q.Profile, Model: q.Model, Title: title, Scope: Scope{Mode: ScopeNormal}})
	default:
		id, err = h.newChatSession(ws, q.Model, "", title)
	}
	if err != nil {
		return id, 0, err
	}
	place := func() error { return h.startProject(ctx, owner, id, q.Project, nil) }
	if q.Folder != "" { // the folder decides the project: the item's, another one, or none
		place = func() error { return h.startHome(ctx, owner, id, q.Folder, nil) }
	}
	if err := place(); err != nil {
		h.log.Warn("work session project", "session", id, "err", err)
	}
	s, err := h.store.Session(id)
	if err != nil {
		return id, 0, err
	}
	_, model := h.sessionModel(s)
	data, _ := json.Marshal(map[string]any{"item": q.Item, "session_id": id, "session_kind": q.Kind, "approach": q.Approach,
		"status": attemptOngoing, "brief": q.Brief, "machine": q.Machine, "cwd": q.CWD, "model": model, "started_by": q.Caller})
	a, err := h.records.Add(owner, h.userTZ(owner), records.NewRecord{Type: attemptType, Data: data, Project: q.Project,
		SourceKind: records.SourceJob, SourceSessionID: id}, records.Editor{Kind: records.EditorJob, SessionID: q.Caller})
	if err != nil {
		return id, 0, err
	}
	refs, _ := h.store.SessionContext(id)
	refs = append(refs, ContextRef{Kind: "attempt", ID: fmt.Sprintf("%d/%d", a.ID, q.Item), Title: q.ItemTitle})
	_ = h.store.SetSessionContext(id, refs)
	h.store.Audit(owner, "work_session_start", fmt.Sprintf("%s item=%d attempt=%d caller=%s", id, q.Item, a.ID, q.Caller))
	if err := h.sendText(ctx, ws, s, q.Brief); err != nil {
		return id, a.ID, userError("the session started but the brief could not be sent: " + userMessage(err, err.Error()))
	}
	return id, a.ID, nil
}
