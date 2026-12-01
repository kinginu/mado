package hub

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Economical event storage (DESIGN §34.6). An event above elideEventMin bytes keeps its
// structure inline, but every long string in it (a tool result, a file a tool wrote, a
// thinking block) moves to event_blobs: zlib-compressed, keyed by the sha256 of the
// string, shared by every event that has the same string. The inline row keeps a
// preview of each moved string and a "mado_elided" list of {p: JSON pointer, h: hash,
// n: bytes}. User and assistant text stays inline, so the transcript, the session
// search and the chat digests read the hot table only. Events and the other readers
// that need the original get it back with rehydrate; the transcript view pages stubs
// and loads one event's full body on demand.

const (
	elideEventMin  = 2048     // events up to this size are stored as they are
	elideStringMin = 1024     // strings above this size are moved out
	elideKeepText  = 32 << 10 // user and assistant text up to this size stays inline
	elidePreview   = 240      // runes of a moved string kept inline
)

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
}

// reTopBlock is the pointer of a message's own content block, where a text block is
// the user's or the model's words (a tool_result's nested text is not).
var reTopBlock = regexp.MustCompile(`^/message/content/\d+$`)

func ptrEscape(s string) string { return strings.NewReplacer("~", "~0", "/", "~1").Replace(s) }

func ptrUnescape(s string) string { return strings.NewReplacer("~1", "/", "~0", "~").Replace(s) }

func preview(s string) string {
	if utf8.RuneCountInString(s) <= elidePreview {
		return s
	}
	return string([]rune(s)[:elidePreview]) + "…"
}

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

func elideWalk(v any, ptr string, parts *[]elidedPart) {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			p := ptr + "/" + ptrEscape(k)
			if s, ok := c.(string); ok {
				if len(s) > elideStringMin && !keepInline(x, ptr, k, s) {
					x[k] = preview(s)
					*parts = append(*parts, elidedPart{elidedRef{P: p, N: len(s)}, s})
				}
				continue
			}
			elideWalk(c, p, parts)
		}
	case []any:
		for i, c := range x {
			p := ptr + "/" + strconv.Itoa(i)
			if s, ok := c.(string); ok {
				if len(s) > elideStringMin {
					x[i] = preview(s)
					*parts = append(*parts, elidedPart{elidedRef{P: p, N: len(s)}, s})
				}
				continue
			}
			elideWalk(c, p, parts)
		}
	}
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

// elide returns the inline form of an event and the strings it moved out; raw itself
// when nothing is worth moving.
func elide(raw []byte) ([]byte, []elidedPart) {
	if len(raw) <= elideEventMin || bytes.Contains(raw, markElided) {
		return raw, nil
	}
	obj, ok := decodeObject(raw)
	if !ok {
		return raw, nil
	}
	var parts []elidedPart
	elideWalk(obj, "", &parts)
	if len(parts) == 0 {
		return raw, nil
	}
	refs := make([]elidedRef, len(parts))
	for i := range parts {
		sum := sha256.Sum256([]byte(parts[i].data))
		parts[i].ref.H = hex.EncodeToString(sum[:])
		refs[i] = parts[i].ref
	}
	obj["mado_elided"] = refs
	out := encodeCompact(obj)
	if out == nil || len(out) >= len(raw) {
		return raw, nil
	}
	return out, parts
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
	data := zcompress([]byte(p.data))
	_, err = tx.Exec(`INSERT INTO event_blobs(h, refs, size, zsize, data) VALUES(?,1,?,?,?)`, h, len(p.data), len(data), data)
	return int64(len(data)), err
}

// storeParts writes the blobs of a newly inserted event and counts its bytes on the session.
func storeParts(tx execer, sessionID string, inline, raw int, parts []elidedPart) error {
	var z int64
	for _, p := range parts {
		n, err := putBlob(tx, p)
		if err != nil {
			return err
		}
		z += n
	}
	_, err := tx.Exec(`UPDATE sessions SET bytes_inline=COALESCE(bytes_inline,0)+?, bytes_blob=COALESCE(bytes_blob,0)+?,
		bytes_raw=COALESCE(bytes_raw,0)+? WHERE id=?`, inline, z, raw, sessionID)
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
		return nil, err
	}
	var z []byte
	if err := s.db.QueryRow(`SELECT data FROM event_blobs WHERE h=?`, h).Scan(&z); err != nil {
		return nil, err
	}
	return zdecompress(z)
}

