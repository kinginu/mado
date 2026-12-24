package hub

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	brw "github.com/kinginu/mado/internal/browser"
)

// Per-session options of M31 (DESIGN §35) in a table of their own, so the sessions
// table and its scans stay as they are: the knowledge scope, the hash of the hub tool
// list a Claude Code session was given, the last date sent to it, and the notes for
// claude that wait for its machine.

const sessionOptsSchema = `
CREATE TABLE IF NOT EXISTS session_opts(session_id TEXT PRIMARY KEY, scope TEXT NOT NULL DEFAULT 'normal',
  scope_detail TEXT NOT NULL DEFAULT '{}', tools_hash TEXT NOT NULL DEFAULT '', last_date TEXT NOT NULL DEFAULT '',
  browser INTEGER NOT NULL DEFAULT 0, browser_allow TEXT NOT NULL DEFAULT '[]');
CREATE TABLE IF NOT EXISTS session_notes_out(id INTEGER PRIMARY KEY, session_id TEXT NOT NULL, kind TEXT NOT NULL,
  text TEXT NOT NULL, quiet INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS session_notes_out_session ON session_notes_out(session_id);
`

// Scope modes: what a session may read and write of the owner's knowledge.
const (
	ScopeNormal     = "normal"     // every knowledge tool
	ScopeRestricted = "restricted" // only the listed maps, record types and path prefixes
	ScopeNone       = "none"       // no knowledge tool is offered at all
	ScopeUnrecorded = "unrecorded" // as none, and never digested or found by other sessions
)

// Scope is a session's knowledge scope (DESIGN §35). The lists apply to restricted.
type Scope struct {
	Mode        string   `json:"mode"`
	Maps        []string `json:"maps,omitempty"`
	RecordTypes []string `json:"record_types,omitempty"`
	Paths       []string `json:"paths,omitempty"`
}

// Knowledge reports whether knowledge tools are offered at all.
func (sc Scope) Knowledge() bool {
	return sc.Mode == ScopeNormal || sc.Mode == ScopeRestricted || sc.Mode == ""
}

// Unrecorded: the session is left out of digests and of other sessions' searches.
func (sc Scope) Unrecorded() bool { return sc.Mode == ScopeUnrecorded }

// AllowsRecordType says whether the scope lets a session see records of a type.
func (sc Scope) AllowsRecordType(t string) bool {
	switch sc.Mode {
	case ScopeNormal, "":
		return true
	case ScopeRestricted:
		return slices.Contains(sc.RecordTypes, t)
	}
	return false
}

// Normalize checks the scope and drops the lists of a mode that has none.
func (sc *Scope) Normalize() error {
	if sc.Mode == "" {
		sc.Mode = ScopeNormal
	}
	if !slices.Contains([]string{ScopeNormal, ScopeRestricted, ScopeNone, ScopeUnrecorded}, sc.Mode) {
		return userError("scope must be normal, restricted, none or unrecorded")
	}
	if sc.Mode != ScopeRestricted {
		sc.Maps, sc.RecordTypes, sc.Paths = nil, nil, nil
		return nil
	}
	clean := func(what string, in []string, ok func(string) bool) ([]string, error) {
		var out []string
		for _, v := range in {
			v = strings.TrimSpace(v)
			if v == "" || slices.Contains(out, v) {
				continue
			}
			if len(v) > 200 || !utf8.ValidString(v) || !ok(v) {
				return nil, userError(fmt.Sprintf("scope: bad %s %q", what, v))
			}
			out = append(out, v)
		}
		if len(out) > 100 {
			return nil, userError("scope: at most 100 " + what + "s")
		}
		return out, nil
	}
	var err error
	if sc.Maps, err = clean("map id", sc.Maps, func(v string) bool { return !strings.ContainsAny(v, " \t\n/") }); err != nil {
		return err
	}
	if sc.RecordTypes, err = clean("record type", sc.RecordTypes, validTypeName); err != nil {
		return err
	}
	if sc.Paths, err = clean("path prefix", sc.Paths, func(v string) bool { return strings.HasPrefix(v, "/") && !strings.Contains(v, "..") }); err != nil {
		return err
	}
	return nil
}

