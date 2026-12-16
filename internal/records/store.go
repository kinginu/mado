package records

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Schema is the records' part of the hub database (DESIGN §29.3). The search index is
// an external-content FTS5 table over records.text, kept in step by triggers.
const Schema = `
CREATE TABLE IF NOT EXISTS record_types(user_id TEXT NOT NULL, name TEXT NOT NULL, json TEXT NOT NULL,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, PRIMARY KEY(user_id, name));
CREATE TABLE IF NOT EXISTS record_type_proposals(id TEXT PRIMARY KEY, user_id TEXT NOT NULL,
  session_id TEXT NOT NULL DEFAULT '', name TEXT NOT NULL, json TEXT NOT NULL, state TEXT NOT NULL,
  error TEXT NOT NULL DEFAULT '', change INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL,
  decided_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS record_type_proposals_user ON record_type_proposals(user_id, state);
CREATE TABLE IF NOT EXISTS records(id INTEGER PRIMARY KEY, user_id TEXT NOT NULL, type TEXT NOT NULL,
  ts INTEGER NOT NULL, tz TEXT NOT NULL, local_date TEXT NOT NULL, data TEXT NOT NULL, text TEXT NOT NULL DEFAULT '',
  source_kind TEXT NOT NULL, source_session_id TEXT NOT NULL DEFAULT '', source_ref TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, deleted_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS records_day ON records(user_id, local_date);
CREATE INDEX IF NOT EXISTS records_type ON records(user_id, type, ts);
CREATE INDEX IF NOT EXISTS records_ref ON records(user_id, type, source_ref) WHERE source_ref != '';
CREATE VIRTUAL TABLE IF NOT EXISTS records_fts USING fts5(text, content='records', content_rowid='id', tokenize='trigram');
CREATE TRIGGER IF NOT EXISTS records_ai AFTER INSERT ON records BEGIN
  INSERT INTO records_fts(rowid, text) VALUES (new.id, new.text);
END;
CREATE TRIGGER IF NOT EXISTS records_ad AFTER DELETE ON records BEGIN
  INSERT INTO records_fts(records_fts, rowid, text) VALUES ('delete', old.id, old.text);
END;
CREATE TRIGGER IF NOT EXISTS records_au AFTER UPDATE OF text ON records BEGIN
  INSERT INTO records_fts(records_fts, rowid, text) VALUES ('delete', old.id, old.text);
  INSERT INTO records_fts(rowid, text) VALUES (new.id, new.text);
END;
CREATE TABLE IF NOT EXISTS record_revisions(record_id INTEGER NOT NULL, rev INTEGER NOT NULL, op TEXT NOT NULL,
  data TEXT NOT NULL, ts INTEGER NOT NULL, tz TEXT NOT NULL, local_date TEXT NOT NULL, editor_kind TEXT NOT NULL,
  editor_session_id TEXT NOT NULL DEFAULT '', at INTEGER NOT NULL, PRIMARY KEY(record_id, rev));
`

// migrations add columns to older databases; a duplicate column is ignored.
var migrations = []string{
	// A record may belong to a project: the id of a knowledge page of type project.
	`ALTER TABLE records ADD COLUMN project TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE record_revisions ADD COLUMN project TEXT NOT NULL DEFAULT ''`,
	`CREATE INDEX IF NOT EXISTS records_project ON records(user_id, project, type) WHERE project != ''`,
}

