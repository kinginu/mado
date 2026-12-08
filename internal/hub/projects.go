package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/records"
)

// Projects (DESIGN §37.3): a project is a knowledge page of type project. A session may
// name one as its primary project (session_opts.project), which groups it in the sidebar
// and on the project page; the page's provenance stays the many-to-many record (§33.8).

const projectSchema = `
CREATE TABLE IF NOT EXISTS project_settings(user_id TEXT NOT NULL, page_id TEXT NOT NULL, json TEXT NOT NULL DEFAULT '{}',
  updated_at INTEGER NOT NULL, PRIMARY KEY(user_id, page_id));
`

var projectMigrations = []string{
	`ALTER TABLE session_opts ADD COLUMN project TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE session_opts ADD COLUMN context TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE session_opts ADD COLUMN context_sent INTEGER NOT NULL DEFAULT 0`,
	`CREATE INDEX IF NOT EXISTS session_opts_project ON session_opts(project) WHERE project != ''`,
}

// PageTypeProject is the page type that makes a page a project.
const PageTypeProject = "project"

func (s *Store) setupProjects() error {
	if _, err := s.db.Exec(projectSchema); err != nil {
		return err
	}
	for _, m := range projectMigrations {
		if _, err := s.db.Exec(m); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	return nil
}

// ProjectSettings are a project's defaults for new sessions started from its page.
type ProjectSettings struct {
	Machine     string `json:"machine,omitempty"`      // code sessions: machine name
	CWD         string `json:"cwd,omitempty"`          // code sessions: working directory
	ChatBackend string `json:"chat_backend,omitempty"` // chats: "claude" or "light"
	ChatProfile string `json:"chat_profile,omitempty"` // Claude Code chats: profile
	ChatModel   string `json:"chat_model,omitempty"`   // the main model (claude) or chat model (light)
}

func (ps *ProjectSettings) normalize() error {
	ps.Machine, ps.CWD = strings.TrimSpace(ps.Machine), strings.TrimSpace(ps.CWD)
	ps.ChatProfile, ps.ChatModel = strings.TrimSpace(ps.ChatProfile), strings.TrimSpace(ps.ChatModel)
	if ps.ChatBackend != "" && ps.ChatBackend != BackendClaude && ps.ChatBackend != BackendLight {
		return userError(`chat_backend must be "claude", "light" or empty`)
	}
	for _, v := range []string{ps.Machine, ps.CWD, ps.ChatProfile, ps.ChatModel} {
		if utf8.RuneCountInString(v) > 400 || !utf8.ValidString(v) {
			return userError("project settings: value too long")
		}
	}
	if ps.CWD != "" && !strings.HasPrefix(ps.CWD, "/") && !strings.HasPrefix(ps.CWD, "~") {
		return userError("project settings: cwd must be an absolute path")
	}
	return nil
}

func (s *Store) ProjectSettings(user, pageID string) ProjectSettings {
	var js string
	var ps ProjectSettings
	if s.db.QueryRow(`SELECT json FROM project_settings WHERE user_id=? AND page_id=?`, user, pageID).Scan(&js) == nil {
		_ = json.Unmarshal([]byte(js), &ps)
	}
	return ps
}

func (s *Store) SetProjectSettings(user, pageID string, ps ProjectSettings) error {
	b, _ := json.Marshal(ps)
	_, err := s.db.Exec(`INSERT INTO project_settings(user_id, page_id, json, updated_at) VALUES(?,?,?,?)
		ON CONFLICT(user_id, page_id) DO UPDATE SET json=excluded.json, updated_at=excluded.updated_at`, user, pageID, string(b), time.Now().UnixMilli())
	return err
}

// ContextRef is one thing a new session is told about before its first message: the
// project page, its folder (a search prefix) or a map. Shown as a removable chip.
type ContextRef struct {
	Kind  string `json:"kind"` // page | section | folder | map
	ID    string `json:"id"`   // page id, page#section, folder path or map id
	Title string `json:"title,omitempty"`
}

func normalizeContext(in []ContextRef) ([]ContextRef, error) {
	if len(in) > 10 {
		return nil, userError("context: at most 10 entries")
	}
	out := []ContextRef{}
	for _, c := range in {
		c.ID, c.Title = strings.TrimSpace(c.ID), strings.TrimSpace(c.Title)
		if c.Kind != "page" && c.Kind != "section" && c.Kind != "folder" && c.Kind != "map" {
			return nil, userError("context: kind must be page, section, folder or map")
		}
		if c.ID == "" || utf8.RuneCountInString(c.ID) > 400 || utf8.RuneCountInString(c.Title) > 200 ||
			strings.ContainsAny(c.ID+c.Title, "\n\r\x00") {
			return nil, userError("context: bad entry")
		}
		out = append(out, c)
	}
	return out, nil
}

// SessionProject is the primary project of a session, "" when none.
func (s *Store) SessionProject(id string) string { return s.sessionOpt(id, "project") }

// SetSessionProject sets ("" clears) the primary project of a session.
func (s *Store) SetSessionProject(id, page string) error { return s.setSessionOpt(id, "project", page) }

// SessionContext is the context a session is given with its first message, and
// whether it was sent.
func (s *Store) SessionContext(id string) ([]ContextRef, bool) {
	var js string
	var sent int
	_ = s.db.QueryRow(`SELECT context, context_sent FROM session_opts WHERE session_id=?`, id).Scan(&js, &sent)
	var refs []ContextRef
	_ = json.Unmarshal([]byte(js), &refs)
	return refs, sent != 0
}

func (s *Store) SetSessionContext(id string, refs []ContextRef) error {
	b, _ := json.Marshal(refs)
	return s.setSessionOpt(id, "context", string(b))
}

func (s *Store) markContextSent(id string) {
	_, _ = s.db.Exec(`UPDATE session_opts SET context_sent=1 WHERE session_id=?`, id)
}

// ownerProjects maps the owner's session ids to their primary project.
func (s *Store) ownerProjects(owner string) map[string]string {
	out := map[string]string{}
	rows, err := s.db.Query(`SELECT o.session_id, o.project FROM session_opts o JOIN sessions s ON s.id=o.session_id
		WHERE s.owner_sub=? AND o.project != ''`, owner)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, p string
		if rows.Scan(&id, &p) == nil {
			out[id] = p
		}
	}
	return out
}

