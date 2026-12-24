package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/transcripts"
)

// Records of a project and the records table of a page (DESIGN §38.1, §38.2).

func noteHTML(title, body string) string {
	return `<article data-type="note"><header><h1>` + title + `</h1></header>
<section id="summary" data-role="summary"><h2>概要</h2><p>メモ．</p></section>
<section id="list" data-role="part"><h2>一覧</h2>` + body + `</section>
<section id="sources" data-role="sources"><h2>出典</h2><ul><li>なし．</li></ul></section></article>`
}

func (x *chatHub) mustDo(t *testing.T, method, path string, body any, v any, want int) {
	t.Helper()
	var raw json.RawMessage
	st := x.do(t, method, path, body, &raw)
	if st != want {
		t.Fatalf("%s %s: %d, want %d (%s)", method, path, st, want, raw)
	}
	if v != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, v); err != nil {
			t.Fatal(err)
		}
	}
}

func (x *chatHub) addIssue(t *testing.T, project string, n int, status string) int64 {
	t.Helper()
	var v struct{ ID int64 }
	x.mustDo(t, "POST", "/api/records", map[string]any{"type": "issue", "project": project,
		"data": map[string]any{"number": n, "title": fmt.Sprintf("Issue %d of %s", n, project), "status": status,
			"upstream_prs": []string{fmt.Sprintf("o/r#%d", 100+n)}, "bounty": n%5 == 0}}, &v, 201)
	return v.ID
}

func TestIssueTableInProjectPage(t *testing.T) {
	x := newChatHub(t)
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "alpha", "path": "Projects/alpha/alpha", "html": projectHTML("alpha", "進行中", "a")}, nil, 201)
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "beta", "path": "Projects/beta/beta", "html": projectHTML("beta", "進行中", "b")}, nil, 201)
	// An issue names a project page of the caller, or none (the inbox).
	if st := x.do(t, "POST", "/api/records", map[string]any{"type": "issue", "data": map[string]any{"title": "x", "status": "active"}}, nil); st != 201 {
		t.Fatalf("issue without a project: %d", st)
	}
	if st := x.do(t, "POST", "/api/records", map[string]any{"type": "issue", "project": "nope", "data": map[string]any{"title": "x", "status": "active"}}, nil); st != 400 {
		t.Fatalf("issue in an unknown project: %d", st)
	}
	statuses := []string{"active", "waiting", "done", "merged", "planned"}
	for i := 1; i <= 60; i++ {
		x.addIssue(t, "alpha", i, statuses[i%len(statuses)])
	}
	for i := 1; i <= 5; i++ {
		x.addIssue(t, "beta", i, "active")
	}
	// A page in alpha's folder embeds the open issues of its project.
	ref := "type:issue?status=active,waiting&amp;sort=-number&amp;cols=number,title,status,upstream_prs"
	body := `<figure><div data-record="` + ref + `"></div><figcaption>Open issues</figcaption></figure>`
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "alpha-issues", "path": "Projects/alpha/Issues", "html": noteHTML("Issues", body)}, nil, 201)
	var out struct {
		Records map[string]RecordTable `json:"records"`
	}
	x.mustDo(t, "GET", "/api/kb/pages/alpha-issues/records", nil, &out, 200)
	var tb RecordTable
	for _, v := range out.Records {
		tb = v
	}
	if tb.Error != "" || !tb.Query || tb.Project != "alpha" || tb.Total != 24 || len(tb.Rows) != 24 || tb.Rows[0][0] != "60" ||
		tb.Columns[1] != "Title" || tb.Rows[0][3] != "o/r#160" {
		t.Fatalf("table %+v", tb)
	}
	// The reader view is a compact table, capped with a count.
	var rd struct{ Text string }
	x.mustDo(t, "GET", "/api/kb/pages/alpha-issues/reader", nil, &rd, 200)
	if !strings.Contains(rd.Text, "| 60 | Issue 60 of alpha | active | o/r#160 |") || !strings.Contains(rd.Text, "24 件中 24 件") &&
		!strings.Contains(rd.Text, "（24 件）") {
		t.Fatalf("reader %s", rd.Text)
	}
	// Every alpha issue: the reader shows 30 rows and points at record_query for the rest.
	body = `<figure><div data-record="type:issue?sort=number"></div><figcaption>All</figcaption></figure>`
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "alpha-all", "path": "Projects/alpha/All", "html": noteHTML("All", body)}, nil, 201)
	x.mustDo(t, "GET", "/api/kb/pages/alpha-all/reader", nil, &rd, 200)
	if !strings.Contains(rd.Text, "60 件中 30 件") || !strings.Contains(rd.Text, "record_query type=issue project=alpha") {
		t.Fatalf("capped reader %s", rd.Text)
	}
	// An explicit project, and every project.
	body = `<figure><div data-record="type:issue?project=beta"></div><figcaption>b</figcaption></figure>` +
		`<figure><div data-record="type:issue?project=*&amp;limit=10&amp;bounty=true"></div><figcaption>all</figcaption></figure>`
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "elsewhere", "path": "Notes/elsewhere", "html": noteHTML("e", body)}, nil, 201)
	x.mustDo(t, "GET", "/api/kb/pages/elsewhere/records", nil, &out, 200)
	if b := out.Records["type:issue?project=beta"]; b.Total != 5 || b.Project != "beta" {
		t.Fatalf("beta %+v", b)
	}
	if a := out.Records["type:issue?project=*&limit=10&bounty=true"]; a.Total != 13 || len(a.Rows) != 10 || !a.More {
		t.Fatalf("all %+v", a)
	}
	// A bad query is refused by the checker.
	bad := `<figure><div data-record="type:issue?sort=-"></div><figcaption>x</figcaption></figure>`
	if st := x.do(t, "POST", "/api/kb/pages", map[string]any{"id": "bad", "path": "Notes/bad", "html": noteHTML("bad", bad)}, nil); st != 422 {
		t.Fatalf("bad query saved: %d", st)
	}
}

