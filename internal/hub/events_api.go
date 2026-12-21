package hub

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// The schedules page (docs/events.md): the owner lists, adds and removes their own event
// jobs. Adding there approves the brief the form showed, as approving its card would.

func init() {
	shellRoutes = append(shellRoutes, "GET /events")
}

func (h *Hub) eventUIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/events/jobs", h.requireAPI(h.apiEventJobs))
	mux.HandleFunc("POST /api/events/jobs", h.requireAPI(h.apiEventJobSet))
	mux.HandleFunc("DELETE /api/events/jobs/{name}", h.requireAPI(h.apiEventJobRemove))
	mux.HandleFunc("GET /api/events/log", h.requireAPI(h.apiEventLog))
	mux.HandleFunc("GET /api/events/preview", h.requireAPI(h.apiEventPreview))
}

// Job states as the list shows them.
const (
	jobApproved   = "approved"   // approved for the section's current version and text
	jobChanged    = "changed"    // approved once; the section or the job changed since
	jobUnapproved = "unapproved" // never approved (for example made with the CLI)
	jobBroken     = "error"      // the brief cannot be read; the next fire fails
)

type eventJobView struct {
	Name            string       `json:"name"`
	Event           string       `json:"event"`
	Page            string       `json:"page"`
	Section         string       `json:"section"`
	Kind            string       `json:"kind"`
	Item            int64        `json:"item"`
	ItemTitle       string       `json:"item_title,omitempty"`
	Profile         string       `json:"profile,omitempty"`
	Folder          string       `json:"folder,omitempty"`
	Rev             int64        `json:"rev"`
	ApprovedVersion int64        `json:"approved_version"`
	ApprovedAt      int64        `json:"approved_at,omitempty"`
	State           string       `json:"state"`
	Version         int64        `json:"version,omitempty"` // the section's current version
	Error           string       `json:"error,omitempty"`
	Last            *EventLogRow `json:"last"`
}

func (h *Hub) eventJobView(r *http.Request, j *EventJob) eventJobView {
	v := eventJobView{Name: j.Name, Event: j.Event, Page: j.Page, Section: j.Section, Kind: j.Kind, Item: j.Item,
		Profile: j.Profile, Folder: j.Folder, Rev: j.Rev, ApprovedVersion: j.ApprovedVersion, ApprovedAt: j.ApprovedAt,
		Last: h.store.lastJobLog(j)}
	if h.records != nil {
		if it, err := h.workItem(j.Owner, j.Item); err == nil {
			v.ItemTitle = sOf(dataOf(it), "title")
		}
	}
	brief, version, err := h.jobBrief(r.Context(), j)
	switch {
	case err != nil:
		v.State, v.Error = jobBroken, userMessage(err, "the brief cannot be read")
	case j.ApprovedVersion == 0:
		v.State, v.Version = jobUnapproved, version
	case j.ApprovedVersion == version && j.ApprovedHash == briefHash(brief):
		v.State, v.Version = jobApproved, version
	default:
		v.State, v.Version = jobChanged, version
	}
	return v
}

// apiEventJobs lists the caller's jobs; events_on is false when the emit route is off.
func (h *Hub) apiEventJobs(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	jobs, err := h.store.ownEventJobs(ws.User.Sub)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "could not read the jobs")
		return
	}
	out := []eventJobView{}
	for _, j := range jobs {
		out = append(out, h.eventJobView(r, j))
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": out, "events_on": h.cfg.Events.KeyRef != "", "limit": maxBrief})
}

// apiEventLog is the caller's newest log rows, newest first.
func (h *Hub) apiEventLog(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 30
	}
	rows, err := h.store.ownEventLog(ws.User.Sub, min(limit, 200))
	if err != nil {
		apiError(w, http.StatusInternalServerError, "could not read the log")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rows": rows})
}

// apiEventPreview is the brief exactly as a fire reads it.
func (h *Hub) apiEventPreview(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	q := r.URL.Query()
	j := &EventJob{Owner: ws.User.Sub, Page: strings.TrimSpace(q.Get("page")), Section: strings.TrimSpace(q.Get("section"))}
	if j.Page == "" || j.Section == "" {
		apiError(w, http.StatusBadRequest, "page and section are required")
		return
	}
	brief, version, err := h.jobBrief(r.Context(), j)
	if err != nil {
		apiError(w, http.StatusBadRequest, userMessage(err, "the brief cannot be read"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"text": brief, "version": version, "hash": briefHash(brief),
		"bytes": len(brief), "limit": maxBrief})
}

// apiEventJobSet creates or changes the caller's job and approves it for the version and
// hash the form showed, after the checks a fire makes; a changed text is refused.
func (h *Hub) apiEventJobSet(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Name    string `json:"name"`
		Event   string `json:"event"`
		Page    string `json:"page"`
		Section string `json:"section"`
		Kind    string `json:"kind"`
		Item    int64  `json:"item"`
		Profile string `json:"profile"`
		Folder  string `json:"folder"`
		Version int64  `json:"version"`
		Hash    string `json:"hash"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	sub := ws.User.Sub
	j := &EventJob{Name: strings.TrimSpace(in.Name), Event: strings.TrimSpace(in.Event), Owner: sub, Page: strings.TrimSpace(in.Page),
		Section: strings.TrimSpace(in.Section), Kind: in.Kind, Item: in.Item, Profile: strings.TrimSpace(in.Profile), Folder: in.Folder}
	if err := j.Check(); err != nil {
		apiError(w, http.StatusBadRequest, err.Error())
		return
	}
	taken := func() {
		apiError(w, http.StatusConflict, fmt.Sprintf("the name %s is in use; pick another", j.Name))
	}
	if old, err := h.store.EventJob(j.Name); err == nil && old.Owner != sub {
		taken()
		return
	}
	brief, version, err := h.jobBrief(r.Context(), j)
	if err != nil {
		apiError(w, http.StatusBadRequest, userMessage(err, "the brief cannot be read"))
		return
	}
	q := h.jobStartReq(j, brief)
	if err := h.normalizeStart(sub, &q); err != nil {
		apiError(w, http.StatusBadRequest, userMessage(err, "the job could not start"))
		return
	}
	hash := briefHash(brief)
	if version != in.Version || hash != in.Hash {
		writeJSON(w, http.StatusConflict, map[string]any{"error": fmt.Sprintf(
			"the section text changed since the preview (now v=%d); preview it again", version), "version": version})
		return
	}
	created, err := h.store.setApprovedEventJob(j, version, hash, sub)
	switch {
	case errors.Is(err, errEventJobTaken):
		taken()
		return
	case err != nil:
		h.log.Error("event job", "name", j.Name, "err", err)
		apiError(w, http.StatusInternalServerError, "could not store the job")
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{"job": h.eventJobView(r, j)})
}

// apiEventJobRemove deletes the caller's job; another user's job is "no such job".
func (h *Hub) apiEventJobRemove(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	name := r.PathValue("name")
	ok, err := h.store.removeEventJob(name, ws.User.Sub, ws.User.Sub)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "could not remove the job")
		return
	}
	if !ok {
		apiError(w, http.StatusNotFound, "no such job")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": name})
}
