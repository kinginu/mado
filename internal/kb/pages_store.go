package kb

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// Store methods of the pages-backend track: saves that canonicalise and mark the
// person's own edits as read, target resolution for the checker, folders, search with
// snippets, reviews and session lookups.

// Targets are the link and embed targets a page names.
type Targets struct {
	Items       []string
	Pages       []string
	Attachments []string
	Records     []string
	Lists       []string // data-pages references
}

// CollectTargets lists the targets named in pages or patch fragments (no checks).
func CollectTargets(htmls ...string) Targets {
	var t Targets
	seen := map[string]bool{}
	add := func(list *[]string, kind, v string) {
		if v != "" && !seen[kind+"\x00"+v] {
			seen[kind+"\x00"+v] = true
			*list = append(*list, v)
		}
	}
	for _, src := range htmls {
		nodes, err := html.ParseFragment(strings.NewReader(src), bodyContext())
		if err != nil {
			continue
		}
		var walk func(n *html.Node)
		walk = func(n *html.Node) {
			for _, x := range elems(n) {
				if isEl(x, "template") {
					continue
				}
				for _, it := range strings.Fields(attr(x, "data-item")) {
					add(&t.Items, "i", it)
				}
				if isEl(x, "div") && hasAttr(x, "data-record") {
					add(&t.Records, "r", attr(x, "data-record"))
				}
				if isEl(x, "div") && hasAttr(x, "data-pages") {
					add(&t.Lists, "l", attr(x, "data-pages"))
				}
				if isEl(x, "a") {
					href := attr(x, "href")
					if m := itemLinkRe.FindStringSubmatch(href); m != nil {
						add(&t.Items, "i", m[1])
					} else if m := pageLinkRe.FindStringSubmatch(href); m != nil {
						add(&t.Pages, "p", m[1])
					} else if m := attachRe.FindStringSubmatch(href); m != nil {
						add(&t.Attachments, "a", m[1])
					}
				}
				if isEl(x, "img") {
					if m := imgSrcRe.FindStringSubmatch(attr(x, "src")); m != nil {
						add(&t.Attachments, "a", m[1])
					}
				}
				walk(x)
			}
		}
		for _, n := range nodes {
			walk(&html.Node{FirstChild: n, LastChild: n})
		}
	}
	return t
}

// ResolveKnown looks the targets up for the checker (records are the caller's: the
// store does not know them). pageID is the page being saved ("" for a new page).
func (s *Store) ResolveKnown(ctx context.Context, user, pageID string, t Targets) (*KnownTargets, error) {
	k := &KnownTargets{Page: pageID, Items: map[string]bool{}, Pages: map[string]map[string]bool{}, Attachments: map[string]bool{},
		AttachmentTypes: map[string]string{}}
	for _, it := range t.Items {
		var n int
		if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM kb_items WHERE user_id=? AND id=?`, user, it).Scan(&n); err != nil {
			return nil, err
		}
		k.Items[it] = n > 0
	}
	for _, pid := range t.Pages {
		if pid == pageID {
			continue
		}
		p, err := getPage(ctx, s.DB, user, pid)
		if errors.Is(err, ErrNotFound) {
			continue
		} else if err != nil {
			return nil, err
		}
		ids := map[string]bool{}
		secs, err := IndexSections(p.HTML)
		if err != nil {
			return nil, err
		}
		for _, sec := range secs {
			ids[sec.ID] = true
		}
		for _, f := range figureIDs(p.HTML) {
			ids[f] = true
		}
		k.Pages[pid] = ids
	}
	if pageID != "" {
		as, err := s.Attachments(ctx, user, pageID)
		if err != nil {
			return nil, err
		}
		for _, a := range as {
			k.Attachments[a.Name] = true
			k.AttachmentTypes[a.Name] = a.Mime
		}
	}
	return k, nil
}

func figureIDs(src string) []string {
	_, art, err := parseLenient(src)
	if err != nil {
		return nil
	}
	var out []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for _, x := range elems(n) {
			if isEl(x, "figure") && attr(x, "id") != "" {
				out = append(out, attr(x, "id"))
			}
			if !isEl(x, "template") {
				walk(x)
			}
		}
	}
	walk(art)
	return out
}

// SaveOptions tune a save.
type SaveOptions struct {
	// MarkRead writes read marks for the sections the save changed: the person's own
	// edit counts as having read them (DESIGN §33.7).
	MarkRead bool
}

// markRead writes read marks at the saved versions for the changed sections.
func markRead(ctx context.Context, tx *sql.Tx, user, pageID string, res *SaveResult, now int64) error {
	for _, id := range res.Changed {
		v, ok := res.Sections[id]
		if !ok {
			continue // removed
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO kb_read_marks(user_id, page_id, section_id, version, state, at, updated_at) VALUES(?,?,?,?,?,?,?)
			ON CONFLICT(user_id, page_id, section_id) DO UPDATE SET version=excluded.version, state=excluded.state, at=excluded.at,
			updated_at=excluded.updated_at WHERE excluded.at >= kb_read_marks.at`, user, pageID, id, v, StateRead, now, now); err != nil {
			return err
		}
	}
	return nil
}

