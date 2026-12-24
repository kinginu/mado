package browser

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/idna"

	"github.com/kinginu/mado/internal/proto"
)

// Schema is the browser part of the hub database (DESIGN §36.14). Times are Unix ms.
// A browser session is one attachment of the owner's instance to a chat session; at
// most one per owner is live (ended_at = 0).
const Schema = `
CREATE TABLE IF NOT EXISTS browser_sessions(id TEXT PRIMARY KEY, owner_sub TEXT NOT NULL, session_id TEXT NOT NULL,
  machine_id TEXT NOT NULL, state TEXT NOT NULL, control TEXT NOT NULL DEFAULT 'agent', busy TEXT NOT NULL DEFAULT '',
  host TEXT NOT NULL DEFAULT '', title TEXT NOT NULL DEFAULT '', actions INTEGER NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT '', started_at INTEGER NOT NULL, ended_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS browser_sessions_session ON browser_sessions(session_id);
CREATE INDEX IF NOT EXISTS browser_sessions_owner ON browser_sessions(owner_sub, ended_at);
CREATE TABLE IF NOT EXISTS browser_actions(id INTEGER PRIMARY KEY, browser_session_id TEXT NOT NULL, session_id TEXT NOT NULL,
  owner_sub TEXT NOT NULL, at INTEGER NOT NULL, tool TEXT NOT NULL, target TEXT NOT NULL DEFAULT '',
  host TEXT NOT NULL DEFAULT '', control TEXT NOT NULL, actor TEXT NOT NULL DEFAULT 'agent', outcome TEXT NOT NULL,
  class TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL DEFAULT '', approval_id TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS browser_actions_session ON browser_actions(session_id, id);
CREATE TABLE IF NOT EXISTS browser_domains(owner_sub TEXT NOT NULL, list TEXT NOT NULL, pattern TEXT NOT NULL,
  created_at INTEGER NOT NULL, PRIMARY KEY(owner_sub, list, pattern)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS browser_settings(owner_sub TEXT PRIMARY KEY, json TEXT NOT NULL, updated_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS browser_downloads(id TEXT PRIMARY KEY, owner_sub TEXT NOT NULL, browser_session_id TEXT NOT NULL,
  session_id TEXT NOT NULL, name TEXT NOT NULL, mime TEXT NOT NULL DEFAULT '', size INTEGER NOT NULL DEFAULT 0,
  sha256 TEXT NOT NULL DEFAULT '', host TEXT NOT NULL DEFAULT '', state TEXT NOT NULL, file_id TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, attached_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS browser_downloads_owner ON browser_downloads(owner_sub, created_at);
CREATE TABLE IF NOT EXISTS browser_handoffs(id TEXT PRIMARY KEY, owner_sub TEXT NOT NULL, browser_session_id TEXT NOT NULL,
  session_id TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', state TEXT NOT NULL, note TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, closed_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS browser_handoffs_session ON browser_handoffs(browser_session_id);
CREATE TABLE IF NOT EXISTS browser_sites(owner_sub TEXT NOT NULL, session_id TEXT NOT NULL, site TEXT NOT NULL,
  source TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY(session_id, site)) WITHOUT ROWID;
`

// Migrate creates the browser tables in the hub database.
func Migrate(db *sql.DB) error {
	_, err := db.Exec(Schema)
	return err
}

// Error is a validation or lookup failure meant for the user as is.
type Error string

func (e Error) Error() string { return string(e) }

// ErrNotFound: no such row for this owner.
var ErrNotFound = Error("not found")

// Store is the browser view of the hub database; every method is scoped to an owner.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// NewStore wraps the hub database (Migrate must have run).
func NewStore(db *sql.DB) *Store { return &Store{db: db, now: time.Now} }

func (s *Store) ms() int64 { return s.now().UnixMilli() }

// --- sessions

// Session is a browser_sessions row.
type Session struct {
	ID        string `json:"id"`
	OwnerSub  string `json:"-"`
	SessionID string `json:"session_id"`
	MachineID string `json:"machine_id"`
	State     string `json:"state"`   // proto.BrowserStarting, …Running, …Stopped, …Error
	Control   string `json:"control"` // proto.ControlAgent, …Human, …Paused
	Busy      string `json:"busy"`    // "credential" while a fill runs: effective control paused
	Host      string `json:"host"`
	Title     string `json:"title"`
	Actions   int    `json:"actions"`
	LastError string `json:"last_error"`
	StartedAt int64  `json:"started_at"`
	EndedAt   int64  `json:"ended_at"`
}

