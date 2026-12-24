package browser

import (
	"sync"
	"time"

	"github.com/kinginu/mado/internal/browser/egress"
)

// blockCoalescer turns the proxy's refusals into few events: the first refusal of a
// (host, reason) in a window is reported at once, the repeats as one count at the
// window's end, at most maxPerWindow events a window; whatever exceeds that becomes
// one summary event (host "", reason "many", the count and the number of hosts).
// A page looping over refused addresses costs it nothing; the worker's channel and
// the hub's action log see a bounded stream.
type blockCoalescer struct {
	window       time.Duration
	maxPerWindow int
	emit         func(e egress.LogEntry, count, hosts int)

	mu       sync.Mutex
	keys     map[string]*pendingBlock
	sent     int
	over     int
	overKeys map[string]bool
	timer    *time.Timer
	closed   bool
}

type pendingBlock struct {
	e egress.LogEntry
	n int // repeats since the first report
}

// OutcomeMany is the reason of the summary event.
const OutcomeMany = "many"

func newBlockCoalescer(emit func(e egress.LogEntry, count, hosts int)) *blockCoalescer {
	return &blockCoalescer{window: 10 * time.Second, maxPerWindow: 20, emit: emit, keys: map[string]*pendingBlock{},
		overKeys: map[string]bool{}}
}

func (c *blockCoalescer) add(e egress.LogEntry) {
	key := e.Host + "\x00" + e.Outcome
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	if c.timer == nil {
		c.timer = time.AfterFunc(c.window, c.flush)
	}
	if p := c.keys[key]; p != nil {
		p.n++
		c.mu.Unlock()
		return
	}
	if c.sent >= c.maxPerWindow || len(c.keys) >= 1000 {
		c.over++
		if len(c.overKeys) < 1000 {
			c.overKeys[key] = true
		}
		c.mu.Unlock()
		return
	}
	c.keys[key] = &pendingBlock{e: e}
	c.sent++
	c.mu.Unlock()
	c.emit(e, 1, 1)
}

// flush reports the counted repeats and the summary, and opens a new window.
func (c *blockCoalescer) flush() {
	c.mu.Lock()
	c.timer = nil
	if c.closed {
		c.mu.Unlock()
		return
	}
	type out struct {
		e    egress.LogEntry
		n, h int
	}
	var list []out
	for _, p := range c.keys {
		if p.n == 0 {
			continue
		}
		if c.sent < 2*c.maxPerWindow {
			e := p.e
			e.Time = time.Now().UTC()
			list = append(list, out{e, p.n, 1})
			c.sent++
		} else {
			c.over += p.n
			c.overKeys[p.e.Host+"\x00"+p.e.Outcome] = true
		}
	}
	if c.over > 0 {
		list = append(list, out{egress.LogEntry{Time: time.Now().UTC(), Outcome: OutcomeMany}, c.over, len(c.overKeys)})
	}
	busy := len(list) > 0
	c.keys, c.overKeys = map[string]*pendingBlock{}, map[string]bool{}
	c.sent, c.over = 0, 0
	if busy {
		c.timer = time.AfterFunc(c.window, c.flush) // keep the window running while refusals go on
	}
	c.mu.Unlock()
	for _, o := range list {
		c.emit(o.e, o.n, o.h)
	}
}

func (c *blockCoalescer) close() {
	c.mu.Lock()
	c.closed = true
	if c.timer != nil {
		c.timer.Stop()
	}
	c.mu.Unlock()
}
