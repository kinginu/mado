package kb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const pageCols = `id, path, title, type, html, version, label, lead, item, created_at, updated_at`

func scanPage(sc interface{ Scan(...any) error }) (*Page, error) {
	var p Page
	err := sc.Scan(&p.ID, &p.Path, &p.Title, &p.Type, &p.HTML, &p.Version, &p.Label, &p.Lead, &p.Item, &p.CreatedAt, &p.UpdatedAt)
	return &p, err
}

func getPage(ctx context.Context, q querier, user, id string) (*Page, error) {
	p, err := scanPage(q.QueryRowContext(ctx, `SELECT `+pageCols+` FROM kb_pages WHERE user_id=? AND id=?`, user, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFoundf("no page %s", id)
	}
	return p, err
}

// CheckPath validates a page path: segments joined by "/", none empty, at most 100
// characters each and 400 in all, no control characters.
func CheckPath(p string) error {
	if p == "" || utf8.RuneCountInString(p) > 400 {
		return errorf("path %q: expected 1 to 400 characters", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if strings.TrimSpace(seg) != seg || seg == "" || utf8.RuneCountInString(seg) > 100 {
			return errorf("path %q: empty, padded or overlong segment", p)
		}
		if strings.ContainsFunc(seg, unicode.IsControl) {
			return errorf("path %q: control character", p)
		}
	}
	return nil
}

func checkLabel(l string) error {
	if !slices.Contains(labels, l) {
		return errorf("label %q: expected normal, ask or never", l)
	}
	return nil
}

func checkAuthor(a Author) error {
	if err := checkActor(a.Kind); err != nil {
		return err
	}
	if a.Kind == ActorImport && a.Model != "" {
		return errorf("an import author names no model")
	}
	return nil
}

// NewPage is what CreatePage needs. Title "" takes the h1; Type "" the article's type.
type NewPage struct {
	ID    string `json:"id"`
	Path  string `json:"path"`
	Title string `json:"title,omitempty"`
	Type  string `json:"type,omitempty"`
	HTML  string `json:"html"`
	Label string `json:"label,omitempty"`
}

// SaveResult is a page after a save: the page, the version of every section, the
// section ids the save changed (removed ones included), and the checker's warnings.
type SaveResult struct {
	Page     *Page            `json:"page"`
	Sections map[string]int64 `json:"sections"`
	Changed  []string         `json:"changed"`
	Warnings []Problem        `json:"warnings,omitempty"`
}

// CreatePage checks and stores a new page at version 1 with its section index, item
// links, references and a "created" provenance event.
func (s *Store) CreatePage(ctx context.Context, user string, np NewPage, a Author) (*SaveResult, error) {
	if err := checkSlug("page", np.ID); err != nil {
		return nil, err
	}
	if err := CheckPath(np.Path); err != nil {
		return nil, err
	}
	if np.Label == "" {
		np.Label = LabelNormal
	}
	if err := checkLabel(np.Label); err != nil {
		return nil, err
	}
	if err := checkAuthor(a); err != nil {
		return nil, err
	}
	parsed, err := s.checker().Check(ctx, np.Type, np.HTML)
	if err != nil {
		return nil, err
	}
	if np.Type == "" {
		np.Type = parsed.Type
	}
	if np.Title == "" {
		np.Title = parsed.Title
	}
	var res *SaveResult
	err = s.tx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		_, err := tx.ExecContext(ctx, `INSERT INTO kb_pages(user_id, `+pageCols+`) VALUES(?,?,?,?,?,?,1,?,?,?,?,?)`,
			user, np.ID, np.Path, np.Title, np.Type, np.HTML, np.Label, parsed.Lead, parsed.Item, now, now)
		if isUnique(err) {
			return existsf("a page with id %s or path %s already exists", np.ID, np.Path)
		} else if err != nil {
			return err
		}
		p := &Page{ID: np.ID, Path: np.Path, Title: np.Title, Type: np.Type, HTML: np.HTML, Version: 1, Label: np.Label,
			Lead: parsed.Lead, Item: parsed.Item, CreatedAt: now, UpdatedAt: now}
		res, err = s.commit(ctx, tx, user, p, nil, "", parsed, a, EventCreated, now)
		return err
	})
	return res, err
}