func validTypeName(v string) bool {
	if len(v) < 2 || len(v) > 40 || v[0] < 'a' || v[0] > 'z' {
		return false
	}
	for _, r := range v {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

func (s *Store) setupSessionOpts() error {
	if _, err := s.db.Exec(sessionOptsSchema); err != nil {
		return err
	}
	// The browser switch and the session's domain allowlist (DESIGN §36.13).
	for _, m := range []string{`ALTER TABLE session_opts ADD COLUMN browser INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE session_opts ADD COLUMN browser_allow TEXT NOT NULL DEFAULT '[]'`} {
		if _, err := s.db.Exec(m); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	return nil
}

// SessionBrowser is a chat's browser option (DESIGN §36.13): the switch, and an
// optional allowlist of domain patterns that narrows the owner's lists for this chat.
type SessionBrowser struct {
	On    bool     `json:"on"`
	Allow []string `json:"allow,omitempty"`
}

// Normalize checks the allowlist's patterns (at most 100).
func (b *SessionBrowser) Normalize() error {
	var out []string
	for _, p := range b.Allow {
		n, err := brw.NormalizePattern(p)
		if err != nil {
			return userError("browser allowlist: " + err.Error())
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	if len(out) > 100 {
		return userError("browser allowlist: at most 100 domains")
	}
	b.Allow = out
	return nil
}

// SessionBrowser is a session's browser option; off when none was stored.
func (s *Store) SessionBrowser(id string) SessionBrowser {
	var on bool
	var allow string
	var b SessionBrowser
	if s.db.QueryRow(`SELECT browser, browser_allow FROM session_opts WHERE session_id=?`, id).Scan(&on, &allow) != nil {
		return b
	}
	b.On = on
	_ = json.Unmarshal([]byte(allow), &b.Allow)
	return b
}

// SetSessionBrowser stores a normalized browser option.
func (s *Store) SetSessionBrowser(id string, b SessionBrowser) error {
	allow := b.Allow
	if allow == nil {
		allow = []string{}
	}
	a, _ := json.Marshal(allow)
	_, err := s.db.Exec(`INSERT INTO session_opts(session_id, browser, browser_allow) VALUES(?,?,?)
		ON CONFLICT(session_id) DO UPDATE SET browser=excluded.browser, browser_allow=excluded.browser_allow`, id, b.On, string(a))
	return err
}

// SessionScope is a session's scope; normal when none was stored.
func (s *Store) SessionScope(id string) Scope {
	var mode, detail string
	err := s.db.QueryRow(`SELECT scope, scope_detail FROM session_opts WHERE session_id=?`, id).Scan(&mode, &detail)
	sc := Scope{Mode: ScopeNormal}
	if err != nil {
		return sc
	}
	_ = json.Unmarshal([]byte(detail), &sc)
	sc.Mode = mode
	return sc
}

// SetSessionScope stores a normalized scope.
func (s *Store) SetSessionScope(id string, sc Scope) error {
	d, _ := json.Marshal(Scope{Maps: sc.Maps, RecordTypes: sc.RecordTypes, Paths: sc.Paths})
	_, err := s.db.Exec(`INSERT INTO session_opts(session_id, scope, scope_detail) VALUES(?,?,?)
		ON CONFLICT(session_id) DO UPDATE SET scope=excluded.scope, scope_detail=excluded.scope_detail`, id, sc.Mode, string(d))
	if err != nil {
		return err
	}
	// continuations hold text cleared under the old scope
	_, err = s.db.Exec(`DELETE FROM kb_tool_handles WHERE session_id=?`, id)
	return err
}

// SessionUnrecorded reports an unrecorded session: digests and searches over other
// sessions leave it out (DESIGN §35; the hook for the knowledge search).
func (s *Store) SessionUnrecorded(id string) bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM session_opts WHERE session_id=? AND scope=?`, id, ScopeUnrecorded).Scan(&n)
	return n > 0
}

// UnrecordedSessions are the owner's unrecorded session ids.
func (s *Store) UnrecordedSessions(owner string) map[string]bool {
	out := map[string]bool{}
	rows, err := s.db.Query(`SELECT o.session_id FROM session_opts o JOIN sessions s ON s.id=o.session_id WHERE s.owner_sub=? AND o.scope=?`,
		owner, ScopeUnrecorded)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			out[id] = true
		}
	}
	return out
}

func (s *Store) sessionOpt(id, col string) string {
	var v string // "" when the session has no row
	_ = s.db.QueryRow(`SELECT `+col+` FROM session_opts WHERE session_id=?`, id).Scan(&v)
	return v
}

func (s *Store) setSessionOpt(id, col, v string) error {
	_, err := s.db.Exec(`INSERT INTO session_opts(session_id, `+col+`) VALUES(?,?) ON CONFLICT(session_id) DO UPDATE SET `+col+`=excluded.`+col, id, v)
	return err
}

// --- notes for claude that wait for the session's machine

type noteOut struct {
	ID          int64
	Kind, Text  string
	Quiet       bool
	CreatedAtMS int64
}

func (s *Store) queueNoteOut(sessionID, kind, text string, quiet bool) error {
	_, err := s.db.Exec(`INSERT INTO session_notes_out(session_id, kind, text, quiet, created_at) VALUES(?,?,?,?,?)`,
		sessionID, kind, text, quiet, time.Now().UnixMilli())
	return err
}

func (s *Store) notesOut(sessionID string) []noteOut {
	rows, err := s.db.Query(`SELECT id, kind, text, quiet, created_at FROM session_notes_out WHERE session_id=? ORDER BY id`, sessionID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []noteOut
	for rows.Next() {
		var n noteOut
		if rows.Scan(&n.ID, &n.Kind, &n.Text, &n.Quiet, &n.CreatedAtMS) == nil {
			out = append(out, n)
		}
	}
	return out
}

func (s *Store) dropNoteOut(id int64) {
	_, _ = s.db.Exec(`DELETE FROM session_notes_out WHERE id=?`, id)
}

func (s *Store) deleteSessionOpts(id string) {
	_, _ = s.db.Exec(`DELETE FROM session_opts WHERE session_id=?`, id)
	_, _ = s.db.Exec(`DELETE FROM session_notes_out WHERE session_id=?`, id)
}