// Effective is the control state that applies now: paused while busy.
func (b Session) Effective() string {
	if b.Busy != "" {
		return proto.ControlPaused
	}
	return b.Control
}

const sessCols = `id, owner_sub, session_id, machine_id, state, control, busy, host, title, actions, last_error, started_at, ended_at`

func scanSession(sc interface{ Scan(...any) error }) (Session, error) {
	var b Session
	err := sc.Scan(&b.ID, &b.OwnerSub, &b.SessionID, &b.MachineID, &b.State, &b.Control, &b.Busy, &b.Host, &b.Title,
		&b.Actions, &b.LastError, &b.StartedAt, &b.EndedAt)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return b, err
}

// CreateSession stores a new live browser session and ends the owner's other live
// one (one instance per user); it returns the ids it ended.
func (s *Store) CreateSession(b Session) (ended []string, err error) {
	if b.ID == "" || b.OwnerSub == "" || b.SessionID == "" {
		return nil, Error("browser session: id, owner and session are required")
	}
	if b.State == "" {
		b.State = proto.BrowserStarting
	}
	if b.Control == "" {
		b.Control = proto.ControlAgent
	}
	if !proto.ValidControl(b.Control) {
		return nil, Error("browser session: bad control state")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id FROM browser_sessions WHERE owner_sub=? AND ended_at=0`, b.OwnerSub)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ended = append(ended, id)
		}
	}
	rows.Close()
	now := s.ms()
	if _, err := tx.Exec(`UPDATE browser_sessions SET ended_at=?, state=? WHERE owner_sub=? AND ended_at=0`,
		now, proto.BrowserStopped, b.OwnerSub); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`INSERT INTO browser_sessions(id, owner_sub, session_id, machine_id, state, control, started_at)
		VALUES(?,?,?,?,?,?,?)`, b.ID, b.OwnerSub, b.SessionID, b.MachineID, b.State, b.Control, now); err != nil {
		return nil, err
	}
	return ended, tx.Commit()
}

// Session is one of the owner's browser sessions.
func (s *Store) Session(owner, id string) (Session, error) {
	return scanSession(s.db.QueryRow(`SELECT `+sessCols+` FROM browser_sessions WHERE id=? AND owner_sub=?`, id, owner))
}

// LiveFor is the live browser session of a chat session, ErrNotFound without one.
func (s *Store) LiveFor(owner, sessionID string) (Session, error) {
	return scanSession(s.db.QueryRow(`SELECT `+sessCols+` FROM browser_sessions WHERE owner_sub=? AND session_id=? AND ended_at=0`,
		owner, sessionID))
}

// LiveOf is the owner's live browser session, ErrNotFound without one.
func (s *Store) LiveOf(owner string) (Session, error) {
	return scanSession(s.db.QueryRow(`SELECT `+sessCols+` FROM browser_sessions WHERE owner_sub=? AND ended_at=0`, owner))
}

// LiveMachine is the machine of a live browser session of any owner: the hub routes
// a worker's media by it and drops media from another machine.
func (s *Store) LiveMachine(id string) (string, error) {
	var m string
	err := s.db.QueryRow(`SELECT machine_id FROM browser_sessions WHERE id=? AND ended_at=0`, id).Scan(&m)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return m, err
}

// SessionsOf lists a chat session's browser sessions, newest first.
func (s *Store) SessionsOf(owner, sessionID string) ([]Session, error) {
	rows, err := s.db.Query(`SELECT `+sessCols+` FROM browser_sessions WHERE owner_sub=? AND session_id=? ORDER BY started_at DESC, id`,
		owner, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		b, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) update(owner, id, set string, args ...any) error {
	args = append(args, id, owner)
	r, err := s.db.Exec(`UPDATE browser_sessions SET `+set+` WHERE id=? AND owner_sub=?`, args...)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetState records the instance state (and its error, "" to clear it).
func (s *Store) SetState(owner, id, state, lastError string) error {
	return s.update(owner, id, `state=?, last_error=?`, state, capRunes(lastError, 500))
}

// SetControl records the control state the hub decided.
func (s *Store) SetControl(owner, id, control string) error {
	if !proto.ValidControl(control) {
		return Error("bad control state")
	}
	return s.update(owner, id, `control=?`, control)
}

// SetBusy records the worker's busy flag ("credential" or "").
func (s *Store) SetBusy(owner, id, busy string) error {
	return s.update(owner, id, `busy=?`, capRunes(busy, 40))
}

// SetPage records the active tab's host and title.
func (s *Store) SetPage(owner, id, host, title string) error {
	return s.update(owner, id, `host=?, title=?`, capRunes(host, 253), capRunes(title, 200))
}

// CountAction adds one to the session's actions and returns the new count.
func (s *Store) CountAction(owner, id string) (int, error) {
	if err := s.update(owner, id, `actions=actions+1`); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRow(`SELECT actions FROM browser_sessions WHERE id=?`, id).Scan(&n)
	return n, err
}

// End marks a browser session ended (state stopped or error).
func (s *Store) End(owner, id, state string) error {
	return s.update(owner, id, `ended_at=?, state=?`, s.ms(), state)
}

// --- the action log

// ActionLog is one audited action (DESIGN §36.8 rule 6). Target is a summary (role
// and accessible name, or the host for open), never typed text or a field's value.
type ActionLog struct {
	ID               int64  `json:"id"`
	BrowserSessionID string `json:"browser_session_id"`
	SessionID        string `json:"session_id"`
	OwnerSub         string `json:"-"`
	At               int64  `json:"at"`
	Tool             string `json:"tool"`
	Target           string `json:"target"`
	Host             string `json:"host"`
	Control          string `json:"control"`
	Actor            string `json:"actor"`   // agent, human (a takeover's summary), broker
	Outcome          string `json:"outcome"` // a proto.Browser* code, or "pending", "approved", "rejected"
	Class            string `json:"class"`
	Reason           string `json:"reason"`
	ApprovalID       string `json:"approval_id"`
}

// LogAction appends one entry and returns its id.
func (s *Store) LogAction(a ActionLog) (int64, error) {
	if a.At == 0 {
		a.At = s.ms()
	}
	if a.Actor == "" {
		a.Actor = "agent"
	}
	r, err := s.db.Exec(`INSERT INTO browser_actions(browser_session_id, session_id, owner_sub, at, tool, target, host, control,
		actor, outcome, class, reason, approval_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.BrowserSessionID, a.SessionID, a.OwnerSub, a.At, capRunes(a.Tool, 64), capRunes(a.Target, 300), capRunes(a.Host, 253),
		a.Control, a.Actor, capRunes(a.Outcome, 40), a.Class, capRunes(a.Reason, 80), a.ApprovalID)
	if err != nil {
		return 0, err
	}
	id, err := r.LastInsertId()
	if err == nil && id%64 == 0 { // now and then: keep the log within its caps
		s.PruneActions(a.OwnerSub, a.BrowserSessionID)
	}
	return id, err
}

// The action log's caps: rows per browser session and per owner; the oldest go first.
const (
	MaxActionsPerBrowserSession = 5000
	MaxActionsPerOwner          = 50000
)

// PruneActions drops the oldest rows over the caps; it returns how many it dropped.
func (s *Store) PruneActions(owner, browserSessionID string) int64 {
	var n int64
	for _, q := range []struct {
		where string
		arg   string
		max   int
	}{{"browser_session_id=?", browserSessionID, MaxActionsPerBrowserSession}, {"owner_sub=?", owner, MaxActionsPerOwner}} {
		r, err := s.db.Exec(`DELETE FROM browser_actions WHERE `+q.where+` AND id <= (SELECT id FROM browser_actions WHERE `+q.where+
			` ORDER BY id DESC LIMIT 1 OFFSET ?)`, q.arg, q.arg, q.max)
		if err == nil {
			k, _ := r.RowsAffected()
			n += k
		}
	}
	return n
}

// ActionCount is the number of log rows a chat session keeps.
func (s *Store) ActionCount(owner, sessionID string) int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM browser_actions WHERE owner_sub=? AND session_id=?`, owner, sessionID).Scan(&n)
	return n
}

// Actions lists a chat session's log, newest first, before id (0 = from the newest).
func (s *Store) Actions(owner, sessionID string, before int64, limit int) ([]ActionLog, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if before <= 0 {
		before = 1 << 62
	}
	rows, err := s.db.Query(`SELECT id, browser_session_id, session_id, owner_sub, at, tool, target, host, control, actor, outcome,
		class, reason, approval_id FROM browser_actions WHERE owner_sub=? AND session_id=? AND id<? ORDER BY id DESC LIMIT ?`,
		owner, sessionID, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ActionLog
	for rows.Next() {
		var a ActionLog
		if err := rows.Scan(&a.ID, &a.BrowserSessionID, &a.SessionID, &a.OwnerSub, &a.At, &a.Tool, &a.Target, &a.Host,
			&a.Control, &a.Actor, &a.Outcome, &a.Class, &a.Reason, &a.ApprovalID); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// --- domain lists and settings

// Domain lists.
const (
	ListAllow = "allow"
	ListDeny  = "deny"
)

// MaxDomains is the cap per list and owner.
const MaxDomains = 500

// NormalizePattern checks a domain pattern: a host name ("example.com", also its
// subdomains) or "*.example.com" (subdomains only), IDNA to ASCII, lower case.
func NormalizePattern(p string) (string, error) {
	p = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(p), "."))
	wild := strings.HasPrefix(p, "*.")
	p = strings.TrimPrefix(p, "*.")
	a, err := idna.Lookup.ToASCII(p)
	if err != nil || a == "" || len(a) > proto.MaxBrowserPattern || !strings.Contains(a, ".") {
		return "", Error("not a domain: " + capRunes(p, 80))
	}
	for _, l := range strings.Split(a, ".") {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return "", Error("not a domain: " + capRunes(p, 80))
		}
		for _, r := range l {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return "", Error("not a domain: " + capRunes(p, 80))
			}
		}
	}
	if wild {
		a = "*." + a
	}
	return a, nil
}

// AddDomain adds a pattern to the owner's allow or deny list (idempotent).
func (s *Store) AddDomain(owner, list, pattern string) (string, error) {
	if list != ListAllow && list != ListDeny {
		return "", Error("list must be allow or deny")
	}
	p, err := NormalizePattern(pattern)
	if err != nil {
		return "", err
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM browser_domains WHERE owner_sub=? AND list=?`, owner, list).Scan(&n)
	if n >= MaxDomains {
		return "", Error("at most 500 domains per list")
	}
	_, err = s.db.Exec(`INSERT OR IGNORE INTO browser_domains(owner_sub, list, pattern, created_at) VALUES(?,?,?,?)`,
		owner, list, p, s.ms())
	return p, err
}

