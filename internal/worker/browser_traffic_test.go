package worker

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser/media"
	"github.com/kinginu/mado/internal/proto"
)

// result sends one browser_result and returns how long it took to reach the hub.
func (rig *priorityRig) result(t *testing.T, id string) time.Duration {
	t0 := time.Now()
	if err := rig.d.send(&proto.BrowserResult{RequestID: id, Code: proto.BrowserOK}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2000; i++ {
		rig.mu.Lock()
		at, ok := rig.results[id]
		rig.mu.Unlock()
		if ok {
			return at.Sub(t0)
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("browser result %s never arrived", id)
	return 0
}

// TestThreeWayTraffic: over a 100 KB/s link carrying a large ingestion backlog and a
// 20 fps screencast (capped at castRate), live session frames and browser results
// reach the hub within a small bound, the cast keeps a usable frame rate, and the
// ingestion uses the link once the browser is idle.
func TestThreeWayTraffic(t *testing.T) {
	const (
		rate      = 100 << 10
		castRate  = 64 << 10 // the default per-session cap (DESIGN §36.25)
		frameSize = 12 << 10 // a 640 px, quality 40 frame of a scrolling page
	)
	rig := newPriorityRig(t, rate, "auto", 1024)
	snd := media.NewSender(rig.d.writeMedia, nil)
	snd.SetRate("b1", castRate)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	wg.Add(1)
	go func() { defer wg.Done(); snd.Run(ctx) }()
	time.Sleep(time.Second) // the pacer settles on the backlog alone

	// A 20 fps producer that, like Chromium, sends the next frame only after an ack.
	castCtx, stopCast := context.WithCancel(ctx)
	wg.Add(1)
	go func() {
		defer wg.Done()
		jpg := make([]byte, frameSize)
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for seq := int64(1); ; seq++ {
			select {
			case <-castCtx.Done():
				return
			case <-tick.C:
			}
			offerAndWait(snd, proto.MediaHeader{BrowserSessionID: "b1", Seq: seq}, jpg)
		}
	}()
	time.Sleep(time.Second)
	mediaBefore, ackedBefore := rig.media.Load(), rig.acked.Load()
	castStart := time.Now()
	var lat []time.Duration
	for i := int64(1); i <= 16; i++ {
		if i%2 == 0 {
			lat = append(lat, rig.live(t, i))
		} else {
			lat = append(lat, rig.result(t, fmt.Sprint("r", i)))
		}
		time.Sleep(time.Duration(97*i%400) * time.Millisecond)
	}
	castFor := time.Since(castStart)
	frames := rig.media.Load() - mediaBefore
	fps := float64(frames) / castFor.Seconds()
	busyIngest := rig.acked.Load() - ackedBefore
	stopCast()
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	t.Logf("control frames under cast and ingestion: median %v, p90 %v, max %v (16 frames)", lat[len(lat)/2],
		lat[len(lat)*9/10], lat[len(lat)-1])
	t.Logf("cast: %.1f fps over %v (%d frames, %.0f KB/s of media); ingestion meanwhile %d KB", fps, castFor.Round(time.Millisecond),
		frames, float64(frames*frameSize)/castFor.Seconds()/1024, busyIngest>>10)
	if lat[len(lat)-1] > 400*time.Millisecond {
		t.Errorf("a control frame waited %v", lat[len(lat)-1])
	}
	if fps < 3 {
		t.Errorf("the cast fell to %.1f fps", fps)
	}
	// Idle browser: the ingestion has the link again.
	time.Sleep(500 * time.Millisecond)
	before := rig.acked.Load()
	time.Sleep(3 * time.Second)
	got := rig.acked.Load() - before
	t.Logf("idle: %d KB acknowledged in 3 s (%.0f%% of the link)", got>>10, 100*float64(got)/float64(3*rate))
	if got < 3*rate/3 {
		t.Errorf("ingestion too slow once the browser is idle: %d bytes in 3 s", got)
	}
}
