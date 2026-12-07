package hub

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/history"
	"github.com/kinginu/mado/internal/proto"
)

// The complete session record (DESIGN §34): transcripts of Claude Code sessions started
// outside mado become sessions of origin "external". A file maps to one session;
// every stored line leaves a key (its uuid, else a hash of the session id and its
// bytes) so a line sent again, a rewritten file or a copy of the conversation in
// another file stores nothing twice.

// OriginExternal marks a session ingested from a transcript; "" is a mado session.
const OriginExternal = "external"

const sessionRecordSchema = eventBlobSchema + coldSchema + `
CREATE TABLE IF NOT EXISTS ingest_files(id INTEGER PRIMARY KEY, machine_id TEXT NOT NULL, path TEXT NOT NULL,
  claude_session_id TEXT NOT NULL DEFAULT '', config_dir TEXT NOT NULL DEFAULT '', default_config INTEGER NOT NULL DEFAULT 0,
  session_id TEXT NOT NULL DEFAULT '', gen INTEGER NOT NULL DEFAULT 0, end_off INTEGER NOT NULL DEFAULT 0,
  lines INTEGER NOT NULL DEFAULT 0, stored INTEGER NOT NULL DEFAULT 0, duplicate INTEGER NOT NULL DEFAULT 0,
  covered INTEGER NOT NULL DEFAULT 0, dropped INTEGER NOT NULL DEFAULT 0, bytes INTEGER NOT NULL DEFAULT 0,
  last_ts TEXT NOT NULL DEFAULT '', deleted_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL DEFAULT '',
  UNIQUE(machine_id, path));
CREATE INDEX IF NOT EXISTS ingest_files_session ON ingest_files(session_id);
CREATE TABLE IF NOT EXISTS ingest_keys(k BLOB PRIMARY KEY, file_id INTEGER NOT NULL) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS ingest_keys_file ON ingest_keys(file_id);
CREATE TABLE IF NOT EXISTS ingest_status(machine_id TEXT PRIMARY KEY, json TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS session_cwds(session_id TEXT NOT NULL, cwd TEXT NOT NULL, PRIMARY KEY(session_id, cwd)) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS session_cwds_cwd ON session_cwds(cwd);
`

var sessionRecordMigrations = []string{
	`ALTER TABLE sessions ADD COLUMN origin TEXT DEFAULT ''`,
	`ALTER TABLE sessions ADD COLUMN last_ts TEXT DEFAULT ''`, // the newest event's time (external sessions)
	`ALTER TABLE machines ADD COLUMN owner_sub TEXT DEFAULT ''`,
	// Where the title came from (titleRank*), so an AI title replaces a prompt but not a /rename.
	`ALTER TABLE sessions ADD COLUMN title_rank INTEGER DEFAULT 0`,
	// The newest line time seen in the file in file order (the span rule's clock).
	`ALTER TABLE ingest_files ADD COLUMN hw_ts TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE ingest_files ADD COLUMN unparsable INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE ingest_files ADD COLUMN nul INTEGER NOT NULL DEFAULT 0`,
}

// Title sources, lowest first; a rename in mado is titleRankUser.
const (
	titleRankPrompt = 1
	titleRankAI     = 2
	titleRankCustom = 3
	titleRankUser   = 4
)