// sessionLastTS is the time of a session's newest event ("" when none).
func (s *Store) sessionLastTS(id string) string {
	var ts string
	_ = s.db.QueryRow(`SELECT ts FROM events WHERE session_id=? ORDER BY seq DESC LIMIT 1`, id).Scan(&ts)
	return ts
}

// --- the project's page

// projectPage loads a project page of the user; a page of another type is a userError.
func (h *Hub) projectPage(ctx context.Context, user, id string) (*kb.Page, error) {
	if h.kb == nil {
		return nil, userError("the knowledge base is off")
	}
	p, err := h.kb.store.Page(ctx, user, id)
	if err != nil {
		return nil, err
	}
	if p.Type != PageTypeProject {
		return nil, userError(fmt.Sprintf("page %s is not a project (type %s)", id, p.Type))
	}
	return p, nil
}

// headerProps reads the header's dl of a page (dt → dd text), as the page view shows it.
func headerProps(src string) map[string]string {
	out := map[string]string{}
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		return out
	}
	var header *html.Node
	var find func(*html.Node)
	find = func(n *html.Node) {
		if header != nil {
			return
		}
		if n.Type == html.ElementNode && n.Data == "header" {
			header = n
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c)
		}
	}
	find(doc)
	if header == nil {
		return out
	}
	for dl := header.FirstChild; dl != nil; dl = dl.NextSibling {
		if dl.Type != html.ElementNode || dl.Data != "dl" {
			continue
		}
		key := ""
		for c := dl.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode {
				continue
			}
			switch c.Data {
			case "dt":
				key = strings.TrimSpace(nodeText(c))
			case "dd":
				if key != "" {
					out[key] = strings.Join(strings.Fields(nodeText(c)), " ")
				}
				key = ""
			}
		}
	}
	return out
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