// --- archive, restore and delete (DESIGN §38.3–§38.5)

type archFixture struct {
	x        *chatHub
	sub      string
	sessions []string
}

// seedArchive makes project alpha (two pages, an attachment, 60 issues, three code
// sessions of realistic transcripts and a chat with an upload), project beta with a
// session, and a page outside both that links into alpha.
func seedArchive(t *testing.T) *archFixture {
	t.Helper()
	x := newChatHub(t)
	f := &archFixture{x: x}
	if err := x.store.db.QueryRow(`SELECT sub FROM users LIMIT 1`).Scan(&f.sub); err != nil {
		t.Fatal(err)
	}
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "alpha", "path": "Projects/alpha/alpha", "html": projectHTML("alpha", "進行中", "a")}, nil, 201)
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "beta", "path": "Projects/beta/beta", "html": projectHTML("beta", "進行中", "b")}, nil, 201)
	body := `<figure><div data-record="type:issue?sort=number"></div><figcaption>Issues</figcaption></figure>`
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "alpha-notes", "path": "Projects/alpha/Notes", "html": noteHTML("Notes", body)}, nil, 201)
	if st, out := x.uploadAttachment(t, "alpha-notes", "fig.png", testPNG); st != 201 {
		t.Fatalf("attachment %d %v", st, out)
	}
	link := `<p>See <a href="page:alpha-notes">the notes</a>.</p>`
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "outside", "path": "Notes/outside", "html": noteHTML("Outside", link)}, nil, 201)
	for i := 1; i <= 60; i++ {
		x.addIssue(t, "alpha", i, "active")
	}
	x.addIssue(t, "beta", 1, "active")
	for i := 0; i < 3; i++ {
		sid := proto.NewID()
		if err := x.store.CreateSession(Session{ID: sid, OwnerSub: f.sub, Kind: KindCode, State: proto.StateExited, Title: fmt.Sprintf("alpha work %d", i)}); err != nil {
			t.Fatal(err)
		}
		ls := transcripts.RealisticLines(transcripts.RealisticOptions{Seed: int64(900 + i), SessionID: sid, CWD: "/w/alpha",
			Start: time.Date(2026, 11, 1+i, 9, 0, 0, 0, time.UTC), Lines: 1500})
		for n, l := range ls {
			if _, err := x.store.InsertEvent(sid, int64(n+1), []byte(l)); err != nil {
				t.Fatal(err)
			}
		}
		if err := x.store.SetSessionProject(sid, "alpha"); err != nil {
			t.Fatal(err)
		}
		f.sessions = append(f.sessions, sid)
	}
	var chat struct{ ID string }
	x.mustDo(t, "POST", "/api/sessions", map[string]any{"kind": "chat", "model": "glm-5.3", "project": "alpha"}, &chat, 201)
	if st, out := x.upload(t, chat.ID, "note.png", testPNG); st != 201 {
		t.Fatalf("upload %d %v", st, out)
	}
	if _, err := x.store.AppendEvent(chat.ID, []byte(`{"type":"user","message":{"role":"user","content":"hello"}}`)); err != nil {
		t.Fatal(err)
	}
	f.sessions = append(f.sessions, chat.ID)
	// The chat's browser rows (an ended browser session) move with it.
	for _, q := range []string{
		`INSERT INTO browser_sessions(id, owner_sub, session_id, machine_id, state, started_at, ended_at) VALUES('bs1',?,?,'m','stopped',1,2)`,
		`INSERT INTO browser_actions(browser_session_id, session_id, owner_sub, at, tool, host, control, outcome) VALUES('bs1',?,?,1,'browser_open','example.com','agent','ok')`,
		`INSERT INTO browser_sites(owner_sub, session_id, site, source, at) VALUES(?,?,'example.com','user',1)`,
	} {
		args := []any{f.sub, chat.ID}
		if strings.Contains(q, "browser_actions") {
			args = []any{chat.ID, f.sub}
		}
		if _, err := x.store.db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	var other struct{ ID string }
	x.mustDo(t, "POST", "/api/sessions", map[string]any{"kind": "chat", "model": "glm-5.3", "project": "beta"}, &other, 201)
	// Let the background passes finish, so only the archive changes rows from here on.
	x.store.bg.Lock()
	for {
		more, err := x.store.MigrateStorageStep(storagePassStep)
		merged, err2 := x.store.CompactColdStep()
		if err != nil || err2 != nil {
			t.Fatal(err, err2)
		}
		if !more && !merged {
			break
		}
	}
	x.store.bg.Unlock()
	return f
}

