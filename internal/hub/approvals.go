package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/render"
	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/tools"
)

// Approvals for chat tools (DESIGN §31): stored requests, the owner's decision, the
// handler run out of band, grants, expiry and restart recovery.

const approvalSchema = `
CREATE TABLE IF NOT EXISTS tool_approvals(id TEXT PRIMARY KEY, session_id TEXT NOT NULL, owner_sub TEXT NOT NULL, tool TEXT NOT NULL,
  ref TEXT NOT NULL DEFAULT '', replace_key TEXT NOT NULL DEFAULT '', req TEXT NOT NULL, state TEXT NOT NULL,
  scope TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL DEFAULT '', outcome TEXT NOT NULL DEFAULT '', decided_by TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL DEFAULT 0, decided_at INTEGER NOT NULL DEFAULT 0, finished_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS tool_approvals_owner ON tool_approvals(owner_sub, state);
CREATE INDEX IF NOT EXISTS tool_approvals_session ON tool_approvals(session_id);
CREATE INDEX IF NOT EXISTS tool_approvals_ref ON tool_approvals(tool, ref);
CREATE TABLE IF NOT EXISTS tool_grants(id TEXT PRIMARY KEY, session_id TEXT NOT NULL, owner_sub TEXT NOT NULL, tool TEXT NOT NULL,
  grant_key TEXT NOT NULL, risk TEXT NOT NULL, scope TEXT NOT NULL, title TEXT NOT NULL, approval_id TEXT NOT NULL,
  created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL DEFAULT 0, revoked_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS tool_grants_session ON tool_grants(session_id, tool);
CREATE TABLE IF NOT EXISTS push_subscriptions(id TEXT PRIMARY KEY, owner_sub TEXT NOT NULL, endpoint TEXT NOT NULL UNIQUE,
  p256dh TEXT NOT NULL, auth TEXT NOT NULL, device TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL,
  last_success_at INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '', last_error_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS push_subscriptions_owner ON push_subscriptions(owner_sub);
CREATE TABLE IF NOT EXISTS push_vapid(id INTEGER PRIMARY KEY CHECK (id = 1), private_pem TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS demo_lines(id INTEGER PRIMARY KEY, session_id TEXT NOT NULL, owner_sub TEXT NOT NULL, text TEXT NOT NULL,
  created_at INTEGER NOT NULL);
`

// Request states.
const (
	apPending  = "pending"
	apRunning  = "running" // approved, the handler runs
	apDone     = "done"
	apFailed   = "failed"
	apRejected = "rejected"
	apExpired  = "expired"
)

// approvalDoc is the stored request.
type approvalDoc struct {
	Title        string           `json:"title"`
	ModelTitle   string           `json:"model_title,omitempty"`
	Detail       approval.Detail  `json:"detail"`
	Risk         approval.Risk    `json:"risk"`
	Scopes       []approval.Scope `json:"scopes"` // Once first
	TimedForS    int64            `json:"timed_for_s"`
	GrantKey     string           `json:"grant_key,omitempty"`
	TimeoutMS    int64            `json:"timeout_ms"`
	Inline       bool             `json:"inline,omitempty"`
	NoteKind     string           `json:"note_kind"`
	Continuation json.RawMessage  `json:"continuation,omitempty"`
}

type toolApproval struct {
	ID, SessionID, Owner, Tool, Ref, ReplaceKey string
	Doc                                         approvalDoc
	State, Scope, Reason, Outcome, DecidedBy    string
	CreatedAt, ExpiresAt, DecidedAt, FinishedAt int64 // Unix ms; 0 = never
}

func (a *toolApproval) call() approval.Call {
	return approval.Call{ID: a.ID, SessionID: a.SessionID, Owner: a.Owner, Tool: a.Tool, Title: a.Doc.Title, Ref: a.Ref,
		Scope: approval.Scope(a.Scope), Continuation: a.Doc.Continuation, ModelTitle: a.modelTitle(),
		ByGrant: strings.HasPrefix(a.DecidedBy, "grant:")}
}

