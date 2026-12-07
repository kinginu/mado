package hub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/history"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/transcripts"
)

// The realistic corpus (transcripts.RealisticLines) stored through the ingestion,
// measured by category: what the transcript holds, what the events table keeps inline
// and what the bodies take (blobs and cold chunks, compressed). DESIGN §34.6 quotes it:
//
//	MADO_STORAGE_REPORT=1 go test -v -run TestRealisticStorage ./internal/hub
func TestRealisticStorage(t *testing.T) {
	files, lines := 3, 900
	if os.Getenv("MADO_STORAGE_REPORT") != "" {
		files, lines = 16, 1800
	}
	rep := measureCorpus(t, files, lines, func(st *Store) {})
	rep.log(t)
	if rep.stored*10 > rep.raw*4 {
		t.Errorf("the realistic corpus takes %.0f%% of its size (want under 40%%)", 100*float64(rep.stored)/float64(rep.raw))
	}
}

type catSize struct{ lines, raw, inline, body int64 }

type corpusReport struct {
	cats        map[string]*catSize
	raw, stored int64
	dbGrowth    int64
	dbRaw       int64
	elapsed     time.Duration
}

func (r *corpusReport) log(t *testing.T) {
	var names []string
	for k := range r.cats {
		names = append(names, k)
	}
	sort.Slice(names, func(i, j int) bool { return r.cats[names[i]].raw > r.cats[names[j]].raw })
	t.Logf("%-22s %8s %10s %10s %10s %7s", "category", "lines", "raw KB", "inline KB", "bodies KB", "stored")
	var tl, tr, ti, tb int64
	for _, n := range names {
		c := r.cats[n]
		tl, tr, ti, tb = tl+c.lines, tr+c.raw, ti+c.inline, tb+c.body
		t.Logf("%-22s %8d %10d %10d %10d %6.1f%%", n, c.lines, c.raw>>10, c.inline>>10, c.body>>10, 100*float64(c.inline+c.body)/float64(max(c.raw, 1)))
	}
	t.Logf("%-22s %8d %10d %10d %10d %6.1f%%", "total", tl, tr>>10, ti>>10, tb>>10, 100*float64(ti+tb)/float64(max(tr, 1)))
	t.Logf("database growth after VACUUM: %.2f MB for %.2f MB of transcript (%.1f%%); raw rows would take %.2f MB; stored in %v",
		float64(r.dbGrowth)/1e6, float64(r.raw)/1e6, 100*float64(r.dbGrowth)/float64(r.raw), float64(r.dbRaw)/1e6, r.elapsed.Round(time.Millisecond))
}

