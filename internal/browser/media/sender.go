// Package media carries the browser's binary messages (DESIGN §36.10): Sender on the
// worker writes screencast frames and download bytes to the hub connection, Fanout
// on the hub hands each frame to the live viewers without ever waiting for one.
package media

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/kinginu/mado/internal/proto"
)

// Frames never queue on the worker: each browser session has one slot, a newer frame
// replaces a waiting one. The writer (the worker's prioritised hub writer) puts control
// frames first, media next and ingestion last, so control traffic waits at most for
// the one message being written. A per-session byte rate spaces a session's frames.

// WriteTimeout bounds one binary write; a slower link drops the frame.
const WriteTimeout = 5 * time.Second

// WriteFunc writes one binary message to the hub connection of the moment.
type WriteFunc func(ctx context.Context, msg []byte) error

// ConnWriter is a WriteFunc over whatever conn returns at the time (nil = disconnected).
func ConnWriter(conn func() *websocket.Conn) WriteFunc {
	return func(ctx context.Context, msg []byte) error {
		c := conn()
		if c == nil {
			return errors.New("hub not connected")
		}
		return c.Write(ctx, websocket.MessageBinary, msg)
	}
}

type mediaSlot struct {
	msg  []byte
	done func()
}

// Sender writes binary messages through its WriteFunc.
type Sender struct {
	write WriteFunc
	log   *slog.Logger

	mu     sync.Mutex
	slots  map[string]*mediaSlot // by browser session: the frame waiting
	order  []string              // sessions with a waiting frame, oldest first
	rate   map[string]int        // by browser session: bytes per second, 0 = no cap
	nextAt map[string]time.Time  // by browser session: the earliest next write under the cap
	wake   chan struct{}

	Sent, Dropped, Bytes atomic.Int64
}

// NewSender writes through write; call Run.
func NewSender(write WriteFunc, log *slog.Logger) *Sender {
	return &Sender{write: write, log: log, slots: map[string]*mediaSlot{}, rate: map[string]int{},
		nextAt: map[string]time.Time{}, wake: make(chan struct{}, 1)}
}

// SetRate caps a browser session's frames at bytesPerSec (0 = no cap).
func (s *Sender) SetRate(bsid string, bytesPerSec int) {
	s.mu.Lock()
	if bytesPerSec <= 0 {
		delete(s.rate, bsid)
		delete(s.nextAt, bsid)
	} else {
		s.rate[bsid] = bytesPerSec
	}
	s.mu.Unlock()
	s.poke()
}

func (s *Sender) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Offer queues a frame for its browser session; done runs once the frame was
// written or dropped (the screencast acks the frame to Chrome there, so Chrome
// sends the next one only then). It never blocks.
func (s *Sender) Offer(h proto.MediaHeader, jpeg []byte, done func()) {
	msg, err := proto.EncodeMedia(proto.MediaFrame, h, jpeg)
	if err != nil {
		s.Dropped.Add(1)
		if done != nil {
			done()
		}
		return
	}
	s.mu.Lock()
	old := s.slots[h.BrowserSessionID]
	if old == nil {
		s.order = append(s.order, h.BrowserSessionID)
	}
	s.slots[h.BrowserSessionID] = &mediaSlot{msg: msg, done: done}
	s.mu.Unlock()
	if old != nil {
		s.Dropped.Add(1)
		if old.done != nil {
			old.done()
		}
	}
	s.poke()
}

// Run writes waiting frames until ctx ends.
func (s *Sender) Run(ctx context.Context) {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		id, slot, wait := s.next(time.Now())
		if slot == nil {
			if wait > 0 {
				timer.Reset(wait)
			}
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			case <-timer.C:
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			continue
		}
		start := time.Now()
		if err := s.writeOne(ctx, slot.msg); err != nil {
			s.Dropped.Add(1)
		} else {
			s.Sent.Add(1)
			s.Bytes.Add(int64(len(slot.msg)))
		}
		s.mu.Lock()
		if r := s.rate[id]; r > 0 {
			s.nextAt[id] = start.Add(time.Duration(float64(len(slot.msg)) / float64(r) * float64(time.Second)))
		}
		s.mu.Unlock()
		if slot.done != nil {
			slot.done()
		}
	}
}

// next takes the oldest waiting frame whose session may write at now; without one it
// returns how long until a capped session may (0 = nothing waits).
func (s *Sender) next(now time.Time) (string, *mediaSlot, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var wait time.Duration
	for i, id := range s.order {
		if at := s.nextAt[id]; at.After(now) {
			if d := at.Sub(now); wait == 0 || d < wait {
				wait = d
			}
			continue
		}
		s.order = append(s.order[:i:i], s.order[i+1:]...)
		slot := s.slots[id]
		delete(s.slots, id)
		return id, slot, 0
	}
	return "", nil, wait
}

func (s *Sender) writeOne(ctx context.Context, msg []byte) error {
	wctx, cancel := context.WithTimeout(ctx, WriteTimeout)
	defer cancel()
	return s.write(wctx, msg)
}

// SendBlob writes r as MediaBlob chunks for a download query, in order, the last
// one flagged; it blocks (downloads are rare and capped by the caller).
func (s *Sender) SendBlob(ctx context.Context, requestID string, r io.Reader) error {
	buf := make([]byte, proto.BlobChunk)
	for seq := int64(0); ; seq++ {
		n, err := io.ReadFull(r, buf)
		last := err == io.EOF || err == io.ErrUnexpectedEOF
		if err != nil && !last {
			return err
		}
		msg, eerr := proto.EncodeMedia(proto.MediaBlob, proto.MediaHeader{RequestID: requestID, Seq: seq, Last: last}, buf[:n])
		if eerr != nil {
			return eerr
		}
		if err := s.writeOne(ctx, msg); err != nil {
			return err
		}
		if last {
			return nil
		}
	}
}
