package hub

import (
	"context"
	"encoding/json"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/tools"
)

// proposeHandler runs a decided propose call: the continuation names the kind and
// carries the request of the kind's own handler (record type, map, session start).
type proposeHandler struct{ h *Hub }

func (p proposeHandler) inner(cont json.RawMessage) (approval.Handler, json.RawMessage, string) {
	var pc proposeCont
	_ = json.Unmarshal(cont, &pc)
	switch pc.Kind {
	case proposeRecordType:
		return recordTypeHandler{p.h}, pc.Cont, pc.Kind
	case proposeMap:
		return kbProposeHandler{p.h}, pc.Cont, pc.Kind
	case proposeSession:
		return sessionStartHandler{p.h}, pc.Cont, pc.Kind
	}
	return nil, nil, ""
}

func (p proposeHandler) Resume(ctx context.Context, c approval.Call) (approval.Outcome, error) {
	hd, cont, _ := p.inner(c.Continuation)
	if hd == nil {
		return approval.Outcome{}, tools.Error("the proposal could not be read")
	}
	c.Continuation = cont
	return hd.Resume(ctx, c)
}

func (p proposeHandler) Closed(c approval.Call, state, reason string) approval.Outcome {
	hd, cont, _ := p.inner(c.Continuation)
	if cl, ok := hd.(approval.Closer); ok {
		c.Continuation = cont
		return cl.Closed(c, state, reason)
	}
	return approval.Outcome{}
}

// Edit lets the owner change a session start before approving it.
func (p proposeHandler) Edit(owner string, cont, edit json.RawMessage) (*approval.Request, error) {
	hd, inner, kind := p.inner(cont)
	ed, ok := hd.(approvalEditor)
	if !ok {
		return nil, userError("this request cannot be edited")
	}
	req, err := ed.Edit(owner, inner, edit)
	if err != nil {
		return nil, err
	}
	req.Continuation, _ = json.Marshal(proposeCont{Kind: kind, Cont: req.Continuation})
	return req, nil
}

// proposeKind is the kind of a stored propose request ("" for another tool).
func proposeKind(tool string, cont json.RawMessage) string {
	if tool != "propose" {
		return ""
	}
	var pc proposeCont
	_ = json.Unmarshal(cont, &pc)
	return pc.Kind
}
