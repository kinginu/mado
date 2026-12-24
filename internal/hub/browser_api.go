package hub

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	brw "github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/proto"
)

// The browser routes of a chat (DESIGN §36.13). Owned by the safety-tools track.
//
//	GET  /api/sessions/{id}/browser           {"browser":SessionBrowser,"ready","session":BS|null,"handoff":H|null,"pending":A|null,"sites":[SiteRow]}
//	DELETE /api/sessions/{id}/browser/sites/{site}  takes a sanctioned site back
//	POST /api/sessions/{id}/browser/start     → BS (start or attach the owner's instance for this chat)
//	POST /api/sessions/{id}/browser/stop      → 204
//	POST /api/sessions/{id}/browser/control   {"control":"human"|"agent","note"?} → BS
//	GET  /api/sessions/{id}/browser/actions   ?before=&limit= → {"actions":[ActionLog], "count", "cap"}
func (h *Hub) browserSessionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sessions/{id}/browser", h.requireAPI(h.apiBrowserSession))
	mux.HandleFunc("POST /api/sessions/{id}/browser/start", h.requireAPI(h.apiBrowserStart))
	mux.HandleFunc("POST /api/sessions/{id}/browser/stop", h.requireAPI(h.apiBrowserStop))
	mux.HandleFunc("POST /api/sessions/{id}/browser/control", h.requireAPI(h.apiBrowserControl))
	mux.HandleFunc("GET /api/sessions/{id}/browser/actions", h.requireAPI(h.apiBrowserActions))
	mux.HandleFunc("DELETE /api/sessions/{id}/browser/sites/{site}", h.requireAPI(h.writable(h.apiBrowserRemoveSite)))
}

// browserChat is the caller's chat of the route, or nil after answering.
func (h *Hub) browserChat(w http.ResponseWriter, r *http.Request, ws *WebSession) *Session {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return nil
	}
	if h.br == nil || !(s.Kind == KindChat && !s.Concierge) && s.Kind != KindClaudeChat {
		apiError(w, http.StatusNotFound, "this session has no browser")
		return nil
	}
	return s
}

