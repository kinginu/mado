package hub

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	brw "github.com/kinginu/mado/internal/browser"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/render"
	"github.com/kinginu/mado/internal/toolname"
)

// The JSON API for the SPA (DESIGN §17.5). Cookie auth; every non-GET request needs a
// same-origin Origin header and the X-CSRF-Token header (its value is in GET /api/me).

func (h *Hub) apiRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/me", h.requireAPI(h.apiMe))
	mux.HandleFunc("GET /api/sessions", h.requireAPI(h.apiSessions))
	mux.HandleFunc("POST /api/sessions", h.requireAPI(h.apiCreateSession))
	mux.HandleFunc("GET /api/sessions/{id}", h.requireAPI(h.apiSession))
	mux.HandleFunc("PATCH /api/sessions/{id}", h.requireAPI(h.apiPatchSession))
	mux.HandleFunc("POST /api/sessions/{id}/title/suggest", h.requireAPI(h.apiSuggestTitle))
	mux.HandleFunc("DELETE /api/sessions/{id}", h.requireAPI(h.apiDeleteSession))
	mux.HandleFunc("GET /api/sessions/{id}/blocks", h.requireAPI(h.apiBlocks))
	mux.HandleFunc("POST /api/sessions/{id}/send", h.requireAPI(h.writable(h.apiSend)))
	mux.HandleFunc("POST /api/sessions/{id}/approve", h.requireAPI(h.writable(h.apiApprove)))
	mux.HandleFunc("POST /api/sessions/{id}/interrupt", h.requireAPI(h.writable(h.apiInterrupt)))
	mux.HandleFunc("POST /api/sessions/{id}/stop", h.requireAPI(h.writable(h.apiStop)))
	mux.HandleFunc("POST /api/sessions/{id}/resume", h.requireAPI(h.apiResume))
	mux.HandleFunc("POST /api/sessions/{id}/seen", h.requireAPI(h.apiSessionSeen))
	mux.HandleFunc("POST /api/sessions/{id}/plans/{plan_id}", h.requireAPI(h.apiPlanDecision))
	mux.HandleFunc("GET /api/machines", h.requireAPI(h.apiMachines))
	mux.HandleFunc("DELETE /api/machines/{name}", h.requireAdminAPI(h.apiRemoveMachine))
	mux.HandleFunc("GET /api/profiles", h.requireAPI(h.apiProfiles))
	mux.HandleFunc("GET /api/chat/models", h.requireAPI(h.apiChatModels))
	mux.HandleFunc("POST /api/files", h.requireAPI(h.apiUpload))
	mux.HandleFunc("DELETE /api/files/{id}", h.requireAPI(h.apiDeleteFile))
	mux.HandleFunc("GET /files/{id}", h.requireUser(h.handleFile))
	mux.HandleFunc("GET /api/usage", h.requireAPI(h.apiUsage))
	mux.HandleFunc("GET /api/usage.csv", h.requireAPI(h.apiUsageCSV))
	mux.HandleFunc("GET /api/admin/users", h.requireAdminAPI(h.apiAdminUsers))
	mux.HandleFunc("PATCH /api/admin/users/{sub}", h.requireAdminAPI(h.apiAdminPatchUser))
	mux.HandleFunc("GET /api/audit", h.requireAPI(h.apiAudit))
	mux.HandleFunc("GET /api/admin/profiles", h.requireAdminAPI(h.apiAdminProfiles))
	mux.HandleFunc("POST /api/admin/profiles", h.requireAdminAPI(h.apiAdminSaveProfile))
	mux.HandleFunc("POST /api/admin/chat-models", h.requireAdminAPI(h.apiAdminSaveChatModel))
	// Overrides of hub.toml entries (DESIGN §28). Price model ids contain '/', so
	// prices take the model as a query parameter.
	mux.HandleFunc("DELETE /api/admin/profiles/{name}/override", h.requireAdminAPI(h.apiAdminRevertProfile))
	mux.HandleFunc("DELETE /api/admin/chat-models/{name}/override", h.requireAdminAPI(h.apiAdminRevertChatModel))
	mux.HandleFunc("POST /api/admin/prices", h.requireAdminAPI(h.apiAdminSavePrice))
	mux.HandleFunc("DELETE /api/admin/prices/override", h.requireAdminAPI(h.apiAdminRevertPrice))
	mux.HandleFunc("DELETE /api/admin/prices", h.requireAdminAPI(h.apiAdminDeletePrice))
	mux.HandleFunc("POST /api/admin/settings", h.requireAdminAPI(h.apiAdminSaveSetting))
	mux.HandleFunc("DELETE /api/admin/settings/{key}/override", h.requireAdminAPI(h.apiAdminRevertSetting))
	mux.HandleFunc("GET /api/admin/upstream-models", h.requireAdminAPI(h.apiAdminUpstreamModels))
	mux.HandleFunc("GET /api/admin/history", h.requireAdminAPI(h.apiHistory))
	mux.HandleFunc("GET /api/admin/history/{id}", h.requireAdminAPI(h.apiHistoryFile))
	mux.HandleFunc("POST /api/admin/history/{id}/resume", h.requireAdminAPI(h.apiHistoryResume))
	mux.HandleFunc("POST /api/admin/history/rescan", h.requireAdminAPI(h.apiHistoryRescan))
	mux.HandleFunc("POST /api/admin/enroll", h.requireAdminAPI(h.apiEnroll))
	h.inboxRoutes(mux)
	h.recordRoutes(mux)   // records (DESIGN §29.6)
	h.fileRoutes(mux)     // the file viewer (DESIGN §27)
	h.filesTabRoutes(mux) // the Files tab (DESIGN §40.2)
	// M22 and M23 (DESIGN §25.3, §26.2).
	mux.HandleFunc("POST /api/sessions/{id}/mode", h.requireAPI(h.writable(h.apiSetMode)))
	mux.HandleFunc("POST /api/sessions/{id}/auto_resume", h.requireAPI(h.writable(h.apiAutoResume)))
	// The location history (DESIGN §30.9).
	h.locationRoutes(mux)
	h.basemapRoutes(mux) // DESIGN §30.12
	// Chat digests as records (DESIGN §29.10).
	h.chatDigestRoutes(mux)
	// Approvals for chat tools and Web Push (DESIGN §31.5).
	h.approvalRoutes(mux)
	// The knowledge base (DESIGN §33.11).
	h.kbRoutes(mux)
	h.projectRoutes(mux) // projects (DESIGN §37.3)
	h.navRoutes(mux)     // mounts, map folders, people (DESIGN §41)
	h.archiveRoutes(mux) // project archives (DESIGN §38)
	h.workRoutes(mux)    // work items and attempts (DESIGN §39)
	h.basisRoutes(mux)   // the basis of statements (DESIGN §39.7)
	// The complete session record: lookup, storage, ingestion status (DESIGN §34.10).
	h.sessionRecordRoutes(mux)
	h.eventRoutes(mux) // `mado event emit` (docs/events.md)
	h.shareRoutes(mux) // share links and export: browser only, no tool
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func apiError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// userMessage is the text of a userError (or a chat refusal); anything else is a
// generic message so internal errors are not shown.
func userMessage(err error, fallback string) string {
	var ue userError
	var ce chat.UserError
	var be budgetError
	switch {
	case errors.As(err, &ue):
		return string(ue)
	case errors.As(err, &be):
		return string(be)
	case errors.As(err, &ce):
		return string(ce)
	}
	return fallback
}

