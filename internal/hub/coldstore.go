package hub

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/render"
)

// Storage layout 2 (DESIGN §34.6). An event over coldMin bytes is split in two:
//
//   - inline (events.raw): a lite form for the transcript, humanTurn, the digests, the
//     usage readers and the SQL markers: the structure with strings over litePreviewMin
//     cut to a preview, user and model text kept whole (up to elideKeepText), the
//     transcript envelope, toolUseResult and thinking signatures dropped, and
//     "mado_cold":1;
//   - cold: what the lite form lacks (a delta: dropped keys, the whole strings behind
//     previews), compressed together with its neighbours in event_cold chunks. Strings
//     over coldBlobMin go to the shared event_blobs (a base64 image as its bytes), and a
//     toolUseResult string that repeats the tool_result (as is, without cat -n line
//     numbers, or as a part of it) becomes a "mado_same" reference.
//
// Rehydration merges the delta into the lite form, puts the blobs back and resolves the
// references. Rows of layout 0 (raw) and 1 (elided, blobs only) stay readable; the
// background pass converts them (MigrateStorageStep).

const (
	coldMin          = 160       // events up to this size stay as they are
	litePreviewMin   = 640       // strings above this size are cut in the lite form
	litePreview      = 600       // runes kept of a cut string (render.maxResult)
	coldBlobMin      = 4 << 10   // strings above this size go to the shared blobs
	sameMin          = 64        // toolUseResult strings checked against the tool_result
	coldChunkMax     = 256 << 10 // raw bytes of one cold chunk
	coldSmall        = 64 << 10  // chunks under this size are merged by the compactor
	coldMergeAtLeast = 8         // small chunks of a session before the compactor merges them
	bookkeepingKeep  = 48        // longer strings of a bookkeeping line stay out of its lite form
)

const coldSchema = `
CREATE TABLE IF NOT EXISTS event_cold(session_id TEXT NOT NULL, last_seq INTEGER NOT NULL, first_seq INTEGER NOT NULL,
  n INTEGER NOT NULL, size INTEGER NOT NULL, zsize INTEGER NOT NULL, data BLOB NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS event_cold_seq ON event_cold(session_id, last_seq);
CREATE INDEX IF NOT EXISTS event_cold_small ON event_cold(session_id, last_seq) WHERE size < 65536;
`

var coldMigrations = []string{
	`ALTER TABLE event_blobs ADD COLUMN enc INTEGER NOT NULL DEFAULT 0`, // 1: base64 stored as its bytes
	`ALTER TABLE sessions ADD COLUMN storage_seq INTEGER DEFAULT 0`,     // the pass's progress in a session
	`ALTER TABLE sessions ADD COLUMN storage_skipped INTEGER DEFAULT 0`, // rows the pass left as they were
}

var (
	markCold  = []byte(`"mado_cold"`)
	markArray = []byte(`"mado_a"`)
	// errColdGone: a chunk to merge was removed meanwhile (its session deleted).
	errColdGone = errors.New("cold chunk gone")
)

// envelopeKeys are transcript bookkeeping fields left out of the lite form.
var envelopeKeys = []string{"uuid", "parentUuid", "logicalParentUuid", "sessionId", "timestamp", "cwd", "version", "gitBranch",
	"userType", "entrypoint", "slug", "promptId", "requestId", "toolUseResult"}

// sameRef: the string at P equals (X "") or is part of (X "sub", at byte O, N bytes) the
// string at F, or equals it without cat -n line numbers (X "catn").
type sameRef struct {
	P string `json:"p"`
	F string `json:"f"`
	X string `json:"x,omitempty"`
	O int    `json:"o,omitempty"`
	N int    `json:"n,omitempty"`
}

type encoded struct {
	lite  []byte
	cold  []byte // nil: the event is stored as it is
	parts []elidedPart
}

