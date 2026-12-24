package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	brw "github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/egress"
	"github.com/kinginu/mado/internal/proto"
)

// The owner's browser settings routes (DESIGN §36.13). Owned by the runtime track.
//
//	GET    /api/browser                          {"enabled","ready","machine","state","image","settings","allow","deny","session"}
//	PUT    /api/browser/settings                 Settings → the GET body
//	POST   /api/browser/domains                  {"list":"allow"|"deny","pattern"} → {"pattern"}
//	DELETE /api/browser/domains/{list}/{pattern} → 204
//	POST   /api/browser/stop                     → 204
//	POST   /api/browser/clear-profile            {"confirm":"clear"} → 204 (stops the instance first)
//	GET    /api/browser/destinations             {"destinations":[egress.LogEntry]}
//	GET    /api/browser/downloads                ?session_id= → {"downloads":[DownloadRow]}
//	POST   /api/browser/downloads/{id}/attach    {"session_id"} → {"file":…} (browser_downloads.go)
func (h *Hub) browserSettingsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/browser", h.requireAPI(h.apiBrowserGet))
	mux.HandleFunc("PUT /api/browser/settings", h.requireAPI(h.apiBrowserSettings))
	mux.HandleFunc("POST /api/browser/domains", h.requireAPI(h.apiBrowserDomainAdd))
	mux.HandleFunc("DELETE /api/browser/domains/{list}/{pattern}", h.requireAPI(h.apiBrowserDomainDelete))
	mux.HandleFunc("POST /api/browser/stop", h.requireAPI(h.apiBrowserOwnerStop))
	mux.HandleFunc("POST /api/browser/clear-profile", h.requireAPI(h.apiBrowserClearProfile))
	mux.HandleFunc("GET /api/browser/destinations", h.requireAPI(h.apiBrowserDestinations))
	mux.HandleFunc("GET /api/browser/downloads", h.requireAPI(h.apiBrowserDownloads))
	mux.HandleFunc("POST /api/browser/downloads/{id}/attach", h.requireAPI(h.apiBrowserAttach))
}

// How long the settings routes wait for the worker.
const (
	settingsAskWait = 10 * time.Second
	stopAskWait     = 45 * time.Second
)

// browserSettingsView is GET /api/browser.
type browserSettingsView struct {
	Enabled  bool         `json:"enabled"`
	Ready    bool         `json:"ready"`
	Machine  string       `json:"machine"`
	State    string       `json:"state"`
	Error    string       `json:"error,omitempty"`
	Image    string       `json:"image"`
	Profile  int64        `json:"profile_mb"`
	Settings brw.Settings `json:"settings"`
	Allow    []string     `json:"allow"`
	Deny     []string     `json:"deny"`
	Session  *brw.Session `json:"session"`
}

func (h *Hub) apiBrowserGet(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	if h.br == nil {
		apiError(w, http.StatusNotFound, "the browser is not set up on this hub")
		return
	}
	v, err := h.browserSettingsView(r.Context(), ws.User.Sub)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "could not read the browser settings")
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// browserSettingsView gathers the settings page: the store's rows and, when a worker
// serves the owner, its instance state (browser_query status).
func (h *Hub) browserSettingsView(ctx context.Context, owner string) (browserSettingsView, error) {
	v := browserSettingsView{Enabled: h.cfg.Browser.on(), State: proto.BrowserStopped, Allow: []string{}, Deny: []string{}}
	st, err := h.br.store.Settings(owner)
	if err != nil {
		return v, err
	}
	v.Settings = st
	allow, deny, err := h.br.store.Domains(owner)
	if err != nil {
		return v, err
	}
	if allow != nil {
		v.Allow = allow
	}
	if deny != nil {
		v.Deny = deny
	}
	if bs, err := h.br.store.LiveOf(owner); err == nil {
		v.Session = &bs
	}
	t := h.browserTargetFor(owner)
	if t == nil {
		return v, nil
	}
	v.Ready, v.Machine, v.State = true, t.machine, t.state
	id := proto.NewID()
	res, _ := h.browserAsk(ctx, t.machineID, id, &proto.BrowserQuery{RequestID: id, User: t.user, Kind: proto.QueryStatus}, settingsAskWait)
	if res != nil && res.OK {
		var q struct {
			State     string `json:"state"`
			Error     string `json:"error"`
			Image     string `json:"image"`
			ProfileMB int64  `json:"profile_mb"`
		}
		if json.Unmarshal(res.Data, &q) == nil {
			v.Image, v.Profile, v.Error = q.Image, q.ProfileMB, q.Error
			if q.State != "" {
				v.State = q.State
			}
		}
	}
	return v, nil
}