// snapshot hashes what an archive of alpha (scope all) would hold, plus every shared
// blob with its reference count.
func (f *archFixture) snapshot(t *testing.T) []archTable {
	t.Helper()
	pl, err := f.x.h.archiver.Plan(context.Background(), f.sub, "alpha", ArchiveAll)
	if err != nil {
		t.Fatal(err)
	}
	tb, err := hashTables(context.Background(), f.x.store.db, pl.tables)
	if err != nil {
		t.Fatal(err)
	}
	all := archTable{Name: "event_blobs", Where: "1"}
	bl, err := hashTables(context.Background(), f.x.store.db, []archTable{all})
	if err != nil {
		t.Fatal(err)
	}
	return append(tb, bl...)
}

func (f *archFixture) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := f.x.store.db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestProjectArchiveRoundTrip(t *testing.T) {
	f := seedArchive(t)
	x := f.x
	before := f.snapshot(t)
	if before[0].Rows != 4 {
		t.Fatalf("sessions %d", before[0].Rows)
	}
	// The dry run.
	var pl ArchivePlan
	x.mustDo(t, "GET", "/api/kb/projects/alpha/archive?scope=all", nil, &pl, 200)
	if len(pl.Sessions) != 4 || len(pl.Pages) != 2 || pl.Records != 60 || pl.Files != 2 || pl.Bytes < 1<<20 || len(pl.Busy) != 0 ||
		len(pl.Outside) != 1 || pl.Outside[0].From != "outside" {
		t.Fatalf("plan %+v", pl)
	}
	x.store.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	dbBefore := x.store.dbFileBytes()
	t.Logf("tables before:\n%s", dbstat(t, x.store.db))
	var row ArchiveRow
	t0 := time.Now()
	x.mustDo(t, "POST", "/api/kb/projects/alpha/archive", map[string]any{"scope": "all"}, &row, 200)
	t.Logf("archive took %v", time.Since(t0))
	dbAfter := x.store.dbFileBytes()
	t.Logf("tables after:\n%s", dbstat(t, x.store.db))
	t.Logf("database %d -> %d bytes (freed %d, estimate %d); bundle %d bytes", dbBefore, dbAfter, row.Freed, pl.Bytes, row.Size)
	if row.State != "archived" || !row.BundleFound || row.Freed < 1<<20 || dbAfter >= dbBefore {
		t.Fatalf("archive %+v", row)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM sessions WHERE id IN `+inList, jsonList(f.sessions)); n != 0 {
		t.Fatalf("%d sessions left", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM records WHERE project='alpha'`); n != 0 {
		t.Fatalf("%d records left", n)
	}
	for _, tb := range []string{"kb_pages", "kb_sections", "kb_event_sections", "kb_page_versions", "kb_attachments", "kb_read_marks"} {
		col := "page_id"
		if tb == "kb_pages" {
			col = "id"
		}
		if n := f.count(t, `SELECT COUNT(*) FROM `+tb+` WHERE `+col+` IN ('alpha','alpha-notes')`); n != 0 {
			t.Fatalf("%d rows left in %s", n, tb)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM event_cold WHERE session_id IN `+inList, jsonList(f.sessions)); n != 0 {
		t.Fatalf("%d cold chunks left", n)
	}
	for _, tb := range []string{"browser_sessions", "browser_actions", "browser_sites"} {
		if n := f.count(t, `SELECT COUNT(*) FROM `+tb+` WHERE session_id IN `+inList, jsonList(f.sessions)); n != 0 {
			t.Fatalf("%d rows left in %s", n, tb)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM records WHERE project='beta'`); n != 1 {
		t.Fatal("beta lost its record")
	}
	// The tombstone lists it; links resolve to it; search by title finds it.
	var list struct{ Archives []ArchiveRow }
	x.mustDo(t, "GET", "/api/kb/archives", nil, &list, 200)
	if len(list.Archives) != 1 || list.Archives[0].Title != "alpha" || list.Archives[0].Counts["events"] == 0 {
		t.Fatalf("list %+v", list)
	}
	var ref ArchiveRow
	x.mustDo(t, "GET", "/api/kb/archived/page/alpha-notes", nil, &ref, 200)
	if ref.ID != row.ID {
		t.Fatalf("archived ref %+v", ref)
	}
	// A new record does not take an archived id.
	id := x.addIssue(t, "beta", 2, "active")
	if f.count(t, `SELECT COUNT(*) FROM records WHERE id=?`, id) != 1 || slices.Contains(pl.recordIDs, id) {
		t.Fatalf("new record %d reuses an archived id", id)
	}
	// Restore gives the same rows.
	x.mustDo(t, "POST", "/api/kb/archives/"+row.ID+"/restore", nil, &row, 200)
	if row.State != "restored" {
		t.Fatalf("restore %+v", row)
	}
	after := f.snapshot(t)
	for i := range before {
		if before[i].Rows != after[i].Rows || before[i].Hash != after[i].Hash {
			t.Errorf("%s: %d rows %s before, %d rows %s after", before[i].Name, before[i].Rows, before[i].Hash[:12], after[i].Rows, after[i].Hash[:12])
		}
	}
	for _, id := range []string{"alpha-notes"} {
		var tb struct{ Records map[string]RecordTable }
		x.mustDo(t, "GET", "/api/kb/pages/"+id+"/records", nil, &tb, 200)
		for _, v := range tb.Records {
			if v.Total != 60 {
				t.Fatalf("restored table %+v", v)
			}
		}
	}
	var fid string
	x.store.db.QueryRow(`SELECT sha256 FROM files WHERE session_id=?`, f.sessions[3]).Scan(&fid)
	if _, err := x.h.blobs.Read(fid); err != nil {
		t.Fatalf("upload bytes after restore: %v", err)
	}
	// Restoring again is a no-op.
	x.mustDo(t, "POST", "/api/kb/archives/"+row.ID+"/restore", nil, &row, 200)
	if f.count(t, `SELECT COUNT(*) FROM archived_refs`) != 0 {
		t.Fatal("archived refs left after the restore")
	}
}

func TestProjectArchiveConflictsAndCrash(t *testing.T) {
	f := seedArchive(t)
	x := f.x
	before := f.snapshot(t)
	ctx := context.Background()
	// A crash after the bundle is written and verified leaves the hub as it was.
	for _, stage := range []string{"bundle-written", "before-commit"} {
		archiveCrash = func(s string) error {
			if s == stage {
				return errors.New("crash at " + s)
			}
			return nil
		}
		pl, err := x.h.archiver.Plan(ctx, f.sub, "alpha", ArchiveAll)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := x.h.archiver.Archive(ctx, pl, ArchiveOptions{}); err == nil {
			t.Fatal("the crash did not stop the archive")
		}
		archiveCrash = nil
		now := f.snapshot(t)
		for i := range before {
			if before[i].Hash != now[i].Hash {
				t.Fatalf("%s: %s changed after a crash", stage, before[i].Name)
			}
		}
		if f.count(t, `SELECT COUNT(*) FROM project_archives`) != 0 {
			t.Fatalf("%s: a tombstone without the delete", stage)
		}
		// The bundle on disk is complete and verifies.
		bs, _ := filepath.Glob(filepath.Join(x.h.cfg.Archive.Dir, "*"+bundleExt))
		if len(bs) == 0 {
			t.Fatalf("%s: no bundle", stage)
		}
		db, done, err := openBundle(bs[len(bs)-1])
		if err != nil {
			t.Fatal(err)
		}
		m, err := readManifest(ctx, db)
		if err == nil {
			err = verifyBundle(ctx, db, m)
		}
		done()
		if err != nil {
			t.Fatalf("%s: bundle %v", stage, err)
		}
		for _, b := range bs {
			os.Remove(b)
		}
	}
	// A running session refuses the archive.
	x.store.db.Exec(`UPDATE sessions SET state='running' WHERE id=?`, f.sessions[0])
	if st := x.do(t, "POST", "/api/kb/projects/alpha/archive", map[string]any{"scope": "all"}, nil); st != 400 {
		t.Fatalf("archive with a running session: %d", st)
	}
	x.store.db.Exec(`UPDATE sessions SET state='exited' WHERE id=?`, f.sessions[0])
	var row ArchiveRow
	x.mustDo(t, "POST", "/api/kb/projects/alpha/archive", map[string]any{"scope": "all"}, &row, 200)
	// A page now at an archived path refuses the restore, with the reason.
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "squatter", "path": "Projects/alpha/Notes", "html": noteHTML("N", "<p>x</p>")}, nil, 201)
	var conflict struct {
		Error    string
		Problems []string
	}
	if st := x.do(t, "POST", "/api/kb/archives/"+row.ID+"/restore", nil, &conflict); st != 409 ||
		!strings.Contains(strings.Join(conflict.Problems, ";"), "Projects/alpha/Notes is taken by page squatter") {
		t.Fatalf("conflict %d %+v", st, conflict)
	}
	if f.count(t, `SELECT COUNT(*) FROM sessions WHERE id IN `+inList, jsonList(f.sessions)) != 0 {
		t.Fatal("a refused restore left rows")
	}
	x.mustDo(t, "DELETE", "/api/kb/pages/squatter", nil, nil, 204)
	// A damaged bundle is refused; the intact one restores.
	p := filepath.Join(x.h.cfg.Archive.Dir, row.Bundle)
	good, _ := os.ReadFile(p)
	bad := slices.Clone(good)
	bad[len(bad)/2] ^= 0xff
	os.WriteFile(p, bad, 0o600)
	if st := x.do(t, "POST", "/api/kb/archives/"+row.ID+"/restore", nil, nil); st != 400 {
		t.Fatalf("damaged bundle: %d", st)
	}
	os.Remove(p)
	var list struct{ Archives []ArchiveRow }
	x.mustDo(t, "GET", "/api/kb/archives", nil, &list, 200)
	if list.Archives[0].BundleFound {
		t.Fatal("a missing bundle is listed as found")
	}
	if st := x.do(t, "POST", "/api/kb/archives/"+row.ID+"/restore", nil, nil); st != 404 {
		t.Fatalf("missing bundle: %d", st)
	}
	os.WriteFile(p, good, 0o600)
	x.mustDo(t, "POST", "/api/kb/archives/"+row.ID+"/restore", nil, &row, 200)
	now := f.snapshot(t)
	for i := range before {
		if before[i].Hash != now[i].Hash {
			t.Fatalf("%s differs after the restore", before[i].Name)
		}
	}
}

