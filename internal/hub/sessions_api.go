package hub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/render"
)

// Routes of the complete session record (DESIGN §34.10): one event's full body, the
// provenance lookups (by conversation id, project, machine, time), a session summary,
// storage figures and a machine's ingestion status.
func (h *Hub) sessionRecordRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sessions/{id}/events/{seq}", h.requireAPI(h.apiEventBody))
	mux.HandleFunc("GET /api/sessions/{id}/events/{seq}/body", h.requireAPI(h.apiEventBodyPart))
	mux.HandleFunc("GET /api/sessions/{id}/summary", h.requireAPI(h.apiSessionSummary))
	mux.HandleFunc("GET /api/sessions/lookup", h.requireAPI(h.apiSessionLookup))
	mux.HandleFunc("GET /api/sessions/find", h.requireAPI(h.apiSessionFind))
	mux.HandleFunc("GET /api/me/storage", h.requireAPI(h.apiMyStorage))
	mux.HandleFunc("GET /api/machines/{name}/ingest", h.requireAPI(h.apiMachineIngest))
	mux.HandleFunc("POST /api/machines/{name}/ingest/rescan", h.requireAPI(h.apiMachineRescan))
	mux.HandleFunc("PUT /api/admin/machines/{name}/owner", h.requireAdminAPI(h.apiSetMachineOwner))
	mux.HandleFunc("GET /api/admin/storage", h.requireAdminAPI(h.apiAdminStorage))
}

// writable refuses the control routes for an ingested session: mado did not start
// it and cannot reach it.
func (h *Hub) writable(next func(http.ResponseWriter, *http.Request, *WebSession)) func(http.ResponseWriter, *http.Request, *WebSession) {
	return func(w http.ResponseWriter, r *http.Request, ws *WebSession) {
		if id := r.PathValue("id"); proto.ValidSessionID(id) {
			if s, err := h.store.Session(id); err == nil && s.OwnerSub == ws.User.Sub && s.Origin == OriginExternal {
				apiError(w, http.StatusBadRequest, "this session was recorded from a Claude Code transcript; it is read-only")
				return
			}
		}
		next(w, r, ws)
	}
}

// liteBlocks renders an event as stored inline and marks the blocks whose bodies are
// previews (user and assistant text always stays inline).
func liteBlocks(e StoredEvent) []apiBlock {
	bs := blocksJSON(e.Seq, bytes.TrimLeft(e.Raw, "\x00"))
	if bytes.Contains(e.Raw, markElided) {
		for i := range bs {
			switch bs[i].Kind {
			case render.KindUser, render.KindAssistant, render.KindNote:
			default:
				bs[i].Elided = true
			}
			bs[i].Full = nil // lengths of the previews; "Show full" brings the real ones
		}
	}
	return bs
}

// eventJSONLite is eventJSON for an inline event.
func (h *Hub) eventJSONLite(sessionID string, e StoredEvent) string {
	bs := h.fillCards(sessionID, liteBlocks(e))
	if len(bs) == 0 {
		return ""
	}
	b, _ := json.Marshal(bs)
	return string(b)
}

func (h *Hub) apiEventBody(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	seq, err := strconv.ParseInt(r.PathValue("seq"), 10, 64)
	if err != nil || seq <= 0 {
		apiError(w, http.StatusNotFound, "no such event")
		return
	}
	raw, err := h.store.EventBody(s.ID, seq)
	if err != nil {
		apiError(w, http.StatusNotFound, "no such event")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"seq": seq, "blocks": h.fillCards(s.ID, blocksJSON(seq, raw))})
}

// Pages of a whole body, in characters (runes).
const (
	bodyPageDefault = 50_000
	bodyPageMax     = 500_000
)

