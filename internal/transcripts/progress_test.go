package transcripts

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
)

// A file the worker may not read is counted once as unreadable, not reported as an
// error every scan, and tried again after RecheckUnreadable.
func TestUnreadableCountedAndRechecked(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	e := newEnv(t)
	p := e.path("-work-app", sidA)
	e.write(p, lines(sidA, 0, 5), true)
	os.Chmod(p, 0)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	s := e.syncer(func(o *Options) { o.Now = func() time.Time { return now } })
	e.scan(s)
	st := s.Status()
	if st.Unreadable != 1 || len(st.Errors) != 0 || st.ErrorKinds["unreadable (permissions)"] != 1 || st.BytesTotal != 0 {
		t.Fatalf("status %+v", st)
	}
	os.Chmod(p, 0o600)
	now = now.Add(10 * time.Minute)
	e.scan(s)
	if got := e.hub.got(p); len(got) != 0 || s.Status().Unreadable != 1 {
		t.Fatalf("rechecked too soon: %d lines", len(got))
	}
	now = now.Add(time.Hour)
	e.scan(s)
	if got := e.hub.got(p); len(got) != 5 || s.Status().Unreadable != 0 || s.Status().ErrorKinds != nil {
		t.Fatalf("after the recheck: %d lines, %+v", len(got), s.Status())
	}
}

// Progress is reported during a scan: totals first, then after each ack.
func TestProgressDuringScan(t *testing.T) {
	e := newEnv(t)
	e.write(e.path("-work-app", sidA), lines(sidA, 0, 400), true)
	e.write(e.path("-work-b", sidB), lines(sidB, 0, 400), true)
	var seen []proto.IngestStatus
	var s *Syncer
	s = e.syncer(func(o *Options) {
		o.BatchBytes = 8 << 10
		o.OnProgress = func() { seen = append(seen, s.Status()) }
	})
	e.scan(s)
	if len(seen) < 5 || !seen[0].Scanning || seen[0].BytesAcked != 0 || seen[0].BytesTotal == 0 {
		t.Fatalf("first progress %+v of %d", seen[0], len(seen))
	}
	mid := seen[len(seen)/2]
	if mid.BytesAcked == 0 || mid.BytesAcked >= mid.BytesTotal || mid.Backlog != mid.BytesTotal-mid.BytesAcked {
		t.Fatalf("mid-scan %+v", mid)
	}
	st := s.Status()
	if st.Scanning || st.FilesDone != 2 || st.BytesAcked != st.BytesTotal || st.Backlog != 0 {
		t.Fatalf("after the scan %+v", st)
	}
}

// A line longer than the automatic batch goes in pieces cut on UTF-8 boundaries and
// arrives whole; without the hub's feature it goes in one batch.
func TestLongLineInPieces(t *testing.T) {
	for _, parts := range []bool{true, false} {
		e := newEnv(t)
		long := line(sidA, 1, strings.Repeat("日本語のテキスト ", 9000)) // about 230 KB
		ls := append(lines(sidA, 0, 1), long, line(sidA, 2, "after"))
		p := e.path("-work-app", sidA)
		e.write(p, ls, true)
		var pieces int
		var buf []byte
		send := func(ctx context.Context, b *proto.IngestBatch) (*proto.IngestAck, error) {
			if b.Part != nil {
				pieces++
				if b.Part.Off != int64(len(buf)) {
					t.Fatalf("piece at %d, have %d", b.Part.Off, len(buf))
				}
				buf = append(buf, b.Lines[0]...)
				if int64(len(buf)) < b.Part.Total {
					return &proto.IngestAck{Ref: b.ID, OK: true, Partial: true}, nil
				}
				b.Lines, b.Part, buf = []string{string(buf)}, nil, nil
			}
			return e.hub.send(ctx, b)
		}
		s := e.syncer(func(o *Options) { o.Auto, o.BatchBytes, o.Parts = true, 1<<20, func() bool { return parts } })
		if err := s.Scan(context.Background(), send); err != nil {
			t.Fatal(err)
		}
		wantLines(t, e.hub.got(p), ls)
		if parts && pieces < 2 || !parts && pieces != 0 {
			t.Fatalf("parts=%v: %d pieces", parts, pieces)
		}
	}
}