// Migrate creates the records tables in the hub database.
func Migrate(db *sql.DB) error {
	if _, err := db.Exec(Schema); err != nil {
		return err
	}
	for _, m := range migrations {
		if _, err := db.Exec(m); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	return migrateAliases(db)
}

// Source kinds of records and editor kinds of revisions.
const (
	SourceChat   = "chat"
	SourceUI     = "ui"
	SourceImport = "import"
	SourceAPI    = "api"
	SourceJob    = "job"

	EditorUser      = "user"
	EditorAssistant = "assistant"
	EditorImport    = "import"
	EditorJob       = "job"
)

var sourceKinds = []string{SourceChat, SourceUI, SourceImport, SourceAPI, SourceJob}

// Revision operations.
const (
	OpCreate  = "create"
	OpUpdate  = "update"
	OpDelete  = "delete"
	OpRestore = "restore"
)

// Proposal states.
const (
	ProposalProposed = "proposed"
	ProposalApproved = "approved"
	ProposalRejected = "rejected"
)

// ErrNotFound: no such row for this user. Errors naming the row match it with errors.Is.
var ErrNotFound = Error("not found")

type notFound string

func (e notFound) Error() string   { return string(e) }
func (e notFound) Is(t error) bool { return t == ErrNotFound }

func notFoundf(format string, a ...any) error { return notFound(fmt.Sprintf(format, a...)) }

// Store is the records' view of the hub database. Every method is scoped to one user.
type Store struct {
	DB  *sql.DB
	Now func() time.Time
	// CheckProject refuses a project id that is not one of the user's project pages;
	// nil accepts any well-formed id.
	CheckProject func(user, id string) error
}

var projectRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// checkProject validates a record's project; "" is no project.
func (s *Store) checkProject(user, id string) error {
	if id == "" {
		return nil
	}
	if !projectRe.MatchString(id) {
		return errorf("project %q: a project page id", id)
	}
	if s.CheckProject != nil {
		return s.CheckProject(user, id)
	}
	return nil
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Editor is who makes a change.
type Editor struct {
	Kind      string
	SessionID string
}

// --- types

// Types are the built-in types followed by the user's own, by name. A user type
// named like a built-in added later shadows it, so its records stay readable.
func (s *Store) Types(user string) ([]*Type, error) {
	own, err := s.UserTypes(user)
	if err != nil {
		return nil, err
	}
	out := slices.DeleteFunc(slices.Clone(builtins), func(b *Type) bool {
		return slices.ContainsFunc(own, func(t *Type) bool { return t.Name == b.Name })
	})
	return append(out, own...), nil
}

// TypeRow is a user type with its times.
type TypeRow struct {
	*Type
	CreatedAt, UpdatedAt int64
}

// UserTypes are the user's own types, by name.
func (s *Store) UserTypes(user string) ([]*Type, error) {
	rows, err := s.UserTypeRows(user)
	if err != nil {
		return nil, err
	}
	out := make([]*Type, len(rows))
	for i, r := range rows {
		out[i] = r.Type
	}
	return out, nil
}

// UserTypeRows are the user's own types with their times, by name.
func (s *Store) UserTypeRows(user string) ([]TypeRow, error) {
	rows, err := s.DB.Query(`SELECT json, created_at, updated_at FROM record_types WHERE user_id=? ORDER BY name`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TypeRow
	for rows.Next() {
		var js string
		var r TypeRow
		if err := rows.Scan(&js, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		t := &Type{}
		if err := json.Unmarshal([]byte(js), t); err != nil {
			continue
		}
		r.Type = t
		out = append(out, r)
	}
	return out, rows.Err()
}

// Type is a built-in or the user's own type.
func (s *Store) Type(user, name string) (*Type, error) {
	var js string
	err := s.DB.QueryRow(`SELECT json FROM record_types WHERE user_id=? AND name=?`, user, name).Scan(&js)
	if errors.Is(err, sql.ErrNoRows) {
		if t := Builtin(name); t != nil {
			return t, nil
		}
		if a := aliases[name]; a != nil {
			return Builtin(a.Type), nil
		}
		return nil, notFoundf("no record type %q", name)
	}
	if err != nil {
		return nil, err
	}
	t := &Type{}
	if err := json.Unmarshal([]byte(js), t); err != nil {
		return nil, err
	}
	return t, nil
}

// TypeCounts are the user's live records per type.
func (s *Store) TypeCounts(user string) (map[string]int, error) {
	rows, err := s.DB.Query(`SELECT type, COUNT(*) FROM records WHERE user_id=? AND deleted_at=0 GROUP BY type`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var n string
		var c int
		if err := rows.Scan(&n, &c); err != nil {
			return nil, err
		}
		out[n] = c
	}
	return out, rows.Err()
}

func (s *Store) liveCount(user, name string) int {
	var n int
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM records WHERE user_id=? AND type=? AND deleted_at=0`, user, name).Scan(&n)
	return n
}

// CheckUserType validates a definition as a user type: not a built-in name, and a
// compatible change when the name exists and has records. It reports whether the name
// is an existing user type.
func (s *Store) CheckUserType(user string, t *Type) (exists bool, err error) {
	if err := t.Validate(); err != nil {
		return false, err
	}
	if (Builtin(t.Name) != nil || aliases[t.Name] != nil) && !s.ownType(user, t.Name) {
		return false, errorf("%q is a built-in type; choose another name", t.Name)
	}
	if t.Managed || t.ProjectOptional {
		return false, Error("managed and project_optional are for built-in types only")
	}
	old, err := s.Type(user, t.Name)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if s.liveCount(user, t.Name) > 0 {
		if err := CheckChange(old, t); err != nil {
			return true, err
		}
	}
	return true, nil
}

// PutUserType creates (create = true) or replaces one of the user's types.
func (s *Store) PutUserType(user string, t *Type, create bool) error {
	exists, err := s.CheckUserType(user, t)
	if err != nil {
		return err
	}
	if create && exists {
		return errorf("a record type %q exists already", t.Name)
	}
	if !create && !exists {
		return notFoundf("no record type %q", t.Name)
	}
	return s.putType(s.DB, user, t)
}

type execer interface {
	Exec(string, ...any) (sql.Result, error)
}

func (s *Store) putType(db execer, user string, t *Type) error {
	js, err := json.Marshal(t)
	if err != nil {
		return err
	}
	now := s.now().UnixMilli()
	_, err = db.Exec(`INSERT INTO record_types(user_id, name, json, created_at, updated_at) VALUES(?,?,?,?,?)
		ON CONFLICT(user_id, name) DO UPDATE SET json=excluded.json, updated_at=excluded.updated_at`, user, t.Name, string(js), now, now)
	return err
}

// ownType reports a user type of that name (possibly shadowing a built-in).
func (s *Store) ownType(user, name string) bool {
	var n int
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM record_types WHERE user_id=? AND name=?`, user, name).Scan(&n)
	return n > 0
}

// DeleteUserType removes a user type without live records.
func (s *Store) DeleteUserType(user, name string) error {
	if Builtin(name) != nil && !s.ownType(user, name) {
		return errorf("%q is a built-in type", name)
	}
	if s.liveCount(user, name) > 0 {
		return ErrInUse
	}
	res, err := s.DB.Exec(`DELETE FROM record_types WHERE user_id=? AND name=?`, user, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ErrInUse: the type has live records.
var ErrInUse = Error("the type has records; delete them first")

// --- proposals

// Proposal is a type definition the model proposed, waiting for the user.
type Proposal struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	Name      string `json:"name"`
	Type      *Type  `json:"definition"`
	State     string `json:"state"`
	Error     string `json:"error"`
	CreatedAt int64  `json:"created_at"`
	DecidedAt int64  `json:"decided_at"`
	// Change: the name is an existing user type.
	Change bool `json:"change"`
}

const proposalCols = `id, session_id, name, json, state, error, change, created_at, decided_at`

func scanProposal(sc interface{ Scan(...any) error }) (*Proposal, error) {
	var p Proposal
	var js string
	if err := sc.Scan(&p.ID, &p.SessionID, &p.Name, &js, &p.State, &p.Error, &p.Change, &p.CreatedAt, &p.DecidedAt); err != nil {
		return nil, err
	}
	p.Type = &Type{}
	_ = json.Unmarshal([]byte(js), p.Type)
	return &p, nil
}

// Propose validates and stores a proposal; a proposal of the same name in the same
// session that is still waiting is rejected and returned in replaced.
func (s *Store) Propose(user, sessionID, id string, t *Type) (p *Proposal, replaced []*Proposal, err error) {
	exists, err := s.CheckUserType(user, t)
	if err != nil {
		return nil, nil, err
	}
	js, err := json.Marshal(t)
	if err != nil {
		return nil, nil, err
	}
	now := s.now().UnixMilli()
	rows, err := s.DB.Query(`SELECT `+proposalCols+` FROM record_type_proposals WHERE user_id=? AND session_id=? AND name=? AND state=?`,
		user, sessionID, t.Name, ProposalProposed)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		if o, err := scanProposal(rows); err == nil {
			replaced = append(replaced, o)
		}
	}
	rows.Close()
	for _, o := range replaced {
		if _, err := s.DB.Exec(`UPDATE record_type_proposals SET state=?, error=?, decided_at=? WHERE id=? AND state=?`,
			ProposalRejected, "replaced by a newer proposal", now, o.ID, ProposalProposed); err != nil {
			return nil, nil, err
		}
		o.State, o.Error, o.DecidedAt = ProposalRejected, "replaced by a newer proposal", now
	}
	p = &Proposal{ID: id, SessionID: sessionID, Name: t.Name, Type: t, State: ProposalProposed, CreatedAt: now, Change: exists}
	if _, err := s.DB.Exec(`INSERT INTO record_type_proposals(user_id, `+proposalCols+`) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		user, p.ID, p.SessionID, p.Name, string(js), p.State, "", exists, now, 0); err != nil {
		return nil, nil, err
	}
	return p, replaced, nil
}

// Proposal is one of the user's proposals.
func (s *Store) Proposal(user, id string) (*Proposal, error) {
	p, err := scanProposal(s.DB.QueryRow(`SELECT `+proposalCols+` FROM record_type_proposals WHERE id=? AND user_id=?`, id, user))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return p, err
}

// Proposals are the user's proposals in a state ("" = every state), newest first.
func (s *Store) Proposals(user, state string) ([]*Proposal, error) {
	q := `SELECT ` + proposalCols + ` FROM record_type_proposals WHERE user_id=?`
	args := []any{user}
	if state != "" {
		q += ` AND state=?`
		args = append(args, state)
	}
	rows, err := s.DB.Query(q+` ORDER BY created_at DESC, rowid DESC LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	var out []*Proposal
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ErrDecided: the proposal is no longer waiting.
var ErrDecided = Error("this proposal was already decided")

// DecideProposal approves (the type is saved) or rejects a waiting proposal. An
// approval whose definition no longer validates turns the proposal into a rejection
// carrying the reason, and returns that reason as the error.
func (s *Store) DecideProposal(user, id string, approve bool) (*Proposal, error) {
	p, err := s.Proposal(user, id)
	if err != nil {
		return nil, err
	}
	if p.State != ProposalProposed {
		return p, ErrDecided
	}
	now := s.now().UnixMilli()
	state, msg := ProposalRejected, ""
	var verr error
	if approve {
		exists, err := s.CheckUserType(user, p.Type)
		p.Change = exists
		if err != nil {
			verr, msg = err, err.Error()
		} else {
			state = ProposalApproved
		}
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE record_type_proposals SET state=?, error=?, change=?, decided_at=? WHERE id=? AND user_id=? AND state=?`,
		state, msg, p.Change, now, id, user, ProposalProposed)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return p, ErrDecided
	}
	if state == ProposalApproved {
		if err := s.putType(tx, user, p.Type); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	p.State, p.Error, p.DecidedAt = state, msg, now
	return p, verr
}

// --- records

// Record is one stored record.
type Record struct {
	ID              int64
	Type            string
	TS              int64 // Unix milliseconds
	TZ              string
	Date            string // local_date
	Data            json.RawMessage
	SourceKind      string
	SourceSessionID string
	SourceRef       string
	Project         string // a project page id, "" when none
	CreatedAt       int64
	UpdatedAt       int64
	DeletedAt       int64
	Rev             int
	EditorKind      string // of the latest revision
}

// Time is the event time in the record's zone.
func (r *Record) Time() time.Time {
	t := time.UnixMilli(r.TS)
	if loc, err := LoadZone(r.TZ); err == nil {
		return t.In(loc)
	}
	return t.UTC()
}

const recordCols = `r.id, r.type, r.ts, r.tz, r.local_date, r.data, r.source_kind, r.source_session_id, r.source_ref, r.project,
  r.created_at, r.updated_at, r.deleted_at,
  COALESCE((SELECT MAX(rev) FROM record_revisions WHERE record_id=r.id), 0),
  COALESCE((SELECT editor_kind FROM record_revisions WHERE record_id=r.id ORDER BY rev DESC LIMIT 1), '')`

func scanRecord(sc interface{ Scan(...any) error }) (*Record, error) {
	var r Record
	var data string
	if err := sc.Scan(&r.ID, &r.Type, &r.TS, &r.TZ, &r.Date, &data, &r.SourceKind, &r.SourceSessionID, &r.SourceRef,
		&r.Project, &r.CreatedAt, &r.UpdatedAt, &r.DeletedAt, &r.Rev, &r.EditorKind); err != nil {
		return nil, err
	}
	r.Data = json.RawMessage(data)
	return &r, nil
}

// NewRecord is the input of Add.
type NewRecord struct {
	Type            string
	Data            json.RawMessage
	When            When
	SourceKind      string
	SourceSessionID string
	SourceRef       string
	Project         string
}

// Add validates and stores a record and its first revision. defTZ is the user's zone.
func (s *Store) Add(user, defTZ string, in NewRecord, ed Editor) (*Record, error) {
	t, err := s.Type(user, in.Type)
	if err != nil {
		return nil, err
	}
	if t.Name != in.Type { // an alias: its kind is the default
		if in.Data, err = withDefault(in.Data, aliases[in.Type].Field, aliases[in.Type].Value); err != nil {
			return nil, err
		}
	}
	data, err := t.ValidateData(in.Data)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(sourceKinds, in.SourceKind) {
		return nil, errorf("source_kind: one of %s", strings.Join(sourceKinds, ", "))
	}
	if utf8.RuneCountInString(in.SourceRef) > 500 {
		return nil, Error("source_ref: at most 500 characters")
	}
	if err := s.checkProject(user, in.Project); err != nil {
		return nil, err
	}
	if t.ProjectScoped && !t.ProjectOptional && in.Project == "" {
		return nil, errorf("a %s record belongs to a project: give project (a project page id)", t.Name)
	}
	now := s.now()
	ts, tz, err := resolveNew(in.When, defTZ, now)
	if err != nil {
		return nil, err
	}
	loc, _ := LoadZone(tz)
	date := LocalDate(ts, loc)
	tx, err := s.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO records(user_id, type, ts, tz, local_date, data, text, source_kind, source_session_id,
		source_ref, project, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, user, t.Name, ts.UnixMilli(), tz, date,
		string(data), searchText(data), in.SourceKind, in.SourceSessionID, in.SourceRef, in.Project, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	if err := addRevision(tx, id, 1, OpCreate, data, ts.UnixMilli(), tz, date, in.Project, ed, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.Get(user, id)
}

func addRevision(tx *sql.Tx, id int64, rev int, op string, data json.RawMessage, ts int64, tz, date, project string, ed Editor, at time.Time) error {
	_, err := tx.Exec(`INSERT INTO record_revisions(record_id, rev, op, data, ts, tz, local_date, project, editor_kind, editor_session_id, at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, rev, op, string(data), ts, tz, date, project, ed.Kind, ed.SessionID, at.UnixMilli())
	return err
}

// Get is one of the user's records, deleted or not.
func (s *Store) Get(user string, id int64) (*Record, error) {
	r, err := scanRecord(s.DB.QueryRow(`SELECT `+recordCols+` FROM records r WHERE r.id=? AND r.user_id=?`, id, user))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFoundf("no record %d", id)
	}
	return r, err
}

// Patch is the input of Update: Data is partial (keys replace, null removes).
// Project, when set, moves the record ("" removes it from its project).
type Patch struct {
	Data    json.RawMessage
	When    When
	Project *string
}

// Update changes a live record and writes a revision.
func (s *Store) Update(user string, id int64, p Patch, ed Editor) (*Record, error) {
	r, err := s.Get(user, id)
	if err != nil {
		return nil, err
	}
	if r.DeletedAt != 0 {
		return nil, errorf("record %d is deleted", id)
	}
	t, err := s.Type(user, r.Type)
	if err != nil {
		return nil, err
	}
	data := r.Data
	if len(p.Data) > 0 {
		merged, err := MergeData(r.Data, p.Data)
		if err != nil {
			return nil, err
		}
		if data, err = t.ValidateData(merged); err != nil {
			return nil, err
		}
	}
	ts, tz, err := resolvePatch(p.When, time.UnixMilli(r.TS), r.TZ)
	if err != nil {
		return nil, err
	}
	project := r.Project
	if p.Project != nil && *p.Project != r.Project {
		if err := s.checkProject(user, *p.Project); err != nil {
			return nil, err
		}
		if t.ProjectScoped && !t.ProjectOptional && *p.Project == "" {
			return nil, errorf("a %s record belongs to a project: it cannot be removed from it", t.Name)
		}
		project = *p.Project
	}
	loc, _ := LoadZone(tz)
	date := LocalDate(ts, loc)
	now := s.now()
	tx, err := s.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE records SET ts=?, tz=?, local_date=?, data=?, text=?, project=?, updated_at=? WHERE id=? AND user_id=?`,
		ts.UnixMilli(), tz, date, string(data), searchText(data), project, now.UnixMilli(), id, user); err != nil {
		return nil, err
	}
	if err := addRevision(tx, id, r.Rev+1, OpUpdate, data, ts.UnixMilli(), tz, date, project, ed, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.Get(user, id)
}

// Delete marks a live record deleted; Restore undoes it. Both write a revision.
func (s *Store) Delete(user string, id int64, ed Editor) (*Record, error) {
	return s.setDeleted(user, id, true, ed)
}

func (s *Store) Restore(user string, id int64, ed Editor) (*Record, error) {
	return s.setDeleted(user, id, false, ed)
}

func (s *Store) setDeleted(user string, id int64, del bool, ed Editor) (*Record, error) {
	r, err := s.Get(user, id)
	if err != nil {
		return nil, err
	}
	if del == (r.DeletedAt != 0) {
		if del {
			return nil, errorf("record %d is already deleted", id)
		}
		return nil, errorf("record %d is not deleted", id)
	}
	now := s.now()
	at, op := now.UnixMilli(), OpDelete
	if !del {
		at, op = 0, OpRestore
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE records SET deleted_at=?, updated_at=? WHERE id=? AND user_id=?`, at, now.UnixMilli(), id, user); err != nil {
		return nil, err
	}
	if err := addRevision(tx, id, r.Rev+1, op, r.Data, r.TS, r.TZ, r.Date, r.Project, ed, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.Get(user, id)
}

// Revision is one entry of a record's history.
type Revision struct {
	Rev             int
	Op              string
	Data            json.RawMessage
	TS              int64
	TZ              string
	Date            string
	EditorKind      string
	EditorSessionID string
	At              int64
}

// Revisions are a record's history, oldest first.
func (s *Store) Revisions(user string, id int64) ([]Revision, error) {
	if _, err := s.Get(user, id); err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(`SELECT v.rev, v.op, v.data, v.ts, v.tz, v.local_date, v.editor_kind, v.editor_session_id, v.at
		FROM record_revisions v JOIN records r ON r.id=v.record_id WHERE v.record_id=? AND r.user_id=? ORDER BY v.rev`, id, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Revision
	for rows.Next() {
		var v Revision
		var data string
		if err := rows.Scan(&v.Rev, &v.Op, &data, &v.TS, &v.TZ, &v.Date, &v.EditorKind, &v.EditorSessionID, &v.At); err != nil {
			return nil, err
		}
		v.Data = json.RawMessage(data)
		out = append(out, v)
	}
	return out, rows.Err()
}

// Query selects records.
type Query struct {
	Types    []string
	From, To string // local dates, inclusive
	Q        string
	Limit    int
	Offset   int
	Asc      bool
	Deleted  bool // include deleted records
	// FromTS (inclusive) and ToTS (exclusive) bound the event time in Unix ms; 0 = open.
	FromTS, ToTS int64
	SourceKinds  []string
	// SourceSessionID, when set, keeps the records of that session.
	SourceSessionID string
	// Project, when set, keeps the records of that project page; NoProject keeps
	// the records without one.
	Project   string
	NoProject bool
	// ownTypes are alias names the user has a type of their own for (set by Find).
	ownTypes map[string]bool
}

func (q *Query) where(user string) (string, []any, error) {
	parts := []string{"r.user_id=?"}
	args := []any{user}
	if !q.Deleted {
		parts = append(parts, "r.deleted_at=0")
	}
	if len(q.Types) > 0 {
		var plain, alt []string
		for _, t := range q.Types {
			if a := aliases[t]; a != nil && !q.ownTypes[t] {
				// the alias's records, and any older ones still stored under its name
				alt = append(alt, "(r.type=? AND json_extract(r.data, '$."+a.Field+"')=?) OR r.type=?")
				args = append(args, a.Type, a.Value, t)
				continue
			}
			plain = append(plain, t)
		}
		if len(plain) > 0 {
			alt = append(alt, "r.type IN ("+strings.TrimSuffix(strings.Repeat("?,", len(plain)), ",")+")")
			for _, t := range plain {
				args = append(args, t)
			}
		}
		parts = append(parts, "("+strings.Join(alt, " OR ")+")")
	}
	for _, d := range []struct {
		v, op, name string
	}{{q.From, ">=", "from"}, {q.To, "<=", "to"}} {
		if d.v == "" {
			continue
		}
		if !validDate(d.v) {
			return "", nil, errorf("%s %q: YYYY-MM-DD", d.name, d.v)
		}
		parts = append(parts, "r.local_date"+d.op+"?")
		args = append(args, d.v)
	}
	if q.FromTS != 0 {
		parts = append(parts, "r.ts>=?")
		args = append(args, q.FromTS)
	}
	if q.ToTS != 0 {
		parts = append(parts, "r.ts<?")
		args = append(args, q.ToTS)
	}
	if len(q.SourceKinds) > 0 {
		parts = append(parts, "r.source_kind IN ("+strings.TrimSuffix(strings.Repeat("?,", len(q.SourceKinds)), ",")+")")
		for _, k := range q.SourceKinds {
			args = append(args, k)
		}
	}
	if q.SourceSessionID != "" {
		parts = append(parts, "r.source_session_id=?")
		args = append(args, q.SourceSessionID)
	}
	if q.Project != "" {
		parts = append(parts, "r.project=?")
		args = append(args, q.Project)
	}
	if q.NoProject {
		parts = append(parts, "r.project=''")
	}
	if q.Q != "" {
		c, a := matchClause(q.Q)
		parts = append(parts, c)
		args = append(args, a...)
	}
	return strings.Join(parts, " AND "), args, nil
}

// matchClause turns search words into SQL: words of three or more characters go
// through the trigram index as quoted phrases, shorter ones fall back to LIKE.
func matchClause(q string) (string, []any) {
	var fts, parts []string
	var args []any
	for _, w := range strings.Fields(q) {
		if len(w) > 200 {
			w = w[:200]
		}
		if utf8.RuneCountInString(w) >= 3 {
			fts = append(fts, `"`+strings.ReplaceAll(w, `"`, `""`)+`"`)
			continue
		}
		parts = append(parts, `r.text LIKE ? ESCAPE '\'`)
		args = append(args, "%"+strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(w)+"%")
	}
	if len(fts) > 0 {
		parts = append([]string{"r.id IN (SELECT rowid FROM records_fts WHERE records_fts MATCH ?)"}, parts...)
		args = append([]any{strings.Join(fts, " ")}, args...)
	}
	if len(parts) == 0 {
		return "1", nil
	}
	return strings.Join(parts, " AND "), args
}

// Find returns matching records, newest first unless Asc, and whether there are more.
func (s *Store) Find(user string, q Query) ([]*Record, bool, error) {
	q.ownTypes = s.ownAliases(user, q.Types)
	w, args, err := q.where(user)
	if err != nil {
		return nil, false, err
	}
	if q.Limit <= 0 {
		q.Limit = 100
	}
	order := "DESC"
	if q.Asc {
		order = "ASC"
	}
	args = append(args, q.Limit+1, max(q.Offset, 0))
	rows, err := s.DB.Query(`SELECT `+recordCols+` FROM records r WHERE `+w+` ORDER BY r.ts `+order+`, r.id `+order+` LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []*Record
	for rows.Next() {
		r, err := scanRecord(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(out) > q.Limit
	if more {
		out = out[:q.Limit]
	}
	return out, more, nil
}

// StringBySession maps the source session of each of the user's live records of a type
// to one string field of its data ("" left out); the newest record of a session wins.
func (s *Store) StringBySession(user, typ, field string) (map[string]string, error) {
	rows, err := s.DB.Query(`SELECT source_session_id, CAST(json_extract(data, '$.'||?) AS TEXT) FROM records
		WHERE user_id=? AND type=? AND deleted_at=0 AND source_session_id != '' AND COALESCE(json_extract(data, '$.'||?), '') != ''
		ORDER BY ts, id`, field, user, typ, field)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var sid, v string
		if err := rows.Scan(&sid, &v); err != nil {
			return nil, err
		}
		out[sid] = v
	}
	return out, rows.Err()
}

// IntBySession maps the source session of each of the user's live records of a type to
// one integer field of its data; the newest record of a session wins.
func (s *Store) IntBySession(user, typ, field string) (map[string]int64, error) {
	rows, err := s.DB.Query(`SELECT source_session_id, COALESCE(json_extract(data, '$.'||?), 0) FROM records
		WHERE user_id=? AND type=? AND deleted_at=0 AND source_session_id != '' ORDER BY ts, id`, field, user, typ)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var sid string
		var v float64
		if err := rows.Scan(&sid, &v); err != nil {
			return nil, err
		}
		out[sid] = int64(v)
	}
	return out, rows.Err()
}

// Day is the user's live records of a local date by time, with the nearest dates
// before and after that have live records ("" when none). Records of span types that
// began earlier and end after the date's midnight are included (their Date is earlier).
func (s *Store) Day(user, date string) (recs []*Record, prev, next string, err error) {
	if !validDate(date) {
		return nil, "", "", errorf("date %q: YYYY-MM-DD", date)
	}
	recs, _, err = s.Find(user, Query{From: date, To: date, Asc: true, Limit: 5000})
	if err != nil {
		return nil, "", "", err
	}
	if cont, err := s.continuing(user, date); err != nil {
		return nil, "", "", err
	} else if len(cont) > 0 {
		recs = append(cont, recs...)
		slices.SortStableFunc(recs, func(a, b *Record) int { return cmp.Compare(a.TS, b.TS) })
	}
	prev, next, err = s.Neighbours(user, date, nil)
	return recs, prev, next, err
}

// Neighbours are the nearest local dates before and after date with live records of
// types (nil: any), counting every date a span record runs into as Day does.
func (s *Store) Neighbours(user, date string, types []string) (prev, next string, err error) {
	d, err := time.Parse("2006-01-02", date)
	if err != nil {
		return "", "", errorf("date %q: YYYY-MM-DD", date)
	}
	filter, args := "", []any{user, date}
	if types != nil {
		if len(types) == 0 {
			return "", "", nil
		}
		filter = " AND type IN (?" + strings.Repeat(",?", len(types)-1) + ")"
		for _, t := range types {
			args = append(args, t)
		}
	}
	var p, n sql.NullString
	if err := s.DB.QueryRow(`SELECT MAX(local_date) FROM records WHERE user_id=? AND deleted_at=0 AND local_date<?`+filter, args...).Scan(&p); err != nil {
		return "", "", err
	}
	if err := s.DB.QueryRow(`SELECT MIN(local_date) FROM records WHERE user_id=? AND deleted_at=0 AND local_date>?`+filter, args...).Scan(&n); err != nil {
		return "", "", err
	}
	prev, next = p.String, n.String
	spans, err := s.SpanTypes(user)
	if err != nil {
		return "", "", err
	}
	if types != nil {
		spans = slices.DeleteFunc(spans, func(t string) bool { return !slices.Contains(types, t) })
	}
	if len(spans) == 0 {
		return prev, next, nil
	}
	day := func(off int) string { return d.AddDate(0, 0, off).Format("2006-01-02") }
	cand, _, err := s.Find(user, Query{Types: spans, From: day(-SpanLookback - 1), To: date, Limit: 5000})
	if err != nil {
		return "", "", err
	}
	for _, r := range cand {
		first, _ := time.Parse("2006-01-02", r.Date)
		last := min(r.LastDate(), first.AddDate(0, 0, SpanLookback).Format("2006-01-02"))
		if r.Date < date {
			prev = max(prev, min(last, day(-1)))
		}
		if last > date && (next == "" || day(1) < next) {
			next = day(1)
		}
	}
	return prev, next, nil
}

// LastDate is the local date (in the record's zone) its span ends on; an end exactly at
// midnight belongs to the day before. Without an end it is the record's date.
func (r *Record) LastDate() string {
	end := r.End()
	if end <= r.TS {
		return r.Date
	}
	loc, err := LoadZone(r.TZ)
	if err != nil {
		loc = time.UTC
	}
	return max(r.Date, time.UnixMilli(end-1).In(loc).Format("2006-01-02"))
}

// SpanLookback is how far back Day looks for a record that runs into the date.
const SpanLookback = 31

// SpanTypes are the user's types with a top-level text field "end": the record runs
// from its time to that RFC 3339 time (stay, trip).
func (s *Store) SpanTypes(user string) ([]string, error) {
	ts, err := s.Types(user)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, t := range ts {
		if IsSpanType(t) {
			out = append(out, t.Name)
		}
	}
	return out, nil
}

// IsSpanType: the type has a top-level text field "end".
func IsSpanType(t *Type) bool {
	for _, f := range t.Fields {
		if f.Key == "end" && f.Type == TText {
			return true
		}
	}
	return false
}

// End is the RFC 3339 "end" of a record's data in Unix ms; 0 when absent or invalid.
func (r *Record) End() int64 {
	var d struct {
		End string `json:"end"`
	}
	if json.Unmarshal(r.Data, &d) != nil {
		return 0
	}
	t, err := time.Parse(time.RFC3339, d.End)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}

// continuing are the live records of span types from the SpanLookback days before date
// whose end lies after the date's midnight in the record's own zone, by time.
func (s *Store) continuing(user, date string) ([]*Record, error) {
	types, err := s.SpanTypes(user)
	if err != nil || len(types) == 0 {
		return nil, err
	}
	d, _ := time.Parse("2006-01-02", date)
	from := d.AddDate(0, 0, -SpanLookback).Format("2006-01-02")
	to := d.AddDate(0, 0, -1).Format("2006-01-02")
	cand, _, err := s.Find(user, Query{Types: types, From: from, To: to, Asc: true, Limit: 5000})
	if err != nil {
		return nil, err
	}
	var out []*Record
	for _, r := range cand {
		loc, err := LoadZone(r.TZ)
		if err != nil {
			loc = time.UTC
		}
		midnight := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc).UnixMilli()
		if r.End() > midnight {
			out = append(out, r)
		}
	}
	return out, nil
}

func (r *Record) String() string { return fmt.Sprintf("record %d (%s %s)", r.ID, r.Type, r.Date) }