// RemoveDomain removes a pattern; ErrNotFound when absent.
func (s *Store) RemoveDomain(owner, list, pattern string) error {
	p, err := NormalizePattern(pattern)
	if err != nil {
		return ErrNotFound
	}
	r, err := s.db.Exec(`DELETE FROM browser_domains WHERE owner_sub=? AND list=? AND pattern=?`, owner, list, p)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Domains returns the owner's allow and deny lists, sorted.
func (s *Store) Domains(owner string) (allow, deny []string, err error) {
	rows, err := s.db.Query(`SELECT list, pattern FROM browser_domains WHERE owner_sub=? ORDER BY pattern`, owner)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var l, p string
		if err := rows.Scan(&l, &p); err != nil {
			return nil, nil, err
		}
		if l == ListAllow {
			allow = append(allow, p)
		} else {
			deny = append(deny, p)
		}
	}
	return allow, deny, rows.Err()
}

// Settings are the owner's browser preferences (DESIGN §36.13).
type Settings struct {
	// NewChatsOn preselects the browser switch in the new-chat form.
	NewChatsOn bool `json:"new_chats_on"`
	// Quality is the live view's JPEG quality (0 = the hub default).
	Quality int `json:"quality,omitempty"`
	// TrustedSites the model may open in every chat without asking (DESIGN §36.26);
	// none by default.
	TrustedSites []string `json:"trusted_sites,omitempty"`
	// AnySite turns the navigation rule off: the model opens any allowed site.
	AnySite bool `json:"any_site,omitempty"`
}

