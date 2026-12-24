package hub

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/files"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/proto"
)

// Project archives (DESIGN §38): a project's sessions (and, with scope all, its pages
// and records) move into one bundle file and leave the hub, which keeps a tombstone.

const archiveSchema = `
CREATE TABLE IF NOT EXISTS project_archives(id TEXT PRIMARY KEY, user_id TEXT NOT NULL, project TEXT NOT NULL,
  title TEXT NOT NULL, path TEXT NOT NULL DEFAULT '', scope TEXT NOT NULL, state TEXT NOT NULL,
  created_at INTEGER NOT NULL, first_at INTEGER NOT NULL DEFAULT 0, last_at INTEGER NOT NULL DEFAULT 0,
  counts TEXT NOT NULL DEFAULT '{}', bundle TEXT NOT NULL DEFAULT '', size INTEGER NOT NULL DEFAULT 0,
  sha256 TEXT NOT NULL DEFAULT '', freed INTEGER NOT NULL DEFAULT 0, restored_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS project_archives_user ON project_archives(user_id, state);
CREATE TABLE IF NOT EXISTS archived_refs(user_id TEXT NOT NULL, kind TEXT NOT NULL, ref TEXT NOT NULL,
  archive_id TEXT NOT NULL, title TEXT NOT NULL DEFAULT '', path TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(user_id, kind, ref));
`

func (s *Store) setupArchives() error {
	_, err := s.db.Exec(archiveSchema)
	return err
}

// Archive scopes and states.
const (
	ArchiveSessions = "sessions" // the project's sessions only; pages and records stay
	ArchiveAll      = "all"      // sessions, pages and records

	archiveArchived = "archived"
	archiveRestored = "restored"
	archiveDeleted  = "deleted" // deleted for good; the bundle, when written, is kept

	bundleFormat  = "mado-project-archive"
	bundleVersion = 1
	bundleExt     = ".madoarc"
)

// archiveCrash, when set by a test, is called between the stages of an archive and
// stops it with its error, as a crash would.
var archiveCrash func(stage string) error

// Archiver moves projects between the hub database and bundle files.
type Archiver struct {
	st    *Store
	kb    *kb.Store
	blobs files.Blobs
	dir   string
	// busy reports a session that is running a turn (the chat runner); nil: none.
	busy func(id string) bool
	now  func() time.Time
}

// NewArchiver works on the store with uploads in filesDir and bundles in dir.
func NewArchiver(st *Store, filesDir, dir string) (*Archiver, error) {
	if err := st.setupSessionOpts(); err != nil {
		return nil, err
	}
	if _, err := st.db.Exec(approvalSchema); err != nil { // the CLI may open a database the hub never ran on
		return nil, err
	}
	if err := st.setupProjects(); err != nil {
		return nil, err
	}
	if err := st.setupHomes(); err != nil {
		return nil, err
	}
	if err := st.setupDone(); err != nil {
		return nil, err
	}
	if err := st.setupArchives(); err != nil {
		return nil, err
	}
	return &Archiver{st: st, kb: st.KBStore(), blobs: files.Blobs{Dir: filesDir}, dir: dir, now: time.Now}, nil
}

// archTable is one table's share of an archive: the rows matching where. omit is a
// surrogate key the restore does not carry (a fresh one is assigned).
type archTable struct {
	Name  string `json:"name"`
	Where string `json:"-"`
	Args  []any  `json:"-"`
	Omit  string `json:"omit,omitempty"`
	// Rows and Hash: the count and the order-free hash of the rows (archHash).
	Rows int64  `json:"rows"`
	Hash string `json:"hash"`
}

// ArchiveSession names a session of a plan.
type ArchiveSession struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Kind  string `json:"kind"`
	State string `json:"state"`
}

// ArchiveRef is a reference from outside the archive to something in it.
type ArchiveRef struct {
	Kind  string `json:"kind"` // link | map
	From  string `json:"from"` // the page or map id
	Title string `json:"title"`
	To    string `json:"to"` // the archived page
}

