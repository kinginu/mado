package hub

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/transcripts"
)

// storeOld writes an event as an older hub did: layout 1 (strings over 1 KiB in blobs,
// the first §34.6 release) or layout 0 (the raw row).
func storeOld(t *testing.T, st *Store, sid string, seq int64, raw []byte, layout int) {
	t.Helper()
	inline, parts := raw, []elidedPart(nil)
	if layout == 1 {
		inline, parts = elide(raw)
	}
	if _, err := st.db.Exec(`INSERT INTO events(session_id, seq, ts, raw) VALUES(?,?,?,?)`, sid, seq, now(), string(inline)); err != nil {
		t.Fatal(err)
	}
	if layout == 1 {
		if err := storeParts(st.db, sid, len(inline), len(raw), parts, 0); err != nil {
			t.Fatal(err)
		}
	}
}

// checkBlobRefs: every blob's count equals the references the rows hold.
func checkBlobRefs(t *testing.T, st *Store) {
	t.Helper()
	checkBlobRefsExcept(t, st, "")
}

// checkBlobRefsExcept is checkBlobRefs for a database whose blob lost is gone.
func checkBlobRefsExcept(t *testing.T, st *Store, lost string) {
	t.Helper()
	want := map[string]int{}
	rows, _ := st.db.Query(`SELECT raw FROM events WHERE instr(raw, '"mado_elided"') > 0`)
	for rows.Next() {
		var raw []byte
		rows.Scan(&raw)
		for _, r := range elidedRefs(raw) {
			want[r.H]++
		}
	}
	rows.Close()
	got := map[string]int{}
	rows, _ = st.db.Query(`SELECT hex(h), refs FROM event_blobs`)
	for rows.Next() {
		var h string
		var n int
		rows.Scan(&h, &n)
		got[toLowerHex(h)] = n
	}
	rows.Close()
	for h, n := range want {
		if h != lost && got[h] != n {
			t.Fatalf("blob %s: refs %d, referenced %d times", h[:12], got[h], n)
		}
	}
	for h, n := range got {
		if want[h] == 0 {
			t.Fatalf("blob %s with %d refs is referenced by no row", h[:12], n)
		}
	}
}

func toLowerHex(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'F' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// TestStorageMigrationFromOlderLayouts: a database written in layouts 0 and 1 reads
// at once, converts in the background step by step, survives restarts in the middle
// and live inserts, and gives back every event as it was.
func TestStorageMigrationFromOlderLayouts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	orig := map[string][][]byte{}
	var sids []string
	var origBytes int64
	for i := 0; i < 6; i++ {
		sid := proto.NewID()
		layout := 1
		if i >= 4 {
			layout = 0
		}
		st.db.Exec(`INSERT INTO sessions(id, owner_sub, state, created_at, storage_v) VALUES(?,?,?,?,?)`, sid, "u", "exited", now(), layout)
		ls := transcripts.RealisticLines(transcripts.RealisticOptions{Seed: int64(70 + i), SessionID: fmt.Sprintf("%08x-0000-4000-a000-000000000000", i),
			CWD: "/w", Start: time.Now().Add(-time.Hour), Lines: 500})
		for j, l := range ls {
			storeOld(t, st, sid, int64(j+1), []byte(l), layout)
			orig[sid] = append(orig[sid], []byte(l))
			origBytes += int64(len(l))
		}
		sids = append(sids, sid)
	}
	checkAll := func(st *Store, what string) {
		t.Helper()
		for _, sid := range sids {
			evs, err := st.Events(sid, 0, 1<<20)
			if err != nil || len(evs) != len(orig[sid]) {
				t.Fatalf("%s: %d events of %d (%v)", what, len(evs), len(orig[sid]), err)
			}
			for i, e := range evs {
				if !sameJSON(e.Raw, orig[sid][i]) {
					t.Fatalf("%s: %s seq %d differs:\n got %.300s\nwant %.300s", what, sid, e.Seq, e.Raw, orig[sid][i])
				}
			}
		}
		checkBlobRefs(t, st)
	}
	checkAll(st, "before the pass")
	var stepTime time.Duration
	steps := 0
	step := func(st *Store) bool {
		t0 := time.Now()
		more, err := st.MigrateStorageStep(storagePassStep)
		if err != nil {
			t.Fatal(err)
		}
		merged, err := st.CompactColdStep()
		if err != nil {
			t.Fatal(err)
		}
		stepTime += time.Since(t0)
		steps++
		return more || merged
	}
	for i := 0; i < 7; i++ {
		step(st)
	}
	// A live event arrives in a session the pass is converting.
	live := []byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"live while converting"}]}}`)
	if _, err := st.InsertEvent(sids[0], int64(len(orig[sids[0]])+1), live); err != nil {
		t.Fatal(err)
	}
	orig[sids[0]] = append(orig[sids[0]], live)
	checkAll(st, "half way")
	// The hub stops in the middle and starts again on the same file.
	st.Close()
	if st, err = OpenStore(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkAll(st, "after a restart")
	for i := 0; step(st); i++ {
		if i > 1000 {
			t.Fatal("the pass does not end")
		}
	}
	checkAll(st, "after the pass")
	var pending, v0 int
	st.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE storage_v<?`, storageCurrent).Scan(&pending)
	if pending != 0 {
		t.Fatalf("%d sessions not converted", pending)
	}
	for _, sid := range sids {
		var inline, rows, raw int64
		st.db.QueryRow(`SELECT bytes_inline, bytes_raw, (SELECT SUM(length(CAST(raw AS BLOB))) FROM events WHERE session_id=?) FROM sessions WHERE id=?`,
			sid, sid).Scan(&inline, &raw, &rows)
		if inline != rows || raw == 0 {
			t.Fatalf("counters of %s: inline %d (rows %d), raw %d", sid, inline, rows, raw)
		}
	}
	_ = v0
	var mb float64 = float64(origBytes) / 1e6
	// A 1.2 GB layout-1 database holds roughly 2 GB of original events (layout 1 keeps about 60 %).
	t.Logf("converted %.1f MB of events in %d steps, %v of step time: %.1f MB/s; busy a fifth of the time, 2 GB of events take about %.0f min",
		mb, steps, stepTime.Round(time.Millisecond), mb/stepTime.Seconds(), 2000/(mb/stepTime.Seconds())*5/60)
	// Deleting a converted session leaves no chunk and no blob of its own.
	tx, _ := st.db.Begin()
	if err := releaseSessionRecord(tx, sids[5]); err != nil { // what DeleteSession does for the record
		t.Fatal(err)
	}
	tx.Exec(`DELETE FROM events WHERE session_id=?`, sids[5])
	tx.Commit()
	var cold int
	st.db.QueryRow(`SELECT COUNT(*) FROM event_cold WHERE session_id=?`, sids[5]).Scan(&cold)
	if cold != 0 {
		t.Fatalf("%d chunks left", cold)
	}
	checkBlobRefs(t, st)
}