// rehydrate returns the original form of an inline event (with its keys in sorted
// order); an event without moved strings comes back as it is. A missing blob leaves
// its preview.
func (s *Store) rehydrate(raw []byte) []byte {
	if !bytes.Contains(raw, markElided) {
		return raw
	}
	obj, ok := decodeObject(raw)
	if !ok {
		return raw
	}
	refs := elidedRefs(raw)
	if refs == nil {
		return raw
	}
	for _, r := range refs {
		data, err := s.blob(r.H)
		if err != nil {
			continue
		}
		setPointer(obj, r.P, string(data))
	}
	delete(obj, "mado_elided")
	if out := encodeCompact(obj); out != nil {
		return out
	}
	return raw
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

// insertEventTx stores one event (elided when large) unless its seq exists, and counts
// its bytes on the session.
// It returns the inline form, nil when the seq existed.
func insertEventTx(tx *sql.Tx, sessionID string, seq int64, ts string, raw []byte) ([]byte, error) {
	inline, parts := elide(raw)
	res, err := tx.Exec(`INSERT OR IGNORE INTO events(session_id,seq,ts,raw) VALUES(?,?,?,?)`, sessionID, seq, ts, string(inline))
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, nil
	}
	return inline, storeParts(tx, sessionID, len(inline), len(raw), parts)
}

// EventBody is one event in its original form (the transcript's "Show full").
func (s *Store) EventBody(sessionID string, seq int64) ([]byte, error) {
	var raw string
	if err := s.db.QueryRow(`SELECT raw FROM events WHERE session_id=? AND seq=?`, sessionID, seq).Scan(&raw); err != nil {
		return nil, err
	}
	return s.rehydrate([]byte(raw)), nil
}

// storageCursor is the background pass's position: the session it works on and the
// last seq it looked at, per Store.
var storageCursor = struct {
	sync.Mutex
	at map[*Store]struct {
		sid string
		seq int64
	}
}{at: map[*Store]struct {
	sid string
	seq int64
}{}}

// MigrateStorageStep moves the bodies of up to n events of one session stored before
// §34.6 into blobs; when that session is done it counts its bytes and marks it. It
// reports whether there was anything to do. Each step is one short transaction, so the
// hub never rewrites the events table at start-up.
func (s *Store) MigrateStorageStep(n int) (bool, error) {
	storageCursor.Lock()
	cur := storageCursor.at[s]
	storageCursor.Unlock()
	var sid string
	err := s.db.QueryRow(`SELECT id FROM sessions WHERE COALESCE(storage_v,0)=0 ORDER BY (id=?) DESC LIMIT 1`, cur.sid).Scan(&sid)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	after := int64(0)
	if sid == cur.sid {
		after = cur.seq
	}
	rows, err := s.db.Query(`SELECT seq, raw FROM events WHERE session_id=? AND seq>? ORDER BY seq LIMIT ?`, sid, after, n)
	if err != nil {
		return false, err
	}
	evs, err := scanEvents(rows)
	if err != nil {
		return false, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	for _, e := range evs {
		after = e.Seq
		inline, parts := elide(e.Raw)
		if len(parts) == 0 {
			continue
		}
		for _, p := range parts {
			if _, err := putBlob(tx, p); err != nil {
				return false, err
			}
		}
		if _, err := tx.Exec(`UPDATE events SET raw=? WHERE session_id=? AND seq=?`, string(inline), sid, e.Seq); err != nil {
			return false, err
		}
	}
	if len(evs) < n {
		if err := countSessionBytes(tx, sid); err != nil {
			return false, err
		}
		after = 0
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	storageCursor.Lock()
	storageCursor.at[s] = struct {
		sid string
		seq int64
	}{sid, after}
	storageCursor.Unlock()
	return true, nil
}

// countSessionBytes sets a session's storage counters from its rows and marks it done.
func countSessionBytes(tx *sql.Tx, sid string) error {
	var inline int64
	if err := tx.QueryRow(`SELECT COALESCE(SUM(length(CAST(raw AS BLOB))),0) FROM events WHERE session_id=?`, sid).Scan(&inline); err != nil {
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
	var blob, orig int64
	for _, r := range refs {
		h, _ := hex.DecodeString(r.H)
		var z int64
		if tx.QueryRow(`SELECT zsize FROM event_blobs WHERE h=?`, h).Scan(&z) == nil {
			blob += z
		}
		orig += int64(r.N)
	}
	_, err = tx.Exec(`UPDATE sessions SET bytes_inline=?, bytes_blob=?, bytes_raw=?, storage_v=1 WHERE id=?`, inline, blob, inline+orig, sid)
	return err
}
