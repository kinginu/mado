package hub

import (
	"bytes"
	"compress/zlib"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// Economical event storage (DESIGN §34.6), layout 1 (its writer is test-only now, in
// storage_layout1_test.go). An event above 2 KiB keeps its structure inline, but every
// long string in it (a tool result, a file a tool wrote, a thinking block) moves to
// event_blobs: zlib-compressed, keyed by the sha256 of the
// string, shared by every event that has the same string. The inline row keeps a
// preview of each moved string and a "mado_elided" list of {p: JSON pointer, h: hash,
// n: bytes}. User and assistant text stays inline, so the transcript, the session
// search and the chat digests read the hot table only. Events and the other readers
// that need the original get it back with rehydrate; the transcript view pages stubs
// and loads one event's full body on demand.

// elideKeepText: user and assistant text up to this size stays inline.
const elideKeepText = 32 << 10

// storageCurrent is the storage_v of a session written in the current layout.
const storageCurrent = 2

const eventBlobSchema = `
CREATE TABLE IF NOT EXISTS event_blobs(h BLOB PRIMARY KEY, refs INTEGER NOT NULL, size INTEGER NOT NULL,
  zsize INTEGER NOT NULL, data BLOB NOT NULL);
`

// storageMigrations add the per-session storage counters (DESIGN §34.6). storage_v 0
// marks a session from before the change; the background pass elides its events.
var storageMigrations = []string{
	`ALTER TABLE sessions ADD COLUMN storage_v INTEGER DEFAULT 0`,
	`ALTER TABLE sessions ADD COLUMN bytes_inline INTEGER DEFAULT 0`,
	`ALTER TABLE sessions ADD COLUMN bytes_blob INTEGER DEFAULT 0`,
	`ALTER TABLE sessions ADD COLUMN bytes_raw INTEGER DEFAULT 0`,
}

var markElided = []byte(`"mado_elided"`)

type elidedRef struct {
	P string `json:"p"`
	H string `json:"h"`
	N int    `json:"n"`
}

type elidedPart struct {
	ref  elidedRef
	data string
	enc  int // 1: a base64 string, stored as its bytes (layout 2)
}

// reTopBlock is the pointer of a message's own content block, where a text block is
// the user's or the model's words (a tool_result's nested text is not).
var reTopBlock = regexp.MustCompile(`^/message/content/\d+$`)

func ptrEscape(s string) string { return strings.NewReplacer("~", "~0", "/", "~1").Replace(s) }

func ptrUnescape(s string) string { return strings.NewReplacer("~1", "/", "~0", "~").Replace(s) }

// keepInline: text a person or the model wrote, up to elideKeepText.
func keepInline(parent map[string]any, ptr, key string, s string) bool {
	if len(s) > elideKeepText {
		return false
	}
	if key == "content" && ptr == "/message" {
		return true // a message whose content is a plain string
	}
	return key == "text" && parent["type"] == "text" && reTopBlock.MatchString(ptr)
}

func decodeObject(raw []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v map[string]any
	if dec.Decode(&v) != nil || v == nil {
		return nil, false
	}
	return v, true
}

func encodeCompact(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return nil
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// elidedRefs lists the blobs an inline event points to.
func elidedRefs(raw []byte) []elidedRef {
	if !bytes.Contains(raw, markElided) {
		return nil
	}
	var e struct {
		Elided []elidedRef `json:"mado_elided"`
	}
	_ = json.Unmarshal(raw, &e)
	return e.Elided
}

func zcompress(b []byte) []byte {
	var buf bytes.Buffer
	w, _ := zlib.NewWriterLevel(&buf, zlib.BestCompression)
	_, _ = w.Write(b)
	_ = w.Close()
	return buf.Bytes()
}

func zdecompress(b []byte) ([]byte, error) {
	r, err := zlib.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, 64<<20))
}

type execer interface {
	Exec(string, ...any) (sql.Result, error)
	QueryRow(string, ...any) *sql.Row
}

