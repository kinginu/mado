package media

import (
	"sync"
	"sync/atomic"
)

// Msg is one message for a live viewer: a binary media message or a JSON text.
type Msg struct {
	Binary bool
	Data   []byte
}

// Sub is one viewer's queues: C for media, T for text (state, events, log). A full
// queue drops its oldest message, so a slow viewer loses frames and never slows the
// hub's read of the worker connection; frames never push text out (T is separate and
// deeper, see TextDepth).
type Sub struct {
	C       chan Msg
	T       chan Msg
	Dropped atomic.Int64
	key     string
}

// TextDepth is the depth of a viewer's text queue.
const TextDepth = 64

// Fanout hands messages of a browser session to its viewers.
type Fanout struct {
	mu   sync.Mutex
	subs map[string]map[*Sub]struct{}
	// OnViewers is called (outside the lock) with a session's viewer count after it
	// changes: the hub turns the screencast on at 1 and off at 0.
	OnViewers func(key string, n int)
}

// Subscribe adds a viewer of key with a queue of depth (at least 1); cancel removes it.
func (f *Fanout) Subscribe(key string, depth int) (s *Sub, cancel func()) {
	s = &Sub{C: make(chan Msg, max(depth, 1)), T: make(chan Msg, TextDepth), key: key}
	f.mu.Lock()
	if f.subs == nil {
		f.subs = map[string]map[*Sub]struct{}{}
	}
	if f.subs[key] == nil {
		f.subs[key] = map[*Sub]struct{}{}
	}
	f.subs[key][s] = struct{}{}
	n := len(f.subs[key])
	cb := f.OnViewers
	f.mu.Unlock()
	if cb != nil {
		cb(key, n)
	}
	var once sync.Once
	return s, func() {
		once.Do(func() {
			f.mu.Lock()
			delete(f.subs[key], s)
			n := len(f.subs[key])
			if n == 0 {
				delete(f.subs, key)
			}
			cb := f.OnViewers
			f.mu.Unlock()
			if cb != nil {
				cb(key, n)
			}
		})
	}
}

// Viewers is the number of viewers of key.
func (f *Fanout) Viewers(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.subs[key])
}

// Publish offers m to every viewer of key without blocking.
func (f *Fanout) Publish(key string, m Msg) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for s := range f.subs[key] {
		q := s.C
		if !m.Binary {
			q = s.T
		}
		for {
			select {
			case q <- m:
			default:
				select { // full: drop the oldest and try again
				case <-q:
					s.Dropped.Add(1)
				default:
				}
				continue
			}
			break
		}
	}
}