// modelTitle is the card's title as mado's notes to the model name it.
func (a *toolApproval) modelTitle() string {
	if a.Doc.ModelTitle != "" {
		return a.Doc.ModelTitle
	}
	return a.Doc.Title
}

const toolApprovalCols = `id, session_id, owner_sub, tool, ref, replace_key, req, state, scope, reason, outcome, decided_by,
	created_at, expires_at, decided_at, finished_at`

func scanToolApproval(sc interface{ Scan(...any) error }) (*toolApproval, error) {
	var a toolApproval
	var doc string
	if err := sc.Scan(&a.ID, &a.SessionID, &a.Owner, &a.Tool, &a.Ref, &a.ReplaceKey, &doc, &a.State, &a.Scope, &a.Reason,
		&a.Outcome, &a.DecidedBy, &a.CreatedAt, &a.ExpiresAt, &a.DecidedAt, &a.FinishedAt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(doc), &a.Doc); err != nil {
		return nil, err
	}
	return &a, nil
}

func (s *Store) InsertToolApproval(a *toolApproval) error {
	doc, _ := json.Marshal(a.Doc)
	_, err := s.db.Exec(`INSERT INTO tool_approvals(`+toolApprovalCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.ID, a.SessionID, a.Owner, a.Tool, a.Ref, a.ReplaceKey, string(doc), a.State, a.Scope, a.Reason, a.Outcome, a.DecidedBy,
		a.CreatedAt, a.ExpiresAt, a.DecidedAt, a.FinishedAt)
	return err
}

func (s *Store) ToolApproval(id string) (*toolApproval, error) {
	return scanToolApproval(s.db.QueryRow(`SELECT `+toolApprovalCols+` FROM tool_approvals WHERE id=?`, id))
}

// ToolApprovalByRef finds the request a tool with a card of its own made.
func (s *Store) ToolApprovalByRef(tool, ref string) (*toolApproval, error) {
	return scanToolApproval(s.db.QueryRow(`SELECT `+toolApprovalCols+` FROM tool_approvals WHERE tool=? AND ref=? ORDER BY created_at DESC LIMIT 1`, tool, ref))
}