// The page type's status property (the project type's 状態, a page content heading).
const projectStatusProp = "状態"

// projectGoal is one line for a card: the goal section's text, else the summary's, else the lead.
func (h *Hub) projectGoal(ctx context.Context, user, pageID string, secs []kb.Section, lead string) string {
	pick := func(role string) string {
		for _, s := range secs {
			if s.Role != role {
				continue
			}
			if full, err := h.kb.store.GetSection(ctx, user, pageID, s.ID); err == nil && strings.TrimSpace(full.Text) != "" {
				return full.Text
			}
		}
		return ""
	}
	g := pick("goal")
	if g == "" {
		g = pick("summary")
	}
	if g == "" {
		g = lead
	}
	g = strings.Join(strings.Fields(g), " ")
	if r := []rune(g); len(r) > 160 {
		g = string(r[:159]) + "…"
	}
	return g
}

// projectMap is the map the project page's item is placed on, a project map first.
func (h *Hub) projectMap(ctx context.Context, user string, p *kb.Page) (id, title string) {
	if p.Item == "" {
		return "", ""
	}
	pls, err := h.kb.store.ItemPlacements(ctx, user, p.Item)
	if err != nil || len(pls) == 0 {
		return "", ""
	}
	kinds, _ := h.kb.store.MapKinds(ctx, user)
	best := pls[0].MapID
	for _, pl := range pls {
		if kinds[pl.MapID] == kb.MapProject {
			best = pl.MapID
			break
		}
	}
	if m, err := h.kb.store.Map(ctx, user, best); err == nil {
		title = m.TitleJa
		if title == "" {
			title = m.TitleEn
		}
	}
	return best, title
}

// defaultProjectContext: the page, its folder and its map.
func (h *Hub) defaultProjectContext(ctx context.Context, user string, p *kb.Page) []ContextRef {
	out := []ContextRef{{Kind: "page", ID: p.ID, Title: p.Title}}
	if dir := path.Dir(p.Path); dir != "." && dir != "/" && dir != "" {
		out = append(out, ContextRef{Kind: "folder", ID: dir, Title: path.Base(dir)})
	}
	if id, title := h.projectMap(ctx, user, p); id != "" {
		out = append(out, ContextRef{Kind: "map", ID: id, Title: title})
	}
	return out
}

// contextNote is the note a session gets once, before its first message: it names the
// page, folder and map and leaves the reading to the model (read, search),
// so the session's prompt stays small and its cache holds.
func contextNote(refs []ContextRef) string {
	if len(refs) == 0 {
		return ""
	}
	lines := []string{prompts.ContextLead}
	for _, c := range refs {
		switch c.Kind {
		case "page":
			lines = append(lines, fmt.Sprintf(prompts.ContextPage, c.Title, c.ID))
		case "section":
			page, sec, _ := strings.Cut(c.ID, "#")
			lines = append(lines, fmt.Sprintf(prompts.ContextSection, c.Title, page, page, sec))
		case "folder":
			lines = append(lines, fmt.Sprintf(prompts.ContextFolder, c.ID))
		case "map":
			lines = append(lines, fmt.Sprintf(prompts.ContextMap, c.Title, c.ID))
		case "attempt": // set by the hub only (DESIGN §39.4)
			var att, item int64
			if _, err := fmt.Sscanf(c.ID, "%d/%d", &att, &item); err == nil {
				lines = append(lines, fmt.Sprintf(prompts.AttemptNote, att, item, c.Title))
			}
		}
	}
	lines = append(lines, prompts.RecordsBasis)
	return strings.Join(lines, "\n")
}