// ArchivePlan is what an archive would move: the dry run.
type ArchivePlan struct {
	User     string           `json:"-"`
	Project  string           `json:"project"`
	Title    string           `json:"title"`
	Path     string           `json:"path"`
	Scope    string           `json:"scope"`
	Sessions []ArchiveSession `json:"sessions"`
	Pages    []ArchivePage    `json:"pages"`
	Records  int              `json:"records"`
	Files    int              `json:"files"`
	Busy     []string         `json:"busy"`     // running sessions: the archive is refused
	Outside  []ArchiveRef     `json:"outside"`  // links and map nodes that will point at archived pages
	Counts   map[string]int64 `json:"counts"`   // rows per table
	Bytes    int64            `json:"bytes"`    // estimated bytes the hub frees (database and files)
	DBBytes  int64            `json:"db_bytes"` // the database file with its WAL now
	FirstAt  int64            `json:"first_at"`
	LastAt   int64            `json:"last_at"`

	tables     []archTable
	sessionIDs []string
	pageIDs    []string
	recordIDs  []int64
	fileIDs    []string       // files rows carried
	fileDrop   []string       // of those, the ones that leave the hub
	blobCounts map[string]int // event_blobs references the sessions hold
}

// ArchivePage names a page of a plan.
type ArchivePage struct {
	ID    string `json:"id"`
	Path  string `json:"path"`
	Title string `json:"title"`
}

