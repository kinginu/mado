package hub

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/transcripts"
)

// TestSessionRecordSizes measures what synthetic transcripts of a realistic shape (many
// large tool results, files read more than once) take on the hub: stored the way the
// events table held them before §34.6 (one raw row per line), and through the
// ingestion with elided bodies in deduplicated compressed blobs. go test -v prints
// the figures DESIGN §34.6 quotes.
func TestSessionRecordSizes(t *testing.T) {
	const sessions, turns = 4, 40
	var batches []*proto.IngestBatch
	var rawBytes, lines int64
	for i := 0; i < sessions; i++ {
		cid := fmt.Sprintf("%08x-0000-4000-a000-%012x", i+1, i+1)
		ls := transcripts.SyntheticLines(transcripts.SynthOptions{Seed: int64(100 + i), SessionID: cid, CWD: "/work/app",
			Start: time.Now().Add(-time.Duration(10-i) * time.Hour), Turns: turns, Files: 10})
		for _, l := range ls {
			rawBytes += int64(len(l))
		}
		lines += int64(len(ls))
		batches = append(batches, &proto.IngestBatch{File: proto.IngestFile{Path: "/home/me/.claude/projects/-work-app/" + cid + ".jsonl",
			ClaudeSessionID: cid, CWD: "/work/app"}, Lines: ls})
	}
	dbSize := func(st *Store, path string) int64 {
		st.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
		st.db.Exec(`VACUUM`)
		st.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	dir := t.TempDir()

	// Before: every line a raw event row (what the events table and history_lines held).
	beforePath := filepath.Join(dir, "before.db")
	before, err := OpenStore(beforePath)
	if err != nil {
		t.Fatal(err)
	}
	defer before.Close()
	emptyPath := filepath.Join(dir, "empty.db")
	empty, _ := OpenStore(emptyPath)
	base := dbSize(empty, emptyPath)
	empty.Close()
	for i, b := range batches {
		sid := proto.NewID()
		before.db.Exec(`INSERT INTO sessions(id, owner_sub, state, created_at) VALUES(?,?,?,?)`, sid, "u", "exited", now())
		tx, _ := before.db.Begin()
		for j, l := range b.Lines {
			tx.Exec(`INSERT INTO events(session_id, seq, ts, raw) VALUES(?,?,?,?)`, sid, j+1, now(), l)
		}
		tx.Commit()
		_ = i
	}
	var beforeInline int64
	before.db.QueryRow(`SELECT SUM(length(CAST(raw AS BLOB))) FROM events`).Scan(&beforeInline)
	beforeDB := dbSize(before, beforePath) - base

	// After: the ingestion path.
	afterPath := filepath.Join(dir, "after.db")
	after, err := OpenStore(afterPath)
	if err != nil {
		t.Fatal(err)
	}
	defer after.Close()
	for _, b := range batches {
		if _, err := after.StoreIngest("m1", "u", b, nil, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	var inline, blobs, blobRaw, blobZ, keys int64
	after.db.QueryRow(`SELECT SUM(length(CAST(raw AS BLOB))) FROM events`).Scan(&inline)
	after.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(size),0), COALESCE(SUM(zsize),0) FROM event_blobs`).Scan(&blobs, &blobRaw, &blobZ)
	after.db.QueryRow(`SELECT COUNT(*) FROM ingest_keys`).Scan(&keys)
	var logical int64
	after.db.QueryRow(`SELECT SUM(bytes_blob) FROM sessions`).Scan(&logical)
	afterDB := dbSize(after, afterPath) - base

	t.Logf("synthetic: %d sessions, %d lines, %.2f MB of transcript (%.1f KB per session)",
		sessions, lines, float64(rawBytes)/1e6, float64(rawBytes)/1e3/sessions)
	t.Logf("before: events inline %.2f MB; database growth %.2f MB (%.1f KB per session)",
		float64(beforeInline)/1e6, float64(beforeDB)/1e6, float64(beforeDB)/1e3/sessions)
	t.Logf("after: events inline %.2f MB; %d blobs holding %.2f MB of strings in %.2f MB compressed (%.2f MB if not shared); %d line keys",
		float64(inline)/1e6, blobs, float64(blobRaw)/1e6, float64(blobZ)/1e6, float64(logical)/1e6, keys)
	t.Logf("after: database growth %.2f MB (%.1f KB per session), %.1f%% of before",
		float64(afterDB)/1e6, float64(afterDB)/1e3/sessions, 100*float64(afterDB)/float64(beforeDB))
	if afterDB*2 > beforeDB {
		t.Errorf("the economical storage saves less than half: %d vs %d bytes", afterDB, beforeDB)
	}
	if inline*5 > beforeInline {
		t.Errorf("the hot table keeps more than a fifth: %d vs %d bytes", inline, beforeInline)
	}
}
