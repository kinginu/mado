package hub

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
)

// A long line arrives in pieces (proto.IngestFeatureParts): partial acks, then the
// line is stored whole; a piece out of order is refused.
func TestIngestLongLineInPieces(t *testing.T) {
	x := newIngestM2(t)
	long := extLine(extCID, 1, time.Now().Add(-time.Hour), "user", strings.Repeat("u long line ", 20000))
	send := func(off int, piece string, from, end int64) *proto.IngestAck {
		b := &proto.IngestBatch{File: proto.IngestFile{Path: extPath(extCID), ClaudeSessionID: extCID, CWD: "/work/app"}, From: from, End: end,
			Lines: []string{piece}, Part: &proto.IngestPart{Off: int64(off), Total: int64(len(long))}}
		b.ID = proto.NewID()
		x.fw.send(b)
		for {
			if a := x.fw.next(proto.TIngestAck).(*proto.IngestAck); a.Ref == b.ID {
				return a
			}
		}
	}
	end := int64(len(long) + 1)
	if a := send(0, long[:100000], 0, end); !a.OK || !a.Partial {
		t.Fatalf("first piece %+v", a)
	}
	if a := send(150000, long[150000:], 0, end); a.OK {
		t.Fatalf("a gap was accepted: %+v", a)
	}
	send(0, long[:100000], 0, end)
	send(100000, long[100000:200000], 0, end)
	a := send(200000, long[200000:], 0, end)
	if !a.OK || a.Partial || a.Stored != 1 {
		t.Fatalf("last piece %+v", a)
	}
	evs, _ := x.th.store.Events(a.SessionID, 0, 10)
	var got, want map[string]any
	json.Unmarshal(evs[0].Raw, &got)
	json.Unmarshal([]byte(long), &want)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatal("the line was not reassembled")
	}
	var rs proto.IngestRescan
	if b, _ := json.Marshal(ingestRescan()); json.Unmarshal(b, &rs) != nil || len(rs.Features) != 1 {
		t.Fatalf("rescan %s", b)
	}
}
