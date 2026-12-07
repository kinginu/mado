package hub

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/proto"
)

func (h *Hub) approvalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/approvals", h.requireAPI(h.apiApprovals))
	mux.HandleFunc("GET /api/approvals/{id}", h.requireAPI(h.apiApproval))
	mux.HandleFunc("POST /api/approvals/{id}", h.requireAPI(h.apiDecideApproval))
	mux.HandleFunc("GET /api/sessions/{id}/grants", h.requireAPI(h.apiGrants))
	mux.HandleFunc("DELETE /api/sessions/{id}/grants/{grant_id}", h.requireAPI(h.apiRevokeGrant))
	mux.HandleFunc("GET /api/push", h.requireAPI(h.apiPush))
	mux.HandleFunc("POST /api/push/subscriptions", h.requireAPI(h.pushOn(h.apiPushSubscribe)))
	mux.HandleFunc("DELETE /api/push/subscriptions/{id}", h.requireAPI(h.pushOn(h.apiPushDelete)))
	mux.HandleFunc("POST /api/push/unsubscribe", h.requireAPI(h.pushOn(h.apiPushUnsubscribe)))
	mux.HandleFunc("POST /api/push/test", h.requireAPI(h.pushOn(h.apiPushTest)))
}

// apiApprovals is GET /api/approvals?state=pending|all: the caller's requests across
// sessions, newest first; pending concierge plans join the pending list.
func (h *Hub) apiApprovals(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	sub := ws.User.Sub
	var as []*toolApproval
	var err error
	switch r.URL.Query().Get("state") {
	case "", apPending:
		as, err = h.store.toolApprovals(`owner_sub=? AND state=? ORDER BY created_at DESC LIMIT 200`, sub, apPending)
	case "all":
		as, err = h.store.toolApprovals(`owner_sub=? AND decided_by NOT LIKE 'grant:%' ORDER BY created_at DESC LIMIT 100`, sub)
	default:
		apiError(w, http.StatusBadRequest, "state: pending or all")
		return
	}
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := []map[string]any{}
	titles := map[string]string{}
	for _, a := range as {
		v := approvalView(a)
		if _, ok := titles[a.SessionID]; !ok {
			titles[a.SessionID] = h.sessionTitle(a.SessionID)
		}
		v["session_title"] = titles[a.SessionID]
		out = append(out, v)
	}
	if q := r.URL.Query().Get("state"); q == "" || q == apPending {
		out = append(out, h.pendingPlans(sub)...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i]["created_at"].(int64) > out[j]["created_at"].(int64) })
	writeJSON(w, http.StatusOK, map[string]any{"approvals": out})
}

func (h *Hub) apiApproval(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	a, err := h.store.ToolApproval(r.PathValue("id"))
	if err != nil || a.Owner != ws.User.Sub {
		apiError(w, http.StatusNotFound, "no such approval request")
		return
	}
	v := approvalView(a)
	v["session_title"] = h.sessionTitle(a.SessionID)
	writeJSON(w, http.StatusOK, v)
}

// apiDecideApproval is POST /api/approvals/{id} {"decision","scope"?,"reason"?}: the
// only way a request is approved. Owner only (404 otherwise), at most once (409).
func (h *Hub) apiDecideApproval(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var q struct {
		Decision string `json:"decision"`
		Scope    string `json:"scope"`
		Reason   string `json:"reason"`
		// Edit (session_start, DESIGN §39.4) changes the request before it is approved.
		Edit json.RawMessage `json:"edit"`
	}
	if !decodeBody(w, r, &q) {
		return
	}
	a, err := h.decideToolApproval(ws.User.Sub, r.PathValue("id"), q.Decision, approval.Scope(q.Scope), q.Reason, q.Edit)
	switch {
	case errors.Is(err, errApprovalNotFound):
		apiError(w, http.StatusNotFound, "no such approval request")
	case errors.Is(err, errApprovalDecided):
		if a != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "this request was already decided or has expired", "approval": approvalView(a)})
			return
		}
		apiError(w, http.StatusConflict, "this request was already decided or has expired")
	case err != nil:
		if msg := userMessage(err, ""); msg != "" {
			apiError(w, http.StatusBadRequest, msg)
			return
		}
		apiError(w, http.StatusInternalServerError, "internal error")
	default:
		writeJSON(w, http.StatusOK, approvalView(a))
	}
}

func (h *Hub) apiGrants(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	out := []map[string]any{}
	for _, g := range h.store.LiveGrants(s.ID, nowMS()) {
		out = append(out, grantView(g))
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": out})
}

func (h *Hub) apiRevokeGrant(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	id := r.PathValue("grant_id")
	if !proto.ValidSessionID(id) || !h.store.RevokeGrant(s.ID, id, nowMS()) {
		apiError(w, http.StatusNotFound, "no such grant")
		return
	}
	h.store.Audit(ws.User.Sub, "approval_grant_revoke", s.ID+" "+id)
	w.WriteHeader(http.StatusNoContent)
}