// commit writes a page's derived state for version p.Version: the version row, the
// section index (versions of changed sections set to p.Version), item links, refs and
// a provenance event. old is the previous section index (nil for a new page).
func (s *Store) commit(ctx context.Context, tx *sql.Tx, user string, p *Page, old map[string]Section, prevHTML string, parsed *Parsed,
	a Author, kind string, now int64) (*SaveResult, error) {
	res := &SaveResult{Page: p, Sections: map[string]int64{}, Changed: []string{}, Warnings: parsed.Warnings}
	seen := map[string]bool{}
	for i, ps := range parsed.Sections {
		if !sectionIDRe.MatchString(ps.ID) || seen[ps.ID] {
			return nil, errorf("section id %q is missing, malformed or repeated", ps.ID)
		}
		seen[ps.ID] = true
		ver := p.Version
		if o, ok := old[ps.ID]; ok && o.hash == ps.Hash {
			ver = o.Version
		} else {
			res.Changed = append(res.Changed, ps.ID)
		}
		res.Sections[ps.ID] = ver
		_, err := tx.ExecContext(ctx, `INSERT INTO kb_sections(user_id, page_id, section_id, parent, ord, depth, role, items, heading,
			version, hash, html, text) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(user_id, page_id, section_id) DO UPDATE SET parent=excluded.parent, ord=excluded.ord, depth=excluded.depth,
			role=excluded.role, items=excluded.items, heading=excluded.heading, version=excluded.version, hash=excluded.hash,
			html=excluded.html, text=excluded.text`,
			user, p.ID, ps.ID, ps.Parent, i, ps.Depth, ps.Role, strings.Join(ps.Items, " "), ps.Heading, ver, ps.Hash, ps.HTML, ps.Text)
		if err != nil {
			return nil, err
		}
	}
	for id := range old {
		if !seen[id] {
			res.Changed = append(res.Changed, id)
			if _, err := tx.ExecContext(ctx, `DELETE FROM kb_sections WHERE user_id=? AND page_id=? AND section_id=?`, user, p.ID, id); err != nil {
				return nil, err
			}
		}
	}
	if old != nil && len(res.Changed) == 0 && headerHTML(prevHTML) == headerHTML(p.HTML) {
		return res, errNoChange // a header-only change (title, properties) still saves
	}
	changed, _ := json.Marshal(res.Changed)
	if _, err := tx.ExecContext(ctx, `INSERT INTO kb_page_versions(user_id, page_id, version, html, author_kind, model, session_id,
		summary, changed, at) VALUES(?,?,?,?,?,?,?,?,?,?)`, user, p.ID, p.Version, p.HTML, a.Kind, a.Model, a.SessionID, a.Summary,
		string(changed), now); err != nil {
		return nil, err
	}
	if err := replaceDerived(ctx, tx, user, p.ID, parsed); err != nil {
		return nil, err
	}
	_, err := appendEvent(ctx, tx, user, Event{PageID: p.ID, Version: p.Version, Kind: kind, ActorKind: a.Kind, Model: a.Model,
		SessionID: a.SessionID, Summary: a.Summary, Sections: res.Changed, At: now})
	return res, err
}

var errNoChange = errors.New("no change")

// headerHTML is the page's header as written, "" when there is none.
func headerHTML(src string) string {
	i := strings.Index(src, "<header")
	j := strings.Index(src, "</header>")
	if i < 0 || j < i {
		return ""
	}
	return src[i:j]
}

// replaceDerived replaces the item links and refs derived from a page.
func replaceDerived(ctx context.Context, tx *sql.Tx, user, pageID string, parsed *Parsed) error {
	for _, t := range []string{"kb_item_links", "kb_refs"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+t+` WHERE user_id=? AND page_id=?`, user, pageID); err != nil {
			return err
		}
	}
	for _, l := range DeriveLinks(pageID, parsed) {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO kb_item_links(user_id, item_id, page_id, section_id) VALUES(?,?,?,?)`,
			user, l.ItemID, l.PageID, l.SectionID); err != nil {
			return err
		}
	}
	for _, r := range parsed.Refs {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO kb_refs(user_id, page_id, section_id, kind, ref, title) VALUES(?,?,?,?,?,?)`,
			user, pageID, r.SectionID, r.Kind, r.Ref, r.Title); err != nil {
			return err
		}
	}
	return nil
}

