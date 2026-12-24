package egress

import (
	"context"
	"sync"
	"time"
)

// rateBucket is a token bucket that makes callers wait for their token, so a page
// that loops over connections, requests or refused destinations is slowed to the
// rate instead of costing the worker without bound.
type rateBucket struct {
	mu     sync.Mutex
	rate   float64 // tokens per second; <= 0: unlimited
	burst  float64
	tokens float64
	at     time.Time
}

func newRateBucket(rate, burst float64) *rateBucket {
	return &rateBucket{rate: rate, burst: burst, tokens: burst}
}

// reserve takes a token and returns how long the caller must wait for it.
func (b *rateBucket) reserve() time.Duration {
	if b == nil || b.rate <= 0 {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	if !b.at.IsZero() {
		b.tokens = min(b.burst, b.tokens+now.Sub(b.at).Seconds()*b.rate)
	}
	b.at = now
	b.tokens--
	if b.tokens >= 0 {
		return 0
	}
	return time.Duration(-b.tokens / b.rate * float64(time.Second))
}

// wait takes a token, waiting at most max for it; false (and no token taken) when
// the wait would be longer.
func (b *rateBucket) wait(ctx context.Context, max time.Duration) bool {
	d := b.reserve()
	if d == 0 {
		return true
	}
	if d > max {
		b.mu.Lock()
		b.tokens++
		b.mu.Unlock()
		return false
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