func (h *Hub) apiBrowserSession(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.browserChat(w, r, ws)
	if s == nil {
		return
	}
	sites, _ := h.br.store.Sites(s.OwnerSub, s.ID)
	if sites == nil {
		sites = []brw.SiteRow{}
	}
	out := map[string]any{"browser": h.store.SessionBrowser(s.ID), "ready": h.browserTargetFor(s.OwnerSub) != nil,
		"session": nil, "handoff": nil, "pending": nil, "sites": sites}
	if bs, err := h.br.store.LiveFor(s.OwnerSub, s.ID); err == nil {
		out["session"] = bs
		if ho, err := h.br.store.OpenHandoffOf(s.OwnerSub, bs.ID); err == nil {
			out["handoff"] = ho
		}
		if a := h.browserPending(s.ID, bs.ID); a != nil {
			out["pending"] = approvalView(a)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// apiBrowserRemoveSite takes a site back from the chat's sanctioned set.
func (h *Hub) apiBrowserRemoveSite(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.browserChat(w, r, ws)
	if s == nil {
		return
	}
	if err := h.br.store.RemoveSite(s.OwnerSub, s.ID, r.PathValue("site")); err != nil {
		apiError(w, http.StatusInternalServerError, "could not remove the site")
		return
	}
	h.store.Audit(ws.User.Sub, "browser_site_remove", s.ID+" "+r.PathValue("site"))
	w.WriteHeader(http.StatusNoContent)
}

func (h *Hub) apiBrowserStart(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.browserChat(w, r, ws)
	if s == nil {
		return
	}
	if !h.store.SessionBrowser(s.ID).On {
		apiError(w, http.StatusBadRequest, "switch the browser on for this chat first")
		return
	}
	tgt := h.browserTargetFor(s.OwnerSub)
	if tgt == nil {
		apiError(w, http.StatusServiceUnavailable, "no browser is online for you")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), browserStartWait+5*time.Second)
	defer cancel()
	bs, err := h.browserEnsure(ctx, s, tgt)
	if err != nil {
		apiError(w, http.StatusBadGateway, err.Error())
		return
	}
	h.store.Audit(ws.User.Sub, "browser_start", s.ID+" "+bs.ID)
	writeJSON(w, http.StatusOK, bs)
}

func (h *Hub) apiBrowserStop(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.browserChat(w, r, ws)
	if s == nil {
		return
	}
	h.browserStopChat(r.Context(), s, true)
	h.store.Audit(ws.User.Sub, "browser_stop", s.ID)
	w.WriteHeader(http.StatusNoContent)
}

// browserStopChat stops the chat's live browser session: the worker stops the
// instance (wait: for its answer), pending approvals are rejected and an open
// handoff is cancelled.
func (h *Hub) browserStopChat(ctx context.Context, s *Session, wait bool) {
	if h.br == nil {
		return
	}
	bs, err := h.br.store.LiveFor(s.OwnerSub, s.ID)
	if err != nil {
		return
	}
	if tgt := h.browserTargetFor(s.OwnerSub); tgt != nil && tgt.machineID == bs.MachineID {
		id := proto.NewID()
		f := &proto.BrowserStop{RequestID: id, User: tgt.user, BrowserSessionID: bs.ID}
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		if wait {
			h.browserAsk(sctx, bs.MachineID, id, f, 30*time.Second)
		} else if wc := h.worker(bs.MachineID); wc != nil {
			_ = wc.send(sctx, f)
		}
		cancel()
	}
	_ = h.br.store.End(s.OwnerSub, bs.ID, proto.BrowserStopped)
	h.browserEnded(s.OwnerSub, bs.ID, "stopped")
}

// browserLiveChat reports a chat session with a live browser.
func (h *Hub) browserLiveChat(id string) bool {
	s, err := h.store.Session(id)
	if err != nil || h.br == nil {
		return false
	}
	_, err = h.br.store.LiveFor(s.OwnerSub, id)
	return err == nil
}

// browserChatDeleted stops the browser of a chat about to be deleted (its rows go
// with the chat).
func (h *Hub) browserChatDeleted(s *Session) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	h.browserStopChat(ctx, s, false)
	h.brSafe().trip.Forget(s.ID)
}

func (h *Hub) apiBrowserControl(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.browserChat(w, r, ws)
	if s == nil {
		return
	}
	var q struct {
		Control string `json:"control"`
		Note    string `json:"note"`
	}
	if !decodeBody(w, r, &q) {
		return
	}
	q.Note = strings.TrimSpace(q.Note)
	if utf8.RuneCountInString(q.Note) > 2000 || !utf8.ValidString(q.Note) {
		apiError(w, http.StatusBadRequest, "note: at most 2000 characters")
		return
	}
	bs, err := h.br.store.LiveFor(s.OwnerSub, s.ID)
	if err != nil {
		apiError(w, http.StatusNotFound, "the browser is not open in this chat")
		return
	}
	switch q.Control {
	case proto.ControlHuman:
		h.browserTakeControl(s, bs)
	case proto.ControlAgent:
		if err := h.browserHandBack(s, bs, q.Note); err != nil {
			apiError(w, http.StatusConflict, err.Error())
			return
		}
	default:
		apiError(w, http.StatusBadRequest, `control: "human" or "agent"`)
		return
	}
	h.store.Audit(ws.User.Sub, "browser_control", s.ID+" "+q.Control)
	bs, _ = h.br.store.Session(s.OwnerSub, bs.ID)
	writeJSON(w, http.StatusOK, bs)
}

// browserTakeControl gives the person the browser: pending browser approvals are
// rejected, the model's tools answer owner_has_control, a running wait is aborted.
func (h *Hub) browserTakeControl(s *Session, bs brw.Session) {
	if bs.Control == proto.ControlHuman {
		return
	}
	h.browserRejectPending(s.OwnerSub, s.ID, bs.ID, takeControlReason)
	h.browserSetControl(s.OwnerSub, bs.ID, proto.ControlHuman)
	h.browserLog(s, bs, "takeover", "", bs.Host, proto.ControlHuman, "start", "", "", "")
}

var errBrowserPendingDecision = errors.New("an approval for a browser action is waiting: decide it first")

// browserHandBack returns the browser to the model; with an open handoff or a note,
// mado's note starts a turn.
func (h *Hub) browserHandBack(s *Session, bs brw.Session, note string) error {
	h.browserSanction(s.OwnerSub, s.ID, brw.SiteFromNote, brw.SitesInText(note))
	if h.browserPending(s.ID, bs.ID) != nil {
		return errBrowserPendingDecision
	}
	if bs.Busy != "" {
		return errors.New("a sign-in is being filled in; hand back when it is done")
	}
	ho, herr := h.br.store.OpenHandoffOf(s.OwnerSub, bs.ID)
	if herr == nil {
		_ = h.br.store.CloseHandoff(s.OwnerSub, ho.ID, brw.HandoffReturned, note)
		ho.State, ho.Note = brw.HandoffReturned, note
		h.browserPublish(bs.ID, map[string]any{"t": "handoff", "handoff": ho})
		h.browserSSE(s.ID, map[string]any{"handoff": ho})
	}
	was := bs.Control
	h.browserSetControl(s.OwnerSub, bs.ID, proto.ControlAgent)
	if was == proto.ControlHuman {
		h.browserLog(s, bs, "takeover", "", bs.Host, proto.ControlAgent, "end", "", "", "")
	}
	if herr != nil && note == "" {
		return nil
	}
	text := "The owner handed the browser back."
	if note != "" {
		text = "The owner handed the browser back: " + note
	}
	if herr == nil && ho.Reason != "" {
		text += "\n(You had asked them: " + capStr(ho.Reason, 500) + ")"
	}
	text += "\nLook at the page again with browser_look before acting: the page may have changed."
	h.tellModel(&toolApproval{SessionID: s.ID, Owner: s.OwnerSub, Doc: approvalDoc{NoteKind: browserNoteKind}}, text, false, true)
	return nil
}

func (h *Hub) apiBrowserActions(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.browserChat(w, r, ws)
	if s == nil {
		return
	}
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := h.br.store.Actions(s.OwnerSub, s.ID, before, limit)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if list == nil {
		list = []brw.ActionLog{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"actions": list, "count": h.br.store.ActionCount(s.OwnerSub, s.ID),
		"cap": brw.MaxActionsPerBrowserSession})
}