// DeriveLinks are the item links a parsed page implies: the article's data-item for
// the whole page, each section's data-item for that section.
func DeriveLinks(pageID string, parsed *Parsed) []ItemLink {
	var out []ItemLink
	if parsed.Item != "" {
		for _, it := range strings.Fields(parsed.Item) {
			out = append(out, ItemLink{ItemID: it, PageID: pageID})
		}
	}
	for _, s := range parsed.Sections {
		for _, it := range s.Items {
			out = append(out, ItemLink{ItemID: it, PageID: pageID, SectionID: s.ID})
		}
	}
	return out
}

func (s *Store) sectionIndex(ctx context.Context, q querier, user, pageID string) (map[string]Section, error) {
	rows, err := q.QueryContext(ctx, `SELECT section_id, version, hash FROM kb_sections WHERE user_id=? AND page_id=?`, user, pageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	idx := map[string]Section{}
	for rows.Next() {
		var sec Section
		if err := rows.Scan(&sec.ID, &sec.Version, &sec.hash); err != nil {
			return nil, err
		}
		idx[sec.ID] = sec
	}
	return idx, rows.Err()
}

// ApplyPatches applies section patches to a page atomically. Every replace and delete
// must name the section's current version, else nothing is written and the error is a
// *StaleError. The patched page is checked as a whole; a section whose own content did
// not change keeps its version. No change at all writes nothing.
func (s *Store) ApplyPatches(ctx context.Context, user, pageID string, patches []SectionPatch, a Author) (*SaveResult, error) {
	if err := checkAuthor(a); err != nil {
		return nil, err
	}
	if len(patches) == 0 {
		return nil, errorf("no patches")
	}
	var res *SaveResult
	err := s.tx(ctx, func(tx *sql.Tx) error {
		p, err := getPage(ctx, tx, user, pageID)
		if err != nil {
			return err
		}
		idx, err := s.sectionIndex(ctx, tx, user, pageID)
		if err != nil {
			return err
		}
		stale := map[string]int64{}
		for _, pt := range patches {
			switch pt.Op {
			case PatchReplace, PatchDelete:
				cur, ok := idx[pt.ID]
				if !ok {
					return notFoundf("page %s has no section %s", pageID, pt.ID)
				}
				if cur.Version != pt.Version {
					stale[pt.ID] = cur.Version
				}
			case PatchInsert:
				for _, anchor := range []string{pt.After, pt.Parent} {
					if _, ok := idx[anchor]; anchor != "" && !ok {
						return notFoundf("page %s has no section %s", pageID, anchor)
					}
				}
			default:
				return errorf("patch op %q: expected replace, insert or delete", pt.Op)
			}
		}
		if len(stale) > 0 {
			return &StaleError{Current: stale}
		}
		html, err := s.checker().Splice(ctx, p.HTML, patches)
		if err != nil {
			return err
		}
		res, err = s.saveHTML(ctx, tx, user, p, html, a)
		return err
	})
	if errors.Is(err, errNoChange) {
		return s.currentResult(ctx, user, pageID)
	}
	return res, err
}

// ReplacePage replaces a page's whole HTML, guarded by the page version (the person's
// editor). Sections whose own content did not change keep their versions.
func (s *Store) ReplacePage(ctx context.Context, user, pageID string, baseVersion int64, html string, a Author) (*SaveResult, error) {
	if err := checkAuthor(a); err != nil {
		return nil, err
	}
	var res *SaveResult
	err := s.tx(ctx, func(tx *sql.Tx) error {
		p, err := getPage(ctx, tx, user, pageID)
		if err != nil {
			return err
		}
		if p.Version != baseVersion {
			return &StaleError{Current: map[string]int64{"": p.Version}}
		}
		res, err = s.saveHTML(ctx, tx, user, p, html, a)
		return err
	})
	if errors.Is(err, errNoChange) {
		return s.currentResult(ctx, user, pageID)
	}
	return res, err
}

func (s *Store) saveHTML(ctx context.Context, tx *sql.Tx, user string, p *Page, html string, a Author) (*SaveResult, error) {
	parsed, err := s.checker().Check(ctx, p.Type, html)
	if err != nil {
		return nil, err
	}
	if parsed.Type != "" && parsed.Type != p.Type {
		return nil, errorf("the page type is %s; it cannot change to %s", p.Type, parsed.Type)
	}
	old, err := s.sectionIndex(ctx, tx, user, p.ID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	np := *p
	np.HTML, np.Version, np.Title, np.Lead, np.Item, np.UpdatedAt = html, p.Version+1, parsed.Title, parsed.Lead, parsed.Item, now
	if np.Title == "" {
		np.Title = p.Title
	}
	res, err := s.commit(ctx, tx, user, &np, old, p.HTML, parsed, a, EventEdited, now)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE kb_pages SET html=?, version=?, title=?, lead=?, item=?, updated_at=? WHERE user_id=? AND id=?`,
		np.HTML, np.Version, np.Title, np.Lead, np.Item, now, user, p.ID)
	return res, err
}

func (s *Store) currentResult(ctx context.Context, user, pageID string) (*SaveResult, error) {
	p, err := s.Page(ctx, user, pageID)
	if err != nil {
		return nil, err
	}
	idx, err := s.sectionIndex(ctx, s.DB, user, pageID)
	if err != nil {
		return nil, err
	}
	res := &SaveResult{Page: p, Sections: map[string]int64{}, Changed: []string{}}
	for id, sec := range idx {
		res.Sections[id] = sec.Version
	}
	return res, nil
}

// Page returns a page with its HTML.
func (s *Store) Page(ctx context.Context, user, id string) (*Page, error) {
	return getPage(ctx, s.DB, user, id)
}

// Pages lists pages (without HTML) whose path is prefix or lies under it ("" = all), by path.
func (s *Store) Pages(ctx context.Context, user, prefix string) ([]Page, error) {
	q := `SELECT id, path, title, type, '', version, label, lead, item, created_at, updated_at FROM kb_pages WHERE user_id=?`
	args := []any{user}
	if prefix = strings.TrimSuffix(prefix, "/"); prefix != "" {
		q += ` AND (path=? OR path LIKE ? ESCAPE '\')`
		args = append(args, prefix, likeEscape(prefix)+"/%")
	}
	rows, err := s.DB.QueryContext(ctx, q+` ORDER BY path`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Page{}
	for rows.Next() {
		p, err := scanPage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// MovePage changes a page's path.
func (s *Store) MovePage(ctx context.Context, user, id, path string) error {
	if err := CheckPath(path); err != nil {
		return err
	}
	r, err := s.DB.ExecContext(ctx, `UPDATE kb_pages SET path=?, updated_at=? WHERE user_id=? AND id=?`, path, s.now(), user, id)
	if isUnique(err) {
		return existsf("a page already has the path %s", path)
	} else if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return notFoundf("no page %s", id)
	}
	return nil
}

// SetPageLabel sets a page's access label.
func (s *Store) SetPageLabel(ctx context.Context, user, id, label string) error {
	if err := checkLabel(label); err != nil {
		return err
	}
	r, err := s.DB.ExecContext(ctx, `UPDATE kb_pages SET label=?, updated_at=? WHERE user_id=? AND id=?`, label, s.now(), user, id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return notFoundf("no page %s", id)
	}
	return s.accessChanged(ctx, user, "", nil)
}

// DeletePage removes a page with its versions, sections, links, refs, attachments
// and marks. Provenance events stay (they name sessions that existed).
func (s *Store) DeletePage(ctx context.Context, user, id string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `DELETE FROM kb_pages WHERE user_id=? AND id=?`, user, id)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return notFoundf("no page %s", id)
		}
		for _, t := range append([]string{"kb_page_versions", "kb_sections", "kb_item_links", "kb_refs", "kb_attachments",
			"kb_read_marks", "kb_positions", "kb_bookmarks"}, BasisPageTables...) {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+t+` WHERE user_id=? AND page_id=?`, user, id); err != nil {
				return err
			}
		}
		return nil
	})
}