// encodeEvent is the layout-2 form of one event.
func encodeEvent(raw []byte) encoded {
	if len(raw) <= coldMin || bytes.Contains(raw, markElided) || bytes.Contains(raw, markCold) || bytes.Contains(raw, markArray) ||
		!reencodable(raw) {
		return encoded{lite: raw}
	}
	obj, ok := decodeObject(raw)
	if !ok {
		return encoded{lite: raw}
	}
	// The original: repeated tool output by reference, long strings to blobs.
	var same []sameRef
	if tur, ok := obj["toolUseResult"]; ok {
		if srcs := toolResultStrings(obj); len(srcs) > 0 {
			sameWalk(tur, "/toolUseResult", srcs, &same)
		}
	}
	var parts []elidedPart
	blobWalk(obj, "", &parts)
	// The lite form, from the original again.
	lite, _ := decodeObject(raw)
	cutAny := false
	for _, k := range envelopeKeys {
		delete(lite, k)
	}
	switch typ, _ := lite["type"].(string); {
	case render.TranscriptBookkeeping(typ):
		// Hidden by default: its short fields are enough for the one-line notice.
		shortScalars(lite)
	case typ == "attachment":
		// A compact notice (its kind and names); the body is behind "Show full".
		if a, ok := lite["attachment"].(map[string]any); ok && shortScalars(a) {
			cutAny = true
		}
	}
	dropKey(lite, "signature") // of thinking blocks: opaque, never shown
	cut := cutAny
	liteWalk(lite, "", &cut)
	// The cold delta: what the original has and the lite form does not.
	d, _ := diffJSON(obj, lite)
	delta, _ := d.(map[string]any)
	if delta == nil {
		delta = map[string]any{}
	}
	if len(same) > 0 {
		delta["mado_same"] = same
	}
	cold := encodeCompact(delta)
	if cold == nil {
		return encoded{lite: raw}
	}
	if len(parts) > 0 || cut {
		refs := make([]elidedRef, len(parts))
		for i := range parts {
			refs[i] = parts[i].ref
		}
		lite["mado_elided"] = refs
	}
	lite["mado_cold"] = 1
	return encoded{lite: encodeCompact(lite), cold: cold, parts: parts}
}

// reencodable: raw survives a decode and encode with its content intact. Invalid UTF-8
// would come back as U+FFFD and anything after the first value would be dropped.
func reencodable(raw []byte) bool {
	return utf8.Valid(raw) && json.Valid(raw) && bytes.HasPrefix(bytes.TrimLeft(raw, " \t\r\n"), []byte("{"))
}

// diffJSON is what o has that l lacks, and whether they are equal. Objects give an
// object of the differing keys, arrays of the same length an object of the differing
// indexes with "mado_a", anything else o itself.
func diffJSON(o, l any) (any, bool) {
	switch ox := o.(type) {
	case map[string]any:
		lx, ok := l.(map[string]any)
		if !ok {
			return o, false
		}
		d := map[string]any{}
		for k, ov := range ox {
			lv, ok := lx[k]
			if !ok {
				d[k] = ov
				continue
			}
			if sub, eq := diffJSON(ov, lv); !eq {
				d[k] = sub
			}
		}
		return d, len(d) == 0
	case []any:
		lx, ok := l.([]any)
		if !ok || len(lx) != len(ox) {
			return o, false
		}
		d := map[string]any{"mado_a": len(ox)}
		for i := range ox {
			if sub, eq := diffJSON(ox[i], lx[i]); !eq {
				d[strconv.Itoa(i)] = sub
			}
		}
		return d, len(d) == 1
	}
	if o == l {
		return nil, true
	}
	return o, false
}

// mergeJSON applies a diffJSON delta to l.
func mergeJSON(l, d any) any {
	dx, ok := d.(map[string]any)
	if !ok {
		return d
	}
	if _, arr := dx["mado_a"]; arr {
		lx, ok := l.([]any)
		if !ok {
			return d
		}
		for k, dv := range dx {
			if i, err := strconv.Atoi(k); err == nil && i >= 0 && i < len(lx) {
				lx[i] = mergeJSON(lx[i], dv)
			}
		}
		return lx
	}
	lx, ok := l.(map[string]any)
	if !ok {
		return d
	}
	for k, dv := range dx {
		lx[k] = mergeJSON(lx[k], dv)
	}
	return lx
}

// shortScalars keeps only an object's short scalar fields; it reports whether it
// dropped anything.
func shortScalars(m map[string]any) bool {
	dropped := false
	for k, v := range m {
		switch x := v.(type) {
		case map[string]any, []any:
			delete(m, k)
			dropped = true
		case string:
			if len(x) > bookkeepingKeep {
				delete(m, k)
				dropped = true
			}
		}
	}
	return dropped
}

