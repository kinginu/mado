package hub

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/kinginu/mado/internal/proto"
)

// The bundle (DESIGN §38.3): a SQLite file with the archived rows in the hub's own
// table layout, a manifest and the upload bytes, gzip-compressed as one file.

// ArchiveRow is a tombstone: what was archived, where the bundle is and what it freed.
type ArchiveRow struct {
	ID          string           `json:"id"`
	Project     string           `json:"project"`
	Title       string           `json:"title"`
	Path        string           `json:"path"`
	Scope       string           `json:"scope"`
	State       string           `json:"state"`
	CreatedAt   int64            `json:"created_at"`
	FirstAt     int64            `json:"first_at"`
	LastAt      int64            `json:"last_at"`
	Counts      map[string]int64 `json:"counts"`
	Bundle      string           `json:"bundle"`
	Size        int64            `json:"size"`
	SHA256      string           `json:"sha256"`
	Freed       int64            `json:"freed"`
	RestoredAt  int64            `json:"restored_at"`
	BundleFound bool             `json:"bundle_found"`
	// FreeInside is the free space left inside the database file after the archive
	// (reused by new rows; a compaction returns it to the disk). Not stored.
	FreeInside int64 `json:"free_inside,omitempty"`
}

const archiveCols = `id, project, title, path, scope, state, created_at, first_at, last_at, counts, bundle, size, sha256, freed, restored_at`

func (a *Archiver) scanArchive(sc interface{ Scan(...any) error }) (*ArchiveRow, error) {
	var r ArchiveRow
	var counts string
	if err := sc.Scan(&r.ID, &r.Project, &r.Title, &r.Path, &r.Scope, &r.State, &r.CreatedAt, &r.FirstAt, &r.LastAt, &counts,
		&r.Bundle, &r.Size, &r.SHA256, &r.Freed, &r.RestoredAt); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(counts), &r.Counts)
	if r.Bundle != "" {
		_, err := os.Stat(a.bundlePath(r.Bundle))
		r.BundleFound = err == nil
	}
	return &r, nil
}

func (a *Archiver) bundlePath(name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(a.dir, name)
}