const sectionCols = `page_id, section_id, parent, ord, depth, role, items, heading, version`

func scanSection(sc interface{ Scan(...any) error }, extra ...any) (Section, error) {
	var sec Section
	var items string
	err := sc.Scan(append([]any{&sec.PageID, &sec.ID, &sec.Parent, &sec.Ord, &sec.Depth, &sec.Role, &items, &sec.Heading, &sec.Version}, extra...)...)
	sec.Items = strings.Fields(items)
	return sec, err
}

// Sections lists a page's section index in document order (no HTML or text).
func (s *Store) Sections(ctx context.Context, user, pageID string) ([]Section, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+sectionCols+` FROM kb_sections WHERE user_id=? AND page_id=? ORDER BY ord`, user, pageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Section{}
	for rows.Next() {
		sec, err := scanSection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sec)
	}
	return out, rows.Err()
}

// GetSection returns one section with its HTML (nested sections included) and text.
func (s *Store) GetSection(ctx context.Context, user, pageID, sectionID string) (*Section, error) {
	var html, text string
	sec, err := scanSection(s.DB.QueryRowContext(ctx, `SELECT `+sectionCols+`, html, text FROM kb_sections WHERE user_id=? AND page_id=? AND section_id=?`,
		user, pageID, sectionID), &html, &text)
	sec.HTML, sec.Text = html, text
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFoundf("page %s has no section %s", pageID, sectionID)
	}
	if err != nil {
		return nil, err
	}
	return &sec, nil
}

