package hub

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/tools"
)

// Reads of subjects labelled ask (DESIGN §33.9, §33.19): the call becomes a §31 request
// (risk other, grant key kb_read:<page | record type | branch:map/item>, once or for
// the session); approved, the handler repeats the call with that key opened and the
// note carries the result to the model.

// kbAskTools are the tools whose reads can ask.
var kbAskTools = []string{toolKBRead, toolKBMap, records.ToolQuery}

func init() {
	kbSetups = append(kbSetups, func(h *Hub) {
		for _, n := range kbAskTools {
			h.registerApproval(n, kbAskHandler{h})
		}
	})
}

// kbAskCont is the continuation of an ask read.
type kbAskCont struct {
	Tool    string          `json:"tool"`
	Input   json.RawMessage `json:"input"`
	Key     string          `json:"key"`
	Owner   string          `json:"owner"`
	Session string          `json:"session"`
}

// kbAskRequest is the tool result asking the owner to let a read through.
func kbAskRequest(s *Session, tool string, input json.RawMessage, key, title string, fields []approval.Field) (tools.Result, error) {
	cont, _ := json.Marshal(kbAskCont{Tool: tool, Input: input, Key: key, Owner: s.OwnerSub, Session: s.ID})
	if len([]rune(title)) > 120 {
		title = string([]rune(title)[:119]) + "…"
	}
	for i := range fields {
		if len(fields[i].Value) > 1900 {
			fields[i].Value = fields[i].Value[:1900] + "…"
		}
	}
	return tools.Result{Approval: &approval.Request{Title: title, Risk: approval.Other, Scopes: []approval.Scope{approval.Session},
		GrantKey: key, Detail: approval.Detail{Fields: fields}, Continuation: cont}}, nil
}

type kbAskHandler struct{ h *Hub }

// Resume repeats the read with its key opened. Scope, never labels and provider rules
// are checked again as they are now; only the approved ask is lifted.
func (k kbAskHandler) Resume(ctx context.Context, c approval.Call) (approval.Outcome, error) {
	var a kbAskCont
	if err := json.Unmarshal(c.Continuation, &a); err != nil || a.Owner != c.Owner || a.Session != c.SessionID {
		return approval.Outcome{}, tools.Error("the request could not be read")
	}
	h := k.h
	s, err := h.store.Session(a.Session)
	if err != nil || s.OwnerSub != a.Owner {
		return approval.Outcome{}, tools.Error("the session is gone")
	}
	tc := h.sessionToolCtx(s)
	if !h.toolsFor(tc).has(a.Tool) {
		return approval.Outcome{}, tools.Error("the session is no longer offered " + a.Tool)
	}
	var res tools.Result
	if a.Tool == records.ToolQuery {
		rs := h.kbRecordTools(tc)
		if rs == nil {
			return approval.Outcome{}, tools.Error("records are off")
		}
		rs.approved = a.Key
		res, err = rs.Run(ctx, a.Tool, a.Input)
	} else {
		ts := &kbToolSet{h: h, c: tc, approved: a.Key}
		res, err = ts.Run(ctx, a.Tool, a.Input)
	}
	if err != nil {
		return approval.Outcome{}, err
	}
	if res.Approval != nil {
		return approval.Outcome{}, tools.Error("the read needs another approval; call the tool again")
	}
	scope := "once"
	if c.Scope == approval.Session {
		scope = "for the rest of this session"
	}
	return approval.Outcome{Text: res.Text,
		Note: fmt.Sprintf("Approval %s: the owner approved %q (%s). Result of %s:\n\n%s", c.ID, c.Title, scope, a.Tool, res.Text)}, nil
}