func (s *Store) toolApprovals(q string, args ...any) ([]*toolApproval, error) {
	rows, err := s.db.Query(`SELECT `+toolApprovalCols+` FROM tool_approvals WHERE `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*toolApproval
	for rows.Next() {
		a, err := scanToolApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// claimToolApproval moves a pending, unexpired request to state; false when it is not
// (any more), so a request is decided at most once.
func (s *Store) claimToolApproval(id, owner, state, scope, reason, by string, now int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE tool_approvals SET state=?, scope=?, reason=?, decided_by=?, decided_at=?
		WHERE id=? AND owner_sub=? AND state=? AND (expires_at=0 OR expires_at>?)`, state, scope, reason, by, now, id, owner, apPending, now)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// closePendingApproval ends a pending request without the expiry check (the sweep
// and replacement).
func (s *Store) closePendingApproval(id, state, reason, by string, now int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE tool_approvals SET state=?, reason=?, decided_by=?, decided_at=? WHERE id=? AND state=?`,
		state, reason, by, now, id, apPending)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// finishToolApproval ends a request in a final state with its outcome.
func (s *Store) finishToolApproval(id, from, state, outcome string, now int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE tool_approvals SET state=?, outcome=?, finished_at=? WHERE id=? AND state=?`, state, outcome, now, id, from)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// --- grants

type toolGrant struct {
	ID, SessionID, Owner, Tool, GrantKey, Risk, Scope, Title, ApprovalID string
	CreatedAt, ExpiresAt, RevokedAt                                      int64
}

const grantCols = `id, session_id, owner_sub, tool, grant_key, risk, scope, title, approval_id, created_at, expires_at, revoked_at`

func (s *Store) grants(q string, args ...any) ([]*toolGrant, error) {
	rows, err := s.db.Query(`SELECT `+grantCols+` FROM tool_grants WHERE `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*toolGrant
	for rows.Next() {
		var g toolGrant
		if err := rows.Scan(&g.ID, &g.SessionID, &g.Owner, &g.Tool, &g.GrantKey, &g.Risk, &g.Scope, &g.Title, &g.ApprovalID,
			&g.CreatedAt, &g.ExpiresAt, &g.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, &g)
	}
	return out, rows.Err()
}

func (s *Store) InsertGrant(g *toolGrant) error {
	_, err := s.db.Exec(`INSERT INTO tool_grants(`+grantCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, g.ID, g.SessionID, g.Owner, g.Tool,
		g.GrantKey, g.Risk, g.Scope, g.Title, g.ApprovalID, g.CreatedAt, g.ExpiresAt, g.RevokedAt)
	return err
}

// MatchGrant is the newest live grant of the session for exactly this tool, key and risk.
func (s *Store) MatchGrant(sessionID, tool, key, risk string, now int64) *toolGrant {
	gs, err := s.grants(`session_id=? AND tool=? AND grant_key=? AND risk=? AND revoked_at=0 AND (expires_at=0 OR expires_at>?)
		ORDER BY created_at DESC LIMIT 1`, sessionID, tool, key, risk, now)
	if err != nil || len(gs) == 0 {
		return nil
	}
	return gs[0]
}

// LiveGrants are the session's grants that still apply, newest first.
func (s *Store) LiveGrants(sessionID string, now int64) []*toolGrant {
	gs, _ := s.grants(`session_id=? AND revoked_at=0 AND (expires_at=0 OR expires_at>?) ORDER BY created_at DESC`, sessionID, now)
	return gs
}

// RevokeGrant ends a live grant of the session; false when there is none.
func (s *Store) RevokeGrant(sessionID, id string, now int64) bool {
	res, err := s.db.Exec(`UPDATE tool_grants SET revoked_at=? WHERE id=? AND session_id=? AND revoked_at=0`, now, id, sessionID)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

// --- the hub side

// approvalState holds the registered handlers (tool name -> handler).
type approvalState struct {
	apMu       sync.RWMutex
	apHandlers map[string]approval.Handler
}

// registerApproval makes a tool's approved calls runnable; a tool without a handler
// cannot ask for approval.
func (h *Hub) registerApproval(tool string, hd approval.Handler) {
	h.apMu.Lock()
	defer h.apMu.Unlock()
	if h.apHandlers == nil {
		h.apHandlers = map[string]approval.Handler{}
	}
	h.apHandlers[tool] = hd
}

func (h *Hub) approvalHandler(tool string) approval.Handler {
	h.apMu.RLock()
	defer h.apMu.RUnlock()
	return h.apHandlers[tool]
}

var (
	errApprovalNotFound = userError("no such approval request")
	errApprovalDecided  = errors.New("this request was already decided")
)

func nowMS() int64 { return time.Now().UnixMilli() }

// approvalStoppedReason closes a card a stopped turn made.
const approvalStoppedReason = "the owner stopped the turn"

// setupApprovals fails the requests a stopped hub left running, adopts record type
// proposals made before M28 and starts the expiry sweep.
func (h *Hub) setupApprovals() error {
	if _, err := h.store.db.Exec(approvalSchema); err != nil {
		return err
	}
	h.registerApproval(toolname.DemoApproval, demoHandler{h})
	h.registerApproval(toolname.ProposeRecordType, recordTypeHandler{h})
	h.registerApproval(toolname.SessionStart, sessionStartHandler{h}) // requests stored before propose
	h.registerApproval(toolname.Propose, proposeHandler{h})
	if err := h.store.migrateGrantKeys(); err != nil {
		return err
	}
	running, err := h.store.toolApprovals(`state=?`, apRunning)
	if err != nil {
		return err
	}
	for _, a := range running {
		if ok, _ := h.store.finishToolApproval(a.ID, apRunning, apFailed, "the hub stopped while this ran; whether it took effect is unknown", nowMS()); ok {
			h.store.Audit(a.Owner, "approval_fail", approvalAudit(a))
			h.appendNoteAs(a.SessionID, fmt.Sprintf(prompts.ApprovalInterrupted, a.ID, a.modelTitle()), a.Doc.NoteKind)
		}
	}
	h.adoptProposals()
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			h.expireToolApprovals(time.Now())
			select {
			case <-h.planCtx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return nil
}

// approvalAudit is "[session] id tool risk [scope]"; event job cards have no session.
func approvalAudit(a *toolApproval) string {
	s := a.ID + " " + a.Tool + " " + string(a.Doc.Risk)
	if a.SessionID != "" {
		s = a.SessionID + " " + s
	}
	if a.Scope != "" {
		s += " " + a.Scope
	}
	return s
}

// approvalGate wraps a turn's tools: a result asking for approval is turned into a
// stored request (or run at once under a matching grant).
type approvalGate struct {
	h                *Hub
	sessionID, owner string
	inner            chat.ToolSet
}

func (g approvalGate) Defs() []messages.Tool { return g.inner.Defs() }

func (g approvalGate) MaxToolRounds() int {
	if rl, ok := g.inner.(chat.RoundLimiter); ok {
		return rl.MaxToolRounds()
	}
	return 0
}

func (g approvalGate) Run(ctx context.Context, name string, input json.RawMessage) (tools.Result, error) {
	res, err := g.inner.Run(ctx, name, input)
	if err != nil || res.Approval == nil {
		return res, err
	}
	return g.h.requestApproval(ctx, g.sessionID, g.owner, name, res)
}

// requestApproval stores the request of a tool result and returns what the model
// gets: under a matching grant the handler's result, otherwise "waiting".
func (h *Hub) requestApproval(ctx context.Context, sessionID, owner, tool string, res tools.Result) (tools.Result, error) {
	req := *res.Approval
	if err := req.Normalize(); err != nil {
		return tools.Result{}, tools.Error("invalid approval request: " + err.Error())
	}
	hd := h.approvalHandler(tool)
	if hd == nil {
		return tools.Result{}, tools.Error("this tool cannot ask for approval here")
	}
	now := nowMS()
	a := &toolApproval{ID: proto.NewID(), SessionID: sessionID, Owner: owner, Tool: tool, Ref: req.Ref, ReplaceKey: req.ReplaceKey,
		Doc: approvalDoc{Title: req.Title, ModelTitle: req.ModelTitle, Detail: req.Detail, Risk: req.Risk, Scopes: req.AllowedScopes(),
			TimedForS: int64(req.TimedFor / time.Second), GrantKey: req.GrantKey, TimeoutMS: req.Timeout.Milliseconds(),
			Inline: req.Inline, NoteKind: req.NoteKind, Continuation: req.Continuation},
		State: apPending, CreatedAt: now}
	if a.Doc.Detail.Fields == nil {
		a.Doc.Detail.Fields = []approval.Field{}
	}
	// A grant covers the same tool, key and risk, and only while the request itself
	// allows that scope: it never reaches past what the owner saw.
	if req.GrantKey != "" && req.Risk.Grantable() {
		if g := h.store.MatchGrant(sessionID, tool, req.GrantKey, string(req.Risk), now); g != nil && slices.Contains(req.Scopes, approval.Scope(g.Scope)) {
			return h.runUnderGrant(ctx, hd, a, g)
		}
	}
	if req.ReplaceKey != "" {
		olds, _ := h.store.toolApprovals(`session_id=? AND tool=? AND replace_key=? AND state=?`, sessionID, tool, req.ReplaceKey, apPending)
		for _, o := range olds {
			h.closeToolApproval(o, "superseded", "replaced by a newer request", "tool")
		}
	}
	if req.TTL > 0 {
		a.ExpiresAt = now + req.TTL.Milliseconds()
	}
	if err := h.store.InsertToolApproval(a); err != nil {
		return tools.Result{}, tools.Error("could not store the approval request")
	}
	// Stop cancels the turn before it rejects the session's cards: a card stored after
	// that is this call's to close.
	if ctx.Err() != nil {
		if ok, _ := h.store.claimToolApproval(a.ID, owner, apRejected, "", approvalStoppedReason, "owner", nowMS()); ok {
			a.State, a.Reason, a.DecidedBy, a.DecidedAt = apRejected, approvalStoppedReason, "owner", nowMS()
			h.finishClosed(a, "superseded", approvalStoppedReason)
		}
		return tools.Result{}, tools.Error("The owner stopped the turn; nothing was done and no card was made.")
	}
	h.store.Audit(owner, "approval_request", approvalAudit(a))
	out := tools.Result{Text: res.Text, Event: res.Event}
	if out.Event == nil {
		out.Event, _ = json.Marshal(map[string]any{"type": "system", "subtype": "mado_approval", "approval_id": a.ID, "tool": tool,
			"title": a.Doc.Title, "risk": a.Doc.Risk, "session_id": sessionID})
	}
	if out.Text == "" {
		out.Text = fmt.Sprintf(prompts.ApprovalWaiting, a.ID, a.modelTitle())
	}
	h.notifyApproval(a)
	return out, nil
}

// runUnderGrant runs a call a grant covers inside the turn and records it.
func (h *Hub) runUnderGrant(ctx context.Context, hd approval.Handler, a *toolApproval, g *toolGrant) (tools.Result, error) {
	a.State, a.Scope, a.DecidedBy, a.DecidedAt = apRunning, g.Scope, "grant:"+g.ID, a.CreatedAt
	if err := h.store.InsertToolApproval(a); err != nil {
		return tools.Result{}, tools.Error("could not store the approval request")
	}
	h.store.Audit(a.Owner, "approval_grant_use", approvalAudit(a)+" "+g.ID)
	if ctx.Err() != nil {
		_, _ = h.store.finishToolApproval(a.ID, apRunning, apFailed, approvalErr(context.Canceled), nowMS())
		return tools.Result{}, tools.Error(approvalErr(context.Canceled))
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(a.Doc.TimeoutMS)*time.Millisecond)
	defer cancel()
	o, err := hd.Resume(cctx, a.call())
	if err != nil {
		_, _ = h.store.finishToolApproval(a.ID, apRunning, apFailed, approvalErr(err), nowMS())
		return tools.Result{}, tools.Error(approvalErr(err))
	}
	_, _ = h.store.finishToolApproval(a.ID, apRunning, apDone, render.Abbrev(o.Text, 4000), nowMS())
	return tools.Result{Text: o.Text}, nil
}

func approvalErr(err error) string {
	var te tools.Error
	switch {
	case errors.As(err, &te):
		return te.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "the action took too long"
	case errors.Is(err, context.Canceled):
		return "the action was cancelled"
	}
	if msg := userMessage(err, ""); msg != "" {
		return msg
	}
	return "the action failed"
}

// decideToolApproval is the owner's decision. Approval starts the handler (inline
// ones finish before it returns); the result is the request after the decision.
func (h *Hub) decideToolApproval(owner, id, decision string, scope approval.Scope, reason string, edit ...json.RawMessage) (*toolApproval, error) {
	a, err := h.store.ToolApproval(id)
	if err != nil || a.Owner != owner {
		return nil, errApprovalNotFound
	}
	if decision != "approve" && decision != "reject" {
		return nil, userError(`decision must be "approve" or "reject"`)
	}
	if len(edit) > 0 && len(edit[0]) > 0 && string(edit[0]) != "null" {
		if decision != "approve" {
			return nil, userError("edit goes with approve")
		}
		if err := h.editToolApproval(a, edit[0]); err != nil {
			return nil, err
		}
	}
	reason = strings.TrimSpace(reason)
	if len(reason) > 500 || !utf8.ValidString(reason) {
		return nil, userError("reason: at most 500 bytes of text")
	}
	if decision == "approve" {
		reason = ""
		if scope == "" {
			scope = approval.Once
		}
		// The stored scopes already exclude grants for payments and credentials.
		if !slices.Contains(a.Doc.Scopes, scope) || (scope != approval.Once && !a.Doc.Risk.Grantable()) {
			return nil, userError("scope " + string(scope) + " is not allowed for this request")
		}
	} else {
		scope = ""
	}
	state := apRunning
	if decision == "reject" {
		state = apRejected
	}
	now := nowMS()
	ok, err := h.store.claimToolApproval(a.ID, owner, state, string(scope), reason, "owner", now)
	if err != nil {
		return nil, err
	}
	if !ok {
		if a.State == apPending && a.ExpiresAt > 0 && a.ExpiresAt <= now {
			h.expireToolApproval(a)
		}
		cur, _ := h.store.ToolApproval(a.ID)
		return cur, errApprovalDecided
	}
	a.State, a.Scope, a.Reason, a.DecidedBy, a.DecidedAt = state, string(scope), reason, "owner", now
	h.store.Audit(owner, "approval_"+decision, approvalAudit(a))
	if state == apRejected {
		h.finishClosed(a, "rejected", reason)
		return a, nil
	}
	if scope != approval.Once {
		g := &toolGrant{ID: proto.NewID(), SessionID: a.SessionID, Owner: owner, Tool: a.Tool, GrantKey: a.Doc.GrantKey,
			Risk: string(a.Doc.Risk), Scope: string(scope), Title: a.Doc.Title, ApprovalID: a.ID, CreatedAt: now}
		if scope == approval.Timed {
			g.ExpiresAt = now + a.Doc.TimedForS*1000
		}
		if err := h.store.InsertGrant(g); err != nil {
			h.log.Error("store grant", "err", err)
		}
	}
	h.publishToolApproval(a)
	if a.Doc.Inline {
		h.runApproved(a)
		cur, _ := h.store.ToolApproval(a.ID)
		return cur, nil
	}
	run := *a // the goroutine changes its copy; a is the caller's answer
	h.planWG.Add(1)
	go func() {
		defer h.planWG.Done()
		h.runApproved(&run)
	}()
	return a, nil
}

// approvalEditor is a handler whose request the owner may edit before approving it.
type approvalEditor interface {
	Edit(owner string, cont, edit json.RawMessage) (*approval.Request, error)
}

// editToolApproval replaces a pending request's card and continuation with the owner's edit.
func (h *Hub) editToolApproval(a *toolApproval, edit json.RawMessage) error {
	ed, ok := h.approvalHandler(a.Tool).(approvalEditor)
	if !ok {
		return userError("this request cannot be edited")
	}
	if a.State != apPending {
		return errApprovalDecided
	}
	req, err := ed.Edit(a.Owner, a.Doc.Continuation, edit)
	if err != nil {
		return err
	}
	if err := req.Normalize(); err != nil {
		return userError(err.Error())
	}
	a.Doc.Title, a.Doc.ModelTitle, a.Doc.Detail, a.Doc.Continuation = req.Title, req.ModelTitle, req.Detail, req.Continuation
	doc, _ := json.Marshal(a.Doc)
	res, err := h.store.db.Exec(`UPDATE tool_approvals SET req=? WHERE id=? AND state=?`, string(doc), a.ID, apPending)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errApprovalDecided
	}
	h.store.Audit(a.Owner, "approval_edit", approvalAudit(a))
	return nil
}

// runApproved runs the handler of an approved request, stores the outcome and tells
// the model. A hub that stops meanwhile leaves it running; the next start fails it.
func (h *Hub) runApproved(a *toolApproval) {
	hd := h.approvalHandler(a.Tool)
	var o approval.Outcome
	err := errors.New("the tool is no longer available")
	if hd != nil {
		ctx, cancel := context.WithTimeout(h.planCtx, time.Duration(a.Doc.TimeoutMS)*time.Millisecond)
		ctx, untrack := h.stopCalls.track(ctx, a.SessionID)
		if h.stopCalls.stoppedSince(a.SessionID, a.DecidedAt) {
			// A Stop between the decision and the tracking: it does not run, and no turn follows.
			err, o.Quiet = context.Canceled, true
			if c, ok := hd.(approval.Closer); ok {
				c.Closed(a.call(), "failed", approvalStoppedReason)
			}
		} else {
			o, err = hd.Resume(ctx, a.call())
		}
		untrack()
		cancel()
	}
	if h.planCtx.Err() != nil {
		return
	}
	state, outcome := apDone, o.Text
	if err != nil {
		state, outcome = apFailed, approvalErr(err)
	}
	if ok, _ := h.store.finishToolApproval(a.ID, apRunning, state, render.Abbrev(outcome, 4000), nowMS()); !ok {
		return
	}
	a.State, a.Outcome, a.FinishedAt = state, render.Abbrev(outcome, 4000), nowMS()
	h.publishToolApproval(a)
	note := o.Note
	if note == "" {
		note = approvedNote(a, err)
	}
	h.tellModel(a, note, o.Quiet, true)
}

func scopeWords(a *toolApproval) string {
	switch approval.Scope(a.Scope) {
	case approval.Session:
		return "for the rest of this session"
	case approval.Timed:
		return fmt.Sprintf("for %d minutes", a.Doc.TimedForS/60)
	}
	return "once"
}

func approvedNote(a *toolApproval, err error) string {
	if err != nil {
		return fmt.Sprintf("Approval %s: the owner approved %q, but it failed: %s", a.ID, a.modelTitle(), approvalErr(err))
	}
	return fmt.Sprintf("Approval %s: the owner approved %q (%s) and it ran. Result:\n\n%s", a.ID, a.modelTitle(), scopeWords(a), a.Outcome)
}

// tellModel stores the note; unless quiet a turn runs on it, and afterwards the
// owner's devices hear that the reply is ready when nobody watches the session.
func (h *Hub) tellModel(a *toolApproval, note string, quiet, replyPush bool) {
	s, err := h.store.Session(a.SessionID)
	if err != nil {
		return
	}
	if !s.IsChat() { // a Claude Code session: the note goes to claude (DESIGN §35)
		h.tellClaude(s, a.Doc.NoteKind, note, quiet)
		return
	}
	if quiet || h.runner == nil || !h.cfg.Chat.Enabled {
		h.appendNoteAs(a.SessionID, note, a.Doc.NoteKind)
		return
	}
	h.planWG.Add(1)
	go func() {
		defer h.planWG.Done()
		h.noteTurn(a.SessionID, note, a.Doc.NoteKind)
		if replyPush {
			h.runner.Wait(a.SessionID)
			h.notifyReply(a.SessionID, a.Owner)
		}
	}()
}

// closeToolApproval ends a pending request without running it (superseded or
// expired); by is who ended it.
func (h *Hub) closeToolApproval(a *toolApproval, why, reason, by string) {
	state := apRejected
	if why == "expired" {
		state = apExpired
	}
	ok, err := h.store.closePendingApproval(a.ID, state, reason, by, nowMS())
	if err != nil || !ok {
		return
	}
	a.State, a.Reason, a.DecidedBy, a.DecidedAt = state, reason, by, nowMS()
	h.store.Audit(a.Owner, "approval_"+map[string]string{"expired": "expire", "superseded": "supersede"}[why], approvalAudit(a))
	h.finishClosed(a, why, reason)
}

func (h *Hub) expireToolApproval(a *toolApproval) { h.closeToolApproval(a, "expired", "", "expiry") }

// finishClosed completes a request that did not run. Expiry never runs a turn, so an
// unattended chat cannot loop through requests nobody answers (DESIGN §31.1).
func (h *Hub) finishClosed(a *toolApproval, why, reason string) {
	var o approval.Outcome
	if c, ok := h.approvalHandler(a.Tool).(approval.Closer); ok {
		o = c.Closed(a.call(), why, reason)
	}
	_, _ = h.store.finishToolApproval(a.ID, a.State, a.State, "", nowMS())
	a.FinishedAt = nowMS()
	h.publishToolApproval(a)
	note := o.Note
	switch why {
	case "superseded":
		return
	case "expired":
		if note == "" {
			note = fmt.Sprintf(prompts.ApprovalExpired, a.ID, a.modelTitle())
		}
		h.tellModel(a, note, true, false)
	default:
		if note == "" {
			note = fmt.Sprintf(prompts.ApprovalRejected, a.ID, a.modelTitle())
			if reason != "" {
				note += prompts.ApprovalRejectedReason + reason
			}
			note += prompts.ApprovalRejectedTail
		}
		h.tellModel(a, note, o.Quiet, false)
	}
}

// expireToolApprovals ends every pending request past its expiry.
func (h *Hub) expireToolApprovals(now time.Time) {
	as, err := h.store.toolApprovals(`state=? AND expires_at>0 AND expires_at<=?`, apPending, now.UnixMilli())
	if err != nil {
		return
	}
	for _, a := range as {
		h.expireToolApproval(a)
	}
}

// --- views

// approvalView is the card's and the API's JSON (DESIGN §31.5).
func approvalView(a *toolApproval) map[string]any {
	kind, pk := "tool", proposeKind(a.Tool, a.Doc.Continuation)
	if a.Tool == toolname.ProposeRecordType || pk == proposeRecordType {
		kind = "record_type"
	}
	by := a.DecidedBy
	if strings.HasPrefix(by, "grant:") {
		by = "grant"
	}
	return map[string]any{"id": a.ID, "session_id": a.SessionID, "tool": a.Tool, "kind": kind, "propose_kind": pk, "title": a.Doc.Title,
		"detail": a.Doc.Detail, "risk": a.Doc.Risk, "scopes": a.Doc.Scopes, "timed_minutes": a.Doc.TimedForS / 60,
		"grant_key": a.Doc.GrantKey, "state": a.State, "scope": a.Scope, "reason": a.Reason, "outcome": a.Outcome,
		"decided_by": by, "created_at": a.CreatedAt, "expires_at": a.ExpiresAt, "decided_at": a.DecidedAt, "finished_at": a.FinishedAt}
}

func (h *Hub) publishToolApproval(a *toolApproval) {
	b, _ := json.Marshal(approvalView(a))
	h.broker.publish(a.SessionID, sseMsg{event: "tool_approval", data: string(b)})
}

func grantView(g *toolGrant) map[string]any {
	return map[string]any{"id": g.ID, "tool": g.Tool, "grant_key": g.GrantKey, "title": g.Title, "risk": g.Risk, "scope": g.Scope,
		"approval_id": g.ApprovalID, "created_at": g.CreatedAt, "expires_at": g.ExpiresAt}
}

// fillToolApprovals gives each approval card its current state.
func (h *Hub) fillToolApprovals(bs []apiBlock) []apiBlock {
	for i := range bs {
		if bs[i].Kind == render.KindToolApproval && bs[i].ApprovalID != "" {
			if a, err := h.store.ToolApproval(bs[i].ApprovalID); err == nil {
				v := approvalView(a)
				if a.State == apDone && (a.Tool == toolname.SessionStart || proposeKind(a.Tool, a.Doc.Continuation) == proposeSession) {
					v["session_done"] = h.store.SessionDone(a.SessionID) // the card's done button (§41.7)
				}
				bs[i].Approval = v
			}
		}
	}
	return bs
}

// pendingPlans are the owner's concierge plans waiting for a decision, for the
// pending list (plans keep their own state machine, DESIGN §31.6).
func (h *Hub) pendingPlans(owner string) []map[string]any {
	rows, err := h.store.db.Query(`SELECT p.id, p.session_id, p.json, COALESCE(p.created_at,''), COALESCE(s.title,'') FROM plans p
		JOIN sessions s ON s.id=p.session_id WHERE s.owner_sub=? AND p.state=?`, owner, PlanProposed)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var id, sid, js, created, title string
		if rows.Scan(&id, &sid, &js, &created, &title) != nil {
			continue
		}
		var d planDoc
		_ = json.Unmarshal([]byte(js), &d)
		t, _ := time.Parse(time.RFC3339Nano, created)
		out = append(out, map[string]any{"id": id, "session_id": sid, "session_title": title, "tool": toolname.Propose, "kind": "plan",
			"title": "Plan: " + render.Abbrev(d.Plan.Summary, 100), "risk": approval.Other, "state": apPending,
			"created_at": t.UnixMilli(), "expires_at": 0})
	}
	return out
}

// sessionTitle is the title shown for a session in lists and notifications.
func (h *Hub) sessionTitle(id string) string {
	var t string
	err := h.store.db.QueryRow(`SELECT COALESCE(title,'') FROM sessions WHERE id=?`, id).Scan(&t)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	return t
}