// pendingContextNote is the note to send with this message, "" when there is none, it
// was sent, or the session has no knowledge tools to follow it with.
func (h *Hub) pendingContextNote(s *Session) string {
	refs, sent := h.store.SessionContext(s.ID)
	if sent || len(refs) == 0 || !h.store.SessionScope(s.ID).Knowledge() {
		return ""
	}
	return contextNote(refs)
}

// startProject sets a new session's project and context (the page's default when refs is nil).
func (h *Hub) startProject(ctx context.Context, user, sessionID, project string, refs *[]ContextRef) error {
	if project == "" { // a chat about a page or a section, outside any project
		if refs == nil {
			return nil
		}
		list, err := normalizeContext(*refs)
		if err != nil {
			return err
		}
		return h.store.SetSessionContext(sessionID, list)
	}
	p, err := h.projectPage(ctx, user, project)
	if err != nil {
		return err
	}
	var list []ContextRef
	if refs != nil {
		if list, err = normalizeContext(*refs); err != nil {
			return err
		}
	} else {
		list = h.defaultProjectContext(ctx, user, p)
	}
	if err := h.store.SetSessionProject(sessionID, p.ID); err != nil {
		return err
	}
	if err := h.store.setSessionHome(sessionID, h.projectHome(ctx, user, p.ID)); err != nil {
		return err
	}
	return h.store.SetSessionContext(sessionID, list)
}

// --- the API

func (h *Hub) projectRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/kb/projects", h.requireAPI(h.kbOn(h.apiProjects)))
	mux.HandleFunc("GET /api/kb/projects/{id}", h.requireAPI(h.kbOn(h.apiProject)))
	mux.HandleFunc("PUT /api/kb/projects/{id}/settings", h.requireAPI(h.kbOn(h.apiProjectSettings)))
}

// kbOn answers 404 while the knowledge base is off.
func (h *Hub) kbOn(next func(http.ResponseWriter, *http.Request, *WebSession)) func(http.ResponseWriter, *http.Request, *WebSession) {
	return func(w http.ResponseWriter, r *http.Request, ws *WebSession) {
		if h.kb == nil {
			apiError(w, http.StatusNotFound, "the knowledge base is off")
			return
		}
		next(w, r, ws)
	}
}

type projectView struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Path     string `json:"path"`
	Status   string `json:"status,omitempty"`
	Goal     string `json:"goal,omitempty"`
	Updated  int64  `json:"updated_at"`
	LastAt   int64  `json:"last_at"` // the page's last change or a session's last event, ms
	Sessions int    `json:"sessions"`
	Running  int    `json:"running"`
	OpenWork int    `json:"open_work"` // work items proposed, planned, active or waiting
	MapID    string `json:"map_id,omitempty"`
	MapTitle string `json:"map_title,omitempty"`
}

type projectSessionView struct {
	apiSessionView
	LastAt  int64           `json:"last_at"`
	Changes []projectChange `json:"changes"`
}

// projectChange is a section of the project page a session changed, with its last kind.
type projectChange struct {
	Section string `json:"section"`
	Heading string `json:"heading"`
	Kind    string `json:"kind"`
}

func tsMillis(ts string) int64 {
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		return t.UnixMilli()
	}
	return 0
}

// projectSessions are the owner's sessions grouped by primary project.
func (h *Hub) projectSessions(owner string) (map[string][]*Session, error) {
	ss, err := h.store.SessionsByOwner(owner)
	if err != nil {
		return nil, err
	}
	byID := h.store.ownerProjects(owner)
	out := map[string][]*Session{}
	for _, s := range ss {
		if p := byID[s.ID]; p != "" && s.ResumedBy == "" {
			out[p] = append(out[p], s)
		}
	}
	return out, nil
}

