package hub

import (
	"database/sql"
	"encoding/json"
	"time"
)

// Share states.
const (
	ShareUploading    = "uploading"
	ShareLive         = "live"
	ShareFailed       = "failed"
	ShareRevoked      = "revoked"
	ShareRevokeFailed = "revoke_failed"
)

// ShareRow is a published snapshot. Key is the base64url AES key of a share without a
// password ("" once revoked), kept so the owner's list can show the whole link.
type ShareRow struct {
	ID          string
	Owner       string
	Kind        string
	Ref         string
	Title       string
	Options     json.RawMessage
	Key         string
	HasPassword bool
	Size        int64
	SHA256      string
	State       string
	LastError   string
	CreatedAt   int64
	RevokedAt   int64
}

const shareCols = `id, owner_sub, kind, ref, title, options, key, has_password, size, sha256, state, last_error, created_at, revoked_at`

func scanShare(sc interface{ Scan(...any) error }) (*ShareRow, error) {
	var r ShareRow
	var opts string
	err := sc.Scan(&r.ID, &r.Owner, &r.Kind, &r.Ref, &r.Title, &opts, &r.Key, &r.HasPassword, &r.Size, &r.SHA256, &r.State,
		&r.LastError, &r.CreatedAt, &r.RevokedAt)
	if err != nil {
		return nil, err
	}
	r.Options = json.RawMessage(opts)
	if !json.Valid(r.Options) {
		r.Options = json.RawMessage("{}")
	}
	return &r, nil
}

// InsertShare stores a new row.
func (s *Store) InsertShare(r *ShareRow) error {
	opts := string(r.Options)
	if opts == "" {
		opts = "{}"
	}
	_, err := s.db.Exec(`INSERT INTO shares(`+shareCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, r.ID, r.Owner, r.Kind, r.Ref, r.Title,
		opts, r.Key, r.HasPassword, r.Size, r.SHA256, r.State, r.LastError, r.CreatedAt, r.RevokedAt)
	return err
}

// Share is the owner's row id; sql.ErrNoRows for another owner's or none.
func (s *Store) Share(owner, id string) (*ShareRow, error) {
	return scanShare(s.db.QueryRow(`SELECT `+shareCols+` FROM shares WHERE id=? AND owner_sub=?`, id, owner))
}

// Shares are the owner's rows, newest first.
func (s *Store) Shares(owner string) ([]*ShareRow, error) {
	return s.shares(`owner_sub=? ORDER BY created_at DESC, id`, owner)
}

func (s *Store) shares(q string, args ...any) ([]*ShareRow, error) {
	rows, err := s.db.Query(`SELECT `+shareCols+` FROM shares WHERE `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ShareRow
	for rows.Next() {
		r, err := scanShare(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetShareState records an upload's or a revocation's outcome. Revoked clears the key.
func (s *Store) SetShareState(id, state, lastError string) error {
	var err error
	if state == ShareRevoked {
		_, err = s.db.Exec(`UPDATE shares SET state=?, last_error='', key='', revoked_at=? WHERE id=?`, state, time.Now().UnixMilli(), id)
	} else {
		_, err = s.db.Exec(`UPDATE shares SET state=?, last_error=? WHERE id=?`, state, lastError, id)
	}
	return err
}

// failInterruptedShares marks the uploads a stopped hub left running as failed.
func (s *Store) failInterruptedShares() error {
	_, err := s.db.Exec(`UPDATE shares SET state=?, last_error='interrupted by restart' WHERE state=?`, ShareFailed, ShareUploading)
	return err
}

// shareIndex is every owner's rows by id.
func (s *Store) shareIndex() (map[string]*ShareRow, error) {
	rs, err := s.shares(`1=1`)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*ShareRow, len(rs))
	for _, r := range rs {
		out[r.ID] = r
	}
	return out, nil
}

// shareEvent is one event with its time, in its original form.
type shareEvent struct {
	Seq int64
	TS  time.Time
	Raw []byte
}

// shareEvents is a page of a session's events after seq, rehydrated.
func (s *Store) shareEvents(sid string, after int64, limit int) ([]shareEvent, error) {
	rows, err := s.db.Query(`SELECT seq, COALESCE(ts,''), raw FROM events WHERE session_id=? AND seq>? ORDER BY seq LIMIT ?`, sid, after, limit)
	if err != nil {
		return nil, err
	}
	var out []shareEvent
	for rows.Next() {
		var e shareEvent
		var ts, raw string
		if err := rows.Scan(&e.Seq, &ts, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		e.TS, _ = time.Parse(time.RFC3339Nano, ts)
		e.Raw = []byte(raw)
		out = append(out, e)
	}
	err = rows.Err()
	rows.Close() // rehydrating reads other tables over the one connection
	if err != nil {
		return nil, err
	}
	c := &coldCache{}
	for i := range out {
		out[i].Raw = s.rehydrateEv(c, sid, out[i].Seq, out[i].Raw)
	}
	return out, nil
}

// shareSessionCounts are the approved restricted reads and the vault releases of a session.
func (s *Store) shareSessionCounts(sid string) (reads, releases int, err error) {
	err = s.db.QueryRow(`SELECT COUNT(*) FROM tool_approvals WHERE session_id=? AND state IN (?,?)
		AND json_extract(req, '$.grant_key') LIKE 'read:%'`, sid, apRunning, apDone).Scan(&reads)
	if err != nil {
		return 0, 0, err
	}
	err = s.db.QueryRow(`SELECT COUNT(*) FROM vault_releases WHERE session_id=?`, sid).Scan(&releases)
	if err == sql.ErrNoRows {
		err = nil
	}
	return reads, releases, err
}
