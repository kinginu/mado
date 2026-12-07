package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/records"
)

// Navigation through the folders (DESIGN §41): mounts that show a view at a folder path,
// the folder a map belongs to, and the people with their meetings.

// --- mounts

// Mount views. A mount shows a view at a folder path; the folder may hold pages too.
const (
	MountPeople  = "people"  // person records, with their last meeting
	MountLife    = "life"    // Today, the records, location
	MountInbox   = "inbox"   // inbox items, work without a project, unfiled sessions
	MountArchive = "archive" // archived projects
	MountMaps    = "maps"    // every map
)

// mountDefaults are the folders the views mount at until the user moves or hides one.
var mountDefaults = [][2]string{
	{MountPeople, "People"}, {MountLife, "Life"}, {MountInbox, "Inbox"}, {MountArchive, "Archive"}, {MountMaps, "Maps"},
}

func (s *Store) setupMounts() error {
	for _, col := range []string{"mounts", "folder_order"} {
		_, err := s.db.Exec(`ALTER TABLE users ADD COLUMN ` + col + ` TEXT DEFAULT ''`)
		if err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	return nil
}

// userMounts is the user's overrides: view → path, "" hides the view.
func (s *Store) userMounts(sub string) map[string]string {
	var js string
	_ = s.db.QueryRow(`SELECT COALESCE(mounts,'') FROM users WHERE sub=?`, sub).Scan(&js)
	out := map[string]string{}
	_ = json.Unmarshal([]byte(js), &out)
	return out
}

type mountView struct {
	View string `json:"view"`
	Path string `json:"path"`
}

// mounts are the user's effective mounts: the defaults with the overrides, without
// those whose feature is off.
func (h *Hub) mounts(sub string) []mountView {
	out := []mountView{}
	if h.kb == nil {
		return out
	}
	over := h.store.userMounts(sub)
	for _, d := range mountDefaults {
		p := d[1]
		if v, ok := over[d[0]]; ok {
			p = v
		}
		switch {
		case p == "":
		case (d[0] == MountPeople || d[0] == MountLife) && h.records == nil:
		case d[0] == MountInbox && h.inbox == nil:
		default:
			out = append(out, mountView{d[0], p})
		}
	}
	return out
}

// mountPath is where a view is mounted for the user, "" when it is not.
func (h *Hub) mountPath(sub, view string) string {
	for _, m := range h.mounts(sub) {
		if m.View == view {
			return m.Path
		}
	}
	return ""
}

// setMounts stores overrides; a path is a folder path or "" (hidden).
func (h *Hub) setMounts(sub string, in map[string]string) error {
	over := h.store.userMounts(sub)
	for view, p := range in {
		known := false
		for _, d := range mountDefaults {
			known = known || d[0] == view
		}
		if !known {
			return userError("mounts: unknown view " + strconv.Quote(view))
		}
		p = strings.Trim(strings.TrimSpace(p), "/")
		if err := checkHome(p); err != nil {
			return userError("mounts: " + err.Error())
		}
		over[view] = p
	}
	b, _ := json.Marshal(over)
	_, err := h.store.db.Exec(`UPDATE users SET mounts=? WHERE sub=?`, string(b), sub)
	return err
}

// --- the order of the top-level folders

// folderOrderDefault is the order until the user sets one; a view's name stands for the
// top folder of its mount path, so a moved mount keeps its place.
var folderOrderDefault = []string{MountInbox, "Projects", "Knowledge", "Courses", "Reading", "Thoughts",
	MountPeople, MountLife, MountMaps, MountArchive}

// maxFolderOrder bounds the stored list.
const maxFolderOrder = 200

// folderOrder is the user's order of top-level folder names: theirs when set, else the
// default with mounts resolved. Folders not in it follow in name order (the SPA does that).
func (h *Hub) folderOrder(sub string) []string {
	var js string
	_ = h.store.db.QueryRow(`SELECT COALESCE(folder_order,'') FROM users WHERE sub=?`, sub).Scan(&js)
	var own []string
	if json.Unmarshal([]byte(js), &own) == nil && len(own) > 0 {
		return own
	}
	at := map[string]string{}
	for _, m := range h.mounts(sub) {
		at[m.View] = strings.SplitN(m.Path, "/", 2)[0]
	}
	out, seen := []string{}, map[string]bool{}
	for _, n := range folderOrderDefault {
		for _, d := range mountDefaults {
			if d[0] == n {
				n = d[1] // not mounted: a plain folder of the default name may still exist
				if p := at[d[0]]; p != "" {
					n = p
				}
			}
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// setFolderOrder stores the order; an empty list returns to the default.
func (h *Hub) setFolderOrder(sub string, in []string) error {
	if len(in) > maxFolderOrder {
		return userError("folder_order: at most " + strconv.Itoa(maxFolderOrder) + " names")
	}
	seen := map[string]bool{}
	out := []string{}
	for _, n := range in {
		n = strings.TrimSpace(n)
		if n == "" || strings.Contains(n, "/") {
			return userError("folder_order: " + strconv.Quote(n) + " is not a top-level folder name")
		}
		if err := kb.CheckPath(n); err != nil {
			return userError("folder_order: " + err.Error())
		}
		if seen[n] {
			return userError("folder_order: " + strconv.Quote(n) + " is listed twice")
		}
		seen[n] = true
		out = append(out, n)
	}
	js := ""
	if len(out) > 0 {
		b, _ := json.Marshal(out)
		js = string(b)
	}
	_, err := h.store.db.Exec(`UPDATE users SET folder_order=? WHERE sub=?`, js, sub)
	return err
}

// mountLabel is the label a new page gets in a mounted folder when it names none:
// pages about people start as ask, like the person records.
func (h *Hub) mountLabel(sub, pagePath string) string {
	if p := h.mountPath(sub, MountPeople); p != "" && strings.HasPrefix(pagePath, p+"/") {
		return kb.LabelAsk
	}
	return ""
}

// --- the folder of a map

const mapFolderSchema = `CREATE TABLE IF NOT EXISTS kb_map_folders(user_id TEXT NOT NULL, map_id TEXT NOT NULL,
  folder TEXT NOT NULL, PRIMARY KEY(user_id, map_id))`

func (s *Store) setupMapFolders() error {
	_, err := s.db.Exec(mapFolderSchema)
	return err
}

type mapPlace struct {
	Folder    string `json:"folder"`               // the folder it shows in, "" for none
	FolderSet string `json:"folder_set,omitempty"` // the folder set in its settings
	Nodes     int    `json:"nodes"`
}

// mapFolders: a map belongs to the folder set in its settings, else to the deepest folder
// holding every page that describes an item placed on it, else to none.
func (h *Hub) mapFolders(ctx context.Context, user string) (map[string]mapPlace, error) {
	out := map[string]mapPlace{}
	db := h.store.db
	rows, err := db.QueryContext(ctx, `SELECT map_id, COUNT(*) FROM kb_placements WHERE user_id=? GROUP BY map_id`, user)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var n int
		if rows.Scan(&id, &n) == nil {
			out[id] = mapPlace{Nodes: n}
		}
	}
	rows.Close()
	rows, err = db.QueryContext(ctx, `SELECT DISTINCT pl.map_id, p.path FROM kb_placements pl
		JOIN kb_item_links l ON l.user_id=pl.user_id AND l.item_id=pl.item_id
		JOIN kb_pages p ON p.user_id=l.user_id AND p.id=l.page_id WHERE pl.user_id=?`, user)
	if err != nil {
		return nil, err
	}
	common := map[string]string{}
	seen := map[string]bool{}
	for rows.Next() {
		var id, p string
		if rows.Scan(&id, &p) != nil {
			continue
		}
		dir := path.Dir(p)
		if dir == "." {
			dir = ""
		}
		if !seen[id] {
			seen[id], common[id] = true, dir
		} else {
			common[id] = commonFolder(common[id], dir)
		}
	}
	rows.Close()
	for id, dir := range common {
		mp := out[id]
		mp.Folder = dir
		out[id] = mp
	}
	rows, err = db.QueryContext(ctx, `SELECT map_id, folder FROM kb_map_folders WHERE user_id=?`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, f string
		if rows.Scan(&id, &f) == nil {
			mp := out[id]
			mp.Folder, mp.FolderSet = f, f
			out[id] = mp
		}
	}
	return out, rows.Err()
}

// commonFolder is the deepest folder both paths lie in.
func commonFolder(a, b string) string {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	n := 0
	for n < len(as) && n < len(bs) && as[n] == bs[n] {
		n++
	}
	return strings.Join(as[:n], "/")
}

// apiKBMapFolder is PUT /api/kb/maps/{id}/folder {"folder"}: "" returns to the derived folder.
func (h *Hub) apiKBMapFolder(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	id := r.PathValue("id")
	if _, err := h.kb.store.Map(r.Context(), ws.User.Sub, id); err != nil {
		kbError(w, err)
		return
	}
	var in struct {
		Folder string `json:"folder"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	f := strings.Trim(strings.TrimSpace(in.Folder), "/")
	if err := checkHome(f); err != nil {
		apiError(w, http.StatusBadRequest, userMessage(err, "bad folder"))
		return
	}
	var err error
	if f == "" {
		_, err = h.store.db.Exec(`DELETE FROM kb_map_folders WHERE user_id=? AND map_id=?`, ws.User.Sub, id)
	} else {
		_, err = h.store.db.Exec(`INSERT INTO kb_map_folders(user_id, map_id, folder) VALUES(?,?,?)
			ON CONFLICT(user_id, map_id) DO UPDATE SET folder=excluded.folder`, ws.User.Sub, id, f)
	}
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	places, _ := h.mapFolders(r.Context(), ws.User.Sub)
	writeJSON(w, http.StatusOK, places[id])
}

// --- people and meetings

// PageTypeMeeting is the page type of meeting notes; its 日付 is the meeting's date.
const PageTypeMeeting = "meeting"

const meetingDateProp = "日付"

type recordPage struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Type  string `json:"type"`
	Path  string `json:"path"`
	Date  string `json:"date,omitempty"` // a meeting's 日付
	At    int64  `json:"updated_at"`
}

// pagesLinking lists the pages that link record:N, by record id, meetings by their date
// and everything newest first.
func (h *Hub) pagesLinking(ctx context.Context, user string, ids []int64) (map[int64][]recordPage, error) {
	out := map[int64][]recordPage{}
	q := `SELECT DISTINCT r.ref, p.id, p.title, p.type, p.path, p.html, p.updated_at FROM kb_refs r
		JOIN kb_pages p ON p.user_id=r.user_id AND p.id=r.page_id WHERE r.user_id=? AND r.kind='record'`
	args := []any{user}
	if len(ids) == 1 {
		q += ` AND r.ref=?`
		args = append(args, strconv.FormatInt(ids[0], 10))
	}
	rows, err := h.store.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ref, src string
		var p recordPage
		if err := rows.Scan(&ref, &p.ID, &p.Title, &p.Type, &p.Path, &src, &p.At); err != nil {
			return nil, err
		}
		if p.Type == PageTypeMeeting {
			p.Date = headerProps(src)[meetingDateProp]
		}
		id, _ := strconv.ParseInt(ref, 10, 64)
		out[id] = append(out[id], p)
	}
	for _, ps := range out {
		sort.SliceStable(ps, func(i, j int) bool { return pageWhen(ps[i]) > pageWhen(ps[j]) })
	}
	return out, rows.Err()
}

// pageWhen sorts pages: a meeting's date, else the page's last change, as text.
func pageWhen(p recordPage) string {
	if p.Date != "" {
		return p.Date
	}
	return time.UnixMilli(p.At).UTC().Format("2006-01-02")
}

func (h *Hub) navRoutes(mux *http.ServeMux) {
	mux.HandleFunc("PUT /api/kb/maps/{id}/folder", h.requireAPI(h.kbOn(h.apiKBMapFolder)))
	mux.HandleFunc("GET /api/kb/records/{id}/pages", h.requireAPI(h.kbOn(h.apiRecordPages)))
	mux.HandleFunc("GET /api/kb/people", h.requireAPI(h.kbOn(h.apiPeople)))
}

// apiRecordPages is GET /api/kb/records/{id}/pages: the pages that link the record.
func (h *Hub) apiRecordPages(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		apiError(w, http.StatusBadRequest, "bad id")
		return
	}
	by, err := h.pagesLinking(r.Context(), ws.User.Sub, []int64{id})
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pages": append([]recordPage{}, by[id]...)})
}

type personView struct {
	ID          int64           `json:"id"`
	Data        json.RawMessage `json:"data"`
	Summary     string          `json:"summary"`
	LastMeeting string          `json:"last_meeting,omitempty"`
	Meetings    int             `json:"meetings"`
}

// apiPeople is GET /api/kb/people: the person records with their last meeting.
func (h *Hub) apiPeople(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	if h.records == nil {
		apiError(w, http.StatusNotFound, "records are off")
		return
	}
	rs, _, err := h.records.Find(ws.User.Sub, records.Query{Types: []string{"person"}, Limit: 1000})
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	by, err := h.pagesLinking(r.Context(), ws.User.Sub, nil)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	views := h.recordViews(ws.User.Sub, rs)
	out := make([]personView, 0, len(rs))
	for i, rec := range rs {
		v := personView{ID: rec.ID, Data: rec.Data, Summary: views[i].Summary}
		for _, p := range by[rec.ID] {
			if p.Type != PageTypeMeeting {
				continue
			}
			v.Meetings++
			if d := pageWhen(p); d > v.LastMeeting {
				v.LastMeeting = d
			}
		}
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].LastMeeting > out[j].LastMeeting })
	writeJSON(w, http.StatusOK, map[string]any{"people": out})
}