func (h *Hub) sessionLastAt(s *Session) int64 {
	at := tsMillis(s.CreatedAt)
	if v := tsMillis(h.store.sessionLastTS(s.ID)); v > at {
		at = v
	}
	if v := tsMillis(s.LastTS); v > at {
		at = v
	}
	return at
}

func (h *Hub) projectViewOf(ctx context.Context, user string, p kb.Page, ss []*Session) projectView {
	v := projectView{ID: p.ID, Title: p.Title, Path: p.Path, Updated: p.UpdatedAt, LastAt: p.UpdatedAt, Sessions: len(ss)}
	if full, err := h.kb.store.Page(ctx, user, p.ID); err == nil {
		v.Status = headerProps(full.HTML)[projectStatusProp]
	}
	secs, _ := h.kb.store.Sections(ctx, user, p.ID)
	v.Goal = h.projectGoal(ctx, user, p.ID, secs, p.Lead)
	v.MapID, v.MapTitle = h.projectMap(ctx, user, &p)
	v.OpenWork = h.openWork(user, p.ID)
	for _, s := range ss {
		if h.sessionView(s).Running {
			v.Running++
		}
		if at := h.sessionLastAt(s); at > v.LastAt {
			v.LastAt = at
		}
	}
	return v
}

// workOpen are the statuses of work still to do (the Work block's "open" filter).
var workOpen = []string{"proposed", "planned", "active", "waiting"}

// openWork counts a project's open work items.
func (h *Hub) openWork(user, project string) int {
	if h.records == nil {
		return 0
	}
	items, _, err := h.records.Find(user, records.Query{Types: []string{workType}, Project: project, Limit: 5000})
	if err != nil {
		return 0
	}
	n := 0
	for _, r := range items {
		if slices.Contains(workOpen, sOf(dataOf(r), "status")) {
			n++
		}
	}
	return n
}

func (h *Hub) apiProjects(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, user := r.Context(), ws.User.Sub
	pages, err := h.kb.store.Pages(ctx, user, "")
	if err != nil {
		kbError(w, err)
		return
	}
	bySession, err := h.projectSessions(user)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := []projectView{}
	for _, p := range pages {
		if p.Type == PageTypeProject {
			out = append(out, h.projectViewOf(ctx, user, p, bySession[p.ID]))
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].LastAt > out[j].LastAt })
	writeJSON(w, http.StatusOK, map[string]any{"projects": out})
}

func (h *Hub) apiProject(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, user := r.Context(), ws.User.Sub
	p, err := h.projectPage(ctx, user, r.PathValue("id"))
	if err != nil {
		projectError(w, err)
		return
	}
	bySession, err := h.projectSessions(user)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	ss := bySession[p.ID]
	secs, _ := h.kb.store.Sections(ctx, user, p.ID)
	heading := map[string]string{}
	for _, s := range secs {
		heading[s.ID] = s.Heading
	}
	views := make([]projectSessionView, 0, len(ss))
	for _, s := range ss {
		v := projectSessionView{apiSessionView: h.sessionView(s), LastAt: h.sessionLastAt(s), Changes: []projectChange{}}
		v.Project = p.ID
		v.ProjectTitle = p.Title
		evs, _ := h.kb.store.SessionEvents(ctx, user, s.ID)
		seen := map[string]int{}
		for _, e := range evs {
			if e.PageID != p.ID || e.Kind == "read" {
				continue
			}
			for _, sid := range e.Sections {
				if i, ok := seen[sid]; ok {
					v.Changes[i].Kind = e.Kind
					continue
				}
				seen[sid] = len(v.Changes)
				v.Changes = append(v.Changes, projectChange{Section: sid, Heading: heading[sid], Kind: e.Kind})
			}
		}
		views = append(views, v)
	}
	sort.SliceStable(views, func(i, j int) bool {
		if views[i].Running != views[j].Running {
			return views[i].Running
		}
		return views[i].LastAt > views[j].LastAt
	})
	writeJSON(w, http.StatusOK, map[string]any{"project": h.projectViewOf(ctx, user, *p, ss), "sessions": views,
		"settings": h.store.ProjectSettings(user, p.ID), "context": h.defaultProjectContext(ctx, user, p)})
}

