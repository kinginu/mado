package media

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kinginu/mado/internal/proto"
)

func TestFanoutDropsOldestForSlowViewers(t *testing.T) {
	var f Fanout
	var counts []int
	var mu sync.Mutex
	f.OnViewers = func(_ string, n int) { mu.Lock(); counts = append(counts, n); mu.Unlock() }
	fast, cancelFast := f.Subscribe("b", 4)
	slow, cancelSlow := f.Subscribe("b", 2)
	for i := 0; i < 10; i++ {
		f.Publish("b", Msg{Binary: true, Data: []byte{byte(i)}})
		<-fast.C
	}
	if fast.Dropped.Load() != 0 || slow.Dropped.Load() != 8 {
		t.Fatal(fast.Dropped.Load(), slow.Dropped.Load())
	}
	if a, b := <-slow.C, <-slow.C; a.Data[0] != 8 || b.Data[0] != 9 {
		t.Fatal("the slow viewer did not keep the newest frames")
	}
	cancelFast()
	cancelSlow()
	cancelSlow()
	if f.Viewers("b") != 0 || len(counts) != 4 || counts[3] != 0 {
		t.Fatal(counts)
	}
}

// The sender keeps one frame per session: a newer frame replaces a waiting one and
// every done callback runs once.
func TestSenderReplacesAndWrites(t *testing.T) {
	got := make(chan []byte, 100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.SetReadLimit(8 << 20)
		for {
			typ, b, err := c.Read(context.Background())
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				got <- b
			}
		}
	}))
	defer srv.Close()
	c, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	s := NewSender(ConnWriter(func() *websocket.Conn { return c }), nil)
	var done sync.WaitGroup
	done.Add(3)
	payload := bytes.Repeat([]byte("j"), 100<<10)
	// Before Run: frame 1 is replaced by frame 2 (its done runs at once).
	s.Offer(proto.MediaHeader{BrowserSessionID: "b", Seq: 1}, payload, done.Done)
	s.Offer(proto.MediaHeader{BrowserSessionID: "b", Seq: 2}, payload, done.Done)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Run(ctx)
	s.Offer(proto.MediaHeader{BrowserSessionID: "other", Seq: 7}, payload, done.Done)
	done.Wait()
	seen := map[string]int64{}
	for i := 0; i < 2; i++ {
		select {
		case b := <-got:
			_, h, p, err := proto.DecodeMedia(b)
			if err != nil || !bytes.Equal(p, payload) {
				t.Fatal(err)
			}
			seen[h.BrowserSessionID] = h.Seq
		case <-time.After(5 * time.Second):
			t.Fatal("timeout")
		}
	}
	if seen["b"] != 2 || seen["other"] != 7 || s.Dropped.Load() != 1 || s.Sent.Load() != 2 {
		t.Fatal(seen, s.Dropped.Load(), s.Sent.Load())
	}
	if err := s.SendBlob(ctx, "r1", bytes.NewReader(make([]byte, proto.BlobChunk+5))); err != nil {
		t.Fatal(err)
	}
	var total int
	for last := false; !last; {
		b := <-got
		k, h, p, _ := proto.DecodeMedia(b)
		if k != proto.MediaBlob || h.RequestID != "r1" {
			t.Fatal(k, h)
		}
		total, last = total+len(p), h.Last
	}
	if total != proto.BlobChunk+5 {
		t.Fatal(total)
	}
}
