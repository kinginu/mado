package hub

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/transcripts"
)

// TestStorageMigrationEveryStep runs the pass in small steps over sessions with the rows
// a real database may hold and checks the readers after every step: a step is one
// transaction, so these states are the only ones a process killed mid-pass leaves. It
// covers a live event that filled a hole below older rows (its chunk inside the range
// of a converted one), an older row with the layout-2 marker as a string value, rows
// that do not decode, a row with invalid UTF-8, a row whose blob is lost and a NULL
// row: each is skipped, counted and left as it was, and the pass ends.
func TestStorageMigrationEveryStep(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { st.Close() }()
	newSession := func(layout int) string {
		sid := proto.NewID()
		st.db.Exec(`INSERT INTO sessions(id, owner_sub, state, created_at, storage_v) VALUES(?,?,?,?,?)`, sid, "u", "exited", now(), layout)
		return sid
	}
	realistic := func(seed int64, n int) []string {
		return transcripts.RealisticLines(transcripts.RealisticOptions{Seed: seed, SessionID: fmt.Sprintf("%08x-0000-4000-a000-000000000000", seed),
			CWD: "/w", Start: time.Now().Add(-time.Hour), Lines: n})
	}
	orig := map[string]map[int64][]byte{} // what a reader must get; nil: whatever it got before the pass
	exact := map[evKey]bool{}             // compared byte for byte
	put := func(sid string, seq int64, raw []byte, layout int, want []byte) {
		storeOld(t, st, sid, seq, raw, layout)
		if orig[sid] == nil {
			orig[sid] = map[int64][]byte{}
		}
		orig[sid][seq] = want
	}
	big := strings.Repeat("payload line\n", 400)

	// A: layout 1, a hole at seq 40 that a live event fills after the upgrade, a row
	// naming "mado_cold" with an elided body, a row that is not JSON, invalid UTF-8.
	a := newSession(1)
	ls := realistic(81, 300)
	for i, l := range ls {
		if i+1 != 40 {
			put(a, int64(i+1), []byte(l), 1, []byte(l))
		}
	}
	named := []byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t0","name":"Grep","input":{"pattern":"mado_cold"}},` +
		`{"type":"tool_use","id":"t1","name":"Write","input":{"content":` + quote(big) + `}}]}}`)
	put(a, 1001, named, 1, named)
	notJSON := []byte(`{"type":"user","message":{"content":"` + big[:3000])
	put(a, 1002, notJSON, 1, notJSON)
	exact[evKey{a, 1002}] = true
	badUTF8 := []byte(`{"type":"user","uuid":"u1","message":{"content":[{"type":"tool_result","content":"` + strings.Repeat("ab\xffcd ", 400) + `"}]}}`)
	put(a, 1003, badUTF8, 0, badUTF8)
	exact[evKey{a, 1003}] = true
	if _, err := st.InsertEvent(a, 40, []byte(ls[39])); err != nil {
		t.Fatal(err)
	}
	orig[a][40] = []byte(ls[39])

	// B: layout 0 with malformed rows between good ones.
	b := newSession(0)
	for i, l := range realistic(82, 120) {
		seq := int64(i + 1)
		switch seq {
		case 30:
			put(b, seq, []byte(`not json at all `+big), 0, nil)
			exact[evKey{b, seq}] = true
		case 31:
			put(b, seq, []byte(`["an","array",`+quote(big)+`]`), 0, nil)
			exact[evKey{b, seq}] = true
		default:
			put(b, seq, []byte(l), 0, []byte(l))
		}
	}

	// C: layout 1 with a lost blob: the row keeps its preview, the pass leaves it.
	c := newSession(1)
	for i, l := range realistic(83, 80) {
		put(c, int64(i+1), []byte(l), 1, []byte(l))
	}
	lost := []byte(`{"type":"user","uuid":"u2","message":{"content":[{"type":"tool_result","content":` + quote(big+"lost") + `}]}}`)
	put(c, 1001, lost, 1, nil)
	exact[evKey{c, 1001}] = true
	var lostRaw string
	st.db.QueryRow(`SELECT raw FROM events WHERE session_id=? AND seq=1001`, c).Scan(&lostRaw)
	refs := elidedRefs([]byte(lostRaw))
	if len(refs) != 1 {
		t.Fatalf("lost row: %d refs", len(refs))
	}
	h, _ := hex.DecodeString(refs[0].H)
	st.db.Exec(`DELETE FROM event_blobs WHERE h=?`, h)

	// D: layout 0 with a NULL row (no reader can read it; the pass must not stall on it).
	d := newSession(0)
	for i, l := range realistic(84, 30) {
		put(d, int64(i+1), []byte(l), 0, []byte(l))
	}
	st.db.Exec(`INSERT INTO events(session_id, seq, ts, raw) VALUES(?,?,?,NULL)`, d, 1001, now())

	sids := []string{a, b, c}
	before := map[evKey][]byte{}
	for _, sid := range sids {
		evs, err := st.Events(sid, 0, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range evs {
			before[evKey{sid, e.Seq}] = e.Raw
			if w := orig[sid][e.Seq]; w != nil && !sameJSON(e.Raw, w) {
				t.Fatalf("before the pass: %s seq %d differs", sid, e.Seq)
			}
		}
	}
	same := func(k evKey, got, want []byte) bool {
		if exact[k] {
			return bytes.Equal(got, want)
		}
		return sameJSON(got, want)
	}
	check := func(what string) {
		t.Helper()
		for _, sid := range sids {
			seqs := make([]int64, 0, len(orig[sid]))
			for q := int64(1); q <= 1003; q++ {
				if _, ok := orig[sid][q]; ok {
					seqs = append(seqs, q)
				}
			}
			want := func(q int64) []byte {
				if w := orig[sid][q]; w != nil {
					return w
				}
				return before[evKey{sid, q}]
			}
			// The readers that need originals, a page at a time.
			var got []int64
			for after := int64(0); ; {
				evs, err := st.Events(sid, after, 37)
				if err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				if len(evs) == 0 {
					break
				}
				for _, e := range evs {
					got = append(got, e.Seq)
					if k := (evKey{sid, e.Seq}); !same(k, e.Raw, want(e.Seq)) {
						t.Fatalf("%s: %s seq %d differs:\n got %.300q\nwant %.300q", what, sid, e.Seq, e.Raw, want(e.Seq))
					}
				}
				after = evs[len(evs)-1].Seq
			}
			if fmt.Sprint(got) != fmt.Sprint(seqs) {
				t.Fatalf("%s: %s originals list seqs %v, want %v", what, sid, got, seqs)
			}
			// The transcript: lite pages from the end, then "Show full" of each event.
			got = got[:0]
			for bf := int64(0); ; {
				evs, more, err := st.EventsBeforeLite(sid, bf, 23)
				if err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				for i := len(evs) - 1; i >= 0; i-- {
					got = append([]int64{evs[i].Seq}, got...)
				}
				if !more || len(evs) == 0 {
					break
				}
				bf = evs[0].Seq
			}
			if fmt.Sprint(got) != fmt.Sprint(seqs) {
				t.Fatalf("%s: %s transcript lists seqs %v, want %v", what, sid, got, seqs)
			}
			for _, q := range seqs {
				body, err := st.EventBody(sid, q)
				if err != nil || !same(evKey{sid, q}, body, want(q)) {
					t.Fatalf("%s: Show full of %s seq %d: %v\n got %.300q\nwant %.300q", what, sid, q, err, body, want(q))
				}
			}
		}
		checkBlobRefsExcept(t, st, refs[0].H)
	}
	check("before the pass")
	steps := 0
	for {
		more, err := st.MigrateStorageStep(17)
		if err != nil {
			t.Fatalf("step %d: %v", steps, err)
		}
		merged, err := st.CompactColdStep()
		if err != nil {
			t.Fatalf("step %d: compaction: %v", steps, err)
		}
		steps++
		check(fmt.Sprintf("after step %d", steps))
		if steps%9 == 0 { // a restart now and then
			st.Close()
			if st, err = OpenStore(path); err != nil {
				t.Fatal(err)
			}
		}
		if !more && !merged {
			break
		}
		if steps > 500 {
			t.Fatal("the pass does not end")
		}
	}
	var pending int
	st.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE storage_v<?`, storageCurrent).Scan(&pending)
	if pending != 0 {
		t.Fatalf("%d sessions not converted after %d steps", pending, steps)
	}
	var cold int
	st.db.QueryRow(`SELECT COUNT(*) FROM events WHERE session_id IN (?,?,?,?) AND instr(raw, '"mado_cold":1') > 0`, a, b, c, d).Scan(&cold)
	if cold < 400 {
		t.Fatalf("only %d rows converted", cold)
	}
	t.Logf("%d steps", steps)
}

// TestStorageMigrationSkipsMalformedRows: rows the pass cannot convert are counted and
// reported, left as they were, and do not stop the session's conversion.
func TestStorageMigrationSkipsMalformedRows(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sid := proto.NewID()
	st.db.Exec(`INSERT INTO sessions(id, owner_sub, state, created_at, storage_v) VALUES(?,?,?,?,0)`, sid, "u", "exited", now())
	big := strings.Repeat("x", 3000)
	good := []byte(`{"type":"user","uuid":"u1","message":{"content":[{"type":"tool_result","content":"` + big + `"}]}}`)
	rows := [][]byte{good, []byte(`{"broken":` + big), nil, []byte(`{"type":"user","message":{"content":"a\xffb` + big + `"}}`), good}
	for i, r := range rows {
		var v any
		if r != nil {
			v = string(r)
		}
		st.db.Exec(`INSERT INTO events(session_id, seq, ts, raw) VALUES(?,?,?,?)`, sid, i+1, now(), v)
	}
	for i := 0; ; i++ {
		more, err := st.MigrateStorageStep(2)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
		if i > 20 {
			t.Fatal("the pass does not end")
		}
	}
	var v int
	st.db.QueryRow(`SELECT storage_v FROM sessions WHERE id=?`, sid).Scan(&v)
	if v != storageCurrent {
		t.Fatalf("storage_v %d", v)
	}
	for i, r := range rows {
		var got *string
		st.db.QueryRow(`SELECT raw FROM events WHERE session_id=? AND seq=?`, sid, i+1).Scan(&got)
		switch {
		case r == nil:
			if got != nil {
				t.Fatalf("seq %d: NULL became %q", i+1, *got)
			}
		case bytes.Equal(r, good):
			if got == nil || !strings.Contains(*got, `"mado_cold":1`) {
				t.Fatalf("seq %d not converted", i+1)
			}
		default:
			if got == nil || *got != string(r) {
				t.Fatalf("seq %d changed", i+1)
			}
		}
	}
	n, last := st.StoragePassSkipped()
	if n != 3 || !strings.Contains(last, sid) {
		t.Fatalf("skipped %d, last %q; want 3 naming the session", n, last)
	}
	// The live path keeps such events byte for byte as well.
	for i, raw := range [][]byte{rows[3], []byte(`{"type":"user","message":{"content":"` + big + `"}} trailing`)} {
		seq := int64(100 + i)
		if _, err := st.InsertEvent(sid, seq, raw); err != nil {
			t.Fatal(err)
		}
		if got, err := st.EventBody(sid, seq); err != nil || !bytes.Equal(got, raw) {
			t.Fatalf("live seq %d: %v, changed: %t", seq, err, !bytes.Equal(got, raw))
		}
	}
}

func quote(s string) string { return string(encodeCompact(s)) }