func (h *Hub) apiProjectSettings(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	p, err := h.projectPage(r.Context(), ws.User.Sub, r.PathValue("id"))
	if err != nil {
		projectError(w, err)
		return
	}
	var ps ProjectSettings
	if !decodeBody(w, r, &ps) {
		return
	}
	if err := ps.normalize(); err != nil {
		apiError(w, http.StatusBadRequest, userMessage(err, "bad settings"))
		return
	}
	if err := h.store.SetProjectSettings(ws.User.Sub, p.ID, ps); err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.store.Audit(ws.User.Sub, "project_settings", p.ID)
	writeJSON(w, http.StatusOK, ps)
}

func projectError(w http.ResponseWriter, err error) {
	var ue userError
	if errors.As(err, &ue) {
		apiError(w, http.StatusBadRequest, string(ue))
		return
	}
	kbError(w, err)
}

// setSessionProject is PATCH /api/sessions/{id} {"project"}: "" clears it.
func (h *Hub) setSessionProject(ctx context.Context, ws *WebSession, s *Session, project string) error {
	project = strings.TrimSpace(project)
	if project != "" {
		if _, err := h.projectPage(ctx, ws.User.Sub, project); err != nil {
			if errors.Is(err, kb.ErrNotFound) {
				return userError("no such project page")
			}
			return err
		}
	}
	if err := h.store.SetSessionProject(s.ID, project); err != nil {
		return err
	}
	if err := h.store.setSessionHome(s.ID, h.projectHome(ctx, ws.User.Sub, project)); err != nil {
		return err
	}
	h.store.Audit(ws.User.Sub, "session_project", s.ID+" "+project)
	return nil
}

// withProject adds a session's project and home to its view; titles maps page ids to
// titles and folders project pages to their folders (nil: looked up).
func (h *Hub) withProject(ctx context.Context, v *apiSessionView, s *Session, p sessionPlace, titles, folders map[string]string) {
	if s.Origin == OriginExternal {
		return
	}
	if folders == nil && p.project != "" {
		folders = h.sessionFolders(ctx, s.OwnerSub)
	}
	v.Home = homeOf(p, folders)
	if p.project == "" {
		return
	}
	v.Project = p.project
	if titles != nil {
		v.ProjectTitle = titles[p.project]
	} else if h.kb != nil {
		if pg, err := h.kb.store.Page(ctx, s.OwnerSub, p.project); err == nil {
			v.ProjectTitle = pg.Title
		}
	}
}

// placeOf is a session's project and stored home.
func (s *Store) placeOf(id string) sessionPlace {
	return sessionPlace{project: s.SessionProject(id), home: s.SessionHome(id)}
}

// withContext adds the chips a session shows before its first message.
func (h *Hub) withContext(v *apiSessionView, s *Session) {
	refs, sent := h.store.SessionContext(s.ID)
	if len(refs) > 0 && !sent && s.State != proto.StateExited {
		v.Context = refs
	}
}

// projectHome is a project's folder, "" for no project.
func (h *Hub) projectHome(ctx context.Context, user, project string) string {
	if project == "" {
		return ""
	}
	return h.sessionFolders(ctx, user)[project]
}

// projectTitles maps the owner's project pages to their titles, for the session list.
func (h *Hub) projectTitles(ctx context.Context, owner string) map[string]string {
	out := map[string]string{}
	if h.kb == nil {
		return out
	}
	pages, err := h.kb.store.Pages(ctx, owner, "")
	if err != nil {
		return out
	}
	for _, p := range pages {
		if p.Type == PageTypeProject {
			out[p.ID] = p.Title
		}
	}
	return out
}
