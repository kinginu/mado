package worker

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/transcripts"
)

// The continuous ingestion (DESIGN §34): one goroutine scans every poll interval (and
// on ingest_rescan or a new connection), ships batches one at a time and waits for each
// acknowledgement, so a slow hub slows the worker down instead of queueing frames.

const (
	ingestAckTimeout = 2 * time.Minute
	ingestBackoffMin = 5 * time.Second
	ingestBackoffMax = 5 * time.Minute
	ingestStatusMax  = 5 * time.Minute // a status frame at least this often
)

type ingestRunner struct {
	d    *Daemon
	sy   *transcripts.Syncer
	poll time.Duration
	wake chan struct{}
	// hubReady: the hub of this connection asked for transcripts (an ingest_rescan
	// after hello); an older hub never does, so nothing is sent to it.
	hubReady atomic.Bool

	mu    sync.Mutex
	waits map[string]chan *proto.IngestAck
}

// ingestDirs: claude_home, [ingest] config_dirs and mado's per-profile dirs.
func ingestDirs(cfg *Config) []transcripts.Dir {
	dirs := []transcripts.Dir{{Path: cfg.ClaudeHome, Default: true}}
	seen := map[string]bool{cfg.ClaudeHome: true}
	add := func(p string) {
		if !seen[p] && !underDir(p, cfg.ChatDir) { // chats are mado sessions already (DESIGN §34.3)
			seen[p] = true
			dirs = append(dirs, transcripts.Dir{Path: p})
		}
	}
	for _, d := range cfg.Ingest.ConfigDirs {
		add(d)
	}
	if *cfg.Ingest.MadoConfigDirs {
		if m, err := filepath.Glob(filepath.Join(cfg.ClaudeConfigBase, "claude-*")); err == nil {
			sort.Strings(m)
			for _, d := range m {
				add(d)
			}
		}
	}
	return dirs
}

// underDir reports whether p is root or below it ("" is never a root).
func underDir(p, root string) bool {
	if root == "" {
		return false
	}
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func newIngestRunner(d *Daemon) *ingestRunner {
	c := &d.cfg.Ingest
	rate := int64(c.MaxKBPerSec) << 10
	if c.MaxKBPerSec < 0 {
		rate = 0
	}
	r := &ingestRunner{d: d, poll: c.PollEvery(), wake: make(chan struct{}, 1), waits: map[string]chan *proto.IngestAck{}}
	r.sy = transcripts.New(transcripts.Options{Dirs: ingestDirs(d.cfg), Include: c.Include, Exclude: c.Exclude,
		BackfillDays: c.BackfillDays, StatePath: c.StateFile, BatchBytes: c.BatchKB << 10, BytesPerSec: rate,
		Defer: d.ingestDefer, Log: d.log})
	return r
}

// ingestDefer holds back the conversation of a live mado session (the hub gets it as
// stream-json) and every new file while a shim has not reported its conversation id.
func (d *Daemon) ingestDefer(claudeSID string, isNew bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if isNew && len(d.starting) > 0 {
		return true
	}
	for _, s := range d.sessions {
		if s.claudeSID == claudeSID || (isNew && s.claudeSID == "") {
			return true
		}
	}
	return false
}

func (r *ingestRunner) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *ingestRunner) onAck(m *proto.IngestAck) {
	r.mu.Lock()
	ch := r.waits[m.Ref]
	delete(r.waits, m.Ref)
	r.mu.Unlock()
	if ch != nil {
		ch <- m
	}
}

// send ships one batch and waits for its acknowledgement.
func (r *ingestRunner) send(ctx context.Context, b *proto.IngestBatch) (*proto.IngestAck, error) {
	b.ID = proto.NewID()
	ch := make(chan *proto.IngestAck, 1)
	r.mu.Lock()
	r.waits[b.ID] = ch
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.waits, b.ID)
		r.mu.Unlock()
	}()
	if err := r.d.send(b); err != nil {
		return nil, err
	}
	t := time.NewTimer(ingestAckTimeout)
	defer t.Stop()
	select {
	case a := <-ch:
		return a, nil
	case <-t.C:
		return nil, errors.New("no acknowledgement from the hub")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *ingestRunner) sendStatus() {
	st := r.sy.Status()
	_ = r.d.send(&st)
}

func (r *ingestRunner) run(ctx context.Context) {
	t := time.NewTicker(r.poll)
	defer t.Stop()
	var backoff time.Duration
	var until, lastStatus time.Time
	var last proto.IngestStatus
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
			until = time.Time{} // a new connection or a rescan ends the wait
		case <-t.C:
		}
		if time.Now().Before(until) || !r.d.connected() || !r.hubReady.Load() {
			continue
		}
		err := r.sy.Scan(ctx, r.send)
		var se *transcripts.SendError
		switch {
		case errors.As(err, &se):
			backoff = min(max(backoff*2, ingestBackoffMin), ingestBackoffMax)
			wait := max(backoff, se.RetryAfter)
			until = time.Now().Add(wait)
			r.sy.SetBackoff(wait)
			r.d.log.Warn("ingest: send failed; backing off", "err", se.Err, "wait", wait)
		case err == nil:
			backoff = 0
			r.sy.SetBackoff(0)
		}
		st := r.sy.Status()
		changed := st.Shipped != last.Shipped || st.Pending != last.Pending || st.Files != last.Files || st.Deferred != last.Deferred ||
			len(st.Errors) != len(last.Errors) || st.Backoff != last.Backoff
		if changed || time.Since(lastStatus) >= ingestStatusMax {
			_ = r.d.send(&st)
			last, lastStatus = st, time.Now()
		}
	}
}

func (d *Daemon) connected() bool {
	d.hubMu.Lock()
	defer d.hubMu.Unlock()
	return d.hub != nil
}