// CreatePageWith is CreatePage that stores the canonical HTML and, with MarkRead,
// marks every section read. Problems are reported against the HTML as given.
func (s *Store) CreatePageWith(ctx context.Context, user string, np NewPage, a Author, opt SaveOptions) (*SaveResult, error) {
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
	if parsed.HTML != "" {
		np.HTML = parsed.HTML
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
		if res, err = s.commit(ctx, tx, user, p, nil, "", parsed, a, EventCreated, now); err != nil {
			return err
		}
		if opt.MarkRead {
			return markRead(ctx, tx, user, p.ID, res, now)
		}
		return nil
	})
	return res, err
}

// saveChecked stores html (already checked as parsed) as the page's next version.
func (s *Store) saveChecked(ctx context.Context, tx *sql.Tx, user string, p *Page, parsed *Parsed, a Author, opt SaveOptions) (*SaveResult, error) {
	if parsed.Type != "" && parsed.Type != p.Type {
		return nil, errorf("the page type is %s; it cannot change to %s", p.Type, parsed.Type)
	}
	old, err := s.sectionIndex(ctx, tx, user, p.ID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	np := *p
	np.HTML, np.Version, np.Title, np.Lead, np.Item, np.UpdatedAt = parsed.HTML, p.Version+1, parsed.Title, parsed.Lead, parsed.Item, now
	if np.Title == "" {
		np.Title = p.Title
	}
	res, err := s.commit(ctx, tx, user, &np, old, p.HTML, parsed, a, EventEdited, now)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE kb_pages SET html=?, version=?, title=?, lead=?, item=?, updated_at=? WHERE user_id=? AND id=?`,
		np.HTML, np.Version, np.Title, np.Lead, np.Item, now, user, p.ID); err != nil {
		return nil, err
	}
	if opt.MarkRead {
		if err := markRead(ctx, tx, user, p.ID, res, now); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func (s *Store) checkCanonical(ctx context.Context, typ, src string) (*Parsed, error) {
	parsed, err := s.checker().Check(ctx, typ, src)
	if err != nil {
		return nil, err
	}
	if parsed.HTML == "" { // a checker that does not canonicalise (IndexOnly)
		parsed.HTML = src
	}
	return parsed, nil
}

// PatchPage is ApplyPatches with the canonical save and the options. All or nothing:
// a stale version is a *StaleError with the current versions, a rejected result a
// *CheckError, and no change writes nothing.
func (s *Store) PatchPage(ctx context.Context, user, pageID string, patches []SectionPatch, a Author, opt SaveOptions) (*SaveResult, error) {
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
			default:
				return errorf("patch op %q: expected replace, insert or delete", pt.Op)
			}
		}
		if len(stale) > 0 {
			return &StaleError{Current: stale}
		}
		spliced, err := s.checker().Splice(ctx, p.HTML, patches)
		if err != nil {
			return err
		}
		parsed, err := s.checkCanonical(ctx, p.Type, spliced)
		if err != nil {
			return err
		}
		res, err = s.saveChecked(ctx, tx, user, p, parsed, a, opt)
		return err
	})
	if errors.Is(err, errNoChange) {
		return s.currentResult(ctx, user, pageID)
	}
	return res, err
}

// ReplacePageWith replaces the whole HTML, guarded by the page version (StaleError key "").
func (s *Store) ReplacePageWith(ctx context.Context, user, pageID string, baseVersion int64, src string, a Author, opt SaveOptions) (*SaveResult, error) {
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
		parsed, err := s.checkCanonical(ctx, p.Type, src)
		if err != nil {
			return err
		}
		res, err = s.saveChecked(ctx, tx, user, p, parsed, a, opt)
		return err
	})
	if errors.Is(err, errNoChange) {
		return s.currentResult(ctx, user, pageID)
	}
	return res, err
}

// CorrectText replaces one passage of text in a section (ReplaceText) as a normal
// version, guarded by the section version.
func (s *Store) CorrectText(ctx context.Context, user, pageID, sectionID string, version int64, old, neu string, a Author, opt SaveOptions) (*SaveResult, error) {
	p, err := s.Page(ctx, user, pageID)
	if err != nil {
		return nil, err
	}
	cur, err := s.GetSection(ctx, user, pageID, sectionID)
	if err != nil {
		return nil, err
	}
	if cur.Version != version {
		return nil, &StaleError{Current: map[string]int64{sectionID: cur.Version}}
	}
	sec, err := ReplaceText(p.HTML, sectionID, old, neu)
	if err != nil {
		return nil, err
	}
	return s.PatchPage(ctx, user, pageID, []SectionPatch{{Op: PatchReplace, ID: sectionID, Version: version, HTML: sec}}, a, opt)
}

// ReviewSections records that the person confirmed sections ("*" = all) and marks
// them read at their current versions, in one transaction.
func (s *Store) ReviewSections(ctx context.Context, user, pageID string, sections []string, summary string) (int64, error) {
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		p, err := getPage(ctx, tx, user, pageID)
		if err != nil {
			return err
		}
		idx, err := s.sectionIndex(ctx, tx, user, pageID)
		if err != nil {
			return err
		}
		if len(sections) == 0 || slices.Contains(sections, AllSections) {
			sections = nil
			for sid := range idx {
				sections = append(sections, sid)
			}
			sort.Strings(sections)
		}
		res := &SaveResult{Sections: map[string]int64{}}
		for _, sid := range sections {
			sec, ok := idx[sid]
			if !ok {
				return notFoundf("page %s has no section %s", pageID, sid)
			}
			res.Changed = append(res.Changed, sid)
			res.Sections[sid] = sec.Version
		}
		now := s.now()
		if id, err = appendEvent(ctx, tx, user, Event{PageID: pageID, Version: p.Version, Kind: EventReviewed, ActorKind: ActorPerson,
			Summary: summary, Sections: sections, At: now}); err != nil {
			return err
		}
		return markRead(ctx, tx, user, pageID, res, now)
	})
	return id, err
}

// Folder is a prefix of page paths.
type Folder struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	Num      string `json:"num,omitempty"`   // a leading number of the name ("03" of "03-題名")
	Title    string `json:"title,omitempty"` // the name after that number
	Parent   string `json:"parent"`
	Pages    int    `json:"pages"`              // pages directly in it
	Total    int    `json:"total"`              // pages anywhere under it
	Imported int    `json:"imported,omitempty"` // of Total, pages an import created
}

var numberedName = regexp.MustCompile(`^([0-9]+)[-_. 　]+(\S.*)$`)

// Folders derives the folder tree from the page paths, in natural path order.
func (s *Store) Folders(ctx context.Context, user string) ([]Folder, error) {
	pages, err := s.Pages(ctx, user, "")
	if err != nil {
		return nil, err
	}
	imported := map[string]bool{}
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT page_id FROM kb_events WHERE user_id=? AND kind=? AND actor_kind=?`,
		user, EventCreated, ActorImport)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		imported[id] = true
	}
	rows.Close()
	m := map[string]*Folder{}
	for _, p := range pages {
		segs := strings.Split(p.Path, "/")
		for i := 1; i < len(segs); i++ {
			path := strings.Join(segs[:i], "/")
			f := m[path]
			if f == nil {
				f = &Folder{Path: path, Name: segs[i-1], Parent: strings.Join(segs[:i-1], "/")}
				if sm := numberedName.FindStringSubmatch(f.Name); sm != nil {
					f.Num, f.Title = sm[1], sm[2]
				}
				m[path] = f
			}
			f.Total++
			if imported[p.ID] {
				f.Imported++
			}
			if i == len(segs)-1 {
				f.Pages++
			}
		}
	}
	out := []Folder{}
	for _, f := range m {
		out = append(out, *f)
	}
	slices.SortFunc(out, func(a, b Folder) int { return ComparePaths(a.Path, b.Path) })
	return out, nil
}