// putBlob adds a reference to a string's blob, storing it when new, and returns its
// compressed size.
func putBlob(tx execer, p elidedPart) (int64, error) {
	h, _ := hex.DecodeString(p.ref.H)
	var z int64
	err := tx.QueryRow(`UPDATE event_blobs SET refs=refs+1 WHERE h=? RETURNING zsize`, h).Scan(&z)
	if err == nil || !errors.Is(err, sql.ErrNoRows) {
		return z, err
	}
	enc, data := 0, zcompress([]byte(p.data))
	if p.enc == 1 {
		if b, ok := isBase64(p.data); ok && len(b) < len(data) {
			enc, data = 1, b // an image: its bytes, which do not compress further
		}
	}
	_, err = tx.Exec(`INSERT INTO event_blobs(h, refs, size, zsize, data, enc) VALUES(?,1,?,?,?,?)`, h, len(p.data), len(data), data, enc)
	return int64(len(data)), err
}

// storeParts writes the blobs of a newly inserted event and counts its bytes on the session.
// at, when not 0, moves the session's last activity forward (Unix ms).
func storeParts(tx execer, sessionID string, inline, raw int, parts []elidedPart, at int64) error {
	var z int64
	for _, p := range parts {
		n, err := putBlob(tx, p)
		if err != nil {
			return err
		}
		z += n
	}
	_, err := tx.Exec(`UPDATE sessions SET bytes_inline=COALESCE(bytes_inline,0)+?, bytes_blob=COALESCE(bytes_blob,0)+?,
		bytes_raw=COALESCE(bytes_raw,0)+?, last_activity_at=MAX(COALESCE(last_activity_at,0), ?) WHERE id=?`, inline, z, raw, at, sessionID)
	return err
}