func TestProjectDeleteAndSessionsOnly(t *testing.T) {
	f := seedArchive(t)
	x := f.x
	// Sessions only: the pages and records stay.
	var row ArchiveRow
	x.mustDo(t, "POST", "/api/kb/projects/alpha/archive", map[string]any{"scope": "sessions"}, &row, 200)
	if f.count(t, `SELECT COUNT(*) FROM kb_pages WHERE id='alpha-notes'`) != 1 || f.count(t, `SELECT COUNT(*) FROM records WHERE project='alpha'`) != 60 ||
		f.count(t, `SELECT COUNT(*) FROM sessions WHERE id IN `+inList, jsonList(f.sessions)) != 0 {
		t.Fatal("a sessions-only archive moved the wrong rows")
	}
	x.mustDo(t, "POST", "/api/kb/archives/"+row.ID+"/restore", nil, &row, 200)
	// Delete needs the typed title.
	if st := x.do(t, "POST", "/api/kb/projects/alpha/delete", map[string]any{"confirm": "alph"}, nil); st != 400 {
		t.Fatalf("delete without the title: %d", st)
	}
	x.mustDo(t, "POST", "/api/kb/projects/alpha/delete", map[string]any{"confirm": "alpha"}, &row, 200)
	if row.State != "deleted" || row.Bundle != "" || f.count(t, `SELECT COUNT(*) FROM kb_pages WHERE id='alpha'`) != 0 ||
		f.count(t, `SELECT COUNT(*) FROM archived_refs`) != 0 {
		t.Fatalf("delete %+v", row)
	}
	var list struct{ Archives []ArchiveRow }
	x.mustDo(t, "GET", "/api/kb/archives", nil, &list, 200)
	for _, a := range list.Archives {
		if a.State == "deleted" {
			t.Fatal("a deleted project is listed as archived")
		}
	}
}