// requireAPI is requireUser for JSON: 401 instead of a redirect, and the Origin and
// X-CSRF-Token checks on every non-GET request.
func (h *Hub) requireAPI(next func(http.ResponseWriter, *http.Request, *WebSession)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ws := h.webSession(r)
		if ws == nil {
			apiError(w, http.StatusUnauthorized, "not logged in")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !h.sameOrigin(r.Header.Get("Origin")) {
				apiError(w, http.StatusForbidden, "bad origin")
				return
			}
			tok := r.Header.Get("X-CSRF-Token")
			if tok == "" || subtle.ConstantTimeCompare([]byte(tok), []byte(ws.CSRF)) != 1 {
				apiError(w, http.StatusForbidden, "bad csrf token")
				return
			}
		}
		next(w, r, ws)
	}
}

// sameOrigin requires an Origin equal to base_url's scheme and host.
func (h *Hub) sameOrigin(o string) bool {
	if o == "" {
		return false
	}
	ou, err := url.Parse(o)
	bu, _ := url.Parse(h.cfg.BaseURL)
	return err == nil && strings.EqualFold(ou.Host, bu.Host) && ou.Scheme == bu.Scheme
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
		apiError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

// apiOwnSession is ownSession with JSON errors.
func (h *Hub) apiOwnSession(w http.ResponseWriter, r *http.Request, ws *WebSession) *Session {
	id := r.PathValue("id")
	if !proto.ValidSessionID(id) {
		apiError(w, http.StatusNotFound, "no such session")
		return nil
	}
	s, err := h.store.Session(id)
	if err != nil || s.OwnerSub != ws.User.Sub {
		apiError(w, http.StatusNotFound, "no such session")
		return nil
	}
	return s
}

func (h *Hub) apiMe(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	writeJSON(w, http.StatusOK, map[string]any{"sub": ws.User.Sub, "email": ws.User.Email, "name": ws.User.Name,
		"is_admin": ws.User.IsAdmin, "csrf": ws.CSRF, "chat_enabled": h.cfg.Chat.Enabled, "currency": h.cfg.Budgets.Currency,
		"concierge": h.cfg.Chat.Enabled && h.conciergeModel() != "",
		"inbox":     h.inbox != nil,
		"records":   h.records != nil, "timezone": h.userTZ(ws.User.Sub), "timezone_default": h.cfg.Records.Timezone,
		"budget": h.userBudgetState(ws.User.Sub), "push": h.push != nil, "kb": h.kb != nil,
		"browser":     h.br != nil && h.cfg.Browser.on(), // DESIGN §36.13
		"claude_chat": h.claudeChatInfo(),                // DESIGN §35
		"locale":      h.store.UserLocale(ws.User.Sub), "theme": h.store.UserTheme(ws.User.Sub),
		"mounts": h.mounts(ws.User.Sub), "folder_order": h.folderOrder(ws.User.Sub)}) // DESIGN §41.3
}

// uiLocales are the languages the SPA has tables for (ui/locales).
var uiLocales = []string{"en", "ja"}

// uiThemes are the colour theme settings (DESIGN §40).
var uiThemes = []string{"system", "light", "dark"}

type apiSessionView struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	State     string `json:"state"`
	LastError string `json:"last_error,omitempty"`
	CreatedAt string `json:"created_at"`
	// LastActivity: the newest event's time (Unix ms), what the session list is ordered by.
	LastActivity   int64  `json:"last_activity"`
	Machine        string `json:"machine,omitempty"`
	MachineID      string `json:"machine_id,omitempty"`
	Online         bool   `json:"online"`
	CWD            string `json:"cwd,omitempty"`
	Profile        string `json:"profile,omitempty"`
	MainModel      string `json:"main_model,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
	// MadoAuto: permission mode auto on a router profile, run by mado's policy (§18).
	// auto on a subscription profile is Claude Code's own auto mode (§25.1).
	MadoAuto bool   `json:"mado_auto,omitempty"`
	Model    string `json:"model,omitempty"`
	System   string `json:"system,omitempty"`
	Running  bool   `json:"running"`
	Models   string `json:"models,omitempty"` // code: the session list's model column
	// Concierge: a chat session run as mado's concierge (DESIGN §20).
	Concierge bool `json:"concierge,omitempty"`
	// Resumable: a stopped code session with a claude conversation id (POST .../resume).
	Resumable bool `json:"resumable"`
	// ResumedBy and ResumedFrom link a resume chain (DESIGN §21.6).
	ResumedBy   string `json:"resumed_by,omitempty"`
	ResumedFrom string `json:"resumed_from,omitempty"`
	// ProfileKind (code): router or subscription, for the mode labels (DESIGN §25.4).
	ProfileKind string `json:"profile_kind,omitempty"`
	// Rate limits (code, DESIGN §26): the latest rate_limit_info as Claude Code sent
	// it; while limited the reset (unix seconds) and window; the auto-resume switch.
	RateLimit    json.RawMessage `json:"rate_limit,omitempty"`
	LimitedUntil int64           `json:"limited_until"` // always sent: the SPA merges views
	LimitedType  string          `json:"limited_type"`
	AutoResume   bool            `json:"auto_resume"`
	// The complete session record (DESIGN §34): origin "external" for a session
	// ingested from a Claude Code transcript (read-only), its last line's time and the
	// bytes its events take on the hub.
	Origin  string `json:"origin,omitempty"`
	EndedAt string `json:"ended_at,omitempty"`
	Bytes   int64  `json:"bytes,omitempty"`
	// Backend (chats, DESIGN §35): "claude" for a Claude Code chat, "light" for the
	// hub's runner; Scope is the chat's knowledge scope.
	Backend string `json:"backend,omitempty"`
	Scope   *Scope `json:"scope,omitempty"`
	// The primary project (a project page, DESIGN §37.3) and, until the first message,
	// the context the session will be told about.
	Project      string       `json:"project,omitempty"`
	ProjectTitle string       `json:"project_title,omitempty"`
	Context      []ContextRef `json:"context,omitempty"`
	// Home is the folder the session belongs to (DESIGN §41.2), "" when unfiled.
	Home string `json:"home,omitempty"`
	// Done is the owner's done mark; Item the work item of the session's attempt (§41.7).
	Done bool  `json:"done,omitempty"`
	Item int64 `json:"item,omitempty"`
	// Unread: finished with events the owner has not seen; the session list only.
	Unread bool `json:"unread,omitempty"`
	// StartedFrom is the session that started this one, newest links of both chains (§41.9).
	StartedFrom string `json:"started_from,omitempty"`
	// Browser (chats, DESIGN §36.13): the switch and allowlist; BrowserReady says a
	// browser worker is online for the owner and the hub offers the browser.
	Browser      *SessionBrowser `json:"browser,omitempty"`
	BrowserReady bool            `json:"browser_ready,omitempty"`
}

func (h *Hub) sessionView(s *Session) apiSessionView {
	v := apiSessionView{ID: s.ID, Kind: s.Kind, Title: s.Title, State: s.State, LastError: s.LastError, CreatedAt: s.CreatedAt,
		LastActivity: s.LastActivity, ResumedBy: s.ResumedBy, ResumedFrom: s.ResumedFrom, Origin: s.Origin, EndedAt: s.LastTS, Bytes: s.Bytes}
	if s.IsChat() {
		v.Model, v.System, v.Running, v.Online, v.Concierge = s.Model, s.System, h.runner.Running(s.ID), true, s.Concierge
		if s.Kind == KindChat && !s.Concierge {
			sc := h.store.SessionScope(s.ID)
			v.Backend, v.Scope = BackendLight, &sc
			h.browserView(s, &v)
		}
		return v
	}
	if s.Kind == KindClaudeChat {
		sc := h.store.SessionScope(s.ID)
		v.Backend, v.Scope = BackendClaude, &sc
		h.browserView(s, &v)
	}
	v.Machine, v.MachineID, v.Online, v.CWD, v.Profile, v.MainModel, v.PermissionMode =
		s.MachineName, s.MachineID, h.online(s.MachineID), s.CWD, s.ProfileName, s.MainModel, s.PermissionMode
	v.Running = s.State == proto.StateRunning || s.State == proto.StateWaitingApproval
	if s.Origin != OriginExternal { // a recorded session has its model in main_model
		v.Models = h.sessionModels(s.ID).Short()
	}
	v.MadoAuto = h.madoAuto(s)
	v.Resumable = canResume(s)
	if p, err := h.store.Profile(s.ProfileName); err == nil {
		v.ProfileKind = p.Kind
	}
	if s.RateLimit != "" && json.Valid([]byte(s.RateLimit)) {
		v.RateLimit = json.RawMessage(s.RateLimit)
	}
	v.LimitedUntil, v.LimitedType, v.AutoResume = s.LimitedUntil, s.LimitedType, s.AutoResume
	return v
}

func (h *Hub) apiSessions(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ss, err := h.store.SessionsByOwner(ws.User.Sub)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	all := r.URL.Query().Get("all") == "1"
	out := make([]apiSessionView, 0, len(ss))
	places, titles := h.store.ownerPlaces(ws.User.Sub), h.projectTitles(r.Context(), ws.User.Sub)
	folders := h.sessionFolders(r.Context(), ws.User.Sub)
	done, items, from := h.store.ownerDone(ws.User.Sub), h.sessionItems(ws.User.Sub), h.startedFromMap(ws.User.Sub)
	unseen := h.store.ownerUnseen(ws.User.Sub)
	for _, s := range ss {
		if s.ResumedBy != "" && !all {
			continue // continued by a newer session in the chain (§21.6)
		}
		v := h.sessionView(s)
		h.withProject(r.Context(), &v, s, places[s.ID], titles, folders)
		v.Done, v.Item, v.StartedFrom = done[s.ID], items[s.ID], from[s.ID]
		v.Unread = sessionUnread(&v, unseen[s.ID])
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

func (h *Hub) apiCreateSession(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var q struct {
		Kind           string `json:"kind"`
		Machine        string `json:"machine"` // id or name
		CWD            string `json:"cwd"`
		Profile        string `json:"profile"`
		MainModel      string `json:"main_model"`
		PermissionMode string `json:"permission_mode"`
		Model          string `json:"model"`
		System         string `json:"system"`
		Title          string `json:"title"`
		Concierge      bool   `json:"concierge"` // with kind chat: mado's concierge (DESIGN §20)
		// Backend (kind chat, DESIGN §35): "claude" or "light" (the default for the
		// API; the SPA's form preselects claude); Scope applies to both.
		Backend string `json:"backend"`
		Scope   Scope  `json:"scope"`
		// Project (DESIGN §37.3): a project page id; Context replaces its default chips.
		Project string        `json:"project"`
		Context *[]ContextRef `json:"context"`
		// Home (DESIGN §41.2): a folder path; ignored when Project is given.
		Home    string         `json:"home"`
		Browser SessionBrowser `json:"browser"` // DESIGN §36.13
	}
	if !decodeBody(w, r, &q) {
		return
	}
	if err := checkHome(strings.Trim(strings.TrimSpace(q.Home), "/")); err != nil {
		apiError(w, http.StatusBadRequest, userMessage(err, "bad home"))
		return
	}
	if q.Project != "" {
		if _, err := h.projectPage(r.Context(), ws.User.Sub, q.Project); err != nil {
			apiError(w, http.StatusBadRequest, "project: "+userMessage(err, "no such project page"))
			return
		}
	}
	var id string
	var err error
	switch q.Kind {
	case KindChat, KindClaudeChat:
		switch {
		case q.Concierge:
			id, err = h.newConciergeSession(ws, q.Title)
		case q.Kind == KindClaudeChat || q.Backend == BackendClaude:
			id, err = h.newClaudeChat(r.Context(), ws, claudeChatReq{Profile: q.Profile, Model: q.MainModel, Title: q.Title, Scope: q.Scope,
				Browser: q.Browser})
		case q.Backend != "" && q.Backend != BackendLight:
			err = userError(`backend must be "claude" or "light"`)
		default:
			if err = q.Scope.Normalize(); err == nil {
				err = q.Browser.Normalize()
			}
			if err == nil {
				id, err = h.newChatSession(ws, q.Model, q.System, q.Title)
			}
			if err == nil {
				err = h.store.SetSessionScope(id, q.Scope)
			}
			if err == nil {
				err = h.store.SetSessionBrowser(id, q.Browser)
			}
		}
	case KindCode, "":
		req := newSessionReq{Project: q.CWD, Profile: q.Profile, Model: q.MainModel, Mode: q.PermissionMode, Title: q.Title}
		if _, merr := h.store.Machine(q.Machine); merr == nil {
			req.MachineID = q.Machine
		} else {
			req.MachineName = q.Machine
		}
		if req.Profile == "" {
			req.Profile = "subscription"
		}
		id, err = h.newSession(r.Context(), ws, req)
	default:
		err = userError(`kind must be "code" or "chat"`)
	}
	if err != nil {
		apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "could not create session"))
		return
	}
	if q.Project == "" && q.Home != "" {
		err = h.startHome(r.Context(), ws.User.Sub, id, q.Home, q.Context)
	} else {
		err = h.startProject(r.Context(), ws.User.Sub, id, q.Project, q.Context)
	}
	if err != nil {
		h.log.Warn("session project", "session", id, "err", err)
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

func (h *Hub) apiSession(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	v := h.sessionView(s)
	h.withProject(r.Context(), &v, s, h.store.placeOf(s.ID), nil, nil)
	h.withContext(&v, s)
	h.withMarks(&v, s)
	out := map[string]any{"session": v, "usage": h.store.SessionUsage(s.ID)}
	out["can_suggest_title"] = h.canSuggestTitle(s) // DESIGN §41.8
	if s.Kind == KindClaudeChat {
		h.claudeChatDetail(s, ws, out) // DESIGN §35
	}
	if s.IsChat() {
		out["month_usage"] = h.store.MonthUsage(ws.User.Sub, monthOf(time.Now()))
		fs, _ := h.store.ReferencedSessionFiles(s.ID)
		list := make([]map[string]any, 0, len(fs))
		for _, f := range fs {
			list = append(list, fileJSON(&f))
		}
		out["files"] = list
		out["tools"] = h.toolsFor(h.sessionToolCtx(s)).Names() // the registry (DESIGN §35)
		if s.Concierge {
			out["spawned"] = h.spawnedViews(s)
		}
		if s.Kind == KindDigest {
			out["tools"] = []string{toolname.ProposeTask}
		}
	} else {
		out["models"] = h.sessionModels(s.ID)
		if s.Kind == KindDigest {
			out["tools"] = []string{toolname.ProposeTask} // a claude digest job (DESIGN §23.6)
		}
		pending, _ := h.store.PendingApprovals(s.ID)
		out["pending_approvals"] = len(pending)
		if s.Origin == OriginExternal {
			out["summary"] = h.summary(s, true) // DESIGN §34.10
		}
		if h.autoSwitchable(s) {
			out["auto"] = h.autoView(s)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Hub) apiPatchSession(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	var q struct {
		Title *string `json:"title"`
		Model *string `json:"model"` // chat only: the composer's model picker
		Auto  *bool   `json:"auto"`  // router code sessions only: the policy switch (§18.1, §18.6)
		Scope *Scope  `json:"scope"` // chats: the knowledge scope (DESIGN §35)
		// The primary project ("" clears) and the context chips (DESIGN §37.3).
		Project *string       `json:"project"`
		Context *[]ContextRef `json:"context"`
		Home    *string       `json:"home"` // a folder ("" unfiles; DESIGN §41.2)
		Done    *bool         `json:"done"` // the owner's done mark (§41.7)
		// Browser is a chat's browser switch and allowlist (DESIGN §36.13).
		Browser *SessionBrowser `json:"browser"`
	}
	if !decodeBody(w, r, &q) {
		return
	}
	if q.Auto != nil {
		if !h.autoSwitchable(s) {
			apiError(w, http.StatusBadRequest, "only a router-profile code session has the auto switch")
			return
		}
		var err error
		if *q.Auto && s.PermissionMode != "auto" {
			// Mid-session switch (§18.6): the running claude keeps its mode; a resume
			// starts it in acceptEdits through claudeMode.
			err = h.store.EnableSessionAuto(s.ID)
			s.PermissionMode = "auto"
		} else {
			err = h.store.SetSessionAuto(s.ID, *q.Auto)
		}
		if err != nil {
			apiError(w, http.StatusInternalServerError, "internal error")
			return
		}
		h.store.Audit(ws.User.Sub, "session_auto", s.ID+" "+strconv.FormatBool(*q.Auto))
		s.AutoPolicy = *q.Auto
	}
	if q.Scope != nil {
		if err := h.setChatScope(r.Context(), ws, s, *q.Scope); err != nil {
			apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "internal error"))
			return
		}
	}
	if q.Project != nil {
		if err := h.setSessionProject(r.Context(), ws, s, *q.Project); err != nil {
			apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "internal error"))
			return
		}
	}
	if q.Home != nil && q.Project == nil {
		if err := h.patchHome(r.Context(), ws, s, *q.Home); err != nil {
			apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "internal error"))
			return
		}
	}
	if q.Done != nil {
		if err := h.markDone(ws.User.Sub, s, *q.Done, "session_done"); err != nil {
			apiError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	if q.Context != nil {
		refs, err := normalizeContext(*q.Context)
		if err == nil {
			err = h.store.SetSessionContext(s.ID, refs)
		}
		if err != nil {
			apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "internal error"))
			return
		}
	}
	if q.Browser != nil {
		if err := h.setChatBrowser(r.Context(), ws, s, *q.Browser); err != nil {
			apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "internal error"))
			return
		}
	}
	if q.Model != nil && *q.Model != s.Model {
		if !s.IsChat() {
			apiError(w, http.StatusBadRequest, "only a chat session can switch models")
			return
		}
		if !slices.ContainsFunc(h.chatModels(), func(m chat.Model) bool { return m.Name == *q.Model }) {
			apiError(w, http.StatusBadRequest, "unknown chat model")
			return
		}
		if err := h.store.SetSessionModel(s.ID, *q.Model); err != nil {
			apiError(w, http.StatusInternalServerError, "internal error")
			return
		}
		h.store.Audit(ws.User.Sub, "session_model", s.ID+" "+*q.Model)
		s.Model = *q.Model
	}
	if q.Title != nil {
		t := strings.TrimSpace(*q.Title)
		if utf8.RuneCountInString(t) > 120 || !utf8.ValidString(t) {
			apiError(w, http.StatusBadRequest, "title too long")
			return
		}
		if err := h.store.SetSessionTitle(s.ID, t); err != nil {
			apiError(w, http.StatusInternalServerError, "internal error")
			return
		}
		s.Title = t
	}
	v := h.sessionView(s)
	h.withProject(r.Context(), &v, s, h.store.placeOf(s.ID), nil, nil)
	h.withContext(&v, s)
	h.withMarks(&v, s)
	out := map[string]any{"session": v}
	if h.autoSwitchable(s) {
		out["auto"] = h.autoView(s)
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Hub) apiDeleteSession(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	if s.IsChat() {
		h.stopTurn(s)
		h.runner.Wait(s.ID)
	} else if s.State != proto.StateExited && s.State != proto.StateDetached {
		apiError(w, http.StatusConflict, "stop the session first")
		return
	}
	h.store.deleteSessionOpts(s.ID) // DESIGN §35
	h.browserSessionDeleted(s)      // DESIGN §36
	orphans, err := h.store.DeleteSession(s.ID)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	for _, sha := range orphans {
		if err := h.blobs.Remove(sha); err != nil {
			h.log.Warn("remove blob", "err", err)
		}
	}
	h.models.mu.Lock()
	delete(h.models.accs, s.ID)
	h.models.mu.Unlock()
	h.store.Audit(ws.User.Sub, "session_delete", s.ID)
	w.WriteHeader(http.StatusNoContent)
}

// apiBlock is one rendered block (DESIGN §17.5). html is set for user and assistant
// text (goldmark output, sanitized); the client escapes every other field.
type apiBlock struct {
	Seq      int64  `json:"seq"`
	Kind     string `json:"kind"`
	Label    string `json:"label"`
	Op       string `json:"op,omitempty"` // a hub tool call: what it did (render/toolop.go)
	HTML     string `json:"html,omitempty"`
	Text     string `json:"text"`
	Detail   string `json:"detail,omitempty"`
	IsError  bool   `json:"is_error"`
	Subagent bool   `json:"subagent"`
	Parent   string `json:"parent,omitempty"`
	ToolID   string `json:"tool_id,omitempty"`
	Agent    string `json:"agent,omitempty"`
	Model    string `json:"model,omitempty"`
	Noise    bool   `json:"noise"`
	Delta    int    `json:"delta,omitempty"`   // thinking_tokens
	FileID   string `json:"file_id,omitempty"` // file
	Mime     string `json:"mime,omitempty"`    // file
	Origin   string `json:"origin,omitempty"`  // file: "generated" for a tool's image
	PlanID   string `json:"plan_id,omitempty"` // plan: the concierge's plan card (DESIGN §20.3)
	Plan     any    `json:"plan,omitempty"`    // plan: its current state
	// record_type: a proposed record type card and its current state (DESIGN §29.5).
	ProposalID string `json:"proposal_id,omitempty"`
	Proposal   any    `json:"proposal,omitempty"`
	// tool_approval: a chat tool's approval card and its current state (DESIGN §31).
	ApprovalID string `json:"approval_id,omitempty"`
	Approval   any    `json:"approval,omitempty"`
	// Elided: the event's large bodies are previews; GET .../events/{seq} has them (§34.6).
	Elided bool `json:"elided,omitempty"`
	// Full: detail is cut; GET .../events/{seq}/body?part= pages the whole body (§34.10).
	Full *apiFull `json:"full,omitempty"`
}

// apiFull points at a cut detail: the block's index in the event's render, the whole
// length and the length shown, both in characters.
type apiFull struct {
	Part  int `json:"part"`
	Chars int `json:"chars"`
	Shown int `json:"shown"`
}

func blocksJSON(seq int64, raw []byte) []apiBlock {
	bs := render.Blocks(raw)
	out := make([]apiBlock, 0, len(bs))
	for i, b := range bs {
		a := apiBlock{Seq: seq, Kind: b.Kind, Label: b.Label, Op: b.Op, Text: b.Text, Detail: b.Detail, IsError: b.IsError,
			Subagent: b.Subagent, Parent: b.Parent, ToolID: b.ToolID, Agent: b.Agent, Model: b.Model, Noise: b.Noise,
			Delta: b.Delta, FileID: b.FileID, Mime: b.Mime, Origin: b.Origin, PlanID: b.PlanID, ProposalID: b.ProposalID,
			ApprovalID: b.ApprovalID}
		if b.DetailChars > 0 {
			a.Full = &apiFull{Part: i, Chars: b.DetailChars, Shown: render.MaxDetail}
		}
		if b.Kind == render.KindUser || b.Kind == render.KindAssistant || b.Kind == render.KindNote {
			a.HTML = string(render.Markdown(b.Text))
		}
		out = append(out, a)
	}
	return out
}

// eventJSON is the SSE form: the JSON list of one event's blocks, "" for none.
func (h *Hub) eventJSON(sessionID string, seq int64, raw []byte) string {
	bs := h.fillCards(sessionID, blocksJSON(seq, raw))
	if len(bs) == 0 {
		return ""
	}
	var buf bytes.Buffer
	_ = json.NewEncoder(&buf).Encode(bs)
	return strings.TrimSpace(buf.String())
}

type apiApproval struct {
	RequestID string `json:"request_id"`
	ToolName  string `json:"tool_name"`
	Summary   string `json:"summary"`
	Detail    string `json:"detail,omitempty"`
	State     string `json:"state"`
	Decision  string `json:"decision,omitempty"`
	// Auto mode (DESIGN §18.3): DecidedBy is "rule", "rule:<name>" or "classifier" for
	// an automatic decision (never a user's sub); Auto the policy outcome (allow, deny,
	// ask); Reason its explanation; AfterSeq where the card goes in the transcript.
	DecidedBy string `json:"decided_by,omitempty"`
	Auto      string `json:"auto,omitempty"`
	Reason    string `json:"reason,omitempty"`
	AfterSeq  int64  `json:"after_seq"`
	// AskUserQuestion (DESIGN §21.2): the questions of the input for the question
	// card, and once answered the answers and notes by question text.
	Questions json.RawMessage   `json:"questions,omitempty"`
	Answers   map[string]string `json:"answers,omitempty"`
	Notes     map[string]string `json:"notes,omitempty"`
}

func (h *Hub) approvalJSON(a Approval) apiApproval {
	v := apiApproval{RequestID: a.RequestID, ToolName: a.ToolName, Summary: render.ToolInputSummary(a.ToolName, json.RawMessage(a.Input)),
		State: a.State, Decision: a.Decision, Auto: a.Auto, Reason: a.Reason, AfterSeq: a.AfterSeq}
	if a.DecidedBy == "rule" || a.DecidedBy == "classifier" || strings.HasPrefix(a.DecidedBy, "rule:") {
		v.DecidedBy = a.DecidedBy
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, []byte(a.Input), "", "  ") == nil {
		v.Detail = render.Abbrev(pretty.String(), 8000)
	}
	if a.ToolName == ToolAskUserQuestion {
		if qs, err := askQuestions(a.Input); err == nil {
			v.Questions, _ = json.Marshal(qs)
		}
		var sa storedAnswers
		if a.Answers != "" && json.Unmarshal([]byte(a.Answers), &sa) == nil {
			v.Answers, v.Notes = sa.Answers, sa.Notes
		}
	}
	return v
}

const blocksPage = 1000

func (h *Hub) apiBlocks(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	q := r.URL.Query()
	approvals := []apiApproval{}
	if pending, err := h.store.TranscriptApprovals(s.ID); err == nil {
		for _, a := range pending {
			approvals = append(approvals, h.approvalJSON(a))
		}
	}
	// ?before=<seq> (DESIGN §17.14): the newest page before seq, empty or 0 for the end.
	if q.Has("before") {
		before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
		evs, moreBefore, err := h.store.EventsBeforeLite(s.ID, before, blocksPage)
		if err != nil {
			apiError(w, http.StatusInternalServerError, "internal error")
			return
		}
		blocks := []apiBlock{}
		var first, last int64
		for _, e := range evs {
			blocks = append(blocks, h.fillCards(s.ID, liteBlocks(e))...)
		}
		if len(evs) > 0 {
			first, last = evs[0].Seq, evs[len(evs)-1].Seq
		}
		writeJSON(w, http.StatusOK, map[string]any{"blocks": blocks, "first": first, "last": last, "more_before": moreBefore,
			"approvals": approvals})
		return
	}
	after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
	evs, err := h.store.EventsLite(s.ID, max(after, 0), blocksPage)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	blocks := []apiBlock{}
	last := after
	for _, e := range evs {
		blocks = append(blocks, h.fillCards(s.ID, liteBlocks(e))...)
		last = e.Seq
	}
	writeJSON(w, http.StatusOK, map[string]any{"blocks": blocks, "last": last, "more": len(evs) == blocksPage,
		"approvals": approvals})
}

func (h *Hub) apiSend(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	var q struct {
		Text    string   `json:"text"`
		FileIDs []string `json:"file_ids"`
	}
	if !decodeBody(w, r, &q) {
		return
	}
	// Sites the person names are sanctioned for the chat's browser (DESIGN §36.26).
	h.browserSanction(ws.User.Sub, s.ID, brw.SiteFromMessage, brw.SitesInText(q.Text))
	// `/new plan [first message]` starts a concierge session from any session (DESIGN §20.1).
	if rest, ok := h.isPlanCommand(q.Text); ok && len(q.FileIDs) == 0 {
		id, err := h.startConcierge(ws, rest)
		if err != nil && id == "" {
			apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "could not start the concierge"))
			return
		}
		writeJSON(w, http.StatusCreated, map[string]string{"id": id})
		return
	}
	if s.Kind == KindDigest {
		apiError(w, http.StatusBadRequest, "a digest session takes no messages")
		return
	}
	if s.Kind == KindClaudeChat { // DESIGN §35
		if err := h.claudeChatSend(r.Context(), ws, s, q.Text, q.FileIDs); err != nil {
			apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "could not send"))
			return
		}
		h.clearDoneOnSend(ws, s)
		writeJSON(w, http.StatusAccepted, map[string]any{})
		return
	}
	if s.IsChat() {
		seq, err := h.chatSend(ws, s, q.Text, q.FileIDs)
		switch {
		case errors.Is(err, chat.ErrBusy):
			apiError(w, http.StatusConflict, err.Error())
		case err != nil:
			apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "could not send"))
		default:
			h.clearDoneOnSend(ws, s)
			writeJSON(w, http.StatusAccepted, map[string]any{"seq": seq})
		}
		return
	}
	text := strings.TrimSpace(q.Text)
	if text == "" || len(text) > 200_000 || !utf8.ValidString(text) {
		apiError(w, http.StatusBadRequest, "empty or invalid message")
		return
	}
	if len(q.FileIDs) > 0 {
		apiError(w, http.StatusBadRequest, "code sessions take no attachments")
		return
	}
	if req, isCmd, err := parseNewCommand(text); isCmd {
		id := ""
		if err == nil {
			id, err = h.newSession(r.Context(), ws, req)
		}
		if err != nil {
			apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "command failed"))
			return
		}
		writeJSON(w, http.StatusCreated, map[string]string{"id": id})
		return
	}
	if err := h.checkProfileBudget(ws.User.Sub, s.ProfileName); err != nil {
		apiError(w, http.StatusPaymentRequired, err.Error())
		return
	}
	if err := h.codeSend(r.Context(), ws, s, text); err != nil {
		st := http.StatusServiceUnavailable
		if errors.Is(err, errSessionEnded) {
			st = http.StatusConflict
		}
		apiError(w, st, err.Error())
		return
	}
	h.clearDoneOnSend(ws, s)
	writeJSON(w, http.StatusAccepted, map[string]any{})
}

// codeSend sends a typed message to a code session, with the context note the first time.
// errSessionEnded refuses a message to a code session whose claude process has exited.
var errSessionEnded = userError("this session has ended; resume it to continue")

func (h *Hub) codeSend(ctx context.Context, ws *WebSession, s *Session, text string) error {
	if s.State == proto.StateExited || s.State == proto.StateDetached {
		return errSessionEnded
	}
	msg := &proto.UserMessage{SessionID: s.ID, Text: text}
	note := h.pendingContextNote(s) // the project the session was started from (DESIGN §37.3)
	if note != "" {
		msg.Content, _ = json.Marshal([]messages.Block{chat.ContextBlock(note), {Type: "text", Text: text}})
		msg.Echo, _ = json.Marshal([]messages.Block{{Type: "text", Text: text}})
	}
	if err := h.sendToSession(ctx, s, msg); err != nil {
		return err
	}
	if note != "" {
		h.store.markContextSent(s.ID)
	}
	h.store.Audit(ws.User.Sub, "message", s.ID+" len="+strconv.Itoa(len(text)))
	return nil
}

// sendText sends a message as the owner would type it, to any kind of session.
func (h *Hub) sendText(ctx context.Context, ws *WebSession, s *Session, text string) error {
	switch {
	case s.Kind == KindClaudeChat:
		return h.claudeChatSend(ctx, ws, s, text, nil)
	case s.IsChat():
		_, err := h.chatSend(ws, s, text, nil)
		return err
	}
	if err := h.checkProfileBudget(ws.User.Sub, s.ProfileName); err != nil {
		return err
	}
	return h.codeSend(ctx, ws, s, text)
}

func (h *Hub) apiApprove(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	var q struct {
		RequestID string `json:"request_id"`
		Decision  string `json:"decision"`
		// AskUserQuestion only (DESIGN §21.1): {question: answer} and {question: notes}.
		Answers map[string]string `json:"answers"`
		Notes   map[string]string `json:"notes"`
	}
	if !decodeBody(w, r, &q) {
		return
	}
	a, status, err := h.decideApproval(r, ws, s, q.RequestID, q.Decision, q.Answers, q.Notes)
	if err != nil {
		apiError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, h.approvalJSON(*a))
}

// stopTurn cancels the session's work in progress (a chat's turn, relayed tool calls,
// approved runs) and then rejects its pending browser cards: a card stored after the
// cancel is closed by requestApproval itself, so none outlives the Stop. It reports
// whether a chat turn was running.
func (h *Hub) stopTurn(s *Session) bool {
	if n := h.stopCalls.cancel(s.ID); n > 0 {
		h.log.Info("stop cancelled calls in progress", "session", s.ID, "calls", n)
	}
	running := false
	if s.IsChat() && h.runner != nil {
		running = h.runner.Interrupt(s.ID)
	}
	h.browserStopTurn(s.OwnerSub, s.ID)
	return running
}

func (h *Hub) apiInterrupt(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	ok := h.stopTurn(s)
	if s.IsChat() {
		if ok {
			h.store.Audit(ws.User.Sub, "interrupt", s.ID)
		}
		writeJSON(w, http.StatusOK, map[string]bool{"interrupted": ok})
		return
	}
	if err := h.sendToSession(r.Context(), s, &proto.Interrupt{SessionID: s.ID}); err != nil {
		apiError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	h.store.Audit(ws.User.Sub, "interrupt", s.ID)
	writeJSON(w, http.StatusOK, map[string]bool{"interrupted": true})
}

func (h *Hub) apiStop(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	if s.IsChat() {
		apiError(w, http.StatusBadRequest, "a chat session has no process to stop; interrupt or delete it")
		return
	}
	h.stopTurn(s)
	if err := h.sendToSession(r.Context(), s, &proto.StopSession{SessionID: s.ID}); err != nil {
		apiError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	h.store.Audit(ws.User.Sub, "session_stop", s.ID)
	writeJSON(w, http.StatusOK, map[string]any{})
}

// canResume: a stopped code session that still knows its claude conversation and has
// not been continued already (the newest session of a chain is the one to resume).
func canResume(s *Session) bool {
	return !s.IsChat() && s.Kind != KindDigest && s.Origin != OriginExternal && s.ClaudeSessionID != "" && s.ResumedBy == "" && (s.State == proto.StateExited || s.State == proto.StateDetached)
}

// apiResume continues a stopped code session's conversation in a new session (new shim,
// current profile settings): `claude --resume <id>` with the old machine, cwd, profile,
// model, mode and title (DESIGN §21.6).
func (h *Hub) apiResume(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	if s.IsChat() {
		apiError(w, http.StatusBadRequest, "a chat session cannot be resumed")
		return
	}
	if s.Kind == KindDigest {
		apiError(w, http.StatusBadRequest, "a digest job cannot be resumed")
		return
	}
	id, conflict, err := h.resumeSession(r.Context(), ws, s)
	switch {
	case conflict != "":
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "id": conflict})
	case err != nil:
		apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "could not resume"))
	default:
		if n, err := h.store.Session(id); err == nil {
			h.clearDoneOnSend(ws, n)
		}
		writeJSON(w, http.StatusCreated, map[string]string{"id": id})
	}
}

// resumeSession is the Resume of a stopped code session (DESIGN §21.6), for the API
// and the rate-limit scheduler (§26.2). conflict names the session the conversation
// already continues or runs in.
func (h *Hub) resumeSession(ctx context.Context, ws *WebSession, s *Session) (id, conflict string, err error) {
	if s.ResumedBy != "" {
		// A stale page: the conversation already continues in a newer session.
		return "", s.ResumedBy, userError("this session continues in a newer session")
	}
	if !canResume(s) {
		return "", "", userError("only a stopped session with a conversation id can be resumed")
	}
	if o := h.liveConversation(s); o != "" {
		return "", o, userError("this conversation is already running in another session")
	}
	if s.Kind == KindClaudeChat { // on its machine, with its scope (DESIGN §35)
		id, err = h.newClaudeChat(ctx, ws, claudeChatReq{Profile: s.ProfileName, Model: s.MainModel, Title: s.Title,
			Scope: h.store.SessionScope(s.ID), Browser: h.store.SessionBrowser(s.ID), ResumeClaudeSessionID: s.ClaudeSessionID, ResumedFrom: s.ID, MachineID: s.MachineID})
	} else {
		id, err = h.newSession(ctx, ws, newSessionReq{MachineID: s.MachineID, Project: s.CWD, Profile: s.ProfileName,
			Model: s.MainModel, Mode: s.PermissionMode, Title: s.Title, ResumeClaudeSessionID: s.ClaudeSessionID, ResumedFrom: s.ID})
	}
	if err != nil {
		return "", "", err
	}
	if err := h.store.SetResumedBy(s.ID, id); err != nil {
		h.log.Warn("set resumed_by", "err", err)
	}
	if p := h.store.SessionProject(s.ID); p != "" { // the continuation stays in its project and folder
		_ = h.store.SetSessionProject(id, p)
	}
	if home := h.store.SessionHome(s.ID); home != "" {
		_ = h.store.setSessionHome(id, home)
	}
	if h.store.SessionDone(s.ID) { // a scheduled resume keeps the mark; the owner's Resume clears it
		_, _ = h.store.setSessionDone(id, true)
	}
	h.store.Audit(ws.User.Sub, "session_resume", s.ID+" -> "+id)
	return id, "", nil
}

// liveConversation is another session of the owner that runs the same claude
// conversation, "" when none.
func (h *Hub) liveConversation(s *Session) string {
	all, err := h.store.SessionsByOwner(s.OwnerSub)
	if err != nil {
		return ""
	}
	for _, o := range all {
		if o.ID != s.ID && !o.IsChat() && o.ClaudeSessionID == s.ClaudeSessionID && o.State != proto.StateExited && o.State != proto.StateDetached {
			return o.ID
		}
	}
	return ""
}

func (h *Hub) apiMachines(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	type mv struct {
		ID            string   `json:"id"`
		Name          string   `json:"name"`
		Online        bool     `json:"online"`
		LastSeen      string   `json:"last_seen"`
		Projects      []string `json:"projects"`
		Version       string   `json:"version"`
		ClaudeVersion string   `json:"claude_version"`
		// LiveSessions (admins only) counts the sessions a removal would end (DESIGN §24).
		LiveSessions *int `json:"live_sessions,omitempty"`
		// BrowserOnly: the machine serves browsers and runs no coding sessions (§36.3).
		BrowserOnly bool `json:"browser_only,omitempty"`
	}
	var live map[string]int
	if ws.User.IsAdmin {
		live, _ = h.store.LiveSessionCounts()
	}
	out := []mv{}
	for _, m := range h.machineViews() {
		ps := m.Projects
		if ps == nil {
			ps = []string{}
		}
		v := mv{ID: m.ID, Name: m.Name, Online: m.Online, LastSeen: m.LastSeen, Projects: ps, Version: m.Version, ClaudeVersion: m.ClaudeVersion}
		if live != nil {
			n := live[m.ID]
			v.LiveSessions = &n
		}
		if wc := h.worker(m.ID); wc != nil {
			h.mu.Lock()
			v.BrowserOnly = slices.Contains(wc.caps, proto.CapBrowserOnly)
			h.mu.Unlock()
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"machines": out, "permission_modes": permissionModes})
}

// apiProfiles is what the new-code-session form needs: per profile the main-model
// choices (default first). Not in the §17.5 list; the SPA needs it for the form.
func (h *Hub) apiProfiles(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ps, _ := h.store.Profiles()
	type pv struct {
		Name    string     `json:"name"`
		Kind    string     `json:"kind"`
		Main    string     `json:"main"`
		Choices []string   `json:"choices"`
		Aliases []aliasRow `json:"aliases"`
		Roles   []aliasRow `json:"roles"`
		RolesOn bool       `json:"roles_on"`
		Enforce string     `json:"enforce"`
	}
	out := []pv{}
	for _, f := range formProfiles(ps) {
		out = append(out, pv{f.Name, f.Kind, f.Main, f.Choices, f.Aliases, f.Roles, f.RolesOn, f.Enforce})
	}
	writeJSON(w, http.StatusOK, map[string]any{"profiles": out})
}

func (h *Hub) apiChatModels(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	type cm struct {
		Name          string `json:"name"`
		Label         string `json:"label"`
		Vision        bool   `json:"vision"`
		Documents     bool   `json:"documents"`
		Default       bool   `json:"default"`
		ContextWindow int    `json:"context_window"`
		MaxOutput     int    `json:"max_output"`
	}
	out := []cm{}
	for i, m := range h.chatModels() {
		out = append(out, cm{m.Name, m.Label, m.Vision, m.NativeDocuments(), i == 0, m.ContextWindow, m.MaxOutput})
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": out, "enabled": h.cfg.Chat.Enabled,
		"max_file_mb": h.cfg.Chat.MaxFileMB})
}
