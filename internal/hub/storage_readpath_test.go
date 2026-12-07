package hub

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/transcripts"
)

// TestReadPathCost compares the read paths of layout 1 and layout 2 on one realistic
// session: opening the transcript (the newest page, lite), paging it to the start,
// "Show full" on every event, and the readers that need every original.
func TestReadPathCost(t *testing.T) {
	ls := transcripts.RealisticLines(transcripts.RealisticOptions{Seed: 3, SessionID: "00000003-0000-4000-a000-000000000000", CWD: "/w",
		Start: time.Now().Add(-time.Hour), Lines: 3000})
	for _, layout := range []int{1, 2} {
		st, err := OpenStore(filepath.Join(t.TempDir(), "hub.db"))
		if err != nil {
			t.Fatal(err)
		}
		sid := proto.NewID()
		st.db.Exec(`INSERT INTO sessions(id, owner_sub, state, created_at, storage_v) VALUES(?,?,?,?,?)`, sid, "u", "exited", now(), layout)
		if layout == 1 {
			for i, l := range ls {
				storeOld(t, st, sid, int64(i+1), []byte(l), 1)
			}
		} else {
			tx, _ := st.db.Begin()
			cb := &coldBatch{sid: sid}
			for i, l := range ls {
				if _, err := storeEventTx(tx, sid, int64(i+1), now(), []byte(l), cb); err != nil {
					t.Fatal(err)
				}
				if (i+1)%200 == 0 {
					cb.flush(tx)
				}
			}
			cb.flush(tx)
			tx.Commit()
		}
		t0 := time.Now()
		evs, more, _ := st.EventsBeforeLite(sid, 0, blocksPage)
		for _, e := range evs {
			liteBlocks(e)
		}
		open := time.Since(t0)
		t0 = time.Now()
		pages := 1
		for more {
			evs, more, _ = st.EventsBeforeLite(sid, evs[0].Seq, blocksPage)
			for _, e := range evs {
				liteBlocks(e)
			}
			pages++
		}
		page := time.Since(t0) / time.Duration(max(pages-1, 1))
		t0 = time.Now()
		for q := int64(1); q <= int64(len(ls)); q += 7 {
			st.EventBody(sid, q)
		}
		full := time.Since(t0) / time.Duration(len(ls)/7)
		t0 = time.Now()
		all, _ := st.Events(sid, 0, 1<<20)
		every := time.Since(t0)
		var inline int64
		st.db.QueryRow(`SELECT SUM(length(CAST(raw AS BLOB))) FROM events WHERE session_id=?`, sid).Scan(&inline)
		t.Logf("layout %d: %d events, inline %d KB; open the transcript %v, a further page %v, Show full %v per event, all originals %v",
			layout, len(all), inline>>10, open.Round(time.Microsecond), page.Round(time.Microsecond), full.Round(time.Microsecond), every.Round(time.Millisecond))
		st.Close()
	}
}