// dbstat is the largest tables' bytes (the dbstat virtual table), for the log.
func dbstat(t *testing.T, db *sql.DB) string {
	rows, err := db.Query(`SELECT name, SUM(pgsize) s FROM dbstat GROUP BY name ORDER BY s DESC LIMIT 8`)
	if err != nil {
		return err.Error()
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var n string
		var s int64
		rows.Scan(&n, &s)
		fmt.Fprintf(&b, "  %-28s %9d\n", n, s)
	}
	return b.String()
}

// A records table shown as a map: pins by the lat/lon or start/end key convention.
func TestRecordMapView(t *testing.T) {
	x := newChatHub(t)
	num := func(k string) records.Field { return records.Field{Key: k, Label: k, Type: records.TNumber} }
	spot := &records.Type{Name: "spot", Title: "Spot", Summary: "{name}", Views: records.Views{Columns: []string{"name"}},
		Fields: []records.Field{{Key: "name", Label: "Name", Type: records.TText}, num("lat"), num("lon")}}
	if err := x.h.records.PutUserType("local", spot, true); err != nil {
		t.Fatal(err)
	}
	add := func(typ, data string) int64 {
		r, err := x.h.records.Add("local", "UTC", records.NewRecord{Type: typ, Data: json.RawMessage(data),
			When: records.When{Date: "2026-11-30"}, SourceKind: records.SourceUI}, records.Editor{Kind: records.EditorUser})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	add("spot", `{"name":"a","lat":35.6,"lon":139.7}`)
	add("spot", `{"name":"b"}`)
	c := add("spot", `{"name":"c","lat":34.7,"lon":135.5}`)
	trip := add("trip", `{"mode":"walking","start_lat":35.0,"start_lon":139.0,"end_lat":35.1,"end_lon":139.1,"end":"2026-11-30T10:00:00Z","duration":600}`)
	add("trip", `{"mode":"walking","start_lat":35.0,"start_lon":139.0,"end":"2026-11-30T11:00:00Z","duration":600}`)
	add("stay", `{"lat":35.6,"lon":139.7,"end":"2026-11-30T12:00:00Z","duration":60}`)

	// The coordinates are read whether or not cols lists them.
	spotMap := "type:spot?view=map&amp;sort=name&amp;cols=name"
	body := `<figure><div data-record="` + spotMap + `"></div><figcaption>m</figcaption></figure>` +
		`<figure><div data-record="type:spot?view=table&amp;sort=name&amp;cols=name"></div><figcaption>t</figcaption></figure>` +
		`<figure><div data-record="type:trip?view=map&amp;sort=end"></div><figcaption>trips</figcaption></figure>` +
		`<figure><div data-record="type:stay?view=map"></div><figcaption>stays</figcaption></figure>` +
		`<figure><div data-record="type:weight?view=map"></div><figcaption>w</figcaption></figure>`
	x.mustDo(t, "POST", "/api/kb/pages", map[string]any{"id": "places", "path": "Notes/places", "html": noteHTML("Places", body)}, nil, 201)
	var out struct {
		Records map[string]RecordTable `json:"records"`
	}
	x.mustDo(t, "GET", "/api/kb/pages/places/records", nil, &out, 200)
	m := out.Records["type:spot?view=map&sort=name&cols=name"]
	if m.Error != "" || m.View != "map" || len(m.Rows) != 3 || m.Rows[1][0] != "b" || len(m.Points) != 2 ||
		m.Points[1].Row != 2 || m.Points[1].ID != c || m.Points[1].Lat != 34.7 || m.Points[1].Lon != 135.5 || m.Points[0].Lat2 != nil {
		t.Fatalf("spot map %+v", m)
	}
	tb := out.Records["type:spot?view=table&sort=name&cols=name"]
	if tb.View != "" || tb.Points != nil || !slices.EqualFunc(tb.Rows, m.Rows, slices.Equal) {
		t.Fatalf("spot table %+v", tb)
	}
	tr := out.Records["type:trip?view=map&sort=end"]
	if tr.Error != "" || len(tr.Points) != 2 || tr.Points[0].ID != trip || tr.Points[0].Lat != 35 || tr.Points[0].Lat2 == nil ||
		*tr.Points[0].Lat2 != 35.1 || *tr.Points[0].Lon2 != 139.1 || tr.Points[1].Lat2 != nil {
		t.Fatalf("trip map %+v", tr)
	}
	if st := out.Records["type:stay?view=map"]; st.Error != "" || len(st.Points) != 1 || st.Points[0].Lon != 139.7 {
		t.Fatalf("stay map %+v", st)
	}
	if w := out.Records["type:weight?view=map"]; !strings.Contains(w.Error, "no number fields lat,lon or start_lat,start_lon in weight for view=map") {
		t.Fatalf("weight map %+v", w)
	}
	// The reader view is the table, with the reference as written.
	var rd struct{ Text string }
	x.mustDo(t, "GET", "/api/kb/pages/places/reader", nil, &rd, 200)
	mapPart := rd.Text[strings.Index(rd.Text, "[データ: m]"):strings.Index(rd.Text, "[データ: t]")]
	tablePart := rd.Text[strings.Index(rd.Text, "[データ: t]"):strings.Index(rd.Text, "[データ: trips]")]
	if !strings.Contains(mapPart, "（記録 type:spot?view=map&sort=name&cols=name から生成）") ||
		strings.ReplaceAll(strings.ReplaceAll(mapPart, "view=map", "view=table"), "[データ: m]", "[データ: t]") != tablePart {
		t.Fatalf("reader map part %q, table part %q", mapPart, tablePart)
	}
	// Any other view is refused by the checker.
	bad := `<figure><div data-record="type:spot?view=pins"></div><figcaption>x</figcaption></figure>`
	if st := x.do(t, "POST", "/api/kb/pages", map[string]any{"id": "bad", "path": "Notes/bad", "html": noteHTML("bad", bad)}, nil); st != 422 {
		t.Fatalf("bad view saved: %d", st)
	}
}
