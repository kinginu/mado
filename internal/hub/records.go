package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/render"
	"github.com/kinginu/mado/internal/tools"
)

// Records in the hub (DESIGN §29): setup, the zone of a user, the chat tools, and
// the record type proposals with their card.

func (h *Hub) setupRecords() error {
	c := &h.cfg.Records
	if err := c.applyDefaults(); err != nil { // idempotent; a Config built in code has no defaults yet
		return err
	}
	if !*c.Enabled {
		return nil
	}
	h.records = &records.Store{DB: h.store.db, CheckProject: h.checkRecordProject}
	return nil
}

// checkRecordProject accepts only the id of one of the user's project pages.
func (h *Hub) checkRecordProject(user, id string) error {
	if h.kb == nil {
		return records.Error("projects need the knowledge base")
	}
	p, err := h.kb.store.Page(context.Background(), user, id)
	if err != nil || p.Type != PageTypeProject {
		return records.Error("project " + strconv.Quote(id) + ": no project page with that id")
	}
	return nil
}

// userTZ is the user's zone: their setting, else [records] timezone.
func (h *Hub) userTZ(sub string) string {
	if tz := h.store.UserTimezone(sub); tz != "" {
		if _, err := records.LoadZone(tz); err == nil {
			return tz
		}
	}
	return h.cfg.Records.Timezone
}

// recordTools are the records tools of a chat turn; nil when records are off and for
// the concierge, whose job is starting sessions.
func (h *Hub) recordTools(s *Session) *records.ChatTools {
	if h.records == nil || s.Concierge {
		return nil
	}
	sid, owner := s.ID, s.OwnerSub
	return &records.ChatTools{Store: h.records, Owner: owner, SessionID: sid, TZ: h.userTZ(owner), Project: h.store.SessionProject(sid),
		Propose: func(_ context.Context, def json.RawMessage) (tools.Result, error) {
			return h.proposeRecordType(sid, owner, def)
		}}
}

// proposeRecordType stores a proposal and returns the card event (DESIGN §29.5).
func (h *Hub) proposeRecordType(sessionID, owner string, def json.RawMessage) (tools.Result, error) {
	t, err := records.ParseType(def)
	if err != nil {
		return tools.Result{}, err
	}
	p, replaced, err := h.records.Propose(owner, sessionID, proto.NewID(), t)
	if err != nil {
		var e records.Error
		if errors.As(err, &e) {
			return tools.Result{}, tools.Error(e.Error())
		}
		return tools.Result{}, tools.Error("could not store the proposal")
	}
	for _, o := range replaced {
		h.publishProposal(o)
	}
	ev, _ := json.Marshal(map[string]any{"type": "system", "subtype": "mado_record_type", "proposal_id": p.ID, "name": p.Name,
		"definition": p.Type, "state": p.State, "session_id": sessionID})
	verb := "new record type " + p.Name
	if p.Change {
		verb = "change of the record type " + p.Name
	}
	// The decision runs through the general approval mechanism (DESIGN §31.6).
	return tools.Result{Text: fmt.Sprintf(prompts.RecordTypeProposed, p.ID, verb), Event: ev,
		Approval: recordTypeRequest(p)}, nil
}

func (h *Hub) publishProposal(p *records.Proposal) {
	if p.SessionID == "" {
		return
	}
	b, _ := json.Marshal(p)
	h.broker.publish(p.SessionID, sseMsg{event: "record_type", data: string(b)})
}

// fillCards gives each plan and record type card of a session its current state.
func (h *Hub) fillCards(sessionID string, bs []apiBlock) []apiBlock {
	bs = h.fillToolApprovals(h.fillPlans(bs))
	owner := ""
	for i := range bs {
		if bs[i].Kind != render.KindRecordType || bs[i].ProposalID == "" || h.records == nil {
			continue
		}
		if owner == "" {
			s, err := h.store.Session(sessionID)
			if err != nil {
				return bs
			}
			owner = s.OwnerSub
		}
		if p, err := h.records.Proposal(owner, bs[i].ProposalID); err == nil {
			bs[i].Proposal = p
		}
	}
	return bs
}
