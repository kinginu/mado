package transcripts

import (
	"sync"
	"time"
)

// pacer sizes batches automatically (DESIGN §34.3): each batch waits for its ack, so
// at most one batch is ever on the link and a live frame waits at most for it. The
// batch grows while a round trip (send to ack) stays under the target and shrinks when
// it takes longer, so on a slow link a batch is a few KB and on a fast one up to the cap.
// While live frames are flowing the target is halved.
type pacer struct {
	mu       sync.Mutex
	cur      int
	min, max int
	target   time.Duration
	live     func() bool
}

const (
	pacerMin    = 4 << 10
	pacerStart  = 16 << 10
	pacerTarget = 150 * time.Millisecond
)

func newPacer(max int, target time.Duration, live func() bool) *pacer {
	if target <= 0 {
		target = pacerTarget
	}
	p := &pacer{cur: min(pacerStart, max), min: min(pacerMin, max), max: max, target: target, live: live}
	return p
}

func (p *pacer) goal() time.Duration {
	if p.live != nil && p.live() {
		return p.target / 2
	}
	return p.target
}

// size is the batch size to use now.
func (p *pacer) size() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.live != nil && p.live() {
		return max(p.min, min(p.cur, p.cur/2+p.min))
	}
	return p.cur
}

// observe takes one batch's bytes and its time from send to ack.
func (p *pacer) observe(n int, dt time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	g := p.goal()
	switch {
	case dt > 2*g:
		p.cur = max(p.min, p.cur/2)
	case dt > g:
		p.cur = max(p.min, p.cur*3/4)
	case dt < g/2 && n >= p.cur*3/4:
		p.cur = min(p.max, p.cur*2)
	case dt < g && n >= p.cur*3/4:
		p.cur = min(p.max, p.cur*5/4)
	}
}

// rateWindow keeps acknowledged byte counts of the last minute for the shipping rate.
type rateWindow struct {
	at    []time.Time
	bytes []int64
}

func (w *rateWindow) add(t time.Time, n int64) {
	w.at, w.bytes = append(w.at, t), append(w.bytes, n)
	for len(w.at) > 1 && t.Sub(w.at[0]) > time.Minute {
		w.at, w.bytes = w.at[1:], w.bytes[1:]
	}
}

// rate is bytes per second over the window, 0 with too little data.
func (w *rateWindow) rate(now time.Time) int64 {
	if len(w.at) == 0 {
		return 0
	}
	span := now.Sub(w.at[0])
	if span < 2*time.Second {
		return 0
	}
	var sum int64
	for _, b := range w.bytes {
		sum += b
	}
	return int64(float64(sum) / span.Seconds())
}
