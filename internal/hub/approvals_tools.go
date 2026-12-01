package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/tools"
)

// The tools that ask for approval through the general mechanism (DESIGN §31): the
// demonstration tool behind [chat.tools.demo_approval], and propose_record_type.

const toolDemoApproval = "demo_approval"

// demoTools offers demo_approval: it writes one line of text into the demo_lines
// table, after the owner approves.
type demoTools struct {
	h                *Hub
	sessionID, owner string
}

func (h *Hub) demoTools(s *Session) chat.ToolSet {
	if !h.cfg.Chat.Tools.DemoApproval.Enabled || s.Concierge {
		return nil
	}
	return demoTools{h: h, sessionID: s.ID, owner: s.OwnerSub}
}

func (d demoTools) Defs() []messages.Tool {
	return []messages.Tool{{Name: toolDemoApproval,
		Description: "Demonstration of mado's approval card: writes one line of text into a scratch table, " +
			"but only after the user approves it on a card. Use it when the user asks to try the approval card.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string","description":"the line to write, at most 200 characters"}},"required":["text"],"additionalProperties":false}`)}}
}

func (d demoTools) MaxToolRounds() int { return d.h.cfg.Chat.Tools.DemoApproval.MaxToolRounds }

func (d demoTools) Run(_ context.Context, name string, input json.RawMessage) (tools.Result, error) {
	if name != toolDemoApproval {
		return tools.Result{}, tools.Error("unknown tool " + name)
	}
	var in struct {
		Text string `json:"text"`
	}
	dec := json.NewDecoder(strings.NewReader(string(input)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return tools.Result{}, tools.Error("input: {\"text\": string}")
	}
	in.Text = strings.TrimSpace(in.Text)
	if in.Text == "" || utf8.RuneCountInString(in.Text) > 200 {
		return tools.Result{}, tools.Error("text: 1..200 characters")
	}
	cont, _ := json.Marshal(in)
	risk := approval.Risk(d.h.cfg.Chat.Tools.DemoApproval.Risk)
	if risk == "" {
		risk = approval.Other
	}
	return tools.Result{Approval: &approval.Request{
		Title:        "Write a line to the demo table",
		Detail:       approval.Detail{Fields: []approval.Field{{Key: "Line", Value: in.Text}, {Key: "Table", Value: "demo_lines"}}},
		Risk:         risk,
		Scopes:       []approval.Scope{approval.Session, approval.Timed},
		GrantKey:     "demo_lines:write",
		Continuation: cont,
	}}, nil
}

type demoHandler struct{ h *Hub }

func (d demoHandler) Resume(ctx context.Context, c approval.Call) (approval.Outcome, error) {
	var in struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(c.Continuation, &in); err != nil || in.Text == "" {
		return approval.Outcome{}, tools.Error("bad continuation")
	}
	res, err := d.h.store.db.ExecContext(ctx, `INSERT INTO demo_lines(session_id, owner_sub, text, created_at) VALUES(?,?,?,?)`,
		c.SessionID, c.Owner, in.Text, nowMS())
	if err != nil {
		return approval.Outcome{}, err
	}
	n, _ := res.LastInsertId()
	return approval.Outcome{Text: fmt.Sprintf("Wrote line #%d to the demo table: %s", n, in.Text)}, nil
}

// demoLines lists a session's lines (tests and the scratch run).
func (s *Store) demoLines(sessionID string) []string {
	rows, err := s.db.Query(`SELECT text FROM demo_lines WHERE session_id=? ORDER BY id`, sessionID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if rows.Scan(&t) == nil {
			out = append(out, t)
		}
	}
	return out
}

// --- propose_record_type on the general mechanism (DESIGN §29.5, §31.6)

const recordTypeTool = records.ToolPropose

// recordTypeRequest is a stored proposal's request: once only, no expiry, inline so
// the decision route can answer with the saved type (DESIGN §31.6).
func recordTypeRequest(p *records.Proposal) *approval.Request {
	title := "New record type " + p.Name
	if p.Change {
		title = "Change of the record type " + p.Name
	}
	fields := []approval.Field{{Key: "Name", Value: p.Name}}
	if p.Type != nil {
		fields = append(fields, approval.Field{Key: "Title", Value: p.Type.Title}, approval.Field{Key: "Fields", Value: fmt.Sprint(len(p.Type.Fields))})
	}
	return &approval.Request{Title: title, Detail: approval.Detail{Fields: fields}, Risk: approval.Other, TTL: approval.NoExpiry,
		Ref: p.ID, ReplaceKey: p.Name, NoteKind: "record_type", Inline: true}
}

type recordTypeHandler struct{ h *Hub }

var errProposalInvalid = errors.New("the definition is no longer valid")

func (r recordTypeHandler) Resume(_ context.Context, c approval.Call) (approval.Outcome, error) {
	h := r.h
	if h.records == nil {
		return approval.Outcome{}, tools.Error("records are off")
	}
	p, err := h.records.DecideProposal(c.Owner, c.Ref, true)
	if p == nil {
		return approval.Outcome{}, err
	}
	h.publishProposal(p)
	if p.State == records.ProposalApproved {
		h.store.Audit(c.Owner, "record_type_approve", p.Name)
		return approval.Outcome{Text: "record type " + p.Name + " is active",
			Note: "The user approved record type " + p.Name + " (" + p.Type.Title + "); it is active now."}, nil
	}
	if errors.Is(err, records.ErrDecided) {
		return approval.Outcome{Quiet: true, Note: "The record type proposal " + p.Name + " was already decided."}, err
	}
	// Approved, but the definition no longer validates: the proposal is rejected.
	h.store.Audit(c.Owner, "record_type_reject", p.Name)
	return approval.Outcome{Quiet: true, Note: "The user approved record type " + p.Name + ", but it could not be saved: " + p.Error},
		fmt.Errorf("%w: %s", errProposalInvalid, p.Error)
}

func (r recordTypeHandler) Closed(c approval.Call, state, _ string) approval.Outcome {
	h := r.h
	if state != "rejected" || h.records == nil {
		return approval.Outcome{} // a replaced proposal was rejected by records.Propose already
	}
	p, err := h.records.DecideProposal(c.Owner, c.Ref, false)
	if p == nil || err != nil {
		return approval.Outcome{Quiet: true, Note: "The record type proposal was already decided."}
	}
	h.publishProposal(p)
	h.store.Audit(c.Owner, "record_type_reject", p.Name)
	return approval.Outcome{Quiet: true, Note: "The user rejected the record type proposal " + p.Name + ". It was not created."}
}

// adoptProposals gives proposals still waiting from before M28 their request row.
func (h *Hub) adoptProposals() {
	rows, err := h.store.db.Query(`SELECT p.user_id, p.id FROM record_type_proposals p WHERE p.state=?
		AND NOT EXISTS (SELECT 1 FROM tool_approvals a WHERE a.tool=? AND a.ref=p.id)`, records.ProposalProposed, recordTypeTool)
	if err != nil {
		return
	}
	type pid struct{ user, id string }
	var ids []pid
	for rows.Next() {
		var x pid
		if rows.Scan(&x.user, &x.id) == nil {
			ids = append(ids, x)
		}
	}
	rows.Close()
	rs := &records.Store{DB: h.store.db}
	for _, x := range ids {
		p, err := rs.Proposal(x.user, x.id)
		if err != nil || p.SessionID == "" {
			continue
		}
		req := recordTypeRequest(p)
		_ = req.Normalize()
		a := &toolApproval{ID: proto.NewID(), SessionID: p.SessionID, Owner: x.user, Tool: recordTypeTool, Ref: p.ID, ReplaceKey: p.Name,
			Doc: approvalDoc{Title: req.Title, Detail: req.Detail, Risk: req.Risk, Scopes: req.AllowedScopes(), TimedForS: int64(req.TimedFor.Seconds()),
				TimeoutMS: req.Timeout.Milliseconds(), Inline: true, NoteKind: req.NoteKind},
			State: apPending, CreatedAt: p.CreatedAt}
		_ = h.store.InsertToolApproval(a)
	}
}
