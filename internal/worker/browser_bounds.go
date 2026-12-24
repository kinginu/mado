package worker

import (
	"sync"
	"time"

	"github.com/kinginu/mado/internal/proto"
)

// Bounds on what a page can make the worker send (DESIGN §36.19): every page event
// passes a token bucket per kind. A state kind (navigated, loading, tabs) keeps its
// newest dropped event and sends it once the bucket refills, so the hub ends on the
// right state; other kinds are counted and reported as one blocked event with reason
// "rate" per kind and interval. A pending dialog always passes: the person answers
// it, and the page cannot open another one meanwhile.

// maxTabs caps the open pages of an instance; a new one beyond it is closed.
const maxTabs = 20

type eventLimit struct {
	rate  float64 // tokens per second
	burst float64
	state bool // keep the newest dropped event and send it later
}

var eventLimits = map[string]eventLimit{
	proto.EvNavigated:   {5, 20, true},
	proto.EvLoading:     {10, 40, true},
	proto.EvTabs:        {5, 20, true},
	proto.EvDialog:      {0.5, 10, false}, // 30 a minute
	proto.EvTabOpened:   {2, 20, false},
	proto.EvTabClosed:   {2, 20, false},
	proto.EvDownload:    {5, 50, false},
	proto.EvBlocked:     {2, 20, false},
	proto.EvCrashed:     {1, 5, false},
	proto.EvFileChooser: {1, 5, false},
}

var defaultEventLimit = eventLimit{5, 20, false}

// rateReportEvery is how often the dropped counts are reported.
var rateReportEvery = 10 * time.Second

type bucket struct {
	tokens float64
	at     time.Time
}

func (b *bucket) take(l eventLimit, now time.Time) bool {
	if b.at.IsZero() {
		b.tokens = l.burst
	} else {
		b.tokens = min(l.burst, b.tokens+now.Sub(b.at).Seconds()*l.rate)
	}
	b.at = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// eventBudget is one attachment's event bounds.
type eventBudget struct {
	mu      sync.Mutex
	send    func(*proto.BrowserEvent)
	buckets map[string]*bucket
	latest  map[string]*proto.BrowserEvent
	dropped map[string]int
	timer   *time.Timer
	closed  bool
}

func newEventBudget(send func(*proto.BrowserEvent)) *eventBudget {
	return &eventBudget{send: send, buckets: map[string]*bucket{}, latest: map[string]*proto.BrowserEvent{}, dropped: map[string]int{}}
}

// admit reports whether ev may be sent now; a dropped event is kept or counted.
func (b *eventBudget) admit(ev *proto.BrowserEvent) bool {
	if ev.Kind == proto.EvDialog && dialogPending(ev) {
		return true
	}
	l, ok := eventLimits[ev.Kind]
	if !ok {
		l = defaultEventLimit
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return false
	}
	bk := b.buckets[ev.Kind]
	if bk == nil {
		bk = &bucket{}
		b.buckets[ev.Kind] = bk
	}
	if bk.take(l, time.Now()) {
		if l.state {
			delete(b.latest, ev.Kind) // this one is newer than any kept
		}
		return true
	}
	if l.state {
		cp := *ev
		b.latest[ev.Kind] = &cp
		b.arm(time.Duration(float64(time.Second) / l.rate))
	} else {
		b.dropped[ev.Kind]++
		b.arm(rateReportEvery)
	}
	return false
}

// arm schedules a flush unless one is pending; b.mu is held.
func (b *eventBudget) arm(d time.Duration) {
	if b.timer == nil {
		b.timer = time.AfterFunc(d, b.flush)
	}
}

// flush sends the kept state events that fit and the dropped counts.
func (b *eventBudget) flush() {
	b.mu.Lock()
	b.timer = nil
	if b.closed {
		b.mu.Unlock()
		return
	}
	var out []*proto.BrowserEvent
	now := time.Now()
	for kind, ev := range b.latest {
		if b.buckets[kind].take(eventLimits[kind], now) {
			out = append(out, ev)
			delete(b.latest, kind)
		}
	}
	for kind, n := range b.dropped {
		out = append(out, &proto.BrowserEvent{BrowserSessionID: "", Kind: proto.EvBlocked,
			Detail: jsonOf(map[string]any{"reason": "rate", "kind": kind, "count": n})})
	}
	clear(b.dropped)
	if len(b.latest) > 0 {
		b.arm(time.Second)
	}
	b.mu.Unlock()
	for _, ev := range out {
		b.send(ev)
	}
}

func (b *eventBudget) close() {
	b.mu.Lock()
	b.closed = true
	if b.timer != nil {
		b.timer.Stop()
	}
	b.mu.Unlock()
}

// dialogPending reports a dialog event the person must answer.
func dialogPending(ev *proto.BrowserEvent) bool {
	var d struct {
		Action string `json:"action"`
	}
	return jsonInto(ev.Detail, &d) && d.Action == "pending"
}