// dropKey deletes a key at every depth.
func dropKey(v any, key string) {
	switch x := v.(type) {
	case map[string]any:
		delete(x, key)
		for _, c := range x {
			dropKey(c, key)
		}
	case []any:
		for _, c := range x {
			dropKey(c, key)
		}
	}
}

// toolResultStrings maps the pointers of a user line's tool_result bodies to their text.
func toolResultStrings(obj map[string]any) map[string]string {
	msg, _ := obj["message"].(map[string]any)
	content, _ := msg["content"].([]any)
	out := map[string]string{}
	for i, c := range content {
		b, _ := c.(map[string]any)
		if b["type"] != "tool_result" {
			continue
		}
		p := "/message/content/" + strconv.Itoa(i) + "/content"
		switch v := b["content"].(type) {
		case string:
			out[p] = v
		case []any:
			for j, x := range v {
				xb, _ := x.(map[string]any)
				if s, ok := xb["text"].(string); ok {
					out[p+"/"+strconv.Itoa(j)+"/text"] = s
				}
				if src, ok := xb["source"].(map[string]any); ok {
					if s, ok := src["data"].(string); ok {
						out[p+"/"+strconv.Itoa(j)+"/source/data"] = s
					}
				}
			}
		}
	}
	for k, v := range out {
		if len(v) < sameMin {
			delete(out, k)
		}
	}
	return out
}

var reCatN = regexp.MustCompile(`(?m)^ *\d+(\x{2192}|\t)`)

// stripCatN removes the line numbers a Read result carries.
func stripCatN(s string) string { return reCatN.ReplaceAllString(s, "") }

// sameWalk replaces strings of v that repeat a tool_result body by references.
func sameWalk(v any, ptr string, srcs map[string]string, out *[]sameRef) {
	match := func(s string) (sameRef, bool) {
		if len(s) < sameMin {
			return sameRef{}, false
		}
		for f, src := range srcs {
			if s == src {
				return sameRef{F: f}, true
			}
		}
		for f, src := range srcs {
			if i := strings.Index(src, s); i >= 0 {
				return sameRef{F: f, X: "sub", O: i, N: len(s)}, true
			}
			if strings.ContainsAny(src, "→\t") {
				if st := stripCatN(src); st == s || strings.TrimSuffix(st, "\n") == s {
					if resolveSame(src, sameRef{X: "catn", N: len(s)}) == s {
						return sameRef{F: f, X: "catn", N: len(s)}, true
					}
				}
			}
		}
		return sameRef{}, false
	}
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			p := ptr + "/" + ptrEscape(k)
			if s, ok := c.(string); ok {
				if r, ok := match(s); ok {
					r.P = p
					*out = append(*out, r)
					x[k] = ""
				}
				continue
			}
			sameWalk(c, p, srcs, out)
		}
	case []any:
		for i, c := range x {
			p := ptr + "/" + strconv.Itoa(i)
			if s, ok := c.(string); ok {
				if r, ok := match(s); ok {
					r.P = p
					*out = append(*out, r)
					x[i] = ""
				}
				continue
			}
			sameWalk(c, p, srcs, out)
		}
	}
}

// resolveSame is the string a reference stands for, given its source.
func resolveSame(src string, r sameRef) string {
	switch r.X {
	case "sub":
		if r.O < 0 || r.O+r.N > len(src) {
			return ""
		}
		return src[r.O : r.O+r.N]
	case "catn":
		s := stripCatN(src)
		if len(s) > r.N {
			s = s[:r.N]
		}
		return s
	}
	return src
}

// isBase64 reports a string that round-trips through standard base64.
func isBase64(s string) ([]byte, bool) {
	if len(s)%4 != 0 {
		return nil, false
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || base64.StdEncoding.EncodeToString(b) != s {
		return nil, false
	}
	return b, true
}

// blobWalk moves strings over coldBlobMin to blobs (blanked in place).
func blobWalk(v any, ptr string, parts *[]elidedPart) {
	take := func(p, key, s string) bool {
		if len(s) <= coldBlobMin {
			return false
		}
		part := elidedPart{ref: elidedRef{P: p, N: len(s)}, data: s}
		if key == "data" || key == "base64" {
			if _, ok := isBase64(s); ok {
				part.enc = 1
			}
		}
		sum := sha256.Sum256([]byte(s))
		part.ref.H = hex.EncodeToString(sum[:])
		*parts = append(*parts, part)
		return true
	}
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			p := ptr + "/" + ptrEscape(k)
			if s, ok := c.(string); ok {
				if !keepInline(x, ptr, k, s) && take(p, k, s) { // kept text is in the lite row
					x[k] = ""
				}
				continue
			}
			blobWalk(c, p, parts)
		}
	case []any:
		for i, c := range x {
			p := ptr + "/" + strconv.Itoa(i)
			if s, ok := c.(string); ok {
				if take(p, "", s) {
					x[i] = ""
				}
				continue
			}
			blobWalk(c, p, parts)
		}
	}
}

