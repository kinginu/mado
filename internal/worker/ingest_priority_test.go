package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/transcripts"
)

// throttledConn writes at most rate bytes per second, like a slow uplink whose
// buffer is full: a Write returns once its bytes are "on the wire".
type throttledConn struct {
	net.Conn
	rate int
}

func (c *throttledConn) Write(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		k := min(len(p)-n, 1024)
		time.Sleep(time.Duration(float64(k) / float64(c.rate) * float64(time.Second)))
		w, err := c.Conn.Write(p[n : n+k])
		n += w
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// priorityRig is a worker whose hub connection is throttled, with a large transcript
// backlog, and a fake hub that acknowledges every batch and timestamps live frames.
type priorityRig struct {
	d        *Daemon
	acked    atomic.Int64
	batches  atomic.Int64
	pieces   atomic.Int64
	mu       sync.Mutex
	liveSeen map[int64]time.Time
	// Browser traffic: results by request id, media frames as they arrive.
	results    map[string]time.Time
	media      atomic.Int64
	mediaBytes atomic.Int64
}

func newPriorityRig(t *testing.T, rate int, pace string, batchKB int) *priorityRig {
	home := t.TempDir()
	proj := filepath.Join(home, "projects", "-w-p")
	os.MkdirAll(proj, 0o700)
	total := 0
	for i := 0; i < 3; i++ {
		sid := fmt.Sprintf("%08x-0000-4000-a000-000000000000", i+1)
		ls := transcripts.RealisticLines(transcripts.RealisticOptions{Seed: int64(i), SessionID: sid, CWD: "/w/p",
			Start: time.Now().Add(-time.Hour), Lines: 600})
		body := strings.Join(ls, "\n") + "\n"
		total += len(body)
		os.WriteFile(filepath.Join(proj, sid+".jsonl"), []byte(body), 0o600)
	}
	t.Logf("backlog %.1f MB", float64(total)/1e6)
	rig := &priorityRig{liveSeen: map[int64]time.Time{}, results: map[string]time.Time{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.SetReadLimit(64 << 20)
		ctx := context.Background()
		for {
			typ, b, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				rig.media.Add(1)
				rig.mediaBytes.Add(int64(len(b)))
				continue
			}
			f, err := proto.Decode(b)
			if err != nil {
				continue
			}
			switch m := f.(type) {
			case *proto.Hello:
				out, _ := proto.Encode(&proto.IngestRescan{Features: []string{proto.IngestFeatureParts}})
				c.Write(ctx, websocket.MessageText, out)
			case *proto.Event:
				rig.mu.Lock()
				rig.liveSeen[m.Seq] = time.Now()
				rig.mu.Unlock()
			case *proto.BrowserResult:
				rig.mu.Lock()
				rig.results[m.RequestID] = time.Now()
				rig.mu.Unlock()
			case *proto.IngestBatch:
				a := &proto.IngestAck{Ref: m.ID, OK: true}
				if m.Part != nil && m.Part.Off+int64(len(m.Lines[0])) < m.Part.Total {
					a.Partial = true
					rig.pieces.Add(1)
				} else {
					rig.acked.Add(m.End - m.From)
					rig.batches.Add(1)
				}
				out, _ := proto.Encode(a)
				c.Write(ctx, websocket.MessageText, out)
			}
		}
	}))
	t.Cleanup(srv.Close)
	cfg := &Config{HubURL: "ws" + strings.TrimPrefix(srv.URL, "http"), MachineName: "m", RuntimeDir: t.TempDir(), SpoolDir: t.TempDir(),
		ClaudeHome: home}
	off := false
	cfg.Ingest = IngestConfig{MadoConfigDirs: &off, Poll: "1s", Pace: pace, BatchKB: batchKB}
	if err := cfg.Ingest.normalize(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{cfg: cfg, log: slog.New(slog.NewTextHandler(io.Discard, nil)), tmux: Tmux{Bin: "/bin/false"},
		sessions: map[string]*session{}, starting: map[string]bool{}, calls: map[callKey]fwdCall{}}
	d.dialClient = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &throttledConn{Conn: c, rate: rate}, nil
	}}}
	d.ingest = newIngestRunner(d)
	ctx, cancel := context.WithCancel(context.Background())
	// Join the goroutines before the temp dirs go: a scan still saving its state races RemoveAll.
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })
	wg.Add(2)
	go func() { defer wg.Done(); d.ingest.run(ctx) }()
	go func() { defer wg.Done(); d.connectOnce(ctx) }()
	rig.d = d
	deadline := time.Now().Add(10 * time.Second)
	for rig.acked.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("ingestion did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return rig
}

// live sends one session event and returns how long it took to reach the hub.
func (rig *priorityRig) live(t *testing.T, seq int64) time.Duration {
	t0 := time.Now()
	raw, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"content": "live " + fmt.Sprint(seq)}})
	if err := rig.d.send(&proto.Event{SessionID: "s1", Seq: seq, Raw: raw}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2000; i++ {
		rig.mu.Lock()
		at, ok := rig.liveSeen[seq]
		rig.mu.Unlock()
		if ok {
			return at.Sub(t0)
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("live frame %d never arrived", seq)
	return 0
}

// TestLiveFramesBeatIngestion: with a large backlog shipping over a 100 KB/s link, a
// live frame is on the wire within 250 ms, and the ingestion keeps going when idle.
func TestLiveFramesBeatIngestion(t *testing.T) {
	const rate = 100 << 10
	rig := newPriorityRig(t, rate, "auto", 1024)
	time.Sleep(2 * time.Second) // let the pacer settle on the link
	var lat []time.Duration
	for i := int64(1); i <= 12; i++ {
		lat = append(lat, rig.live(t, i))
		time.Sleep(time.Duration(97*i%400) * time.Millisecond)
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	t.Logf("live frame latency: median %v, max %v (12 frames); chunk now %d KB", lat[len(lat)/2], lat[len(lat)-1], rig.d.ingest.sy.Status().ChunkKB)
	if lat[len(lat)-1] > 250*time.Millisecond {
		t.Errorf("a live frame waited %v behind the ingestion", lat[len(lat)-1])
	}
	// Idle: the ingestion uses the link.
	before := rig.acked.Load()
	time.Sleep(4 * time.Second)
	got := rig.acked.Load() - before
	t.Logf("idle: %d KB acknowledged in 4 s (%.0f%% of the link), %d batches, %d pieces of long lines so far",
		got>>10, 100*float64(got)/float64(4*rate), rig.batches.Load(), rig.pieces.Load())
	if got < 4*rate/3 {
		t.Errorf("ingestion too slow when idle: %d bytes in 4 s", got)
	}
	st := rig.d.ingest.sy.Status()
	if !st.Scanning || st.BytesTotal == 0 || st.BytesAcked == 0 || st.Rate == 0 {
		t.Errorf("progress during the scan: %+v", st)
	}
}

// TestFixedBatchesDelayLiveFrames documents what the automatic pacing fixes: with the
// first release's fixed 256 KB batches a live frame waits seconds.
func TestFixedBatchesDelayLiveFrames(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	rig := newPriorityRig(t, 100<<10, "fixed", 256)
	time.Sleep(500 * time.Millisecond)
	l := rig.live(t, 1)
	t.Logf("fixed 256 KB batches: a live frame waited %v", l)
	if l < 500*time.Millisecond {
		t.Logf("(the frame happened to arrive between two batches)")
	}
}