// List is the user's tombstones, newest first; states "" = every state.
func (a *Archiver) List(ctx context.Context, user string, states ...string) ([]*ArchiveRow, error) {
	rows, err := a.st.db.QueryContext(ctx, `SELECT `+archiveCols+` FROM project_archives WHERE user_id=? ORDER BY created_at DESC`, user)
	if err != nil {
		return nil, err
	}
	var all []*ArchiveRow
	for rows.Next() {
		r, err := a.scanArchive(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, r)
	}
	rows.Close()
	out := []*ArchiveRow{}
	for _, r := range all {
		if len(states) == 0 || slices.Contains(states, r.State) {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

// Get is one of the user's tombstones.
func (a *Archiver) Get(ctx context.Context, user, id string) (*ArchiveRow, error) {
	r, err := a.scanArchive(a.st.db.QueryRowContext(ctx, `SELECT `+archiveCols+` FROM project_archives WHERE id=? AND user_id=?`, id, user))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	return r, err
}

// ArchivedRef says which archive holds a page or a session that left the hub.
func (a *Archiver) ArchivedRef(ctx context.Context, user, kind, ref string) (*ArchiveRow, error) {
	var id string
	err := a.st.db.QueryRowContext(ctx, `SELECT archive_id FROM archived_refs WHERE user_id=? AND kind=? AND ref=?`, user, kind, ref).Scan(&id)
	if err != nil {
		return nil, errNotFound
	}
	return a.Get(ctx, user, id)
}

var errNotFound = errors.New("not found")

// ArchiveOptions: Delete removes the project for good (scope all; the tombstone is
// kept as deleted and nothing points at it); NoBundle skips the bundle (Delete only).
type ArchiveOptions struct {
	Delete   bool
	NoBundle bool
}

// Archive writes the plan's bundle, verifies it, and only then removes the rows from
// the hub in one transaction that first checks they are still what the bundle holds.
func (a *Archiver) Archive(ctx context.Context, pl *ArchivePlan, opt ArchiveOptions) (*ArchiveRow, error) {
	if len(pl.Busy) > 0 {
		return nil, userError(fmt.Sprintf("%d session(s) of the project are running; stop them first", len(pl.Busy)))
	}
	if opt.NoBundle && !opt.Delete {
		return nil, userError("an archive needs its bundle")
	}
	a.st.bg.Lock()
	defer a.st.bg.Unlock()
	before := a.st.dbFileBytes()
	now := a.now()
	row := &ArchiveRow{ID: proto.NewID(), Project: pl.Project, Title: pl.Title, Path: pl.Path, Scope: pl.Scope, State: archiveArchived,
		CreatedAt: now.UnixMilli(), FirstAt: pl.FirstAt, LastAt: pl.LastAt, Counts: map[string]int64{}}
	if opt.Delete {
		row.State = archiveDeleted
	}
	tables, err := hashTables(ctx, a.st.db, pl.tables)
	if err != nil {
		return nil, err
	}
	for _, t := range tables {
		row.Counts[t.Name] = t.Rows
	}
	row.Counts["event_blobs"] = int64(len(pl.blobCounts))
	if !opt.NoBundle {
		if err := os.MkdirAll(a.dir, 0o700); err != nil {
			return nil, err
		}
		name := fmt.Sprintf("%s-%s-%s%s", pl.Project, now.UTC().Format("20060102-150405"), row.ID[:8], bundleExt)
		size, sum, err := a.writeBundle(ctx, pl, row, tables, filepath.Join(a.dir, name))
		if err != nil {
			return nil, err
		}
		row.Bundle, row.Size, row.SHA256 = name, size, sum
		if archiveCrash != nil {
			if err := archiveCrash("bundle-written"); err != nil {
				return nil, err
			}
		}
	}
	orphans, err := a.removeRows(ctx, pl, tables, row)
	if err != nil {
		return nil, err
	}
	for _, sha := range orphans {
		_ = a.blobs.Remove(sha)
	}
	if _, free, err := a.st.Reclaim(ctx); err == nil {
		row.Freed, row.FreeInside = max(0, before-a.st.dbFileBytes()), free
		_, _ = a.st.db.ExecContext(ctx, `UPDATE project_archives SET freed=? WHERE id=?`, row.Freed, row.ID)
	}
	row.BundleFound = row.Bundle != ""
	return row, nil
}

// bundleManifest is the manifest table's content.
type bundleManifest struct {
	Format    string           `json:"format"`
	Version   int              `json:"version"`
	ArchiveID string           `json:"archive_id"`
	User      string           `json:"user"`
	Project   string           `json:"project"`
	Title     string           `json:"title"`
	Path      string           `json:"path"`
	Scope     string           `json:"scope"`
	CreatedAt int64            `json:"created_at"`
	FirstAt   int64            `json:"first_at"`
	LastAt    int64            `json:"last_at"`
	Tables    []archTable      `json:"tables"`
	Blobs     archTable        `json:"blobs"`      // event_blobs, refs = the archive's references
	FileBlobs archTable        `json:"file_blobs"` // upload bytes by sha256
	Sessions  []ArchiveSession `json:"sessions"`
	Pages     []ArchivePage    `json:"pages"`
	Records   []int64          `json:"records"`
	Missing   []string         `json:"missing_files,omitempty"` // uploads whose bytes were already gone
}

func openBundleDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(OFF)&_pragma=synchronous(OFF)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// writeBundle writes, compresses and verifies the bundle; it returns its size and sha256.
func (a *Archiver) writeBundle(ctx context.Context, pl *ArchivePlan, row *ArchiveRow, tables []archTable, final string) (int64, string, error) {
	tmp := final + ".sqlite.tmp"
	part := final + ".part"
	defer os.Remove(tmp)
	defer os.Remove(part)
	os.Remove(tmp)
	b, err := openBundleDB(tmp)
	if err != nil {
		return 0, "", err
	}
	m := bundleManifest{Format: bundleFormat, Version: bundleVersion, ArchiveID: row.ID, User: pl.User, Project: pl.Project, Title: pl.Title,
		Path: pl.Path, Scope: pl.Scope, CreatedAt: row.CreatedAt, FirstAt: pl.FirstAt, LastAt: pl.LastAt, Tables: tables,
		Sessions: pl.Sessions, Pages: pl.Pages, Records: pl.recordIDs}
	err = a.fillBundle(ctx, b, pl, &m)
	if cerr := b.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, "", err
	}
	size, sum, err := gzipFile(tmp, part)
	if err != nil {
		return 0, "", err
	}
	if err := verifyBundleFile(ctx, part, &m); err != nil {
		return 0, "", fmt.Errorf("the bundle did not verify: %w", err)
	}
	if err := os.Rename(part, final); err != nil {
		return 0, "", err
	}
	syncDir(filepath.Dir(final))
	return size, sum, nil
}

func (a *Archiver) fillBundle(ctx context.Context, b *sql.DB, pl *ArchivePlan, m *bundleManifest) error {
	hub := a.st.db
	tx, err := b.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	create := func(name string) error {
		var ddl string
		if err := hub.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&ddl); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		_, err := tx.ExecContext(ctx, ddl)
		return err
	}
	for _, t := range m.Tables {
		if err := create(t.Name); err != nil {
			return err
		}
		err := scanTable(ctx, hub, pl.tableByName(t.Name), func(cols []string, vals []any) error {
			return insertRow(ctx, tx, t.Name, cols, vals)
		})
		if err != nil {
			return fmt.Errorf("%s: %w", t.Name, err)
		}
	}
	// The shared event blobs, each with the number of references the archive holds.
	if err := create("event_blobs"); err != nil {
		return err
	}
	bh := newArchHash()
	keys := make([]string, 0, len(pl.blobCounts))
	for k := range pl.blobCounts {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		hb, _ := hex.DecodeString(k)
		t := archTable{Name: "event_blobs", Where: "h=?", Args: []any{hb}}
		err := scanTable(ctx, hub, t, func(cols []string, vals []any) error {
			vals[slices.Index(cols, "refs")] = int64(pl.blobCounts[k])
			bh.add(encodeRow(cols, vals, "", nil))
			return insertRow(ctx, tx, "event_blobs", cols, vals)
		})
		if err != nil {
			return err
		}
	}
	m.Blobs = archTable{Name: "event_blobs", Rows: bh.n, Hash: bh.hex()}
	// The uploads' bytes.
	if _, err := tx.ExecContext(ctx, `CREATE TABLE file_blobs(sha256 TEXT PRIMARY KEY, data BLOB NOT NULL)`); err != nil {
		return err
	}
	fh := newArchHash()
	seen := map[string]bool{}
	for _, id := range pl.fileIDs {
		var sha string
		if err := hub.QueryRowContext(ctx, `SELECT sha256 FROM files WHERE id=?`, id).Scan(&sha); err != nil || seen[sha] {
			continue
		}
		seen[sha] = true
		data, err := a.blobs.Read(sha)
		if err != nil {
			m.Missing = append(m.Missing, id)
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO file_blobs(sha256, data) VALUES(?,?)`, sha, data); err != nil {
			return err
		}
		fh.add(encodeRow([]string{"sha256", "data"}, []any{sha, data}, "", nil))
	}
	m.FileBlobs = archTable{Name: "file_blobs", Rows: fh.n, Hash: fh.hex()}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE manifest(key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		return err
	}
	js, _ := json.Marshal(m)
	if _, err := tx.ExecContext(ctx, `INSERT INTO manifest(key, value) VALUES('manifest', ?), ('format', ?), ('version', ?)`,
		string(js), bundleFormat, strconv.Itoa(bundleVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

func (pl *ArchivePlan) tableByName(name string) archTable {
	for _, t := range pl.tables {
		if t.Name == name {
			return t
		}
	}
	return archTable{Name: name, Where: "0"}
}

type ctxExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func insertRow(ctx context.Context, db ctxExecer, table string, cols []string, vals []any) error {
	q := make([]string, len(cols))
	names := make([]string, len(cols))
	for i, c := range cols {
		q[i], names[i] = "?", quoteIdent(c)
	}
	_, err := db.ExecContext(ctx, `INSERT INTO `+table+`(`+strings.Join(names, ",")+`) VALUES(`+strings.Join(q, ",")+`)`, vals...)
	return err
}

// gzipFile compresses src into dst (synced) and returns dst's size and sha256.
func gzipFile(src, dst string) (int64, string, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, "", err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, "", err
	}
	h := sha256.New()
	zw, _ := gzip.NewWriterLevel(io.MultiWriter(out, h), gzip.BestSpeed)
	if _, err := io.Copy(zw, in); err != nil {
		out.Close()
		return 0, "", err
	}
	if err := zw.Close(); err != nil {
		out.Close()
		return 0, "", err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return 0, "", err
	}
	st, err := out.Stat()
	if err != nil {
		out.Close()
		return 0, "", err
	}
	return st.Size(), hex.EncodeToString(h.Sum(nil)), out.Close()
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// openBundle decompresses a bundle next to it and opens it; close removes the copy.
func openBundle(path string) (*sql.DB, func(), error) {
	in, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer in.Close()
	zr, err := gzip.NewReader(in)
	if err != nil {
		return nil, nil, fmt.Errorf("not a bundle: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".open-*.sqlite")
	if err != nil {
		return nil, nil, err
	}
	if _, err := io.Copy(tmp, zr); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return nil, nil, fmt.Errorf("the bundle is damaged: %w", err)
	}
	tmp.Close()
	db, err := openBundleDB(tmp.Name())
	if err != nil {
		os.Remove(tmp.Name())
		return nil, nil, err
	}
	return db, func() { db.Close(); os.Remove(tmp.Name()) }, nil
}

func readManifest(ctx context.Context, db *sql.DB) (*bundleManifest, error) {
	var js string
	if err := db.QueryRowContext(ctx, `SELECT value FROM manifest WHERE key='manifest'`).Scan(&js); err != nil {
		return nil, errors.New("the bundle has no manifest")
	}
	var m bundleManifest
	if err := json.Unmarshal([]byte(js), &m); err != nil {
		return nil, errors.New("the bundle's manifest is unreadable")
	}
	if m.Format != bundleFormat {
		return nil, fmt.Errorf("not a mado project archive (format %q)", m.Format)
	}
	if m.Version > bundleVersion {
		return nil, fmt.Errorf("the bundle has format version %d; this hub reads up to %d", m.Version, bundleVersion)
	}
	return &m, nil
}

// verifyBundle recomputes every table's hash in an opened bundle against the manifest
// (and against want's, when given: the rows read from the hub).
func verifyBundle(ctx context.Context, db *sql.DB, m *bundleManifest) error {
	all := make([]archTable, len(m.Tables))
	for i, t := range m.Tables {
		all[i] = archTable{Name: t.Name, Where: "1", Omit: t.Omit}
	}
	got, err := hashTables(ctx, db, all)
	if err != nil {
		return err
	}
	for i, t := range m.Tables {
		if got[i].Rows != t.Rows || got[i].Hash != t.Hash {
			return fmt.Errorf("table %s: %d rows, hash %s; the manifest says %d rows, %s", t.Name, got[i].Rows, got[i].Hash[:12], t.Rows, t.Hash[:12])
		}
	}
	for _, x := range []archTable{m.Blobs, m.FileBlobs} {
		h := newArchHash()
		err := scanTable(ctx, db, archTable{Name: x.Name, Where: "1"}, func(cols []string, vals []any) error {
			if x.Name == "file_blobs" {
				d := sha256.Sum256(vals[slices.Index(cols, "data")].([]byte))
				if hex.EncodeToString(d[:]) != vals[slices.Index(cols, "sha256")] {
					return errors.New("an upload's bytes do not match their sha256")
				}
			}
			h.add(encodeRow(cols, vals, "", nil))
			return nil
		})
		if err != nil {
			return fmt.Errorf("%s: %w", x.Name, err)
		}
		if h.n != x.Rows || h.hex() != x.Hash {
			return fmt.Errorf("table %s does not match the manifest", x.Name)
		}
	}
	return nil
}

func verifyBundleFile(ctx context.Context, path string, want *bundleManifest) error {
	db, done, err := openBundle(path)
	if err != nil {
		return err
	}
	defer done()
	m, err := readManifest(ctx, db)
	if err != nil {
		return err
	}
	if m.ArchiveID != want.ArchiveID || len(m.Tables) != len(want.Tables) {
		return errors.New("the manifest is not the one written")
	}
	for i := range m.Tables {
		if m.Tables[i].Hash != want.Tables[i].Hash || m.Tables[i].Rows != want.Tables[i].Rows {
			return fmt.Errorf("table %s differs from the hub's rows", m.Tables[i].Name)
		}
	}
	return verifyBundle(ctx, db, m)
}

// removeRows deletes the archived rows in one transaction, after checking that they
// still hash to what the bundle holds, and writes the tombstone. It returns the upload
// bytes no row names any more.
func (a *Archiver) removeRows(ctx context.Context, pl *ArchivePlan, tables []archTable, row *ArchiveRow) ([]string, error) {
	tx, err := a.st.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now, err := hashTables(ctx, tx, pl.tables)
	if err != nil {
		return nil, err
	}
	for i := range now {
		if now[i].Rows != tables[i].Rows || now[i].Hash != tables[i].Hash {
			return nil, userError(fmt.Sprintf("the project changed while it was being archived (%s); nothing was removed, try again", now[i].Name))
		}
	}
	counts := map[string]int{}
	if err := blobCountsTo(ctx, tx, pl.sessionIDs, counts); err != nil {
		return nil, err
	}
	if len(counts) != len(pl.blobCounts) {
		return nil, userError("the project changed while it was being archived (event_blobs); nothing was removed, try again")
	}
	var shas []string
	for _, id := range pl.sessionIDs {
		s, err := deleteSessionTx(tx, id)
		if err != nil {
			return nil, err
		}
		shas = append(shas, s...)
	}
	var maxRecord int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),0) FROM records`).Scan(&maxRecord); err != nil {
		return nil, err
	}
	for i := len(pl.tables) - 1; i >= 0; i-- { // children first: their where may name a parent
		t := pl.tables[i]
		if t.Name == "files" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+t.Name+` WHERE `+t.Where, t.Args...); err != nil {
			return nil, fmt.Errorf("%s: %w", t.Name, err)
		}
	}
	for _, id := range pl.fileDrop {
		var sha string
		if tx.QueryRowContext(ctx, `SELECT sha256 FROM files WHERE id=?`, id).Scan(&sha) == nil {
			shas = append(shas, sha)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM files WHERE owner_sub=? AND id IN `+inList, pl.User, jsonList(pl.fileDrop)); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM kb_tool_handles WHERE user_id=? AND (session_id IN `+inList+` OR page_id IN `+inList+`)`,
		pl.User, jsonList(pl.sessionIDs), jsonList(pl.pageIDs)); err != nil {
		return nil, err
	}
	if slices.Contains(pl.recordIDs, maxRecord) {
		// a high-water row keeps the archived maximum id from being handed out again
		if _, err := tx.ExecContext(ctx, `INSERT INTO records(id, user_id, type, ts, tz, local_date, data, source_kind, created_at, updated_at, deleted_at)
			VALUES(?, '', '', 0, '', '', '{}', 'archive', 0, 0, 1)`, maxRecord); err != nil {
			return nil, err
		}
	}
	counts64, _ := json.Marshal(row.Counts)
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_archives(user_id, `+archiveCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		pl.User, row.ID, row.Project, row.Title, row.Path, row.Scope, row.State, row.CreatedAt, row.FirstAt, row.LastAt, string(counts64),
		row.Bundle, row.Size, row.SHA256, 0, 0); err != nil {
		return nil, err
	}
	if row.State == archiveArchived {
		for _, s := range pl.Sessions {
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO archived_refs(user_id, kind, ref, archive_id, title) VALUES(?, 'session', ?, ?, ?)`,
				pl.User, s.ID, row.ID, s.Title); err != nil {
				return nil, err
			}
		}
		for _, p := range pl.Pages {
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO archived_refs(user_id, kind, ref, archive_id, title, path) VALUES(?, 'page', ?, ?, ?, ?)`,
				pl.User, p.ID, row.ID, p.Title, p.Path); err != nil {
				return nil, err
			}
		}
	}
	orphans, err := orphanFiles(tx, uniq(shas))
	if err != nil {
		return nil, err
	}
	if archiveCrash != nil {
		if err := archiveCrash("before-commit"); err != nil {
			return nil, err
		}
	}
	return orphans, tx.Commit()
}

func uniq(s []string) []string {
	slices.Sort(s)
	return slices.Compact(s)
}

// RestoreConflict lists what keeps a bundle from going back.
type RestoreConflict struct{ Problems []string }

func (e *RestoreConflict) Error() string {
	return "cannot restore: " + strings.Join(e.Problems, "; ")
}

// Restore brings an archive back from its bundle: by tombstone id, or from a bundle
// file (the CLI). Ids are kept; anything that now exists under one of them refuses the
// whole restore. A restored archive restores again as a no-op.
func (a *Archiver) Restore(ctx context.Context, user, id, file string) (*ArchiveRow, error) {
	var row *ArchiveRow
	if id != "" {
		r, err := a.Get(ctx, user, id)
		if err != nil {
			return nil, err
		}
		if r.State == archiveRestored {
			return r, nil
		}
		if r.Bundle == "" {
			return nil, userError("this project was deleted without a bundle")
		}
		row, file = r, a.bundlePath(r.Bundle)
	}
	if _, err := os.Stat(file); err != nil {
		return nil, ErrBundleMissing
	}
	if row != nil {
		sum, err := fileSHA256(file)
		if err != nil {
			return nil, err
		}
		if sum != row.SHA256 {
			return nil, userError("the bundle's checksum does not match the one recorded when it was written")
		}
	}
	b, done, err := openBundle(file)
	if err != nil {
		return nil, err
	}
	defer done()
	m, err := readManifest(ctx, b)
	if err != nil {
		return nil, err
	}
	if m.User != user {
		return nil, userError("the bundle belongs to another user")
	}
	if row == nil {
		if r, err := a.Get(ctx, user, m.ArchiveID); err == nil {
			if r.State == archiveRestored {
				return r, nil
			}
			row = r
		}
	} else if m.ArchiveID != row.ID {
		return nil, userError("the bundle is of another archive")
	}
	if err := verifyBundle(ctx, b, m); err != nil {
		return nil, userError("the bundle did not verify: " + err.Error())
	}
	// Upload bytes first: content-addressed, so a failed restore leaves only spare copies.
	if err := scanTable(ctx, b, archTable{Name: "file_blobs", Where: "1"}, func(cols []string, vals []any) error {
		_, err := a.blobs.Put(vals[slices.Index(cols, "data")].([]byte))
		return err
	}); err != nil {
		return nil, err
	}
	a.st.bg.Lock()
	defer a.st.bg.Unlock()
	tx, err := a.st.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := restoreConflicts(ctx, tx, b, m); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM records WHERE user_id='' AND type='' AND id IN `+inList, jsonList(m.Records)); err != nil {
		return nil, err
	}
	evMap := map[int64]int64{}
	for _, t := range m.Tables {
		hubCols, _, err := tableCols(ctx, tx, t.Name)
		if err != nil {
			return nil, err
		}
		err = scanTable(ctx, b, archTable{Name: t.Name, Where: "1"}, func(cols []string, vals []any) error {
			var cs []string
			var vs []any
			var oldID int64
			for i, c := range cols {
				if !slices.Contains(hubCols, c) {
					return fmt.Errorf("the bundle has column %s.%s, which this hub lacks", t.Name, c)
				}
				if c == t.Omit {
					oldID, _ = vals[i].(int64)
					continue
				}
				v := vals[i]
				if t.Name == "kb_event_sections" && c == "event_id" {
					v = evMap[v.(int64)]
				}
				cs, vs = append(cs, c), append(vs, v)
			}
			if t.Name == "files" {
				var n int
				_ = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM files WHERE id=?`, vals[slices.Index(cols, "id")]).Scan(&n)
				if n > 0 {
					return nil // a shared attachment that stayed
				}
			}
			if err := insertRow(ctx, tx, t.Name, cs, vs); err != nil {
				return fmt.Errorf("%s: %w", t.Name, err)
			}
			if t.Name == "kb_events" {
				var nid int64
				if err := tx.QueryRowContext(ctx, `SELECT last_insert_rowid()`).Scan(&nid); err != nil {
					return err
				}
				evMap[oldID] = nid
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	err = scanTable(ctx, b, archTable{Name: "event_blobs", Where: "1"}, func(cols []string, vals []any) error {
		names := make([]string, len(cols))
		q := make([]string, len(cols))
		for i, c := range cols {
			names[i], q[i] = quoteIdent(c), "?"
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO event_blobs(`+strings.Join(names, ",")+`) VALUES(`+strings.Join(q, ",")+`)
			ON CONFLICT(h) DO UPDATE SET refs=refs+excluded.refs`, vals...)
		return err
	})
	if err != nil {
		return nil, err
	}
	at := a.now().UnixMilli()
	if row == nil {
		counts := map[string]int64{}
		for _, t := range m.Tables {
			counts[t.Name] = t.Rows
		}
		js, _ := json.Marshal(counts)
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_archives(user_id, `+archiveCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			user, m.ArchiveID, m.Project, m.Title, m.Path, m.Scope, archiveRestored, m.CreatedAt, m.FirstAt, m.LastAt, string(js),
			file, 0, "", 0, at); err != nil {
			return nil, err
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE project_archives SET state=?, restored_at=? WHERE id=?`, archiveRestored, at, row.ID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM archived_refs WHERE user_id=? AND archive_id=?`, user, m.ArchiveID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return a.Get(ctx, user, m.ArchiveID)
}

// restoreConflicts refuses a restore when a session, page (id or path), record or
// project setting of the bundle exists in the hub again.
func restoreConflicts(ctx context.Context, tx *sql.Tx, b *sql.DB, m *bundleManifest) error {
	var probs []string
	add := func(s string) {
		if len(probs) < 10 {
			probs = append(probs, s)
		}
	}
	for _, s := range m.Sessions {
		var n int
		_ = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE id=?`, s.ID).Scan(&n)
		if n > 0 {
			add(fmt.Sprintf("session %s (%s) exists", s.ID, s.Title))
		}
	}
	for _, p := range m.Pages {
		var other string
		if tx.QueryRowContext(ctx, `SELECT id FROM kb_pages WHERE user_id=? AND id=?`, m.User, p.ID).Scan(&other) == nil {
			add(fmt.Sprintf("a page with the id %s exists", p.ID))
		} else if tx.QueryRowContext(ctx, `SELECT id FROM kb_pages WHERE user_id=? AND path=?`, m.User, p.Path).Scan(&other) == nil {
			add(fmt.Sprintf("the path %s is taken by page %s", p.Path, other))
		}
	}
	for _, id := range m.Records {
		var n int
		_ = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM records WHERE id=? AND NOT (user_id='' AND type='')`, id).Scan(&n)
		if n > 0 {
			add(fmt.Sprintf("record %d exists", id))
		}
	}
	if m.Scope == ArchiveAll {
		var n int
		_ = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_settings WHERE user_id=? AND page_id=?`, m.User, m.Project).Scan(&n)
		if n > 0 {
			add("the project's settings exist")
		}
	}
	// Shared attachments that stayed must be the same upload.
	_ = scanTable(ctx, b, archTable{Name: "files", Where: "1"}, func(cols []string, vals []any) error {
		var sha string
		id := vals[slices.Index(cols, "id")]
		if tx.QueryRowContext(ctx, `SELECT sha256 FROM files WHERE id=?`, id).Scan(&sha) == nil && sha != vals[slices.Index(cols, "sha256")] {
			add(fmt.Sprintf("upload %v exists with other content", id))
		}
		return nil
	})
	if len(probs) > 0 {
		return &RestoreConflict{Problems: probs}
	}
	return nil
}