// Versions lists a page's versions, newest first, without HTML.
func (s *Store) Versions(ctx context.Context, user, pageID string) ([]PageVersion, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT page_id, version, author_kind, model, session_id, summary, changed, at
		FROM kb_page_versions WHERE user_id=? AND page_id=? ORDER BY version DESC`, user, pageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PageVersion{}
	for rows.Next() {
		var v PageVersion
		var ch string
		if err := rows.Scan(&v.PageID, &v.Version, &v.AuthorKind, &v.Model, &v.SessionID, &v.Summary, &ch, &v.At); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(ch), &v.Changed)
		out = append(out, v)
	}
	return out, rows.Err()
}

// Version returns one version with its HTML.
func (s *Store) Version(ctx context.Context, user, pageID string, version int64) (*PageVersion, error) {
	var v PageVersion
	var ch string
	err := s.DB.QueryRowContext(ctx, `SELECT page_id, version, html, author_kind, model, session_id, summary, changed, at
		FROM kb_page_versions WHERE user_id=? AND page_id=? AND version=?`, user, pageID, version).
		Scan(&v.PageID, &v.Version, &v.HTML, &v.AuthorKind, &v.Model, &v.SessionID, &v.Summary, &ch, &v.At)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFoundf("page %s has no version %d", pageID, version)
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(ch), &v.Changed)
	return &v, nil
}

// ItemLinks lists the derived links of an item ("" = every item), by item, page, section.
func (s *Store) ItemLinks(ctx context.Context, user, item string) ([]ItemLink, error) {
	q := `SELECT item_id, page_id, section_id FROM kb_item_links WHERE user_id=?`
	args := []any{user}
	if item != "" {
		q += ` AND item_id=?`
		args = append(args, item)
	}
	return s.links(ctx, q+` ORDER BY item_id, page_id, section_id`, args...)
}

// PageItemLinks lists the links derived from one page.
func (s *Store) PageItemLinks(ctx context.Context, user, pageID string) ([]ItemLink, error) {
	return s.links(ctx, `SELECT item_id, page_id, section_id FROM kb_item_links WHERE user_id=? AND page_id=? ORDER BY section_id, item_id`, user, pageID)
}

func (s *Store) links(ctx context.Context, q string, args ...any) ([]ItemLink, error) {
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ItemLink{}
	for rows.Next() {
		var l ItemLink
		if err := rows.Scan(&l.ItemID, &l.PageID, &l.SectionID); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// Refs lists the references derived from a page.
func (s *Store) Refs(ctx context.Context, user, pageID string) ([]Ref, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT section_id, kind, ref, title FROM kb_refs WHERE user_id=? AND page_id=? ORDER BY section_id, kind, ref`, user, pageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Ref{}
	for rows.Next() {
		var r Ref
		if err := rows.Scan(&r.SectionID, &r.Kind, &r.Ref, &r.Title); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- attachments

// AddAttachment records a file (already stored in the hub's files) as a page attachment.
func (s *Store) AddAttachment(ctx context.Context, user string, at Attachment) error {
	if _, err := s.Page(ctx, user, at.PageID); err != nil {
		return err
	}
	if at.Name == "" || strings.ContainsAny(at.Name, "/\\:") {
		return errorf("attachment name %q: no slashes or colons", at.Name)
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO kb_attachments(user_id, page_id, name, file_id, mime, size, sha256, created_at)
		VALUES(?,?,?,?,?,?,?,?)`, user, at.PageID, at.Name, at.FileID, at.Mime, at.Size, at.SHA256, s.now())
	if isUnique(err) {
		return existsf("page %s already has an attachment %s", at.PageID, at.Name)
	}
	return err
}

// Attachments lists a page's attachments by name.
func (s *Store) Attachments(ctx context.Context, user, pageID string) ([]Attachment, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT page_id, name, file_id, mime, size, sha256, created_at FROM kb_attachments
		WHERE user_id=? AND page_id=? ORDER BY name`, user, pageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Attachment{}
	for rows.Next() {
		var a Attachment
		if err := rows.Scan(&a.PageID, &a.Name, &a.FileID, &a.Mime, &a.Size, &a.SHA256, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// RemoveAttachment deletes an attachment row (the caller deletes the file).
func (s *Store) RemoveAttachment(ctx context.Context, user, pageID, name string) error {
	r, err := s.DB.ExecContext(ctx, `DELETE FROM kb_attachments WHERE user_id=? AND page_id=? AND name=?`, user, pageID, name)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return notFoundf("page %s has no attachment %s", pageID, name)
	}
	return nil
}

// --- search

// SearchHit is one matching section.
type SearchHit struct {
	PageID    string `json:"page_id"`
	Path      string `json:"path"`
	Title     string `json:"title"`
	Lead      string `json:"lead,omitempty"`
	SectionID string `json:"section_id"`
	Heading   string `json:"heading"`
	Label     string `json:"label"`
}

// Search finds sections containing every term of q: terms of three or more characters
// through the trigram index, shorter ones (two-character Japanese words) by LIKE.
func (s *Store) Search(ctx context.Context, user, q string, limit int) ([]SearchHit, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var long []string
	var conds []string
	args := []any{}
	for _, t := range strings.Fields(q) {
		if utf8.RuneCountInString(t) >= 3 {
			long = append(long, `"`+strings.ReplaceAll(t, `"`, `""`)+`"`)
		} else {
			conds = append(conds, `(s.text LIKE ? ESCAPE '\' OR s.heading LIKE ? ESCAPE '\')`)
			p := "%" + likeEscape(t) + "%"
			args = append(args, p, p)
		}
	}
	if len(long) == 0 && len(conds) == 0 {
		return []SearchHit{}, nil
	}
	query := `SELECT s.page_id, p.path, p.title, p.lead, s.section_id, s.heading, p.label FROM kb_sections s
		JOIN kb_pages p ON p.user_id=s.user_id AND p.id=s.page_id WHERE s.user_id=?`
	all := []any{user}
	if len(long) > 0 {
		query += ` AND s.rid IN (SELECT rowid FROM kb_sections_fts WHERE kb_sections_fts MATCH ?)`
		all = append(all, strings.Join(long, " AND "))
	}
	for _, c := range conds {
		query += ` AND ` + c
	}
	all = append(all, args...)
	all = append(all, limit)
	rows, err := s.DB.QueryContext(ctx, query+` ORDER BY p.path, s.ord LIMIT ?`, all...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SearchHit{}
	for rows.Next() {
		var h SearchHit
		if err := rows.Scan(&h.PageID, &h.Path, &h.Title, &h.Lead, &h.SectionID, &h.Heading, &h.Label); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