// Sources of a chat's sanctioned sites (DESIGN §36.26).
const (
	SiteFromMessage  = "message"  // named in the owner's own message
	SiteFromNote     = "note"     // named in the owner's hand-back note
	SiteFromTakeover = "takeover" // the person navigated there while in control
	SiteFromApproval = "approval" // the owner allowed it on a card
)

// SiteRow is one sanctioned site of a chat.
type SiteRow struct {
	Site   string `json:"site"`
	Source string `json:"source"`
	At     int64  `json:"at"`
}

// AddSites records sites sanctioned for a chat; it returns how many were new.
func (s *Store) AddSites(owner, sessionID, source string, sites []string) (int, error) {
	n := 0
	for _, site := range sites {
		if site == "" || len(site) > 253 {
			continue
		}
		r, err := s.db.Exec(`INSERT OR IGNORE INTO browser_sites(owner_sub, session_id, site, source, at) VALUES(?,?,?,?,?)`,
			owner, sessionID, site, source, s.ms())
		if err != nil {
			return n, err
		}
		if k, _ := r.RowsAffected(); k > 0 {
			n++
		}
	}
	return n, nil
}

// RemoveSite takes a site back from a chat's sanctioned set.
func (s *Store) RemoveSite(owner, sessionID, site string) error {
	_, err := s.db.Exec(`DELETE FROM browser_sites WHERE owner_sub=? AND session_id=? AND site=?`, owner, sessionID, site)
	return err
}

