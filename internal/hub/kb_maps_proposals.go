package hub

import (
	"encoding/json"
	"net/http"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/toolname"
)

// GET /api/kb/maps/{id}/proposals: the owner's pending kb_propose requests for a map
// with their operations, read from the stored continuation, so the map view can
// preview them through POST …/structure {changes, preview: true} (DESIGN §33.17).

type kbMapProposal struct {
	ApprovalID   string           `json:"approval_id"`
	Title        string           `json:"title"`
	SessionID    string           `json:"session_id"`
	SessionTitle string           `json:"session_title"`
	Model        string           `json:"model,omitempty"`
	Reason       string           `json:"reason,omitempty"`
	Changes      []kb.StructureOp `json:"changes"`
	Hidden       []int            `json:"hidden,omitempty"` // per change: nodes the model could not see
	CreatedAt    int64            `json:"created_at"`
	ExpiresAt    int64            `json:"expires_at,omitempty"`
}

func (h *Hub) apiKBProposals(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	sub, id := ws.User.Sub, r.PathValue("id")
	if _, err := h.kb.store.Map(r.Context(), sub, id); err != nil {
		kbError(w, err)
		return
	}
	as, err := h.store.toolApprovals(`owner_sub=? AND tool IN (?,?) AND state=? ORDER BY created_at DESC LIMIT 100`, sub,
		toolname.KBPropose, toolname.Propose, apPending)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := []kbMapProposal{}
	for _, a := range as {
		cont := a.Doc.Continuation
		if a.Tool == toolname.Propose {
			var pc proposeCont
			if json.Unmarshal(cont, &pc) != nil || pc.Kind != proposeMap {
				continue
			}
			cont = pc.Cont
		}
		var c kbProposalCont
		if json.Unmarshal(cont, &c) != nil || c.User != sub || c.Map != id {
			continue
		}
		out = append(out, kbMapProposal{ApprovalID: a.ID, Title: a.Doc.Title, SessionID: a.SessionID, SessionTitle: h.sessionTitle(a.SessionID),
			Model: c.Model, Reason: c.Reason, Changes: c.Changes, Hidden: c.Hidden, CreatedAt: a.CreatedAt, ExpiresAt: a.ExpiresAt})
	}
	writeJSON(w, http.StatusOK, map[string]any{"proposals": out})
}
