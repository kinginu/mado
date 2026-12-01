package hub

import (
	"net/http"

	"github.com/kinginu/mado/internal/records"
)

// The chat digest API (DESIGN §29.10). Everything is the caller's own.

func (h *Hub) chatDigestRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sessions/{id}/digests", h.requireAPI(h.recordsOn(h.apiSessionDigests)))
	mux.HandleFunc("POST /api/sessions/{id}/digest", h.requireAPI(h.recordsOn(h.apiDigestNow)))
	mux.HandleFunc("GET /api/records/digest-status", h.requireAPI(h.recordsOn(h.apiDigestStatus)))
}

// apiSessionDigests lists the session's chat_digest records, oldest day first, and
// the digester's state of it.
func (h *Hub) apiSessionDigests(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	recs, _, err := h.records.Find(ws.User.Sub, records.Query{Types: []string{chatDigestType}, SourceSessionID: s.ID,
		Asc: true, Limit: 500})
	if err != nil {
		recordsError(w, err)
		return
	}
	out := map[string]any{"digests": h.recordViews(ws.User.Sub, recs), "enabled": h.digests != nil}
	if d := h.digests; d != nil {
		st := d.state(s.ID, s.OwnerSub)
		maxSeq := h.store.MaxSeq(s.ID)
		reason := ""
		if err := d.eligible(s); err != nil {
			reason = err.Error()
		}
		out["state"] = map[string]any{"eligible": reason == "", "reason": reason, "pending": reason == "" && maxSeq > st.DigestedSeq,
			"running": d.isRunning(s.ID), "digested_seq": st.DigestedSeq, "attempts": st.Attempts, "next_try": st.NextTry,
			"last_try": st.LastTry, "last_ok": st.LastOK, "last_error": st.LastError, "last_note": st.LastNote,
			"gave_up": d.gaveUp(st, maxSeq)}
	}
	writeJSON(w, http.StatusOK, out)
}

// apiDigestNow queues a digest of the session now: 202, or 400 for a session that
// is never digested, 402 over the budget, 409 when one is queued or running.
func (h *Hub) apiDigestNow(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	d := h.digests
	if d == nil {
		apiError(w, http.StatusNotFound, "chat digests are off on this hub ([records.digest] model)")
		return
	}
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	if err := d.eligible(s); err != nil {
		apiError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.checkBudget(ws.User.Sub); err != nil {
		apiError(w, errStatus(err, http.StatusPaymentRequired), err.Error())
		return
	}
	pending := h.store.MaxSeq(s.ID) > d.state(s.ID, s.OwnerSub).DigestedSeq
	if !pending {
		writeJSON(w, http.StatusOK, map[string]any{"queued": false, "pending": false})
		return
	}
	if !d.request(s.ID) {
		apiError(w, http.StatusConflict, "a digest of this session is already queued or running")
		return
	}
	h.store.Audit(ws.User.Sub, "chat_digest_request", s.ID)
	writeJSON(w, http.StatusAccepted, map[string]any{"queued": true, "pending": true})
}

func (h *Hub) apiDigestStatus(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	d := h.digests
	if d == nil {
		writeJSON(w, http.StatusOK, digestStatus{Failed: []digestFault{}})
		return
	}
	st, err := d.status(ws.User.Sub)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (d *chatDigester) isRunning(sid string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.running[sid] != "" || d.queued[sid]
}