// releaseBlobs drops one reference per elided string of the session's events and
// deletes the blobs nobody references any more. It runs inside DeleteSession.
func releaseBlobs(tx *sql.Tx, sessionID string) error {
	rows, err := tx.Query(`SELECT raw FROM events WHERE session_id=? AND instr(raw, '"mado_elided"') > 0`, sessionID)
	if err != nil {
		return err
	}
	counts := map[string]int{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return err
		}
		for _, r := range elidedRefs([]byte(raw)) {
			counts[r.H]++
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for hs, n := range counts {
		h, err := hex.DecodeString(hs)
		if err != nil {
			continue
		}
		if _, err := tx.Exec(`UPDATE event_blobs SET refs=refs-? WHERE h=?`, n, h); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM event_blobs WHERE h=? AND refs<=0`, h); err != nil {
			return err
		}
	}
	return nil
}

// blob returns one string by its hash.
func (s *Store) blob(hs string) ([]byte, error) {
	h, err := hex.DecodeString(hs)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errBlobLost, err)
	}
	var z []byte
	var enc int
	if err := s.db.QueryRow(`SELECT data, enc FROM event_blobs WHERE h=?`, h).Scan(&z, &enc); err != nil {
		return nil, err
	}
	if enc == 1 {
		return []byte(base64.StdEncoding.EncodeToString(z)), nil
	}
	b, err := zdecompress(z)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errBlobLost, err)
	}
	return b, nil
}

// rehydrate returns the original form of an inline event (with its keys in sorted
// order); an event without moved strings comes back as it is. A missing blob leaves
// its preview.
func (s *Store) rehydrate(raw []byte) []byte {
	out, _ := s.rehydrateStrict(raw)
	return out
}

// errBlobLost: a row refers to a blob that is gone or does not decompress.
var errBlobLost = errors.New("blob lost")

// rehydrateStrict is rehydrate that also reports a blob it could not put back: errBlobLost
// for a missing or broken blob, the database error otherwise.
func (s *Store) rehydrateStrict(raw []byte) ([]byte, error) {
	if !bytes.Contains(raw, markElided) {
		return raw, nil
	}
	obj, ok := decodeObject(raw)
	if !ok {
		return raw, nil
	}
	refs := elidedRefs(raw)
	if refs == nil {
		return raw, nil
	}
	var first error
	for _, r := range refs {
		data, err := s.blob(r.H)
		if err != nil {
			if first == nil {
				first = err
				if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errBlobLost) {
					first = errBlobLost
				}
			}
			continue
		}
		setPointer(obj, r.P, string(data))
	}
	delete(obj, "mado_elided")
	if out := encodeCompact(obj); out != nil {
		return out, first
	}
	return raw, first
}

// setPointer sets the string at a JSON pointer that exists in v.
func setPointer(v any, ptr, val string) {
	parts := strings.Split(strings.TrimPrefix(ptr, "/"), "/")
	for i, p := range parts {
		last := i == len(parts)-1
		switch x := v.(type) {
		case map[string]any:
			k := ptrUnescape(p)
			if last {
				if _, ok := x[k]; ok {
					x[k] = val
				}
				return
			}
			v = x[k]
		case []any:
			n, err := strconv.Atoi(p)
			if err != nil || n < 0 || n >= len(x) {
				return
			}
			if last {
				x[n] = val
				return
			}
			v = x[n]
		default:
			return
		}
	}
}

// insertEventTx stores one event in the current layout unless its seq exists, and
// counts its bytes on the session. It returns the inline form, nil when the seq existed.
func insertEventTx(tx *sql.Tx, sessionID string, seq int64, ts string, raw []byte) ([]byte, error) {
	return storeEventTx(tx, sessionID, seq, ts, raw, nil)
}

// EventBody is one event in its original form (the transcript's "Show full").
func (s *Store) EventBody(sessionID string, seq int64) ([]byte, error) {
	var raw string
	if err := s.db.QueryRow(`SELECT raw FROM events WHERE session_id=? AND seq=?`, sessionID, seq).Scan(&raw); err != nil {
		return nil, err
	}
	return s.rehydrateEv(nil, sessionID, seq, []byte(raw)), nil
}

// MigrateStorageStep converts up to n events of one session stored in an older layout
// (0: raw rows, 1: bodies in blobs) to the current one; when the session is done it
// counts its bytes and marks it. It reports whether there was anything to do. Each
// step is one short transaction that also records the progress (storage_seq), so the
// pass can stop anywhere and resumes where it was; nothing rewrites the table at
// start-up, and every row stays readable in whichever layout it is in. A row it cannot
// convert without changing it (not a JSON object, invalid UTF-8, NULL, a lost blob) is
// left as it is and counted in sessions.storage_skipped.
func (s *Store) MigrateStorageStep(n int) (bool, error) {
	var sid string
	var v, after int64
	err := s.db.QueryRow(`SELECT id, COALESCE(storage_v,0), COALESCE(storage_seq,0) FROM sessions WHERE COALESCE(storage_v,0)<?
		ORDER BY COALESCE(storage_seq,0)>0 DESC, rowid LIMIT 1`, storageCurrent).Scan(&sid, &v, &after)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	rows, err := s.db.Query(`SELECT seq, raw IS NULL, COALESCE(raw,'') FROM events WHERE session_id=? AND seq>? ORDER BY seq LIMIT ?`, sid, after, n)
	if err != nil {
		return false, err
	}
	type row struct {
		seq  int64
		null bool
		raw  []byte
	}
	var evs []row
	for rows.Next() {
		var r row
		var raw string
		if err := rows.Scan(&r.seq, &r.null, &raw); err != nil {
			rows.Close()
			return false, err
		}
		r.raw = []byte(raw)
		evs = append(evs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	// The originals, read before the transaction (the store has one connection).
	type conv struct {
		seq       int64
		old, orig []byte
	}
	var todo []conv
	var origBytes, skipped int64
	skip := func(seq int64, why string) {
		skipped++
		note := fmt.Sprintf("session %s seq %d: %s", sid, seq, why)
		s.passNote.Store(&note)
	}
	for _, e := range evs {
		after = e.seq
		if e.null {
			skip(e.seq, "NULL row")
			continue
		}
		if isLiteRow(e.raw) {
			continue // converted already (a step that committed before a restart)
		}
		orig, err := s.rehydrateStrict(e.raw)
		if errors.Is(err, errBlobLost) {
			skip(e.seq, "a blob it refers to is lost")
			continue
		}
		if err != nil {
			return false, err
		}
		origBytes += int64(len(orig))
		if !reencodable(orig) {
			skip(e.seq, "not a JSON object in valid UTF-8")
			continue
		}
		todo = append(todo, conv{e.seq, e.raw, orig})
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	cb := &coldBatch{sid: sid}
	for _, c := range todo {
		enc := encodeEvent(c.orig)
		if enc.cold == nil && bytes.Equal(enc.lite, c.old) {
			continue
		}
		// Only a row still as it was read: a session deleted meanwhile is left alone.
		res, err := tx.Exec(`UPDATE events SET raw=? WHERE session_id=? AND seq=? AND raw=?`, string(enc.lite), sid, c.seq, string(c.old))
		if err != nil {
			return false, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			continue
		}
		for _, p := range enc.parts { // the new references before the old ones go
			if _, err := putBlob(tx, p); err != nil {
				return false, err
			}
		}
		for _, r := range elidedRefs(c.old) {
			if err := releaseBlob(tx, r.H, 1); err != nil {
				return false, err
			}
		}
		if enc.cold != nil {
			cb.add(c.seq, enc.cold)
		}
	}
	if err := cb.flush(tx); err != nil {
		return false, err
	}
	if v == 0 {
		// Layout 0 kept no counters; the originals are what the transcript held.
		if _, err := tx.Exec(`UPDATE sessions SET bytes_raw=COALESCE(bytes_raw,0)+? WHERE id=?`, origBytes, sid); err != nil {
			return false, err
		}
	}
	if skipped > 0 {
		if _, err := tx.Exec(`UPDATE sessions SET storage_skipped=COALESCE(storage_skipped,0)+? WHERE id=?`, skipped, sid); err != nil {
			return false, err
		}
	}
	if len(evs) < n {
		if err := countSessionBytes(tx, sid); err != nil {
			return false, err
		}
	} else if _, err := tx.Exec(`UPDATE sessions SET storage_seq=? WHERE id=?`, after, sid); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// isLiteRow: a row in layout 2 (a top-level mado_cold), not an older row whose text
// merely names the marker.
func isLiteRow(raw []byte) bool {
	if !bytes.Contains(raw, markCold) {
		return false
	}
	var m struct {
		Cold json.Number `json:"mado_cold"`
	}
	return json.Unmarshal(raw, &m) == nil && m.Cold != ""
}

// StoragePassSkipped is the number of rows the storage pass left as they were, and the
// last one this process skipped.
func (s *Store) StoragePassSkipped() (int64, string) {
	var n int64
	_ = s.db.QueryRow(`SELECT COALESCE(SUM(storage_skipped),0) FROM sessions`).Scan(&n)
	if p := s.passNote.Load(); p != nil {
		return n, *p
	}
	return n, ""
}

// releaseBlob drops n references to a blob and deletes it when none is left.
func releaseBlob(tx execer, hs string, n int) error {
	h, err := hex.DecodeString(hs)
	if err != nil {
		return nil
	}
	if _, err := tx.Exec(`UPDATE event_blobs SET refs=refs-? WHERE h=?`, n, h); err != nil {
		return err
	}
	_, err = tx.Exec(`DELETE FROM event_blobs WHERE h=? AND refs<=0`, h)
	return err
}

// countSessionBytes sets a session's storage counters from its rows and marks it done.
func countSessionBytes(tx *sql.Tx, sid string) error {
	var inline, cold int64
	if err := tx.QueryRow(`SELECT COALESCE(SUM(length(CAST(raw AS BLOB))),0) FROM events WHERE session_id=?`, sid).Scan(&inline); err != nil {
		return err
	}
	if err := tx.QueryRow(`SELECT COALESCE(SUM(zsize),0) FROM event_cold WHERE session_id=?`, sid).Scan(&cold); err != nil {
		return err
	}
	rows, err := tx.Query(`SELECT raw FROM events WHERE session_id=? AND instr(raw, '"mado_elided"') > 0`, sid)
	if err != nil {
		return err
	}
	var refs []elidedRef
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return err
		}
		refs = append(refs, elidedRefs([]byte(raw))...)
	}
	rows.Close()
	blob := cold
	for _, r := range refs {
		h, _ := hex.DecodeString(r.H)
		var z int64
		if tx.QueryRow(`SELECT zsize FROM event_blobs WHERE h=?`, h).Scan(&z) == nil {
			blob += z
		}
	}
	_, err = tx.Exec(`UPDATE sessions SET bytes_inline=?, bytes_blob=?, storage_v=?, storage_seq=0 WHERE id=?`, inline, blob, storageCurrent, sid)
	return err
}