// ComparePaths orders page paths naturally, segment by segment: digit runs by value
// (2 before 10), other text with ASCII case folded, then byte order (ASCII before kana
// and kanji); ties fall back to the raw strings, so the order is total.
func ComparePaths(a, b string) int {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	for i := 0; i < len(as) && i < len(bs); i++ {
		if c := compareNatural(as[i], bs[i]); c != 0 {
			return c
		}
	}
	if c := len(as) - len(bs); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

func compareNatural(a, b string) int {
	isDigit := func(c byte) bool { return c >= '0' && c <= '9' }
	run := func(s string, digits bool) int {
		i := 0
		for i < len(s) && isDigit(s[i]) == digits {
			i++
		}
		return i
	}
	for a != "" && b != "" {
		da, db := isDigit(a[0]), isDigit(b[0])
		if da && db {
			na, nb := run(a, true), run(b, true)
			x, y := strings.TrimLeft(a[:na], "0"), strings.TrimLeft(b[:nb], "0")
			if c := len(x) - len(y); c != 0 {
				return c
			}
			if c := strings.Compare(x, y); c != 0 {
				return c
			}
			a, b = a[na:], b[nb:]
			continue
		}
		if da != db {
			if da {
				return -1
			}
			return 1
		}
		na, nb := run(a, false), run(b, false)
		if c := strings.Compare(strings.ToLower(a[:na]), strings.ToLower(b[:nb])); c != 0 {
			return c
		}
		a, b = a[na:], b[nb:]
	}
	return len(a) - len(b)
}

// SnippetHit is a search hit with a snippet of the matching text.
type SnippetHit struct {
	SearchHit
	Snippet string `json:"snippet"`
}

// SearchSnippets is Search with a snippet per hit and an optional path prefix. Pages whose
// id, title, path or item label holds every term come first, as hits without a section.
func (s *Store) SearchSnippets(ctx context.Context, user, q, prefix string, limit int) ([]SnippetHit, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	terms := strings.Fields(q)
	if len(terms) == 0 {
		return []SnippetHit{}, nil
	}
	prefix = strings.TrimSuffix(prefix, "/")
	under := func(query string, all []any) (string, []any) {
		if prefix == "" {
			return query, all
		}
		return query + ` AND (p.path=? OR p.path LIKE ? ESCAPE '\')`, append(all, prefix, likeEscape(prefix)+"/%")
	}
	out, err := s.searchPageNames(ctx, user, q, terms, under, limit)
	if err != nil || len(out) >= limit {
		return out, err
	}
	var long, conds []string
	var args []any
	for _, t := range terms {
		if utf8.RuneCountInString(t) >= 3 {
			long = append(long, `"`+strings.ReplaceAll(t, `"`, `""`)+`"`)
		} else {
			conds = append(conds, `(s.text LIKE ? ESCAPE '\' OR s.heading LIKE ? ESCAPE '\')`)
			p := "%" + likeEscape(t) + "%"
			args = append(args, p, p)
		}
	}
	query := `SELECT s.page_id, p.path, p.title, p.lead, s.section_id, s.heading, p.label, s.text FROM kb_sections s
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
	query, all = under(query, all)
	all = append(all, limit-len(out))
	rows, err := s.DB.QueryContext(ctx, query+` ORDER BY p.path, s.ord LIMIT ?`, all...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var h SnippetHit
		var text string
		if err := rows.Scan(&h.PageID, &h.Path, &h.Title, &h.Lead, &h.SectionID, &h.Heading, &h.Label, &text); err != nil {
			return nil, err
		}
		h.Snippet = snippet(text, terms, 40)
		out = append(out, h)
	}
	return out, rows.Err()
}

// searchPageNames finds pages by id, title, path or item label, an exact id or title
// first. The hits have no section; their heading is the title.
func (s *Store) searchPageNames(ctx context.Context, user, q string, terms []string,
	under func(string, []any) (string, []any), limit int) ([]SnippetHit, error) {
	query := `SELECT p.id, p.path, p.title, p.lead, p.label FROM kb_pages p
		LEFT JOIN kb_items i ON i.user_id=p.user_id AND i.id=p.item WHERE p.user_id=?`
	all := []any{user}
	for _, t := range terms {
		query += ` AND (p.id LIKE ? ESCAPE '\' OR p.title LIKE ? ESCAPE '\' OR p.path LIKE ? ESCAPE '\'
			OR COALESCE(i.ja, '') LIKE ? ESCAPE '\' OR COALESCE(i.en, '') LIKE ? ESCAPE '\')`
		p := "%" + likeEscape(t) + "%"
		all = append(all, p, p, p, p, p)
	}
	query, all = under(query, all)
	q = strings.Join(terms, " ")
	all = append(all, q, q, limit)
	rows, err := s.DB.QueryContext(ctx, query+` ORDER BY (lower(p.id)=lower(?) OR lower(p.title)=lower(?)) DESC, p.path LIMIT ?`, all...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SnippetHit{}
	for rows.Next() {
		var h SnippetHit
		if err := rows.Scan(&h.PageID, &h.Path, &h.Title, &h.Lead, &h.Label); err != nil {
			return nil, err
		}
		h.Heading = h.Title
		out = append(out, h)
	}
	return out, rows.Err()
}

// snippet cuts radius runes around the first term found in text.
func snippet(text string, terms []string, radius int) string {
	rs := []rune(strings.ReplaceAll(text, "\n", " "))
	lower := strings.ToLower(string(rs))
	at := -1
	for _, t := range terms {
		if i := strings.Index(lower, strings.ToLower(t)); i >= 0 {
			at = utf8.RuneCountInString(lower[:i])
			break
		}
	}
	if at < 0 {
		at = 0
	}
	from, to := max(0, at-radius), min(len(rs), at+radius)
	out := string(rs[from:to])
	if from > 0 {
		out = "…" + out
	}
	if to < len(rs) {
		out += "…"
	}
	return out
}

// SessionPage is a page a session touched.
type SessionPage struct {
	PageID string   `json:"page_id"`
	Title  string   `json:"title"`
	Path   string   `json:"path"`
	Kinds  []string `json:"kinds"`
}

// SessionPages lists the pages a session created, edited, read or discussed.
func (s *Store) SessionPages(ctx context.Context, user, sessionID string) ([]SessionPage, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT e.page_id, COALESCE(p.title,''), COALESCE(p.path,''), e.kind FROM kb_events e
		LEFT JOIN kb_pages p ON p.user_id=e.user_id AND p.id=e.page_id
		WHERE e.user_id=? AND e.session_id=? AND e.page_id!='' ORDER BY e.at, e.id`, user, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionPage{}
	at := map[string]int{}
	for rows.Next() {
		var sp SessionPage
		var kind string
		if err := rows.Scan(&sp.PageID, &sp.Title, &sp.Path, &kind); err != nil {
			return nil, err
		}
		i, ok := at[sp.PageID]
		if !ok {
			i = len(out)
			at[sp.PageID] = i
			sp.Kinds = []string{}
			out = append(out, sp)
		}
		if !slices.Contains(out[i].Kinds, kind) {
			out[i].Kinds = append(out[i].Kinds, kind)
		}
	}
	return out, rows.Err()
}

// AttachmentRefs lists the sections that link to an attachment.
func (s *Store) AttachmentRefs(ctx context.Context, user, pageID, name string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT section_id FROM kb_refs WHERE user_id=? AND page_id=? AND kind='attachment' AND ref=?`, user, pageID, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Attachment returns one attachment row.
func (s *Store) Attachment(ctx context.Context, user, pageID, name string) (*Attachment, error) {
	var a Attachment
	err := s.DB.QueryRowContext(ctx, `SELECT page_id, name, file_id, mime, size, sha256, created_at FROM kb_attachments
		WHERE user_id=? AND page_id=? AND name=?`, user, pageID, name).Scan(&a.PageID, &a.Name, &a.FileID, &a.Mime, &a.Size, &a.SHA256, &a.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFoundf("page %s has no attachment %s", pageID, name)
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}