func migrateSessionRecord(db *sql.DB) error {
	if _, err := db.Exec(sessionRecordSchema); err != nil {
		return err
	}
	for _, m := range append(append(append([]string{}, storageMigrations...), sessionRecordMigrations...), coldMigrations...) {
		if _, err := db.Exec(m); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	for _, ix := range []string{
		`CREATE INDEX IF NOT EXISTS sessions_claude ON sessions(claude_session_id)`,
		`CREATE INDEX IF NOT EXISTS sessions_owner ON sessions(owner_sub, created_at)`,
	} {
		if _, err := db.Exec(ix); err != nil {
			return err
		}
	}
	return nil
}

// releaseSessionRecord runs inside DeleteSession: blob references go, the session's
// line keys go, and its files become tombstones so a re-sent old line is not stored again.
func releaseSessionRecord(tx *sql.Tx, id string) error {
	if err := releaseCold(tx, id); err != nil {
		return err
	}
	if err := releaseBlobs(tx, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM ingest_keys WHERE file_id IN (SELECT id FROM ingest_files WHERE session_id=?)`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM session_cwds WHERE session_id=?`, id); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE ingest_files SET session_id='', deleted_at=? WHERE session_id=?`, now(), id)
	return err
}

// madoSpan is the time a mado-started session of the same conversation covers.
type madoSpan struct {
	from, to time.Time // to zero: still live
	id       string
}

// coverMargin widens a mado session's span for clock skew between machine and hub.
const coverMargin = 5 * time.Second

// madoSpans lists the mado sessions on a machine that run the conversation.
func (s *Store) madoSpans(machineID, cid string) ([]madoSpan, error) {
	rows, err := s.db.Query(`SELECT s.id, s.created_at, s.state, COALESCE((SELECT MAX(ts) FROM events e WHERE e.session_id=s.id),'')
		FROM sessions s WHERE s.machine_id=? AND s.claude_session_id=? AND COALESCE(s.origin,'')<>?`, machineID, cid, OriginExternal)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []madoSpan
	for rows.Next() {
		var id, created, state, last string
		if err := rows.Scan(&id, &created, &state, &last); err != nil {
			return nil, err
		}
		sp := madoSpan{id: id}
		sp.from, _ = time.Parse(time.RFC3339Nano, created)
		sp.from = sp.from.Add(-coverMargin)
		if state == proto.StateExited || state == proto.StateDetached {
			t, _ := time.Parse(time.RFC3339Nano, last)
			if t.IsZero() {
				t, _ = time.Parse(time.RFC3339Nano, created)
			}
			sp.to = t.Add(coverMargin)
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}

func covered(ts time.Time, spans []madoSpan) bool {
	for _, sp := range spans {
		if !ts.Before(sp.from) && (sp.to.IsZero() || !ts.After(sp.to)) {
			return true
		}
	}
	return false
}

// ingestKey scopes a line key to its machine; 12 bytes keep the key table small.
func ingestKey(machineID string, k []byte) []byte {
	h := sha256.New()
	h.Write([]byte(machineID + "\x00"))
	h.Write(k)
	return h.Sum(nil)[:12]
}

func tsString(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

type ingestResult struct {
	SessionID, Owner, ResumedFrom string
	Created                       bool
	Stored, Dup, Covered, Dropped int
	FirstTS, LastTS               time.Time
	Events                        []StoredEvent // the stored lines, inline form
}

// unparsable wraps a line that is not a JSON object so the transcript can show it.
func unparsable(line []byte) []byte {
	b, _ := json.Marshal(map[string]any{"type": "mado_unparsable", "text": string(line)})
	return b
}

// StoreIngest stores one batch in one transaction (DESIGN §34.4). spans are the mado
// sessions of the same conversation; lines inside them are not stored again.
//
// File order is the truth for sequence: a line's own timestamp is stored as its time,
// but the span rule reads the newest time seen so far in the file (hw), so a stale
// line an hour back is judged where it stands, not where its clock says.
func (s *Store) StoreIngest(machineID, owner string, b *proto.IngestBatch, spans []madoSpan, nowT time.Time) (*ingestResult, error) {
	f := b.File
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var fileID int64
	var sid, deletedAt, lastTS, hwTS string
	err = tx.QueryRow(`SELECT id, session_id, deleted_at, last_ts, hw_ts FROM ingest_files WHERE machine_id=? AND path=?`, machineID, f.Path).
		Scan(&fileID, &sid, &deletedAt, &lastTS, &hwTS)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRow(`INSERT INTO ingest_files(machine_id, path, claude_session_id, config_dir, default_config, updated_at)
			VALUES(?,?,?,?,?,?) RETURNING id`, machineID, f.Path, f.ClaudeSessionID, f.ConfigDir, f.DefaultConfig, now()).Scan(&fileID)
	}
	if err != nil {
		return nil, err
	}
	res := &ingestResult{SessionID: sid, Owner: owner}
	var seq int64
	var title, model, cwd string
	rank, titleRank := 0, 0 // the stored title's source, and the best one in this batch
	if sid != "" {
		if err := tx.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM events WHERE session_id=?`, sid).Scan(&seq); err != nil {
			return nil, err
		}
		var t string
		_ = tx.QueryRow(`SELECT title, cwd, owner_sub, COALESCE(title_rank,0) FROM sessions WHERE id=?`, sid).Scan(&t, &cwd, &res.Owner, &rank)
		if t != "" && rank == 0 {
			rank = titleRankPrompt // titled by the first release: only a custom title replaces it
		}
	}
	if b.From == 0 {
		hwTS = "" // the file is read from its start again
	}
	hw, _ := time.Parse(time.RFC3339Nano, hwTS)
	deleted, _ := time.Parse(time.RFC3339Nano, deletedAt)
	var prev time.Time
	var fromFile int64
	var nbytes int64
	var unparsableN, nulN int
	cwds := map[string]bool{}
	var cb *coldBatch
	// A line without a timestamp takes the previous line's, else the next one's.
	entries := make([]history.Entry, len(b.Lines))
	for i, line := range b.Lines {
		entries[i] = history.ParseEntry([]byte(line))
	}
	nextTS := make([]time.Time, len(b.Lines)+1)
	for i := len(b.Lines) - 1; i >= 0; i-- {
		nextTS[i] = entries[i].TS
		if nextTS[i].IsZero() {
			nextTS[i] = nextTS[i+1]
		}
	}
	for i, line := range b.Lines {
		raw := bytes.TrimLeft([]byte(line), "\x00")
		nbytes += int64(len(line))
		if len(bytes.TrimSpace(raw)) == 0 {
			res.Dropped++
			continue
		}
		e := entries[i]
		if e.NUL {
			nulN++
		}
		if !e.Valid {
			unparsableN++
		}
		ts := e.TS
		if ts.IsZero() {
			ts = prev
		}
		if ts.IsZero() {
			ts = nextTS[i]
		}
		if ts.IsZero() {
			ts = hw
		}
		if ts.IsZero() {
			ts = nowT.UTC()
		}
		prev = ts
		if ts.After(hw) {
			hw = ts
		}
		if !deleted.IsZero() && !hw.After(deleted) {
			res.Dropped++ // older than the deletion of the session it belonged to
			continue
		}
		if covered(hw, spans) {
			res.Covered++
			continue
		}
		k := ingestKey(machineID, history.Key(f.ClaudeSessionID, raw, e))
		other, err := lookupKey(tx, k)
		if err == nil && other == 0 {
			if lk := history.LegacyKey(e); lk != nil {
				other, err = lookupKey(tx, ingestKey(machineID, lk)) // stored by the first release
			}
		}
		if err != nil {
			return nil, err
		}
		if other != 0 {
			res.Dup++
			if sid == "" && fromFile == 0 && other != fileID {
				fromFile = other
			}
			continue
		}
		if sid == "" && len(spans) > 0 && !e.Human {
			res.Dropped++ // the tail of a mado run; a terminal continuation starts with a prompt
			continue
		}
		if sid == "" {
			sid = proto.NewID()
			cwd = e.CWD
			if cwd == "" {
				cwd = f.CWD
			}
			if _, err := tx.Exec(`INSERT INTO sessions(id, machine_id, owner_sub, cwd, profile_name, main_model, state, title, created_at,
				permission_mode, claude_session_id, kind, model, system, auto_policy, concierge, auto_resume, origin, last_ts, storage_v)
				VALUES(?,?,?,?,'','',?,'',?,'default',?,?,'','',0,0,0,?,?,?)`,
				sid, machineID, owner, cwd, proto.StateExited, tsString(ts), f.ClaudeSessionID, KindCode, OriginExternal, tsString(ts),
				storageCurrent); err != nil {
				return nil, err
			}
			res.SessionID, res.Created = sid, true
		}
		stored := raw
		if !e.Valid {
			stored = unparsable(raw)
		}
		seq++
		if cb == nil {
			cb = &coldBatch{sid: sid} // the batch's originals compress together
		}
		inline, err := storeEventTx(tx, sid, seq, tsString(ts), stored, cb)
		if err != nil {
			return nil, err
		}
		res.Events = append(res.Events, StoredEvent{Seq: seq, Raw: inline})
		if _, err := tx.Exec(`INSERT OR IGNORE INTO ingest_keys(k, file_id) VALUES(?,?)`, k, fileID); err != nil {
			return nil, err
		}
		res.Stored++
		if res.FirstTS.IsZero() || ts.Before(res.FirstTS) {
			res.FirstTS = ts
		}
		if ts.After(res.LastTS) {
			res.LastTS = ts
		}
		r, t := 0, ""
		switch {
		case e.CustomTitle != "":
			r, t = titleRankCustom, e.CustomTitle
		case e.AITitle != "":
			r, t = titleRankAI, e.AITitle
		case e.Human:
			r, t = titleRankPrompt, history.CleanTitle(e.Prompt)
		}
		// A higher source wins; the first prompt and the newest AI or custom title count.
		if t != "" && (r > titleRank || (r == titleRank && r > titleRankPrompt)) {
			title, titleRank = t, r
		}
		if e.Model != "" {
			model = e.Model
		}
		if e.CWD != "" {
			cwds[e.CWD] = true
		}
		if cwd == "" && e.CWD != "" {
			cwd = e.CWD
		}
	}
	if cb != nil {
		if err := cb.flush(tx); err != nil {
			return nil, err
		}
	}
	if sid != "" && res.Stored > 0 {
		setTitle := titleRank > rank || (titleRank == rank && titleRank > titleRankPrompt && titleRank < titleRankUser)
		if _, err := tx.Exec(`UPDATE sessions SET title=CASE WHEN ? THEN ? ELSE title END, title_rank=CASE WHEN ? THEN ? ELSE title_rank END,
			main_model=CASE WHEN ?<>'' THEN ? ELSE main_model END, cwd=CASE WHEN cwd='' THEN ? ELSE cwd END,
			created_at=CASE WHEN ?<created_at THEN ? ELSE created_at END,
			last_ts=CASE WHEN COALESCE(last_ts,'')<? THEN ? ELSE last_ts END WHERE id=?`,
			setTitle, title, setTitle, titleRank, model, model, cwd, tsString(res.FirstTS), tsString(res.FirstTS),
			tsString(res.LastTS), tsString(res.LastTS), sid); err != nil {
			return nil, err
		}
		for c := range cwds {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO session_cwds(session_id, cwd) VALUES(?,?)`, sid, c); err != nil {
				return nil, err
			}
		}
	}
	if res.Created && fromFile != 0 {
		// The file starts with lines of another file's conversation: a continuation.
		var from string
		if tx.QueryRow(`SELECT session_id FROM ingest_files WHERE id=?`, fromFile).Scan(&from) == nil && from != "" && from != sid {
			if _, err := tx.Exec(`UPDATE sessions SET resumed_from=? WHERE id=?`, from, sid); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(`UPDATE sessions SET resumed_by=? WHERE id=? AND COALESCE(resumed_by,'')=''`, sid, from); err != nil {
				return nil, err
			}
			res.ResumedFrom = from
		}
	}
	lt := lastTS
	if !hw.IsZero() && tsString(hw) > lt {
		lt = tsString(hw)
	}
	hwOut := ""
	if !hw.IsZero() {
		hwOut = tsString(hw)
	}
	if _, err := tx.Exec(`UPDATE ingest_files SET session_id=?, claude_session_id=?, config_dir=?, default_config=?, gen=?, end_off=?,
		lines=lines+?, stored=stored+?, duplicate=duplicate+?, covered=covered+?, dropped=dropped+?, bytes=bytes+?, last_ts=?, hw_ts=?,
		unparsable=unparsable+?, nul=nul+?, updated_at=? WHERE id=?`, sid, f.ClaudeSessionID, f.ConfigDir, f.DefaultConfig, b.Gen, b.End,
		len(b.Lines), res.Stored, res.Dup, res.Covered, res.Dropped, nbytes, lt, hwOut, unparsableN, nulN, now(), fileID); err != nil {
		return nil, err
	}
	return res, tx.Commit()
}

// lookupKey is the file a line key belongs to, 0 when the key is new.
func lookupKey(tx *sql.Tx, k []byte) (int64, error) {
	var id int64
	err := tx.QueryRow(`SELECT file_id FROM ingest_keys WHERE k=?`, k).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// PutIngestStatus keeps a worker's latest ingest_status.
func (s *Store) PutIngestStatus(machineID string, st *proto.IngestStatus) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO ingest_status(machine_id, json, updated_at) VALUES(?,?,?)
		ON CONFLICT(machine_id) DO UPDATE SET json=excluded.json, updated_at=excluded.updated_at`, machineID, string(b), now())
	return err
}