// Sites lists a chat's sanctioned sites, oldest first.
func (s *Store) Sites(owner, sessionID string) ([]SiteRow, error) {
	rows, err := s.db.Query(`SELECT site, source, at FROM browser_sites WHERE owner_sub=? AND session_id=? ORDER BY at, site`, owner, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SiteRow
	for rows.Next() {
		var r SiteRow
		if err := rows.Scan(&r.Site, &r.Source, &r.At); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Settings returns the owner's settings (zero values without a row).
func (s *Store) Settings(owner string) (Settings, error) {
	var js string
	var st Settings
	err := s.db.QueryRow(`SELECT json FROM browser_settings WHERE owner_sub=?`, owner).Scan(&js)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	err = json.Unmarshal([]byte(js), &st)
	return st, err
}

// PutSettings stores the owner's settings.
func (s *Store) PutSettings(owner string, st Settings) error {
	if st.Quality < 0 || st.Quality > 100 {
		return Error("quality must be 0..100")
	}
	if len(st.TrustedSites) > 50 {
		return Error("at most 50 trusted sites")
	}
	var sites []string
	for _, p := range st.TrustedSites {
		site := Site(strings.TrimPrefix(strings.TrimSpace(p), "*."))
		if site == "" {
			return Error("not a site: " + capRunes(p, 80))
		}
		if !slices.Contains(sites, site) {
			sites = append(sites, site)
		}
	}
	st.TrustedSites = sites
	b, _ := json.Marshal(st)
	_, err := s.db.Exec(`INSERT INTO browser_settings(owner_sub, json, updated_at) VALUES(?,?,?)
		ON CONFLICT(owner_sub) DO UPDATE SET json=excluded.json, updated_at=excluded.updated_at`, owner, string(b), s.ms())
	return err
}

// --- downloads

// DownloadRow is the hub's record of a quarantined download.
type DownloadRow struct {
	ID               string `json:"id"`
	OwnerSub         string `json:"-"`
	BrowserSessionID string `json:"browser_session_id"`
	SessionID        string `json:"session_id"`
	Name             string `json:"name"`
	MIME             string `json:"mime"`
	Size             int64  `json:"size"`
	SHA256           string `json:"sha256"`
	Host             string `json:"host"`
	State            string `json:"state"`   // in_progress, done, refused, failed, attached
	FileID           string `json:"file_id"` // the chat file once attached
	CreatedAt        int64  `json:"created_at"`
	AttachedAt       int64  `json:"attached_at"`
}

// PutDownload inserts or updates a download (by its worker id).
func (s *Store) PutDownload(d DownloadRow) error {
	if d.ID == "" || d.OwnerSub == "" {
		return Error("download: id and owner are required")
	}
	if d.CreatedAt == 0 {
		d.CreatedAt = s.ms()
	}
	_, err := s.db.Exec(`INSERT INTO browser_downloads(id, owner_sub, browser_session_id, session_id, name, mime, size, sha256, host,
		state, created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name, mime=excluded.mime,
		size=excluded.size, sha256=excluded.sha256, state=excluded.state WHERE browser_downloads.owner_sub=excluded.owner_sub`,
		d.ID, d.OwnerSub, d.BrowserSessionID, d.SessionID, capRunes(d.Name, 255), capRunes(d.MIME, 100), d.Size, d.SHA256,
		capRunes(d.Host, 253), d.State, d.CreatedAt)
	return err
}

// Downloads lists the owner's downloads, newest first; sessionID "" = all.
func (s *Store) Downloads(owner, sessionID string) ([]DownloadRow, error) {
	q := `SELECT id, owner_sub, browser_session_id, session_id, name, mime, size, sha256, host, state, file_id, created_at, attached_at
		FROM browser_downloads WHERE owner_sub=?`
	args := []any{owner}
	if sessionID != "" {
		q += ` AND session_id=?`
		args = append(args, sessionID)
	}
	rows, err := s.db.Query(q+` ORDER BY created_at DESC, id LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DownloadRow
	for rows.Next() {
		var d DownloadRow
		if err := rows.Scan(&d.ID, &d.OwnerSub, &d.BrowserSessionID, &d.SessionID, &d.Name, &d.MIME, &d.Size, &d.SHA256, &d.Host,
			&d.State, &d.FileID, &d.CreatedAt, &d.AttachedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// AttachDownload records the chat file a download became.
func (s *Store) AttachDownload(owner, id, fileID string) error {
	r, err := s.db.Exec(`UPDATE browser_downloads SET state='attached', file_id=?, attached_at=? WHERE id=? AND owner_sub=?`,
		fileID, s.ms(), id, owner)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- handoffs

// Handoff states.
const (
	HandoffOpen      = "open"      // the model asked; the person has control
	HandoffReturned  = "returned"  // the person handed back (with an optional note)
	HandoffCancelled = "cancelled" // the browser session ended first
)

// Handoff is a request of the model for the person to take over.
type Handoff struct {
	ID               string `json:"id"`
	OwnerSub         string `json:"-"`
	BrowserSessionID string `json:"browser_session_id"`
	SessionID        string `json:"session_id"`
	Reason           string `json:"reason"`
	State            string `json:"state"`
	Note             string `json:"note"`
	CreatedAt        int64  `json:"created_at"`
	ClosedAt         int64  `json:"closed_at"`
}

// OpenHandoff stores a handoff; an open one of the same browser session is cancelled.
func (s *Store) OpenHandoff(h Handoff) error {
	if h.ID == "" || h.OwnerSub == "" || h.BrowserSessionID == "" {
		return Error("handoff: id, owner and browser session are required")
	}
	now := s.ms()
	if _, err := s.db.Exec(`UPDATE browser_handoffs SET state=?, closed_at=? WHERE browser_session_id=? AND owner_sub=? AND state=?`,
		HandoffCancelled, now, h.BrowserSessionID, h.OwnerSub, HandoffOpen); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO browser_handoffs(id, owner_sub, browser_session_id, session_id, reason, state, created_at)
		VALUES(?,?,?,?,?,?,?)`, h.ID, h.OwnerSub, h.BrowserSessionID, h.SessionID, capRunes(h.Reason, 500), HandoffOpen, now)
	return err
}

// OpenHandoffOf is the open handoff of a browser session, ErrNotFound without one.
func (s *Store) OpenHandoffOf(owner, browserSessionID string) (Handoff, error) {
	var h Handoff
	err := s.db.QueryRow(`SELECT id, owner_sub, browser_session_id, session_id, reason, state, note, created_at, closed_at
		FROM browser_handoffs WHERE owner_sub=? AND browser_session_id=? AND state=?`, owner, browserSessionID, HandoffOpen).
		Scan(&h.ID, &h.OwnerSub, &h.BrowserSessionID, &h.SessionID, &h.Reason, &h.State, &h.Note, &h.CreatedAt, &h.ClosedAt)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return h, err
}

// CloseHandoff ends an open handoff as returned or cancelled, with the person's note.
func (s *Store) CloseHandoff(owner, id, state, note string) error {
	if state != HandoffReturned && state != HandoffCancelled {
		return Error("bad handoff state")
	}
	r, err := s.db.Exec(`UPDATE browser_handoffs SET state=?, note=?, closed_at=? WHERE id=? AND owner_sub=? AND state=?`,
		state, capRunes(note, 2000), s.ms(), id, owner, HandoffOpen)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- deletion

// DeleteChatSession removes every browser row of a deleted chat session.
func (s *Store) DeleteChatSession(owner, sessionID string) error {
	for _, t := range []string{"browser_sessions", "browser_actions", "browser_downloads", "browser_handoffs", "browser_sites"} {
		if _, err := s.db.Exec(`DELETE FROM `+t+` WHERE owner_sub=? AND session_id=?`, owner, sessionID); err != nil {
			return err
		}
	}
	return nil
}

func capRunes(s string, n int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}