// apiEventBodyPart serves one block's whole detail (a body past the render cap):
// ?part= is the block's index in the event, offset/limit page it in characters, and
// download=1 sends all of it as a text file.
func (h *Hub) apiEventBodyPart(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	seq, err := strconv.ParseInt(r.PathValue("seq"), 10, 64)
	if err != nil || seq <= 0 {
		apiError(w, http.StatusNotFound, "no such event")
		return
	}
	raw, err := h.store.EventBody(s.ID, seq)
	if err != nil {
		apiError(w, http.StatusNotFound, "no such event")
		return
	}
	q := r.URL.Query()
	bs := render.BlocksUncut(raw)
	part, err := strconv.Atoi(q.Get("part"))
	if err != nil || part < 0 || part >= len(bs) {
		apiError(w, http.StatusNotFound, "no such part")
		return
	}
	body := bs[part].Detail
	if q.Get("download") == "1" {
		hd := w.Header()
		hd.Set("Content-Type", "text/plain; charset=utf-8")
		hd.Set("Content-Disposition", mime.FormatMediaType("attachment",
			map[string]string{"filename": fmt.Sprintf("session-%s-event-%d-part-%d.txt", s.ID, seq, part)}))
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Cache-Control", "no-store")
		hd.Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
		return
	}
	offset, limit := 0, bodyPageDefault
	if v := q.Get("offset"); v != "" {
		if offset, err = strconv.Atoi(v); err != nil || offset < 0 {
			apiError(w, http.StatusBadRequest, "offset must be a character offset ≥ 0")
			return
		}
	}
	if v := q.Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit <= 0 {
			apiError(w, http.StatusBadRequest, "limit must be a positive number of characters")
			return
		}
		limit = min(limit, bodyPageMax)
	}
	total := utf8.RuneCountInString(body)
	from := min(offset, total)
	to := from + min(limit, total-from)
	out := map[string]any{"seq": seq, "part": part, "offset": from, "total": total, "text": runeSlice(body, from, to), "more": to < total}
	if to < total {
		out["next"] = to
	}
	writeJSON(w, http.StatusOK, out)
}

// runeSlice is s from rune from to rune to, without copying s into runes.
func runeSlice(s string, from, to int) string {
	start, end, i := len(s), len(s), 0
	for b := range s {
		if i == from {
			start = b
		}
		if i == to {
			end = b
			break
		}
		i++
	}
	return s[start:end]
}

// sessionSummary is the compact view the knowledge pages link to (DESIGN §34.10).
type sessionSummary struct {
	ID              string  `json:"id"`
	Title           string  `json:"title"`
	Origin          string  `json:"origin"` // "mado" or "external"
	Kind            string  `json:"kind"`
	Model           string  `json:"model,omitempty"`
	Machine         string  `json:"machine,omitempty"`
	MachineID       string  `json:"machine_id,omitempty"`
	CWD             string  `json:"cwd,omitempty"`
	ClaudeSessionID string  `json:"claude_session_id,omitempty"`
	StartedAt       string  `json:"started_at"`
	EndedAt         string  `json:"ended_at,omitempty"`
	State           string  `json:"state"`
	Events          int64   `json:"events"`
	Bytes           int64   `json:"bytes"`
	ResumedFrom     string  `json:"resumed_from,omitempty"`
	ResumedBy       string  `json:"resumed_by,omitempty"`
	Digests         []int64 `json:"digests"` // chat_digest record ids
	Link            string  `json:"link"`
	LinkEvent       string  `json:"link_event"` // with {seq}: a deep link to one event
}

func originName(s *Session) string {
	if s.Origin == OriginExternal {
		return OriginExternal
	}
	return "mado"
}