func jsonList[T any](v []T) string {
	if v == nil {
		v = []T{}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

const inList = `(SELECT value FROM json_each(?))`

// Plan computes what archiving a project would move, without changing anything.
func (a *Archiver) Plan(ctx context.Context, user, project, scope string) (*ArchivePlan, error) {
	if scope != ArchiveSessions && scope != ArchiveAll {
		return nil, userError(`scope must be "sessions" or "all"`)
	}
	p, err := a.kb.Page(ctx, user, project)
	if err != nil {
		return nil, err
	}
	if p.Type != PageTypeProject {
		return nil, userError(fmt.Sprintf("page %s is not a project (type %s)", project, p.Type))
	}
	pl := &ArchivePlan{User: user, Project: project, Title: p.Title, Path: p.Path, Scope: scope, Counts: map[string]int64{},
		Sessions: []ArchiveSession{}, Pages: []ArchivePage{}, Busy: []string{}, Outside: []ArchiveRef{}}
	db := a.st.db
	rows, err := db.QueryContext(ctx, `SELECT s.id, COALESCE(s.title,''), COALESCE(s.kind,'code'), COALESCE(s.state,''), COALESCE(s.created_at,'')
		FROM sessions s JOIN session_opts o ON o.session_id=s.id WHERE s.owner_sub=? AND o.project=? ORDER BY s.created_at`, user, project)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var x ArchiveSession
		var created string
		if err := rows.Scan(&x.ID, &x.Title, &x.Kind, &x.State, &created); err != nil {
			rows.Close()
			return nil, err
		}
		pl.Sessions = append(pl.Sessions, x)
		pl.sessionIDs = append(pl.sessionIDs, x.ID)
		pl.span(tsMillis(created))
	}
	rows.Close()
	for _, x := range pl.Sessions {
		live := x.State == proto.StateRunning || x.State == proto.StateStarting
		if x.Kind == "code" || x.Kind == "" {
			live = x.State != proto.StateExited && x.State != proto.StateDetached
		}
		if live || (a.busy != nil && a.busy(x.ID)) {
			pl.Busy = append(pl.Busy, x.ID)
		}
		var last string
		_ = db.QueryRowContext(ctx, `SELECT COALESCE(MAX(ts),'') FROM events WHERE session_id=?`, x.ID).Scan(&last)
		pl.span(tsMillis(last))
	}
	if scope == ArchiveAll {
		pages, err := projectPagesOf(ctx, a.kb, user, project)
		if err != nil {
			return nil, err
		}
		for _, pg := range pages {
			pl.Pages = append(pl.Pages, ArchivePage{ID: pg.ID, Path: pg.Path, Title: pg.Title})
			pl.pageIDs = append(pl.pageIDs, pg.ID)
			pl.span(pg.CreatedAt)
			pl.span(pg.UpdatedAt)
		}
		rr, err := db.QueryContext(ctx, `SELECT id, created_at, updated_at FROM records WHERE user_id=? AND project=? ORDER BY id`, user, project)
		if err != nil {
			return nil, err
		}
		for rr.Next() {
			var id, c, u int64
			if err := rr.Scan(&id, &c, &u); err != nil {
				rr.Close()
				return nil, err
			}
			pl.recordIDs = append(pl.recordIDs, id)
			pl.span(c)
			pl.span(u)
		}
		rr.Close()
		pl.Records = len(pl.recordIDs)
		if err := a.outside(ctx, pl); err != nil {
			return nil, err
		}
	}
	if err := a.planFiles(ctx, pl); err != nil {
		return nil, err
	}
	if err := a.planBlobs(ctx, pl); err != nil {
		return nil, err
	}
	for _, t := range a.tables(pl) {
		var n int
		// a table a feature never created (a scratch database) holds nothing to move
		if db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, t.Name).Scan(&n) == nil && n > 0 {
			pl.tables = append(pl.tables, t)
		}
	}
	for _, t := range pl.tables {
		var n, bytes sql.NullInt64
		cols, _, err := tableCols(ctx, db, t.Name)
		if err != nil {
			return nil, err
		}
		sum := "0"
		for _, c := range cols {
			sum += "+COALESCE(length(" + quoteIdent(c) + "),0)"
		}
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*), SUM(`+sum+`) FROM `+t.Name+` WHERE `+t.Where, t.Args...).Scan(&n, &bytes); err != nil {
			return nil, fmt.Errorf("%s: %w", t.Name, err)
		}
		pl.Counts[t.Name] = n.Int64
		pl.Bytes += bytes.Int64
	}
	for h, n := range pl.blobCounts {
		hb, _ := hex.DecodeString(h)
		var refs, size int64
		if db.QueryRowContext(ctx, `SELECT refs, length(data) FROM event_blobs WHERE h=?`, hb).Scan(&refs, &size) == nil {
			pl.Counts["event_blobs"]++
			if refs <= int64(n) {
				pl.Bytes += size
			}
		}
	}
	for _, id := range pl.fileDrop {
		var size int64
		_ = db.QueryRowContext(ctx, `SELECT size FROM files WHERE id=?`, id).Scan(&size)
		pl.Bytes += size
	}
	pl.Files = len(pl.fileIDs)
	pl.DBBytes = a.st.dbFileBytes()
	return pl, nil
}

func (pl *ArchivePlan) span(t int64) {
	if t <= 0 {
		return
	}
	if pl.FirstAt == 0 || t < pl.FirstAt {
		pl.FirstAt = t
	}
	if t > pl.LastAt {
		pl.LastAt = t
	}
}

// projectPagesOf is projectPageSet without a hub (the CLI).
func projectPagesOf(ctx context.Context, st *kb.Store, user, project string) ([]kb.Page, error) {
	pages, err := st.Pages(ctx, user, "")
	if err != nil {
		return nil, err
	}
	folders := projectFolders(pages)
	var out []kb.Page
	for _, p := range pages {
		if projectOfPage(p, folders) == project {
			if p.ID == project {
				out = append([]kb.Page{p}, out...)
			} else {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// outside lists links from pages that stay to archived pages, and maps that place the
// item an archived page describes.
func (a *Archiver) outside(ctx context.Context, pl *ArchivePlan) error {
	db := a.st.db
	for _, pg := range pl.Pages {
		rows, err := db.QueryContext(ctx, `SELECT id, title FROM kb_pages WHERE user_id=? AND id NOT IN `+inList+`
			AND (instr(html, 'href="page:'||?||'"')>0 OR instr(html, 'href="page:'||?||'#')>0)`, pl.User, jsonList(pl.pageIDs), pg.ID, pg.ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			r := ArchiveRef{Kind: "link", To: pg.ID}
			if rows.Scan(&r.From, &r.Title) == nil {
				pl.Outside = append(pl.Outside, r)
			}
		}
		rows.Close()
		rows, err = db.QueryContext(ctx, `SELECT DISTINCT m.id, m.title_en, m.title_ja FROM kb_pages p
			JOIN kb_placements x ON x.user_id=p.user_id AND x.item_id=p.item
			JOIN kb_maps m ON m.user_id=x.user_id AND m.id=x.map_id WHERE p.user_id=? AND p.id=? AND p.item!=''`, pl.User, pg.ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			r := ArchiveRef{Kind: "map", To: pg.ID}
			var en, ja string
			if rows.Scan(&r.From, &en, &ja) == nil {
				r.Title = ja
				if r.Title == "" {
					r.Title = en
				}
				pl.Outside = append(pl.Outside, r)
			}
		}
		rows.Close()
	}
	return nil
}

// planFiles collects the uploads the archive carries: the sessions' files and the
// archived pages' attachments; an attachment another page still uses stays in the hub.
func (a *Archiver) planFiles(ctx context.Context, pl *ArchivePlan) error {
	db := a.st.db
	rows, err := db.QueryContext(ctx, `SELECT id FROM files WHERE owner_sub=? AND session_id IN `+inList+` ORDER BY id`, pl.User, jsonList(pl.sessionIDs))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			pl.fileIDs = append(pl.fileIDs, id)
			pl.fileDrop = append(pl.fileDrop, id)
		}
	}
	rows.Close()
	if len(pl.pageIDs) == 0 {
		return nil
	}
	rows, err = db.QueryContext(ctx, `SELECT DISTINCT a.file_id, EXISTS(SELECT 1 FROM kb_attachments o WHERE o.user_id=a.user_id AND o.file_id=a.file_id
		AND o.page_id NOT IN `+inList+`) FROM kb_attachments a JOIN files f ON f.id=a.file_id
		WHERE a.user_id=? AND a.page_id IN `+inList+` ORDER BY a.file_id`, jsonList(pl.pageIDs), pl.User, jsonList(pl.pageIDs))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var shared bool
		if rows.Scan(&id, &shared) == nil && !slices.Contains(pl.fileIDs, id) {
			pl.fileIDs = append(pl.fileIDs, id)
			if !shared {
				pl.fileDrop = append(pl.fileDrop, id)
			}
		}
	}
	rows.Close()
	return rows.Err()
}

// planBlobs counts the shared event blobs the sessions' events refer to, as
// releaseBlobs does when a session is deleted.
func (a *Archiver) planBlobs(ctx context.Context, pl *ArchivePlan) error {
	pl.blobCounts = map[string]int{}
	return blobCountsTo(ctx, a.st.db, pl.sessionIDs, pl.blobCounts)
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func blobCountsTo(ctx context.Context, db queryer, sessions []string, out map[string]int) error {
	for _, sid := range sessions {
		rows, err := db.QueryContext(ctx, `SELECT raw FROM events WHERE session_id=? AND instr(raw, '"mado_elided"') > 0`, sid)
		if err != nil {
			return err
		}
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				rows.Close()
				return err
			}
			for _, r := range elidedRefs([]byte(raw)) {
				out[r.H]++
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

// tables lists every table share of a plan, parents before children.
func (a *Archiver) tables(pl *ArchivePlan) []archTable {
	u, sess, pages, recs := pl.User, jsonList(pl.sessionIDs), jsonList(pl.pageIDs), jsonList(pl.recordIDs)
	t := []archTable{
		{Name: "sessions", Where: `owner_sub=? AND id IN ` + inList, Args: []any{u, sess}},
		{Name: "session_opts", Where: `session_id IN ` + inList, Args: []any{sess}},
		{Name: "events", Where: `session_id IN ` + inList, Args: []any{sess}},
		{Name: "event_cold", Where: `session_id IN ` + inList, Args: []any{sess}},
		{Name: "files", Where: `owner_sub=? AND id IN ` + inList, Args: []any{u, jsonList(pl.fileIDs)}},
		{Name: "approvals", Where: `session_id IN ` + inList, Args: []any{sess}},
		{Name: "session_rules", Where: `session_id IN ` + inList, Args: []any{sess}},
		{Name: "plans", Where: `session_id IN ` + inList, Args: []any{sess}},
		{Name: "tool_approvals", Where: `session_id IN ` + inList, Args: []any{sess}},
		{Name: "tool_grants", Where: `session_id IN ` + inList, Args: []any{sess}},
		{Name: "demo_lines", Where: `session_id IN ` + inList, Args: []any{sess}},
		{Name: "session_cwds", Where: `session_id IN ` + inList, Args: []any{sess}},
		{Name: "session_notes_out", Where: `session_id IN ` + inList, Args: []any{sess}, Omit: "id"},
		{Name: "kb_session_scopes", Where: `user_id=? AND session_id IN ` + inList, Args: []any{u, sess}},
		// the chats' browser rows (internal/browser/store.go); the owner's lists stay
		{Name: "browser_sessions", Where: `owner_sub=? AND session_id IN ` + inList, Args: []any{u, sess}},
		{Name: "browser_actions", Where: `owner_sub=? AND session_id IN ` + inList, Args: []any{u, sess}, Omit: "id"},
		{Name: "browser_downloads", Where: `owner_sub=? AND session_id IN ` + inList, Args: []any{u, sess}},
		{Name: "browser_handoffs", Where: `owner_sub=? AND session_id IN ` + inList, Args: []any{u, sess}},
		{Name: "browser_sites", Where: `owner_sub=? AND session_id IN ` + inList, Args: []any{u, sess}},
	}
	if pl.Scope != ArchiveAll {
		return t
	}
	for _, n := range append([]string{"kb_page_versions", "kb_item_links", "kb_refs", "kb_attachments", "kb_read_marks", "kb_positions",
		"kb_bookmarks"}, kb.BasisPageTables...) {
		t = append(t, archTable{Name: n, Where: `user_id=? AND page_id IN ` + inList, Args: []any{u, pages}})
	}
	return append(t,
		archTable{Name: "kb_pages", Where: `user_id=? AND id IN ` + inList, Args: []any{u, pages}},
		archTable{Name: "kb_sections", Where: `user_id=? AND page_id IN ` + inList, Args: []any{u, pages}, Omit: "rid"},
		archTable{Name: "kb_events", Where: `user_id=? AND page_id IN ` + inList, Args: []any{u, pages}, Omit: "id"},
		archTable{Name: "kb_event_sections", Where: `user_id=? AND event_id IN (SELECT id FROM kb_events WHERE user_id=? AND page_id IN ` + inList + `)`,
			Args: []any{u, u, pages}},
		archTable{Name: "project_settings", Where: `user_id=? AND page_id=?`, Args: []any{u, pl.Project}},
		archTable{Name: "records", Where: `user_id=? AND id IN ` + inList, Args: []any{u, recs}},
		archTable{Name: "record_revisions", Where: `record_id IN ` + inList, Args: []any{recs}},
	)
}

// --- hashing: a table's rows as an order-free sum of per-row hashes

// archHash adds row hashes modulo 2^256, so rows may come in any order.
type archHash struct {
	sum *big.Int
	n   int64
}

var mod256 = new(big.Int).Lsh(big.NewInt(1), 256)

func newArchHash() *archHash { return &archHash{sum: new(big.Int)} }

func (h *archHash) add(row []byte) {
	d := sha256.Sum256(row)
	h.sum.Add(h.sum, new(big.Int).SetBytes(d[:]))
	h.sum.Mod(h.sum, mod256)
	h.n++
}

func (h *archHash) hex() string { return fmt.Sprintf("%064x", h.sum) }

// encodeRow is a row's canonical bytes: name and typed value per column, by name,
// leaving out omit. refs maps a column's value to another canonical value (the
// content of a surrogate key's row).
func encodeRow(cols []string, vals []any, omit string, refs map[string]map[int64]string) []byte {
	idx := make([]int, len(cols))
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(a, b int) bool { return cols[idx[a]] < cols[idx[b]] })
	var b []byte
	put := func(tag byte, p []byte) {
		b = append(b, tag)
		b = binary.BigEndian.AppendUint64(b, uint64(len(p)))
		b = append(b, p...)
	}
	for _, i := range idx {
		c := cols[i]
		if c == omit {
			continue
		}
		put('c', []byte(c))
		v := vals[i]
		if m, ok := refs[c]; ok {
			if n, ok := v.(int64); ok {
				v = m[n]
			}
		}
		switch x := v.(type) {
		case nil:
			put('n', nil)
		case int64:
			put('i', binary.BigEndian.AppendUint64(nil, uint64(x)))
		case float64:
			put('f', binary.BigEndian.AppendUint64(nil, math.Float64bits(x)))
		case string:
			put('s', []byte(x))
		case []byte:
			put('b', x)
		case bool:
			if x {
				put('i', binary.BigEndian.AppendUint64(nil, 1))
			} else {
				put('i', binary.BigEndian.AppendUint64(nil, 0))
			}
		default:
			put('s', []byte(fmt.Sprint(x)))
		}
	}
	return b
}

// tableCols are a table's columns in order and whether it has a rowid.
func tableCols(ctx context.Context, db queryer, name string) ([]string, bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM pragma_table_info(?) ORDER BY cid`, name)
	if err != nil {
		return nil, false, err
	}
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			rows.Close()
			return nil, false, err
		}
		cols = append(cols, c)
	}
	rows.Close()
	if len(cols) == 0 {
		return nil, false, fmt.Errorf("no table %s", name)
	}
	var sqlText string
	_ = db.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&sqlText)
	return cols, !strings.Contains(strings.ToUpper(sqlText), "WITHOUT ROWID"), nil
}

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// scanTable streams a table share in rowid order, in batches so the hub's single
// connection is free between them; fn gets each row.
func scanTable(ctx context.Context, db queryer, t archTable, fn func(cols []string, vals []any) error) error {
	cols, rowid, err := tableCols(ctx, db, t.Name)
	if err != nil {
		return err
	}
	sel := make([]string, len(cols))
	for i, c := range cols {
		sel[i] = quoteIdent(c)
	}
	list := strings.Join(sel, ", ")
	if !rowid {
		rows, err := db.QueryContext(ctx, `SELECT `+list+` FROM `+t.Name+` WHERE `+t.Where, t.Args...)
		if err != nil {
			return err
		}
		return eachRow(rows, len(cols), func(v []any) error { return fn(cols, v) })
	}
	last := int64(math.MinInt64)
	for {
		rows, err := db.QueryContext(ctx, `SELECT rowid, `+list+` FROM `+t.Name+` WHERE (`+t.Where+`) AND rowid > ? ORDER BY rowid LIMIT 500`,
			append(slices.Clone(t.Args), last)...)
		if err != nil {
			return err
		}
		n := 0
		err = eachRow(rows, len(cols)+1, func(v []any) error {
			n++
			last = v[0].(int64)
			return fn(cols, v[1:])
		})
		if err != nil {
			return err
		}
		if n < 500 {
			return nil
		}
	}
}