// IngestStatus is a machine's latest status and when it came; nil when none.
func (s *Store) IngestStatus(machineID string) (*proto.IngestStatus, string) {
	var j, at string
	if s.db.QueryRow(`SELECT json, updated_at FROM ingest_status WHERE machine_id=?`, machineID).Scan(&j, &at) != nil {
		return nil, ""
	}
	var st proto.IngestStatus
	if json.Unmarshal([]byte(j), &st) != nil {
		return nil, ""
	}
	return &st, at
}

// IngestFileStats sums a machine's ingested files.
type IngestFileStats struct {
	Files     int    `json:"files"`
	Sessions  int    `json:"sessions"`
	Lines     int64  `json:"lines"`
	Stored    int64  `json:"stored"`
	Duplicate int64  `json:"duplicate"`
	Covered   int64  `json:"covered"`
	Dropped   int64  `json:"dropped"`
	Bytes     int64  `json:"bytes"`
	LastSync  string `json:"last_sync"`
}

func (s *Store) IngestFileStats(machineID string) IngestFileStats {
	var st IngestFileStats
	_ = s.db.QueryRow(`SELECT COUNT(*), COUNT(DISTINCT NULLIF(session_id,'')), COALESCE(SUM(lines),0), COALESCE(SUM(stored),0),
		COALESCE(SUM(duplicate),0), COALESCE(SUM(covered),0), COALESCE(SUM(dropped),0), COALESCE(SUM(bytes),0), COALESCE(MAX(updated_at),'')
		FROM ingest_files WHERE machine_id=?`, machineID).
		Scan(&st.Files, &st.Sessions, &st.Lines, &st.Stored, &st.Duplicate, &st.Covered, &st.Dropped, &st.Bytes, &st.LastSync)
	return st
}