func (h *Hub) summary(s *Session, full bool) sessionSummary {
	v := sessionSummary{ID: s.ID, Title: s.Title, Origin: originName(s), Kind: s.Kind, Model: s.MainModel, Machine: s.MachineName,
		MachineID: s.MachineID, CWD: s.CWD, ClaudeSessionID: s.ClaudeSessionID, StartedAt: s.CreatedAt, EndedAt: s.LastTS,
		State: s.State, Bytes: s.Bytes, ResumedFrom: s.ResumedFrom, ResumedBy: s.ResumedBy, Digests: []int64{},
		Link: "/s/" + s.ID, LinkEvent: "/s/" + s.ID + "?seq={seq}"}
	if s.IsChat() {
		v.Model = s.Model
	}
	if !full {
		return v
	}
	var last string
	_ = h.store.db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(ts),'') FROM events WHERE session_id=?`, s.ID).Scan(&v.Events, &last)
	if v.EndedAt == "" && s.State != proto.StateRunning && s.State != proto.StateWaitingApproval {
		v.EndedAt = last
	}
	if h.records != nil {
		if rows, err := h.store.db.Query(`SELECT id FROM records WHERE user_id=? AND source_session_id=? AND type='chat_digest' AND deleted_at=0
			ORDER BY local_date`, s.OwnerSub, s.ID); err == nil {
			for rows.Next() {
				var id int64
				if rows.Scan(&id) == nil {
					v.Digests = append(v.Digests, id)
				}
			}
			rows.Close()
		}
	}
	return v
}

func (h *Hub) apiSessionSummary(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	writeJSON(w, http.StatusOK, h.summary(s, true))
}

// apiSessionLookup resolves a Claude Code conversation id to the caller's sessions
// (a mado session, its resumes, and an external continuation), oldest first.
func (h *Hub) apiSessionLookup(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	cid := strings.TrimSpace(r.URL.Query().Get("claude_session_id"))
	if !reClaudeID.MatchString(cid) {
		apiError(w, http.StatusBadRequest, "claude_session_id must be a conversation id (a UUID)")
		return
	}
	ss, err := h.store.FindSessions(ws.User.Sub, sessionFilter{ClaudeSessionID: cid, Limit: 100, Asc: true})
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := []sessionSummary{}
	for _, s := range ss {
		out = append(out, h.summary(s, true))
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

// sessionFilter narrows FindSessions; zero fields do not filter.
type sessionFilter struct {
	Origin          string // "mado" or "external"
	MachineID       string
	CWD             string
	Under           bool // CWD and everything below it
	Since, Until    string
	Q               string
	ClaudeSessionID string
	Before          string // created_at cursor (newest first paging)
	Limit           int
	Asc             bool
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// FindSessions lists one owner's sessions by the filter, newest first (Asc: oldest).
// A time range keeps the sessions active in it: started before Until, and last active
// (or started) after Since.
func (s *Store) FindSessions(owner string, f sessionFilter) ([]*Session, error) {
	q := `SELECT ` + sessionCols + ` FROM sessions s LEFT JOIN machines m ON m.id=s.machine_id LEFT JOIN removed_machines rm ON rm.id=s.machine_id
		WHERE s.owner_sub=?`
	args := []any{owner}
	switch f.Origin {
	case OriginExternal:
		q += ` AND COALESCE(s.origin,'')=?`
		args = append(args, OriginExternal)
	case "mado":
		q += ` AND COALESCE(s.origin,'')<>?`
		args = append(args, OriginExternal)
	}
	if f.MachineID != "" {
		q += ` AND s.machine_id=?`
		args = append(args, f.MachineID)
	}
	if f.CWD != "" {
		// Any directory the session's lines name counts, not only the first (DESIGN §34.2).
		if f.Under {
			like := likeEscape(strings.TrimSuffix(f.CWD, "/")) + "/%"
			q += ` AND (s.cwd=? OR s.cwd LIKE ? ESCAPE '\' OR EXISTS (SELECT 1 FROM session_cwds c WHERE c.session_id=s.id
				AND (c.cwd=? OR c.cwd LIKE ? ESCAPE '\')))`
			args = append(args, f.CWD, like, f.CWD, like)
		} else {
			q += ` AND (s.cwd=? OR EXISTS (SELECT 1 FROM session_cwds c WHERE c.session_id=s.id AND c.cwd=?))`
			args = append(args, f.CWD, f.CWD)
		}
	}
	if f.ClaudeSessionID != "" {
		q += ` AND s.claude_session_id=?`
		args = append(args, f.ClaudeSessionID)
	}
	if f.Since != "" {
		q += ` AND COALESCE(NULLIF(s.last_ts,''), s.created_at)>=?`
		args = append(args, f.Since)
	}
	if f.Until != "" {
		q += ` AND s.created_at<=?`
		args = append(args, f.Until)
	}
	if f.Q != "" {
		like := "%" + likeEscape(f.Q) + "%"
		q += ` AND (s.title LIKE ? ESCAPE '\' OR s.cwd LIKE ? ESCAPE '\' OR s.claude_session_id=? OR COALESCE(m.name,rm.name,'') LIKE ? ESCAPE '\')`
		args = append(args, like, like, f.Q, like)
	}
	if f.Before != "" {
		q += ` AND s.created_at<?`
		args = append(args, f.Before)
	}
	if f.Asc {
		q += ` ORDER BY s.created_at, s.rowid`
	} else {
		q += ` ORDER BY s.created_at DESC, s.rowid DESC`
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	q += ` LIMIT ?`
	args = append(args, f.Limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		x, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// parseWhen accepts RFC 3339 or a date (YYYY-MM-DD, start of the day UTC; for until,
// its end).
func parseWhen(v string, end bool) (string, bool) {
	if v == "" {
		return "", true
	}
	if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
		return tsString(t), true
	}
	if t, err := time.Parse("2006-01-02", v); err == nil {
		if end {
			t = t.Add(24*time.Hour - time.Nanosecond)
		}
		return tsString(t), true
	}
	return "", false
}

// machineID resolves a machine id or name (removed machines included), "" when unknown.
func (h *Hub) machineID(v string) string {
	if v == "" {
		return ""
	}
	var id string
	if h.store.db.QueryRow(`SELECT id FROM machines WHERE id=? OR name=? UNION ALL SELECT id FROM removed_machines WHERE id=? OR name=? LIMIT 1`,
		v, v, v, v).Scan(&id) != nil {
		return ""
	}
	return id
}

// apiSessionFind lists the caller's sessions: ?origin=mado|external, machine (name or
// id), cwd (with under=1 also below it), since/until (RFC 3339 or YYYY-MM-DD), q
// (title, cwd, machine, conversation id), limit (≤ 500), before (paging cursor).
func (h *Hub) apiSessionFind(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	qv := r.URL.Query()
	f := sessionFilter{Origin: qv.Get("origin"), CWD: strings.TrimSpace(qv.Get("cwd")), Under: qv.Get("under") == "1",
		Q: strings.TrimSpace(qv.Get("q")), Before: qv.Get("before")}
	if f.Origin != "" && f.Origin != "mado" && f.Origin != OriginExternal {
		apiError(w, http.StatusBadRequest, "origin must be mado or external")
		return
	}
	if m := qv.Get("machine"); m != "" {
		if f.MachineID = h.machineID(m); f.MachineID == "" {
			writeJSON(w, http.StatusOK, map[string]any{"sessions": []sessionSummary{}, "more": false})
			return
		}
	}
	if f.CWD != "" && !strings.HasPrefix(f.CWD, "/") {
		apiError(w, http.StatusBadRequest, "cwd must be an absolute path")
		return
	}
	if utf8.RuneCountInString(f.Q) > 200 {
		apiError(w, http.StatusBadRequest, "search text too long")
		return
	}
	var ok1, ok2 bool
	f.Since, ok1 = parseWhen(qv.Get("since"), false)
	f.Until, ok2 = parseWhen(qv.Get("until"), true)
	if !ok1 || !ok2 {
		apiError(w, http.StatusBadRequest, "since and until must be RFC 3339 times or YYYY-MM-DD dates")
		return
	}
	f.Limit, _ = strconv.Atoi(qv.Get("limit"))
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	want := f.Limit
	f.Limit++
	ss, err := h.store.FindSessions(ws.User.Sub, f)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	more := len(ss) > want
	if more {
		ss = ss[:want]
	}
	out := []sessionSummary{}
	for _, s := range ss {
		out = append(out, h.summary(s, false))
	}
	next := ""
	if more && len(ss) > 0 {
		next = ss[len(ss)-1].CreatedAt
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out, "more": more, "next": next})
}