func (h *Hub) apiBrowserSettings(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	if h.br == nil {
		apiError(w, http.StatusNotFound, "the browser is not set up on this hub")
		return
	}
	var st brw.Settings
	if !decodeBody(w, r, &st) {
		return
	}
	if err := h.br.store.PutSettings(ws.User.Sub, st); err != nil {
		var be brw.Error
		if errors.As(err, &be) {
			apiError(w, http.StatusBadRequest, string(be))
			return
		}
		apiError(w, http.StatusInternalServerError, "could not store the settings")
		return
	}
	h.store.Audit(ws.User.Sub, "browser_settings", fmt.Sprintf("new_chats_on=%t quality=%d any_site=%t trusted=%d", st.NewChatsOn, st.Quality,
		st.AnySite, len(st.TrustedSites)))
	h.apiBrowserGet(w, r, ws)
}

func (h *Hub) apiBrowserDomainAdd(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	if h.br == nil {
		apiError(w, http.StatusNotFound, "the browser is not set up on this hub")
		return
	}
	var in struct {
		List    string `json:"list"`
		Pattern string `json:"pattern"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	p, err := h.br.store.AddDomain(ws.User.Sub, in.List, in.Pattern)
	if err != nil {
		var be brw.Error
		if errors.As(err, &be) {
			apiError(w, http.StatusBadRequest, string(be))
			return
		}
		apiError(w, http.StatusInternalServerError, "could not store the domain")
		return
	}
	h.store.Audit(ws.User.Sub, "browser_domain_add", in.List+" "+p)
	h.browserPushRules(r.Context(), ws.User.Sub)
	writeJSON(w, http.StatusOK, map[string]string{"pattern": p})
}

func (h *Hub) apiBrowserDomainDelete(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	if h.br == nil {
		apiError(w, http.StatusNotFound, "the browser is not set up on this hub")
		return
	}
	list := r.PathValue("list")
	if list != brw.ListAllow && list != brw.ListDeny {
		apiError(w, http.StatusNotFound, "no such list")
		return
	}
	if err := h.br.store.RemoveDomain(ws.User.Sub, list, r.PathValue("pattern")); err != nil {
		if errors.Is(err, brw.ErrNotFound) {
			apiError(w, http.StatusNotFound, "no such domain")
			return
		}
		apiError(w, http.StatusInternalServerError, "could not remove the domain")
		return
	}
	h.store.Audit(ws.User.Sub, "browser_domain_remove", list+" "+r.PathValue("pattern"))
	h.browserPushRules(r.Context(), ws.User.Sub)
	w.WriteHeader(http.StatusNoContent)
}

// browserPushRules gives a live instance the owner's changed lists: browser_start
// again for the attached session, which on the worker only replaces the proxy's
// rules. A failure is logged; the next start carries the lists anyway.
func (h *Hub) browserPushRules(ctx context.Context, owner string) {
	bs, err := h.br.store.LiveOf(owner)
	if err != nil {
		return
	}
	t := h.browserTargetFor(owner)
	if t == nil || t.machineID != bs.MachineID {
		return
	}
	id := proto.NewID()
	res, code := h.browserAsk(ctx, t.machineID, id, &proto.BrowserStart{RequestID: id, User: t.user, BrowserSessionID: bs.ID,
		SessionID: bs.SessionID, Control: bs.Control, Policy: h.browserPolicy(owner, bs.SessionID)}, settingsAskWait)
	if res == nil || !res.OK {
		h.log.Warn("browser: pushing the domain lists failed", "code", code)
	}
}

// browserStopOwner stops the owner's instance (and clears its profile) and ends the
// live browser session.
func (h *Hub) browserStopOwner(w http.ResponseWriter, r *http.Request, ws *WebSession, clear bool) {
	if h.br == nil {
		apiError(w, http.StatusNotFound, "the browser is not set up on this hub")
		return
	}
	t := h.browserTargetFor(ws.User.Sub)
	if t == nil {
		apiError(w, http.StatusServiceUnavailable, "no browser machine is online")
		return
	}
	bsid := ""
	if bs, err := h.br.store.LiveOf(ws.User.Sub); err == nil {
		bsid = bs.ID
	}
	id := proto.NewID()
	res, code := h.browserAsk(r.Context(), t.machineID, id, &proto.BrowserStop{RequestID: id, User: t.user, BrowserSessionID: bsid,
		ClearProfile: clear}, stopAskWait)
	if res == nil || !res.OK {
		if code == "" && res != nil {
			code = res.Code
		}
		apiError(w, http.StatusBadGateway, "the browser machine did not stop the browser ("+code+")")
		return
	}
	if bsid != "" {
		_ = h.br.store.End(ws.User.Sub, bsid, proto.BrowserStopped)
		h.browserForget(bsid)
		if bs, err := h.br.store.Session(ws.User.Sub, bsid); err == nil {
			h.browserPublish(bsid, map[string]any{"t": "state", "session": bs})
		}
	}
	action := "browser_stop"
	if clear {
		action = "browser_clear_profile"
	}
	h.store.Audit(ws.User.Sub, action, t.machine)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Hub) apiBrowserOwnerStop(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	h.browserStopOwner(w, r, ws, false)
}

func (h *Hub) apiBrowserClearProfile(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Confirm string `json:"confirm"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Confirm != "clear" {
		apiError(w, http.StatusBadRequest, `send {"confirm":"clear"} to delete the browser profile`)
		return
	}
	h.browserStopOwner(w, r, ws, true)
}

func (h *Hub) apiBrowserDestinations(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	if h.br == nil {
		apiError(w, http.StatusNotFound, "the browser is not set up on this hub")
		return
	}
	t := h.browserTargetFor(ws.User.Sub)
	if t == nil {
		writeJSON(w, http.StatusOK, map[string]any{"destinations": []egress.LogEntry{}, "offline": true})
		return
	}
	id := proto.NewID()
	res, code := h.browserAsk(r.Context(), t.machineID, id, &proto.BrowserQuery{RequestID: id, User: t.user,
		Kind: proto.QueryDestinations, Args: json.RawMessage(`{"n":200}`)}, settingsAskWait)
	if res == nil || !res.OK {
		apiError(w, http.StatusBadGateway, "the browser machine did not answer ("+code+")")
		return
	}
	var out struct {
		Destinations []egress.LogEntry `json:"destinations"`
	}
	if json.Unmarshal(res.Data, &out) != nil {
		apiError(w, http.StatusBadGateway, "the browser machine sent a bad answer")
		return
	}
	if out.Destinations == nil {
		out.Destinations = []egress.LogEntry{}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Hub) apiBrowserDownloads(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	if h.br == nil {
		apiError(w, http.StatusNotFound, "the browser is not set up on this hub")
		return
	}
	sid := r.URL.Query().Get("session_id")
	if sid != "" && !proto.ValidSessionID(sid) {
		apiError(w, http.StatusBadRequest, "bad session_id")
		return
	}
	list, err := h.br.store.Downloads(ws.User.Sub, sid)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "could not list the downloads")
		return
	}
	if list == nil {
		list = []brw.DownloadRow{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"downloads": list})
}

