package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/tools"
)

// The basis of statements (DESIGN §39.7): folder defaults, the facts the system knows
// about each section (when it was written and by which session, re-verifications,
// corrections, review flags), the reader view's tags, page_write's verify and
// correct, and the browser's routes.

// --- folder defaults

// folderBases are the user's folder defaults.
func (h *Hub) folderBases(ctx context.Context, user string) map[string]string {
	out := map[string]string{}
	rows, err := h.store.db.QueryContext(ctx, `SELECT path, basis FROM kb_folder_basis WHERE user_id=?`, user)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var p, b string
		if rows.Scan(&p, &b) == nil {
			out[p] = b
		}
	}
	return out
}

// folderDefault is the default of the nearest folder above a page path ("" = none).
func folderDefault(bases map[string]string, pagePath string) string {
	for dir := path.Dir(pagePath); dir != "." && dir != "/" && dir != ""; dir = path.Dir(dir) {
		if b := bases[dir]; b != "" {
			return b
		}
	}
	return ""
}

// --- the facts of a page

type basisVerification struct {
	At        int64  `json:"at"`
	Date      string `json:"date"`
	SessionID string `json:"session_id,omitempty"`
	Actor     string `json:"actor"`
	Evidence  string `json:"evidence,omitempty"`
}

type basisCorrection struct {
	ID        int64  `json:"id"`
	PageID    string `json:"page_id"`
	SectionID string `json:"section_id"`
	Was       string `json:"was"`
	Now       string `json:"now"`
	Evidence  string `json:"evidence,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Actor     string `json:"actor"`
	Version   int64  `json:"version"`
	At        int64  `json:"at"`
	Date      string `json:"date"`
	// for lists
	PageTitle string `json:"page_title,omitempty"`
	Heading   string `json:"heading,omitempty"`
}

type basisFlag struct {
	PageID     string           `json:"page_id"`
	SectionID  string           `json:"section_id"`
	State      string           `json:"state"`
	CreatedAt  int64            `json:"created_at"`
	Correction *basisCorrection `json:"correction"`
	// for lists
	PageTitle string `json:"page_title,omitempty"`
	Heading   string `json:"heading,omitempty"`
}

type sectionBasisView struct {
	Label       string              `json:"label,omitempty"`
	Own         kb.SectionBasis     `json:"own"`
	Observed    string              `json:"observed,omitempty"` // the attribute, else the date it was written
	WrittenAt   int64               `json:"written_at,omitempty"`
	Session     string              `json:"session,omitempty"` // the session that wrote it last
	Verified    []basisVerification `json:"verified"`
	Corrections []basisCorrection   `json:"corrections"`
	Flags       []basisFlag         `json:"flags"`
}

type pageBasisView struct {
	Project       string                       `json:"project,omitempty"` // the page's project (DESIGN §38.1)
	Default       string                       `json:"default,omitempty"`
	FolderDefault string                       `json:"folder_default,omitempty"`
	Sections      map[string]*sectionBasisView `json:"sections"`
}

// userLoc is the user's zone; read it before a query's rows are open (one connection).
func (h *Hub) userLoc(user string) *time.Location {
	loc, err := records.LoadZone(h.userTZ(user))
	if err != nil {
		return time.UTC
	}
	return loc
}

func dateIn(loc *time.Location, ms int64) string {
	return time.UnixMilli(ms).In(loc).Format("2006-01-02")
}

func scanCorrection(sc interface{ Scan(...any) error }) (basisCorrection, error) {
	var c basisCorrection
	err := sc.Scan(&c.ID, &c.PageID, &c.SectionID, &c.Was, &c.Now, &c.Evidence, &c.SessionID, &c.Actor, &c.Version, &c.At)
	return c, err
}

const correctionCols = `c.id, c.page_id, c.section_id, c.was, c.now, c.evidence, c.session_id, c.actor_kind, c.version, c.at`

// pageBasis gathers a page's basis: labels, writes, re-verifications, corrections, flags.
func (h *Hub) pageBasis(ctx context.Context, user string, p *kb.Page) (*pageBasisView, error) {
	pb, err := kb.ParseBasis(p.HTML)
	if err != nil {
		return nil, err
	}
	fd := folderDefault(h.folderBases(ctx, user), p.Path)
	loc := h.userLoc(user)
	out := &pageBasisView{Default: pb.Default, FolderDefault: fd, Sections: map[string]*sectionBasisView{}}
	for _, id := range pb.Order {
		out.Sections[id] = &sectionBasisView{Label: pb.Label(id, fd), Own: pb.Sections[id], Observed: pb.Sections[id].Observed,
			Verified: []basisVerification{}, Corrections: []basisCorrection{}, Flags: []basisFlag{}}
	}
	db := h.store.db
	// the last write of each section, from the provenance events
	rows, err := db.QueryContext(ctx, `SELECT es.section_id, e.at, e.session_id FROM kb_event_sections es JOIN kb_events e ON e.id=es.event_id
		WHERE es.user_id=? AND es.page_id=? AND e.kind IN (?,?) ORDER BY e.at`, user, p.ID, kb.EventCreated, kb.EventEdited)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var sid, sess string
		var at int64
		if rows.Scan(&sid, &at, &sess) == nil {
			if s := out.Sections[sid]; s != nil {
				s.WrittenAt, s.Session = at, sess
			}
		}
	}
	rows.Close()
	for _, s := range out.Sections {
		if s.Observed == "" && s.WrittenAt > 0 {
			s.Observed = dateIn(loc, s.WrittenAt)
		}
	}
	rows, err = db.QueryContext(ctx, `SELECT section_id, at, session_id, actor_kind, evidence FROM kb_verifications
		WHERE user_id=? AND page_id=? ORDER BY at`, user, p.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var sid string
		var v basisVerification
		if rows.Scan(&sid, &v.At, &v.SessionID, &v.Actor, &v.Evidence) == nil {
			v.Date = dateIn(loc, v.At)
			if s := out.Sections[sid]; s != nil {
				s.Verified = append(s.Verified, v)
			}
		}
	}
	rows.Close()
	rows, err = db.QueryContext(ctx, `SELECT `+correctionCols+` FROM kb_corrections c WHERE c.user_id=? AND c.page_id=? ORDER BY c.at`, user, p.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		if c, err := scanCorrection(rows); err == nil {
			c.Date = dateIn(loc, c.At)
			if s := out.Sections[c.SectionID]; s != nil {
				s.Corrections = append(s.Corrections, c)
			}
		}
	}
	rows.Close()
	flags, err := h.basisFlags(ctx, user, `f.page_id=?`, p.ID)
	if err != nil {
		return nil, err
	}
	for _, f := range flags {
		if s := out.Sections[f.SectionID]; s != nil {
			s.Flags = append(s.Flags, f)
		}
	}
	return out, nil
}

// basisFlags lists review flags with their corrections and the cited section's titles.
func (h *Hub) basisFlags(ctx context.Context, user, where string, args ...any) ([]basisFlag, error) {
	loc := h.userLoc(user)
	rows, err := h.store.db.QueryContext(ctx, `SELECT f.page_id, f.section_id, f.state, f.created_at, `+correctionCols+`,
		COALESCE(cp.title, ''), COALESCE(cs.heading, ''), COALESCE(fp.title, ''), COALESCE(fs.heading, '')
		FROM kb_basis_flags f JOIN kb_corrections c ON c.id=f.correction_id AND c.user_id=f.user_id
		LEFT JOIN kb_pages cp ON cp.user_id=c.user_id AND cp.id=c.page_id
		LEFT JOIN kb_sections cs ON cs.user_id=c.user_id AND cs.page_id=c.page_id AND cs.section_id=c.section_id
		LEFT JOIN kb_pages fp ON fp.user_id=f.user_id AND fp.id=f.page_id
		LEFT JOIN kb_sections fs ON fs.user_id=f.user_id AND fs.page_id=f.page_id AND fs.section_id=f.section_id
		WHERE f.user_id=? AND `+where+` ORDER BY c.at DESC`, append([]any{user}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []basisFlag{}
	for rows.Next() {
		var f basisFlag
		var c basisCorrection
		if err := rows.Scan(&f.PageID, &f.SectionID, &f.State, &f.CreatedAt, &c.ID, &c.PageID, &c.SectionID, &c.Was, &c.Now, &c.Evidence,
			&c.SessionID, &c.Actor, &c.Version, &c.At, &c.PageTitle, &c.Heading, &f.PageTitle, &f.Heading); err != nil {
			return nil, err
		}
		c.Date = dateIn(loc, c.At)
		f.Correction = &c
		out = append(out, f)
	}
	return out, rows.Err()
}

// basisTags are the reader view's tags of a page (DESIGN §39.7).
func (h *Hub) basisTags(ctx context.Context, user string, p *kb.Page) map[string]string {
	v, err := h.pageBasis(ctx, user, p)
	if err != nil {
		return nil
	}
	tags := map[string]string{}
	if v.Default != "" {
		tags[""] = "[page default " + v.Default + "]"
	} else if v.FolderDefault != "" {
		tags[""] = "[page default " + v.FolderDefault + "]"
	}
	for id, s := range v.Sections {
		f := kb.BasisFacts{Label: s.Label, Observed: s.Observed, Commit: s.Own.Commit, Env: s.Own.Env, Depends: s.Own.Depends}
		if n := len(s.Verified); n > 0 {
			f.Verified = s.Verified[n-1].Date
		}
		if n := len(s.Corrections); n > 0 {
			f.Corrected, f.Was = s.Corrections[n-1].Date, s.Corrections[n-1].Was
		}
		for _, fl := range s.Flags {
			if fl.State == "open" {
				c := fl.Correction
				f.Changed = append(f.Changed, fmt.Sprintf("cites %s#%s, corrected %s (was %q)", c.PageID, c.SectionID, c.Date, kbClip(c.Was, 80)))
			}
		}
		if tag := f.Tag(); tag != "" {
			tags[id] = tag
		}
	}
	return tags
}

func kbClip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// --- writing

// addVerification stamps a re-verification with today's time and the session.
func (h *Hub) addVerification(ctx context.Context, user, pageID, sectionID, sessionID, actor, evidence string) error {
	if _, err := h.kb.store.GetSection(ctx, user, pageID, sectionID); err != nil {
		return userError("no section " + sectionID + " on page " + pageID)
	}
	_, err := h.store.db.ExecContext(ctx, `INSERT INTO kb_verifications(user_id, page_id, section_id, session_id, actor_kind, evidence, at)
		VALUES(?,?,?,?,?,?,?)`, user, pageID, sectionID, sessionID, actor, evidence, time.Now().UnixMilli())
	return err
}

// citeLink is how a page links to a section (docs/page-vocabulary.md, links).
func citeLink(pageID, sectionID string) string { return `href="page:` + pageID + `#` + sectionID + `"` }

// addCorrection records a correction and flags every section of other pages that links
// to the corrected section. It returns the correction id and the number of flags.
func (h *Hub) addCorrection(ctx context.Context, user, pageID, sectionID, was, now, evidence, sessionID, actor string) (int64, int, error) {
	was, now, evidence = strings.TrimSpace(was), strings.TrimSpace(now), strings.TrimSpace(evidence)
	if was == "" || now == "" {
		return 0, 0, userError("was and now: what the section said and what replaces it")
	}
	if utf8.RuneCountInString(was) > 2000 || utf8.RuneCountInString(now) > 2000 || utf8.RuneCountInString(evidence) > 4000 {
		return 0, 0, userError("was and now at most 2000 characters, evidence at most 4000")
	}
	sec, err := h.kb.store.GetSection(ctx, user, pageID, sectionID)
	if err != nil {
		return 0, 0, userError("no section " + sectionID + " on page " + pageID)
	}
	tx, err := h.store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	at := time.Now().UnixMilli()
	res, err := tx.ExecContext(ctx, `INSERT INTO kb_corrections(user_id, page_id, section_id, was, now, evidence, session_id, actor_kind, version, at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, user, pageID, sectionID, was, now, evidence, sessionID, actor, sec.Version, at)
	if err != nil {
		return 0, 0, err
	}
	id, _ := res.LastInsertId()
	// the innermost section holding the link cites it
	rows, err := tx.QueryContext(ctx, `SELECT page_id, section_id, depth FROM kb_sections WHERE user_id=? AND page_id!=? AND instr(html, ?) > 0
		ORDER BY page_id, depth DESC`, user, pageID, citeLink(pageID, sectionID))
	if err != nil {
		return 0, 0, err
	}
	type cite struct{ page, section string }
	var cites []cite
	for rows.Next() {
		var c cite
		var depth int
		if rows.Scan(&c.page, &c.section, &depth) == nil {
			cites = append(cites, c)
		}
	}
	rows.Close()
	for _, c := range cites {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO kb_basis_flags(user_id, page_id, section_id, correction_id, state, created_at)
			VALUES(?,?,?,?,'open',?)`, user, c.page, c.section, id, at); err != nil {
			return 0, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return id, len(cites), nil
}

// --- tools (in the knowledge set)

func (t *kbToolSet) verify(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in struct {
		Page, Section, Evidence string
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	if strings.TrimSpace(in.Evidence) == "" {
		return tools.Result{}, tools.Error("evidence: what you checked it against")
	}
	if _, err := t.writable(ctx, in.Page); err != nil {
		return tools.Result{}, err
	}
	if err := t.h.addVerification(ctx, t.user(), in.Page, in.Section, t.c.S.ID, kb.ActorModel, in.Evidence); err != nil {
		return tools.Result{}, tools.Error(userMessage(err, "could not record it"))
	}
	return tools.Result{Text: fmt.Sprintf("re-verified %s#%s on %s by this session", in.Page, in.Section, t.h.today(t.user()))}, nil
}

func (t *kbToolSet) correct(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in struct {
		Page, Section, HTML, Was, Now, Evidence string
		Version                                 int64
	}
	if err := kbDecode(input, &in); err != nil {
		return tools.Result{}, err
	}
	if strings.TrimSpace(in.Evidence) == "" {
		return tools.Result{}, tools.Error("evidence: link the command, log, measurement or page that shows it")
	}
	if _, err := t.writable(ctx, in.Page); err != nil {
		return tools.Result{}, err
	}
	var saved string
	if strings.TrimSpace(in.HTML) != "" {
		patch, _ := json.Marshal(map[string]any{"page": in.Page, "summary": "correction: " + kbClip(in.Now, 200),
			"patches": []map[string]any{{"op": "replace", "id": in.Section, "version": in.Version, "html": in.HTML}}})
		res, err := t.patchPlain(ctx, patch)
		if err != nil {
			return tools.Result{}, err
		}
		saved = res
	}
	id, n, err := t.h.addCorrection(ctx, t.user(), in.Page, in.Section, in.Was, in.Now, in.Evidence, t.c.S.ID, kb.ActorModel)
	if err != nil {
		return tools.Result{}, tools.Error(userMessage(err, "could not record the correction"))
	}
	// the session's attempt lists the statement it changed, linked to the correction
	if t.h.records != nil {
		if a := t.h.sessionAttempt(t.user(), t.c.S.ID); a != nil {
			d := dataOf(a)
			changed, _ := d["changed"].([]any)
			changed = append(changed, map[string]any{"old": in.Was, "new": in.Now, "evidence": in.Evidence, "correction": id})
			b, _ := json.Marshal(map[string]any{"changed": changed})
			_, _ = t.h.records.Update(t.user(), a.ID, records.Patch{Data: b}, records.Editor{Kind: records.EditorAssistant, SessionID: t.c.S.ID})
		}
	}
	return tools.Result{Text: saved + fmt.Sprintf("correction %d recorded on %s#%s; %d citing section(s) flagged for review", id, in.Page, in.Section, n)}, nil
}

// observedHint names the changed sections of a save that are Observed.
func (h *Hub) observedHint(ctx context.Context, user, pageID string, changed []string) string {
	p, err := h.kb.store.Page(ctx, user, pageID)
	if err != nil {
		return ""
	}
	pb, err := kb.ParseBasis(p.HTML)
	if err != nil {
		return ""
	}
	fd := folderDefault(h.folderBases(ctx, user), p.Path)
	var obs []string
	for _, id := range changed {
		if _, ok := pb.Sections[id]; ok && pb.Label(id, fd) == kb.BasisObserved {
			obs = append(obs, id)
		}
	}
	if len(obs) == 0 {
		return ""
	}
	return fmt.Sprintf(prompts.PatchObservedHint, strings.Join(obs, ", ")) + "\n"
}

// --- routes

func (h *Hub) basisRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/kb/pages/{id}/basis", h.requireAPI(h.kbOn(h.apiPageBasis)))
	mux.HandleFunc("POST /api/kb/pages/{id}/sections/{sid}/verify", h.requireAPI(h.kbOn(h.apiBasisVerify)))
	mux.HandleFunc("POST /api/kb/pages/{id}/sections/{sid}/corrections", h.requireAPI(h.kbOn(h.apiBasisCorrect)))
	mux.HandleFunc("GET /api/kb/projects/{id}/corrections", h.requireAPI(h.kbOn(h.apiProjectCorrections)))
	mux.HandleFunc("GET /api/kb/review", h.requireAPI(h.kbOn(h.apiBasisReview)))
	mux.HandleFunc("POST /api/kb/review", h.requireAPI(h.kbOn(h.apiBasisReviewDecide)))
	mux.HandleFunc("GET /api/kb/folders/basis", h.requireAPI(h.kbOn(h.apiFolderBases)))
	mux.HandleFunc("PUT /api/kb/folders/basis", h.requireAPI(h.kbOn(h.apiPutFolderBasis)))
}

func (h *Hub) apiPageBasis(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	p, err := h.kb.store.Page(r.Context(), ws.User.Sub, r.PathValue("id"))
	if err != nil {
		apiError(w, http.StatusNotFound, "no such page")
		return
	}
	v, err := h.pageBasis(r.Context(), ws.User.Sub, p)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	v.Project = h.pageProject(r.Context(), ws.User.Sub, p.ID)
	writeJSON(w, http.StatusOK, v)
}

func (h *Hub) apiBasisVerify(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var q struct {
		Evidence string `json:"evidence"`
	}
	if !decodeBody(w, r, &q) {
		return
	}
	if err := h.addVerification(r.Context(), ws.User.Sub, r.PathValue("id"), r.PathValue("sid"), "", kb.ActorPerson, strings.TrimSpace(q.Evidence)); err != nil {
		apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "internal error"))
		return
	}
	h.store.Audit(ws.User.Sub, "kb_verify", r.PathValue("id")+"#"+r.PathValue("sid"))
	writeJSON(w, http.StatusCreated, map[string]any{})
}

func (h *Hub) apiBasisCorrect(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var q struct {
		Was      string `json:"was"`
		Now      string `json:"now"`
		Evidence string `json:"evidence"`
	}
	if !decodeBody(w, r, &q) {
		return
	}
	id, n, err := h.addCorrection(r.Context(), ws.User.Sub, r.PathValue("id"), r.PathValue("sid"), q.Was, q.Now, q.Evidence, "", kb.ActorPerson)
	if err != nil {
		apiError(w, errStatus(err, http.StatusBadRequest), userMessage(err, "internal error"))
		return
	}
	h.store.Audit(ws.User.Sub, "kb_correct", r.PathValue("id")+"#"+r.PathValue("sid")+" "+strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "flagged": n})
}

// projectPageIDs are the ids of a project's pages as an IN list's arguments.
func (h *Hub) projectPageIDs(ctx context.Context, user, project string) ([]any, string, error) {
	pages, err := h.projectPageSet(ctx, user, project)
	if err != nil {
		return nil, "", err
	}
	if len(pages) == 0 {
		return nil, "", sql.ErrNoRows
	}
	args := make([]any, 0, len(pages))
	for _, p := range pages {
		args = append(args, p.ID)
	}
	return args, "(" + strings.TrimSuffix(strings.Repeat("?,", len(args)), ",") + ")", nil
}

func (h *Hub) apiProjectCorrections(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	user := ws.User.Sub
	if _, err := h.projectPage(r.Context(), user, r.PathValue("id")); err != nil {
		projectError(w, err)
		return
	}
	ids, in, err := h.projectPageIDs(r.Context(), user, r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"corrections": []any{}})
		return
	}
	loc := h.userLoc(user)
	rows, err := h.store.db.QueryContext(r.Context(), `SELECT `+correctionCols+`, COALESCE(p.title,''), COALESCE(s.heading,'')
		FROM kb_corrections c LEFT JOIN kb_pages p ON p.user_id=c.user_id AND p.id=c.page_id
		LEFT JOIN kb_sections s ON s.user_id=c.user_id AND s.page_id=c.page_id AND s.section_id=c.section_id
		WHERE c.user_id=? AND c.page_id IN `+in+` ORDER BY c.at DESC`, append([]any{user}, ids...)...)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	defer rows.Close()
	out := []basisCorrection{}
	for rows.Next() {
		var c basisCorrection
		if rows.Scan(&c.ID, &c.PageID, &c.SectionID, &c.Was, &c.Now, &c.Evidence, &c.SessionID, &c.Actor, &c.Version, &c.At, &c.PageTitle, &c.Heading) == nil {
			c.Date = dateIn(loc, c.At)
			out = append(out, c)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"corrections": out})
}

// apiBasisReview lists the flags: open ones by default, state=all for every one, with
// project= the flags on that project's pages.
func (h *Hub) apiBasisReview(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	user := ws.User.Sub
	where, args := `1`, []any{}
	if r.URL.Query().Get("state") != "all" {
		where = `f.state='open'`
	}
	if pr := r.URL.Query().Get("project"); pr != "" {
		ids, in, err := h.projectPageIDs(r.Context(), user, pr)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"flags": []any{}})
			return
		}
		where += ` AND f.page_id IN ` + in
		args = append(args, ids...)
	}
	flags, err := h.basisFlags(r.Context(), user, where, args...)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"flags": flags})
}

func (h *Hub) apiBasisReviewDecide(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var q struct {
		Page       string `json:"page"`
		Section    string `json:"section"`
		Correction int64  `json:"correction"`
		State      string `json:"state"`
	}
	if !decodeBody(w, r, &q) {
		return
	}
	if q.State != "open" && q.State != "holds" {
		apiError(w, http.StatusBadRequest, "state: open or holds")
		return
	}
	res, err := h.store.db.ExecContext(r.Context(), `UPDATE kb_basis_flags SET state=?, decided_at=? WHERE user_id=? AND page_id=? AND section_id=? AND correction_id=?`,
		q.State, time.Now().UnixMilli(), ws.User.Sub, q.Page, q.Section, q.Correction)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		apiError(w, http.StatusNotFound, "no such flag")
		return
	}
	h.store.Audit(ws.User.Sub, "kb_review", fmt.Sprintf("%s#%s %d %s", q.Page, q.Section, q.Correction, q.State))
	writeJSON(w, http.StatusOK, map[string]any{"state": q.State})
}

func (h *Hub) apiFolderBases(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	writeJSON(w, http.StatusOK, map[string]any{"folders": h.folderBases(r.Context(), ws.User.Sub)})
}

func (h *Hub) apiPutFolderBasis(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var q struct {
		Path  string `json:"path"`
		Basis string `json:"basis"`
	}
	if !decodeBody(w, r, &q) {
		return
	}
	q.Path = strings.Trim(strings.TrimSpace(q.Path), "/")
	if q.Path == "" || utf8.RuneCountInString(q.Path) > 400 || strings.Contains(q.Path, "..") {
		apiError(w, http.StatusBadRequest, "path: a folder path")
		return
	}
	var err error
	switch q.Basis {
	case "":
		_, err = h.store.db.ExecContext(r.Context(), `DELETE FROM kb_folder_basis WHERE user_id=? AND path=?`, ws.User.Sub, q.Path)
	case kb.BasisSettled, kb.BasisObserved, kb.BasisHypothesis:
		_, err = h.store.db.ExecContext(r.Context(), `INSERT INTO kb_folder_basis(user_id, path, basis, updated_at) VALUES(?,?,?,?)
			ON CONFLICT(user_id, path) DO UPDATE SET basis=excluded.basis, updated_at=excluded.updated_at`, ws.User.Sub, q.Path, q.Basis, time.Now().UnixMilli())
	default:
		apiError(w, http.StatusBadRequest, "basis: settled, observed, hypothesis or empty")
		return
	}
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.store.Audit(ws.User.Sub, "kb_folder_basis", q.Path+" "+q.Basis)
	writeJSON(w, http.StatusOK, map[string]any{"path": q.Path, "basis": q.Basis})
}