// liteWalk cuts long strings to previews, except the user's and the model's text.
func liteWalk(v any, ptr string, cut *bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			p := ptr + "/" + ptrEscape(k)
			if s, ok := c.(string); ok {
				if len(s) > litePreviewMin && !keepInline(x, ptr, k, s) {
					n := litePreview
					if k == "thinking" {
						n = 120 // the transcript shows 120 runes of thinking collapsed
					}
					x[k], *cut = previewN(s, n), true
				}
				continue
			}
			liteWalk(c, p, cut)
		}
	case []any:
		for i, c := range x {
			if s, ok := c.(string); ok {
				if len(s) > litePreviewMin {
					x[i], *cut = previewN(s, litePreview), true
				}
				continue
			}
			liteWalk(c, ptr+"/"+strconv.Itoa(i), cut)
		}
	}
}

func previewN(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// --- cold chunks

type coldRec struct {
	seq  int64
	data []byte
}

// coldBatch collects the cold originals of one transaction for one session.
type coldBatch struct {
	sid  string
	recs []coldRec
}

func (b *coldBatch) add(seq int64, data []byte) { b.recs = append(b.recs, coldRec{seq, data}) }

// flush writes the records in chunks of at most coldChunkMax raw bytes.
func (b *coldBatch) flush(tx execer) error {
	var cur []coldRec
	n := 0
	for i, r := range b.recs {
		cur = append(cur, r)
		n += len(r.data)
		if n >= coldChunkMax || i == len(b.recs)-1 {
			if err := writeChunk(tx, b.sid, cur); err != nil {
				return err
			}
			cur, n = nil, 0
		}
	}
	b.recs = nil
	return nil
}

func packChunk(recs []coldRec) (raw, z []byte) {
	var buf bytes.Buffer
	var tmp [binary.MaxVarintLen64]byte
	for _, r := range recs {
		buf.Write(tmp[:binary.PutUvarint(tmp[:], uint64(r.seq-recs[0].seq))])
		buf.Write(tmp[:binary.PutUvarint(tmp[:], uint64(len(r.data)))])
		buf.Write(r.data)
	}
	var zb bytes.Buffer
	w, _ := zlib.NewWriterLevel(&zb, zlib.BestCompression)
	_, _ = w.Write(buf.Bytes())
	_ = w.Close()
	return buf.Bytes(), zb.Bytes()
}

func unpackChunk(first int64, z []byte) (map[int64][]byte, error) {
	zr, err := zlib.NewReader(bytes.NewReader(z))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	raw, err := io.ReadAll(io.LimitReader(zr, 256<<20))
	if err != nil {
		return nil, err
	}
	out := map[int64][]byte{}
	r := bytes.NewReader(raw)
	for r.Len() > 0 {
		d, err := binary.ReadUvarint(r)
		if err != nil {
			return nil, err
		}
		n, err := binary.ReadUvarint(r)
		if err != nil || n > uint64(r.Len()) {
			return nil, errors.New("bad cold chunk")
		}
		b := make([]byte, n)
		_, _ = io.ReadFull(r, b)
		out[first+int64(d)] = b
	}
	return out, nil
}

// writeChunk stores records (ascending seqs) as one chunk and counts it on the session.
func writeChunk(tx execer, sid string, recs []coldRec) error {
	if len(recs) == 0 {
		return nil
	}
	raw, z := packChunk(recs)
	first, last := recs[0].seq, recs[len(recs)-1].seq
	if _, err := tx.Exec(`INSERT INTO event_cold(session_id, last_seq, first_seq, n, size, zsize, data) VALUES(?,?,?,?,?,?,?)`,
		sid, last, first, len(recs), len(raw), len(z), z); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE sessions SET bytes_blob=COALESCE(bytes_blob,0)+? WHERE id=?`, len(z), sid)
	return err
}

// coldCache keeps the last chunk read, so paging through a session reads each once.
type coldCache struct {
	sid         string
	first, last int64
	recs        map[int64][]byte
}

func (s *Store) coldRecord(c *coldCache, sid string, seq int64) ([]byte, bool) {
	if c == nil {
		c = &coldCache{}
	}
	if c.recs != nil && c.sid == sid && seq >= c.first && seq <= c.last {
		if b, ok := c.recs[seq]; ok {
			return b, true
		}
	}
	// Ranges may overlap: a live event that filled a hole has its own chunk inside the
	// range the pass later wrote around it, so try every chunk whose range holds seq.
	rows, err := s.db.Query(`SELECT first_seq, last_seq FROM event_cold WHERE session_id=? AND last_seq>=? AND first_seq<=? ORDER BY last_seq`,
		sid, seq, seq)
	if err != nil {
		return nil, false
	}
	var cand [][2]int64
	for rows.Next() {
		var r [2]int64
		if rows.Scan(&r[0], &r[1]) == nil {
			cand = append(cand, r)
		}
	}
	rows.Close()
	for _, r := range cand {
		var z []byte
		if s.db.QueryRow(`SELECT data FROM event_cold WHERE session_id=? AND last_seq=?`, sid, r[1]).Scan(&z) != nil {
			continue
		}
		recs, err := unpackChunk(r[0], z)
		if err != nil {
			continue
		}
		if b, ok := recs[seq]; ok {
			c.sid, c.first, c.last, c.recs = sid, r[0], r[1], recs
			return b, true
		}
	}
	return nil, false
}

// rehydrateEv returns an event in its original form whatever its layout.
func (s *Store) rehydrateEv(c *coldCache, sid string, seq int64, raw []byte) []byte {
	if !bytes.Contains(raw, markCold) {
		return s.rehydrate(raw)
	}
	var marker struct {
		Cold   json.Number `json:"mado_cold"`
		Elided []elidedRef `json:"mado_elided"`
	}
	if json.Unmarshal(raw, &marker) != nil || marker.Cold == "" {
		return s.rehydrate(raw) // an older row whose text names the marker
	}
	cold, ok := s.coldRecord(c, sid, seq)
	if !ok {
		return raw // the lite form is better than nothing
	}
	delta, ok := decodeObject(cold)
	lite, ok2 := decodeObject(raw)
	if !ok || !ok2 {
		return raw
	}
	same, hasSame := delta["mado_same"]
	delete(delta, "mado_same")
	delete(lite, "mado_cold")
	delete(lite, "mado_elided")
	obj, _ := mergeJSON(lite, delta).(map[string]any)
	if obj == nil {
		return raw
	}
	for _, r := range marker.Elided {
		if data, err := s.blob(r.H); err == nil {
			setPointer(obj, r.P, string(data))
		}
	}
	if hasSame {
		b, _ := json.Marshal(same)
		var refs []sameRef
		_ = json.Unmarshal(b, &refs)
		for _, r := range refs {
			if src, ok := getPointer(obj, r.F).(string); ok {
				setPointer(obj, r.P, resolveSame(src, r))
			}
		}
	}
	if out := encodeCompact(obj); out != nil {
		return out
	}
	return raw
}

// getPointer is the value at a JSON pointer, nil when absent.
func getPointer(v any, ptr string) any {
	for _, p := range strings.Split(strings.TrimPrefix(ptr, "/"), "/") {
		switch x := v.(type) {
		case map[string]any:
			v = x[ptrUnescape(p)]
		case []any:
			n, err := strconv.Atoi(p)
			if err != nil || n < 0 || n >= len(x) {
				return nil
			}
			v = x[n]
		default:
			return nil
		}
	}
	return v
}

// storeEventTx writes one event in layout 2: its lite row, its blobs and its cold
// original (into cb, or a chunk of its own when cb is nil). It returns the lite row,
// nil when the seq existed.
func storeEventTx(tx *sql.Tx, sid string, seq int64, ts string, raw []byte, cb *coldBatch) ([]byte, error) {
	enc := encodeEvent(raw)
	res, err := tx.Exec(`INSERT OR IGNORE INTO events(session_id,seq,ts,raw) VALUES(?,?,?,?)`, sid, seq, ts, string(enc.lite))
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, nil
	}
	if err := storeParts(tx, sid, len(enc.lite), len(raw), enc.parts, tsMS(ts)); err != nil {
		return nil, err
	}
	if enc.cold != nil {
		if cb != nil {
			cb.add(seq, enc.cold)
		} else if err := writeChunk(tx, sid, []coldRec{{seq, enc.cold}}); err != nil {
			return nil, err
		}
	}
	return enc.lite, nil
}

// releaseCold drops a session's cold chunks (DeleteSession).
func releaseCold(tx *sql.Tx, sid string) error {
	_, err := tx.Exec(`DELETE FROM event_cold WHERE session_id=?`, sid)
	return err
}

// CompactColdStep merges the small chunks of one session (live sessions and small
// batches write a chunk per event or batch) into chunks of up to coldChunkMax. It
// reports whether it did anything.
func (s *Store) CompactColdStep() (bool, error) {
	cand, err := s.db.Query(`SELECT session_id, COUNT(*) FROM event_cold WHERE size < 65536 GROUP BY session_id HAVING COUNT(*) >= ? LIMIT 100`,
		coldMergeAtLeast)
	if err != nil {
		return false, err
	}
	var sid string
	var small int
	coldFutile.Lock()
	for cand.Next() {
		var id string
		var n int
		if cand.Scan(&id, &n) == nil && coldFutile.at[s][id] != n {
			sid, small = id, n
			break
		}
	}
	coldFutile.Unlock()
	cand.Close()
	if sid == "" {
		return false, nil
	}
	rows, err := s.db.Query(`SELECT last_seq, first_seq, size, zsize, data FROM event_cold WHERE session_id=? ORDER BY last_seq LIMIT 2000`, sid)
	if err != nil {
		return false, err
	}
	type chunk struct {
		last, first, size, zsize int64
		data                     []byte
	}
	var all []chunk
	for rows.Next() {
		var c chunk
		if err := rows.Scan(&c.last, &c.first, &c.size, &c.zsize, &c.data); err != nil {
			rows.Close()
			return false, err
		}
		all = append(all, c)
	}
	rows.Close()
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	merged := false
	merge := func(run []chunk) error {
		if len(run) < 2 {
			return nil
		}
		merged = true
		var recs []coldRec
		var freed int64
		for _, c := range run {
			m, err := unpackChunk(c.first, c.data)
			if err != nil {
				return err
			}
			for q, b := range m {
				recs = append(recs, coldRec{q, b})
			}
			freed += c.zsize
			res, err := tx.Exec(`DELETE FROM event_cold WHERE session_id=? AND last_seq=?`, sid, c.last)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return errColdGone
			}
		}
		sortRecs(recs)
		if _, err := tx.Exec(`UPDATE sessions SET bytes_blob=MAX(COALESCE(bytes_blob,0)-?,0) WHERE id=?`, freed, sid); err != nil {
			return err
		}
		return writeChunk(tx, sid, recs)
	}
	var run []chunk
	var n int64
	for _, c := range all {
		if c.size >= coldSmall || n+c.size > coldChunkMax {
			if err := merge(run); errors.Is(err, errColdGone) {
				return true, nil // changed meanwhile (a deletion): the next step looks again
			} else if err != nil {
				return false, err
			}
			run, n = nil, 0
			if c.size >= coldSmall {
				continue
			}
		}
		run, n = append(run, c), n+c.size
	}
	if err := merge(run); errors.Is(err, errColdGone) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	if !merged {
		// Small chunks between large ones: nothing to merge until the count changes.
		coldFutile.Lock()
		if coldFutile.at[s] == nil {
			coldFutile.at[s] = map[string]int{}
		}
		coldFutile.at[s][sid] = small
		coldFutile.Unlock()
		return true, nil
	}
	return true, tx.Commit()
}

// coldFutile remembers, per Store, sessions whose small chunks could not be merged and
// how many there were then.
var coldFutile = struct {
	sync.Mutex
	at map[*Store]map[string]int
}{at: map[*Store]map[string]int{}}

func sortRecs(r []coldRec) { sort.Slice(r, func(i, j int) bool { return r[i].seq < r[j].seq }) }