// apiBrowserAttach checks the ids and hands over to browserAttachDownload (cdp-view).
func (h *Hub) apiBrowserAttach(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	if h.br == nil {
		apiError(w, http.StatusNotFound, "the browser is not set up on this hub")
		return
	}
	var in struct {
		SessionID string `json:"session_id"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if !proto.ValidSessionID(in.SessionID) {
		apiError(w, http.StatusNotFound, "no such chat")
		return
	}
	s, err := h.store.Session(in.SessionID)
	if err != nil || s.OwnerSub != ws.User.Sub {
		apiError(w, http.StatusNotFound, "no such chat")
		return
	}
	id := r.PathValue("id")
	var row *brw.DownloadRow
	if list, err := h.br.store.Downloads(ws.User.Sub, s.ID); err == nil {
		for i := range list {
			if list[i].ID == id { // a download of this chat goes to this chat only
				row = &list[i]
			}
		}
	}
	if row == nil {
		apiError(w, http.StatusNotFound, "no such download")
		return
	}
	bs, err := h.br.store.Session(ws.User.Sub, row.BrowserSessionID)
	if err != nil {
		apiError(w, http.StatusNotFound, "no such download")
		return
	}
	fileID, err := h.browserAttachDownload(r.Context(), s, bs, id)
	if err != nil {
		apiError(w, http.StatusBadGateway, userMessage(err, "could not attach the download"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"file": map[string]any{"id": fileID, "name": row.Name, "mime": row.MIME, "size": row.Size}})
}