// corpusCategory sorts an original line for the report.
func corpusCategory(raw []byte) string {
	var m struct {
		Type          string          `json:"type"`
		ToolUseResult json.RawMessage `json:"toolUseResult"`
		Message       *struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	json.Unmarshal(raw, &m)
	switch {
	case m.Type == "attachment":
		return "attachment"
	case m.Type == "custom-title" || m.Type == "ai-title":
		return "title"
	case m.Type == "user" && len(m.ToolUseResult) > 0 && bytes.Contains(raw, []byte(`"type":"base64"`)):
		return "tool result (image)"
	case m.Type == "user" && len(m.ToolUseResult) > 0:
		return "tool result + copy"
	case m.Type == "user":
		if e := history.ParseEntry(raw); e.Human {
			return "prompt"
		}
		return "user (other)"
	case m.Type == "assistant" && m.Message != nil:
		var blocks []struct {
			Type string `json:"type"`
		}
		json.Unmarshal(m.Message.Content, &blocks)
		if len(blocks) > 0 {
			return "assistant " + blocks[0].Type
		}
		return "assistant"
	case m.Type == "system":
		return "system"
	case strings.Contains(m.Type, "-") || m.Type == "mode":
		return "bookkeeping"
	}
	return "other"
}

// sameJSON compares two JSON texts as values (numbers as written).
func sameJSON(a, b []byte) bool {
	da, ok1 := decodeObject(a)
	db, ok2 := decodeObject(b)
	if !ok1 || !ok2 {
		return bytes.Equal(a, b)
	}
	return reflect.DeepEqual(da, db)
}

func corpusBatches(files, lines int) ([]*proto.IngestBatch, map[string][]string) {
	var out []*proto.IngestBatch
	orig := map[string][]string{}
	for i := 0; i < files; i++ {
		cid := fmt.Sprintf("%08x-0000-4000-a000-%012x", i+1, i+1)
		ls := transcripts.RealisticLines(transcripts.RealisticOptions{Seed: int64(1000 + i), SessionID: cid, CWD: "/work/app",
			Start: time.Now().Add(-time.Duration(48-i) * time.Hour), Lines: lines})
		orig[cid] = ls
		// Batches of about 256 KB, as a worker on a fast link sends them.
		var cur []string
		n := 0
		from := int64(0)
		flush := func() {
			if len(cur) == 0 {
				return
			}
			end := from
			for _, l := range cur {
				end += int64(len(l)) + 1
			}
			out = append(out, &proto.IngestBatch{File: proto.IngestFile{Path: "/home/me/.claude/projects/-work-app/" + cid + ".jsonl",
				ClaudeSessionID: cid, CWD: "/work/app"}, From: from, End: end, Lines: cur})
			from, cur, n = end, nil, 0
		}
		for _, l := range ls {
			cur = append(cur, l)
			if n += len(l); n > 256<<10 {
				flush()
			}
		}
		flush()
	}
	return out, orig
}

func vacuumSize(t *testing.T, st *Store, path string) int64 {
	st.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	st.db.Exec(`VACUUM`)
	st.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

// measureCorpus stores the corpus, checks that every event comes back as it was sent,
// and measures where the bytes go. after runs before the measurement (a pass to finish).
func measureCorpus(t *testing.T, files, lines int, after func(*Store)) *corpusReport {
	dir := t.TempDir()
	emptyPath := filepath.Join(dir, "empty.db")
	empty, _ := OpenStore(emptyPath)
	base := vacuumSize(t, empty, emptyPath)
	empty.Close()

	batches, orig := corpusBatches(files, lines)
	rep := &corpusReport{cats: map[string]*catSize{}}
	path := filepath.Join(dir, "after.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	t0 := time.Now()
	for _, b := range batches {
		if _, err := st.StoreIngest("m1", "u", b, nil, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	rep.elapsed = time.Since(t0)
	after(st)
	sizes := storedSizes(st)
	for cid, ls := range orig {
		var sid string
		st.db.QueryRow(`SELECT id FROM sessions WHERE claude_session_id=?`, cid).Scan(&sid)
		evs, err := st.Events(sid, 0, 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		// Every distinct line comes back (a repeated uuid with the same message is one event).
		seen := map[string]bool{}
		k := 0
		for _, l := range ls {
			rep.raw += int64(len(l))
			key := string(history.Key(cid, []byte(l), history.ParseEntry([]byte(l))))
			if seen[key] {
				continue
			}
			seen[key] = true
			if k >= len(evs) {
				t.Fatalf("%s: %d events for more lines", cid, len(evs))
			}
			if !sameJSON(evs[k].Raw, []byte(l)) {
				t.Fatalf("%s seq %d does not come back as sent:\n got %.300s\nwant %.300s", cid, evs[k].Seq, evs[k].Raw, l)
			}
			c := rep.cats[corpusCategory([]byte(l))]
			if c == nil {
				c = &catSize{}
				rep.cats[corpusCategory([]byte(l))] = c
			}
			sz := sizes[evKey{sid, evs[k].Seq}]
			c.lines++
			c.raw += int64(len(l))
			c.inline += sz.inline
			c.body += sz.body
			rep.stored += sz.inline + sz.body
			k++
		}
	}
	rep.dbGrowth = vacuumSize(t, st, path) - base
	rep.dbRaw = rep.raw + int64(len(batches))*0
	return rep
}

type evKey struct {
	sid string
	seq int64
}

type evSize struct{ inline, body int64 }

// storedSizes is each event's inline row and its share of the bodies: a blob counts
// for the first event that references it.
func storedSizes(st *Store) map[evKey]evSize {
	out := map[evKey]evSize{}
	rows, _ := st.db.Query(`SELECT session_id, seq, raw FROM events ORDER BY session_id, seq`)
	seenBlob := map[string]bool{}
	type ref struct {
		k evKey
		h string
	}
	var refs []ref
	for rows.Next() {
		var k evKey
		var raw []byte
		rows.Scan(&k.sid, &k.seq, &raw)
		s := out[k]
		s.inline = int64(len(raw))
		out[k] = s
		for _, r := range elidedRefs(raw) {
			refs = append(refs, ref{k, r.H})
		}
	}
	rows.Close()
	for _, r := range refs {
		if seenBlob[r.h] {
			continue
		}
		seenBlob[r.h] = true
		var z int64
		h, _ := hexDecode(r.h)
		st.db.QueryRow(`SELECT zsize FROM event_blobs WHERE h=?`, h).Scan(&z)
		s := out[r.k]
		s.body += z
		out[r.k] = s
	}
	for k, n := range coldShares(st) {
		s := out[k]
		s.body += n
		out[k] = s
	}
	return out
}