// eachRow reads all rows before calling fn, so fn may use the connection.
func eachRow(rows *sql.Rows, n int, fn func([]any) error) error {
	var all [][]any
	for rows.Next() {
		v := make([]any, n)
		p := make([]any, n)
		for i := range v {
			p[i] = &v[i]
		}
		if err := rows.Scan(p...); err != nil {
			rows.Close()
			return err
		}
		all = append(all, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, v := range all {
		if err := fn(v); err != nil {
			return err
		}
	}
	return nil
}

// hashTables computes every table's count and hash in db, with kb_event_sections
// keyed by the content of their event rather than its surrogate id.
func hashTables(ctx context.Context, db queryer, tables []archTable) ([]archTable, error) {
	out := slices.Clone(tables)
	refs := map[string]map[int64]string{}
	for i := range out {
		h := newArchHash()
		t := out[i]
		ev := map[int64]string{}
		err := scanTable(ctx, db, t, func(cols []string, vals []any) error {
			row := encodeRow(cols, vals, t.Omit, refs)
			h.add(row)
			if t.Name == "kb_events" {
				d := sha256.Sum256(row)
				ev[vals[slices.Index(cols, "id")].(int64)] = hex.EncodeToString(d[:])
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", t.Name, err)
		}
		if t.Name == "kb_events" {
			refs["event_id"] = ev
		}
		out[i].Rows, out[i].Hash = h.n, h.hex()
	}
	return out, nil
}

// --- the database file

func (s *Store) dbPath() string {
	var seq int
	var name, file string
	if s.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &file) != nil {
		return ""
	}
	return file
}

// dbFileBytes is the database file with its WAL.
func (s *Store) dbFileBytes() int64 {
	p := s.dbPath()
	if p == "" {
		return 0
	}
	var n int64
	for _, f := range []string{p, p + "-wal"} {
		if st, err := os.Stat(f); err == nil {
			n += st.Size()
		}
	}
	return n
}

// Reclaim returns free pages to the disk where the database allows it: with
// auto_vacuum incremental it vacuums in short steps, then truncates the WAL. It
// returns the bytes the file shrank and the free bytes left inside it.
func (s *Store) Reclaim(ctx context.Context) (shrunk, free int64, err error) {
	before := s.dbFileBytes()
	var mode int
	if err := s.db.QueryRowContext(ctx, `PRAGMA auto_vacuum`).Scan(&mode); err != nil {
		return 0, 0, err
	}
	if mode == 2 {
		for i := 0; i < 100000; i++ {
			var fl int
			if err := s.db.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&fl); err != nil || fl == 0 {
				break
			}
			if _, err := s.db.ExecContext(ctx, `PRAGMA incremental_vacuum(2000)`); err != nil {
				return 0, 0, err
			}
		}
	}
	_, _ = s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	var fl, ps int64
	_ = s.db.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&fl)
	_ = s.db.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&ps)
	return before - s.dbFileBytes(), fl * ps, nil
}

// Compact rewrites the whole database with VACUUM and switches it to incremental
// auto_vacuum, so later archives shrink the file at once. The hub should be stopped:
// the rewrite holds the database for its whole length and needs its size free again.
func (s *Store) Compact(ctx context.Context) (before, after int64, err error) {
	before = s.dbFileBytes()
	if _, err := s.db.ExecContext(ctx, `PRAGMA auto_vacuum=INCREMENTAL`); err != nil {
		return 0, 0, err
	}
	if _, err := s.db.ExecContext(ctx, `VACUUM`); err != nil {
		return 0, 0, err
	}
	_, _ = s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return before, s.dbFileBytes(), nil
}

// ErrBundleMissing: the tombstone's bundle file is not in the archive directory.
var ErrBundleMissing = errors.New("bundle not found")