// storageFigure is what a set of sessions takes on the hub.
type storageFigure struct {
	Sessions int64 `json:"sessions"`
	External int64 `json:"external"`
	Inline   int64 `json:"inline"` // event rows
	Blob     int64 `json:"blob"`   // compressed bodies, counted once per referencing event
	Raw      int64 `json:"raw"`    // the events' original size
}

func (s *Store) storageWhere(where string, args ...any) storageFigure {
	var f storageFigure
	_ = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(COALESCE(origin,'')='external'),0), COALESCE(SUM(bytes_inline),0),
		COALESCE(SUM(bytes_blob),0), COALESCE(SUM(bytes_raw),0) FROM sessions WHERE `+where, args...).
		Scan(&f.Sessions, &f.External, &f.Inline, &f.Blob, &f.Raw)
	return f
}

func (h *Hub) apiMyStorage(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	writeJSON(w, http.StatusOK, h.store.storageWhere(`owner_sub=?`, ws.User.Sub))
}

// apiMachineIngest is a machine's page data: the worker's ingestion status, the hub's
// counts of its files, and the storage its sessions use (all of them for an admin and
// the machine's owner, else the caller's own).
func (h *Hub) apiMachineIngest(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	id := h.machineID(r.PathValue("name"))
	m, err := h.store.Machine(id)
	if id == "" || err != nil {
		apiError(w, http.StatusNotFound, "no such machine")
		return
	}
	owner := h.machineOwner(id)
	privileged := ws.User.IsAdmin || owner == ws.User.Sub
	out := map[string]any{"machine": m.Name, "id": m.ID, "online": h.online(id), "enabled": h.cfg.Ingest.on(),
		"owner": "", "owner_set": h.store.MachineOwner(id) != "", "privileged": privileged}
	if u, err := h.store.User(owner); err == nil {
		out["owner"] = u.Email
	}
	h.mu.Lock()
	if wc := h.workers[id]; wc != nil {
		out["capable"] = containsStr(wc.caps, proto.CapIngest)
	}
	h.mu.Unlock()
	if privileged {
		st, at := h.store.IngestStatus(id)
		out["status"], out["status_at"] = st, at
		out["files"] = h.store.IngestFileStats(id)
		out["storage"] = h.store.storageWhere(`machine_id=?`, id)
	} else {
		out["storage"] = h.store.storageWhere(`machine_id=? AND owner_sub=?`, id, ws.User.Sub)
	}
	writeJSON(w, http.StatusOK, out)
}

func containsStr(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func (h *Hub) apiMachineRescan(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	id := h.machineID(r.PathValue("name"))
	if id == "" {
		apiError(w, http.StatusNotFound, "no such machine")
		return
	}
	if !ws.User.IsAdmin && h.machineOwner(id) != ws.User.Sub {
		apiError(w, http.StatusForbidden, "only an admin or the machine's owner")
		return
	}
	wc := h.worker(id)
	if wc == nil {
		apiError(w, http.StatusServiceUnavailable, "machine is offline")
		return
	}
	if err := wc.send(r.Context(), ingestRescan()); err != nil {
		apiError(w, http.StatusServiceUnavailable, "could not reach the machine")
		return
	}
	h.store.Audit(ws.User.Sub, "ingest_rescan", id)
	writeJSON(w, http.StatusOK, map[string]any{})
}

// apiSetMachineOwner sets (or with "" clears) the user a machine's transcripts belong
// to. Sessions already ingested keep their owner.
func (h *Hub) apiSetMachineOwner(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	id := h.machineID(r.PathValue("name"))
	if _, err := h.store.Machine(id); id == "" || err != nil {
		apiError(w, http.StatusNotFound, "no such machine")
		return
	}
	var q struct {
		User string `json:"user"`
	}
	if !decodeBody(w, r, &q) {
		return
	}
	sub := ""
	if q.User = strings.TrimSpace(q.User); q.User != "" {
		if sub = h.store.UserSubOf(q.User); sub == "" {
			apiError(w, http.StatusBadRequest, "no such user (they must have logged in once)")
			return
		}
	}
	if err := h.store.SetMachineOwner(id, sub); err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.store.Audit(ws.User.Sub, "machine_owner", id+" "+sub)
	if wc := h.worker(id); wc != nil && sub != "" {
		_ = wc.send(r.Context(), ingestRescan()) // refused batches can go now
	}
	writeJSON(w, http.StatusOK, map[string]any{"owner": q.User})
}

// apiAdminStorage is the hub-wide storage summary: the database files, the event rows
// and blobs, per user and per machine, the legacy history import, and the storage
// pass's remaining sessions.
func (h *Hub) apiAdminStorage(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	db := h.store.db
	out := map[string]any{"total": h.store.storageWhere(`1=1`)}
	var blobs, blobSize, blobZ int64
	_ = db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(size),0), COALESCE(SUM(zsize),0) FROM event_blobs`).Scan(&blobs, &blobSize, &blobZ)
	out["blobs"] = map[string]int64{"count": blobs, "size": blobSize, "stored": blobZ}
	var pending int64
	_ = db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE COALESCE(storage_v,0)<?`, storageCurrent).Scan(&pending)
	out["storage_pass_pending"] = pending
	out["storage_pass_skipped"], _ = h.store.StoragePassSkipped()
	var hf, hb int64
	_ = db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(offset),0) FROM history_files`).Scan(&hf, &hb)
	out["legacy_history"] = map[string]int64{"files": hf, "bytes": hb}
	var file string
	_ = db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&file)
	var dbBytes int64
	for _, suffix := range []string{"", "-wal"} {
		if fi, err := os.Stat(file + suffix); err == nil {
			dbBytes += fi.Size()
		}
	}
	out["db_bytes"] = dbBytes
	type row struct {
		Key  string `json:"key"`
		Name string `json:"name"`
		storageFigure
	}
	byUser := []row{}
	if rows, err := db.Query(`SELECT s.owner_sub, COALESCE(u.email,''), COUNT(*), COALESCE(SUM(COALESCE(s.origin,'')='external'),0),
		COALESCE(SUM(s.bytes_inline),0), COALESCE(SUM(s.bytes_blob),0), COALESCE(SUM(s.bytes_raw),0)
		FROM sessions s LEFT JOIN users u ON u.sub=s.owner_sub GROUP BY s.owner_sub ORDER BY COALESCE(SUM(s.bytes_inline),0)+COALESCE(SUM(s.bytes_blob),0) DESC`); err == nil {
		for rows.Next() {
			var x row
			if rows.Scan(&x.Key, &x.Name, &x.Sessions, &x.External, &x.Inline, &x.Blob, &x.Raw) == nil {
				byUser = append(byUser, x)
			}
		}
		rows.Close()
	}
	byMachine := []row{}
	if rows, err := db.Query(`SELECT s.machine_id, COALESCE(m.name,rm.name,''), COUNT(*), COALESCE(SUM(COALESCE(s.origin,'')='external'),0),
		COALESCE(SUM(s.bytes_inline),0), COALESCE(SUM(s.bytes_blob),0), COALESCE(SUM(s.bytes_raw),0)
		FROM sessions s LEFT JOIN machines m ON m.id=s.machine_id LEFT JOIN removed_machines rm ON rm.id=s.machine_id
		WHERE COALESCE(s.machine_id,'')<>'' GROUP BY s.machine_id ORDER BY 2`); err == nil {
		for rows.Next() {
			var x row
			if rows.Scan(&x.Key, &x.Name, &x.Sessions, &x.External, &x.Inline, &x.Blob, &x.Raw) == nil {
				byMachine = append(byMachine, x)
			}
		}
		rows.Close()
	}
	out["by_user"], out["by_machine"] = byUser, byMachine
	writeJSON(w, http.StatusOK, out)
}
