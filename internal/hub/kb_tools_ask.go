package hub

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/tools"
)

// Reads of subjects labelled ask (DESIGN §33.9, §33.19): the call becomes a §31 request
// (risk other, grant key read:page:<id> | read:type:<name> | read:branch:<map>/<item>, once or for
// the session); approved, the handler repeats the call with that key opened and the
// note carries the result to the model.

// kbAskTools are the tools whose reads can ask; kb_read and kb_map for requests
// stored before the hub tools were consolidated.
var kbAskTools = []string{toolname.Read, toolname.Search, toolname.RecordQuery, toolname.KBRead, toolname.KBMap}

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
	tool, input, key := a.Tool, a.Input, aliasGrantKey(a.Key)
	if n, in, ok, err := h.aliasCall(tc, tool, input); ok { // a request stored under an old name
		if err != nil {
			return approval.Outcome{}, tools.Error(err.Error())
		}
		tool, input = n, in
	}
	if !h.toolsFor(tc).has(tool) {
		return approval.Outcome{}, tools.Error("the session is no longer offered " + tool)
	}
	res, err := (&hubTools{h: h, c: tc, approved: key}).Run(ctx, tool, input)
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
		Note: fmt.Sprintf(prompts.ApprovalResult, c.ID, c.Title, scope, a.Tool, res.Text)}, nil
}
