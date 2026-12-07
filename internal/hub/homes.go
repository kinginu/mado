package hub

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/kinginu/mado/internal/kb"
)

// A session's home (DESIGN §41.2): the folder it belongs to. A project session's home is
// its project's folder (§38.1), followed live, so a moved project page takes its sessions
// along; any other session keeps the stored path. No home is "unfiled".

var homeMigrations = []string{
	`ALTER TABLE session_opts ADD COLUMN home TEXT NOT NULL DEFAULT ''`,
	`CREATE INDEX IF NOT EXISTS session_opts_home ON session_opts(home) WHERE home != ''`,
}

func (s *Store) setupHomes() error {
	for _, m := range homeMigrations {
		if _, err := s.db.Exec(m); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	return nil
}

// SessionHome is the stored home of a session, "" when none.
func (s *Store) SessionHome(id string) string { return s.sessionOpt(id, "home") }

func (s *Store) setSessionHome(id, home string) error { return s.setSessionOpt(id, "home", home) }

// sessionPlace is a session's primary project and stored home.
type sessionPlace struct{ project, home string }

// ownerPlaces maps the owner's session ids to their project and stored home.
func (s *Store) ownerPlaces(owner string) map[string]sessionPlace {
	out := map[string]sessionPlace{}
	rows, err := s.db.Query(`SELECT o.session_id, o.project, o.home FROM session_opts o JOIN sessions s ON s.id=o.session_id
		WHERE s.owner_sub=? AND (o.project != '' OR o.home != '')`, owner)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var p sessionPlace
		if rows.Scan(&id, &p.project, &p.home) == nil {
			out[id] = p
		}
	}
	return out
}

// homeOf is the effective home: the project's folder when the project page exists.
func homeOf(p sessionPlace, folders map[string]string) string {
	if dir, ok := folders[p.project]; ok && p.project != "" {
		return dir
	}
	return p.home
}

// backfillHomes gives project sessions without a home their project's folder, once per
// row; the view follows the project live, the column serves filters and the archive.
func (h *Hub) backfillHomes(ctx context.Context) error {
	if h.kb == nil {
		return nil
	}
	rows, err := h.store.db.Query(`SELECT o.session_id, o.project, s.owner_sub FROM session_opts o JOIN sessions s ON s.id=o.session_id
		WHERE o.project != '' AND o.home = ''`)
	if err != nil {
		return err
	}
	type row struct{ id, project, owner string }
	var todo []row
	for rows.Next() {
		var r row
		if rows.Scan(&r.id, &r.project, &r.owner) == nil {
			todo = append(todo, r)
		}
	}
	rows.Close()
	byOwner := map[string]map[string]string{}
	for _, r := range todo {
		folders, ok := byOwner[r.owner]
		if !ok {
			pages, err := h.kb.store.Pages(ctx, r.owner, "")
			if err != nil {
				return err
			}
			folders = projectFolders(pages)
			byOwner[r.owner] = folders
		}
		if dir := folders[r.project]; dir != "" {
			if err := h.store.setSessionHome(r.id, dir); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkHome validates a home folder path ("" is unfiled).
func checkHome(home string) error {
	if home == "" {
		return nil
	}
	if err := kb.CheckPath(home); err != nil {
		return userError("home: " + err.Error())
	}
	return nil
}

// folderIndex is the page that acts as a folder's index: the project page for a project
// folder, else the page named like the folder inside it (Courses/x/x). nil when none.
func folderIndex(pages []kb.Page, folder string) *kb.Page {
	for id, dir := range projectFolders(pages) {
		if dir == folder {
			for i := range pages {
				if pages[i].ID == id {
					return &pages[i]
				}
			}
		}
	}
	want := folder + "/" + path.Base(folder)
	for i := range pages {
		if pages[i].Path == want {
			return &pages[i]
		}
	}
	return nil
}

// projectOfFolder is the project whose folder is exactly folder, "" when none.
func projectOfFolder(pages []kb.Page, folder string) string {
	for id, dir := range projectFolders(pages) {
		if dir == folder {
			return id
		}
	}
	return ""
}

// homeContext is the default context of a session in a folder: the folder as the search
// prefix and its index page, if it has one.
func homeContext(pages []kb.Page, folder string) []ContextRef {
	var out []ContextRef
	if p := folderIndex(pages, folder); p != nil {
		out = append(out, ContextRef{Kind: "page", ID: p.ID, Title: p.Title})
	}
	return append(out, ContextRef{Kind: "folder", ID: folder, Title: path.Base(folder)})
}

// setHome files a session under a folder ("" unfiles it). The folder of a project makes
// the session that project's (§37.3); any other folder clears the project.
func (h *Hub) setHome(ctx context.Context, user, sessionID, home string) (project string, err error) {
	home = strings.Trim(strings.TrimSpace(home), "/")
	if err := checkHome(home); err != nil {
		return "", err
	}
	if home != "" && h.kb != nil {
		pages, err := h.kb.store.Pages(ctx, user, "")
		if err != nil {
			return "", err
		}
		project = projectOfFolder(pages, home)
	}
	if err := h.store.SetSessionProject(sessionID, project); err != nil {
		return "", err
	}
	return project, h.store.setSessionHome(sessionID, home)
}

// startHome sets a new session's home and its context (the folder's default when refs is nil).
func (h *Hub) startHome(ctx context.Context, user, sessionID, home string, refs *[]ContextRef) error {
	project, err := h.setHome(ctx, user, sessionID, home)
	if err != nil || home == "" {
		return err
	}
	if project != "" {
		return h.startProject(ctx, user, sessionID, project, refs)
	}
	var list []ContextRef
	if refs != nil {
		if list, err = normalizeContext(*refs); err != nil {
			return err
		}
	} else if h.kb != nil {
		pages, err := h.kb.store.Pages(ctx, user, "")
		if err != nil {
			return err
		}
		list = homeContext(pages, strings.Trim(strings.TrimSpace(home), "/"))
	}
	return h.store.SetSessionContext(sessionID, list)
}

// patchHome is PATCH /api/sessions/{id} {"home"}.
func (h *Hub) patchHome(ctx context.Context, ws *WebSession, s *Session, home string) error {
	if _, err := h.setHome(ctx, ws.User.Sub, s.ID, home); err != nil {
		if errors.Is(err, kb.ErrNotFound) {
			return userError("no such folder")
		}
		return err
	}
	h.store.Audit(ws.User.Sub, "session_home", s.ID+" "+home)
	return nil
}

// sessionFolders maps the owner's project pages to their folders (nil without the knowledge base).
func (h *Hub) sessionFolders(ctx context.Context, owner string) map[string]string {
	if h.kb == nil {
		return nil
	}
	pages, err := h.kb.store.Pages(ctx, owner, "")
	if err != nil {
		return nil
	}
	return projectFolders(pages)
}
