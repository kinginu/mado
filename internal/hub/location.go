package hub

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/location"
	"github.com/kinginu/mado/internal/records"
)

// The location history in the hub (DESIGN §30): setup, the debounced detection after
// ingest, and the background imports.

type locState struct {
	store  *location.Store
	derive *location.Deriver
	cfg    *LocationConfig
	spool  string     // directory of uploads waiting for their import
	tiles  *tileCache // nil when the map is off

	mu      sync.Mutex
	pending map[string][2]int64 // user -> span of points added since the last detection
	timers  map[string]*time.Timer
	work    sync.Mutex // one detection or import writes at a time
	wg      sync.WaitGroup
	ctx     context.Context
	cancel  context.CancelFunc
	queue   chan importJob
}

type importJob struct {
	user, path string
	imp        *location.Import
}

func (h *Hub) setupLocation() error {
	c := &h.cfg.Location
	if err := c.applyDefaults(); err != nil {
		return err
	}
	if !*c.Enabled {
		return nil
	}
	if h.records == nil {
		h.log.Warn("[location] needs [records]; the location history is off")
		return nil
	}
	st := &location.Store{DB: h.store.db}
	if err := st.FailUnfinishedImports(); err != nil {
		return err
	}
	var dbFile string
	_ = h.store.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&dbFile)
	spool := filepath.Join(os.TempDir(), "mado-loc-imports")
	if dbFile != "" {
		spool = filepath.Join(filepath.Dir(dbFile), "loc-imports")
	}
	_ = os.RemoveAll(spool) // uploads of imports a restart interrupted
	if err := os.MkdirAll(spool, 0o700); err != nil {
		return err
	}
	l := &locState{store: st, cfg: c, spool: spool, pending: map[string][2]int64{}, timers: map[string]*time.Timer{},
		queue:  make(chan importJob, 64),
		derive: &location.Deriver{Loc: st, Rec: h.records, Params: c.params}}
	if *c.Map.Tiles != "" {
		dir := filepath.Join(os.TempDir(), "mado-tile-cache")
		if dbFile != "" {
			dir = filepath.Join(filepath.Dir(dbFile), "tile-cache")
		}
		tc, err := newTileCache(&c.Map, tileCacheDir(dir, *c.Map.Tiles))
		if err != nil {
			return err
		}
		l.tiles = tc
	}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	h.loc = l
	l.wg.Add(1)
	go h.importLoop(l)
	return nil
}

func (h *Hub) closeLocation() {
	l := h.loc
	if l == nil {
		return
	}
	l.cancel()
	l.mu.Lock()
	for _, t := range l.timers {
		t.Stop()
	}
	l.timers = map[string]*time.Timer{}
	l.mu.Unlock()
	l.wg.Wait()
}

// pointsAdded schedules detection over the span of new points for the user.
func (h *Hub) pointsAdded(user string, from, to int64) {
	l := h.loc
	if l == nil || from == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctx.Err() != nil {
		return
	}
	sp, ok := l.pending[user]
	if !ok {
		sp = [2]int64{from, to}
	}
	sp[0], sp[1] = min(sp[0], from), max(sp[1], to)
	l.pending[user] = sp
	if t := l.timers[user]; t != nil {
		t.Reset(l.cfg.delay)
		return
	}
	l.timers[user] = time.AfterFunc(l.cfg.delay, func() { h.detectPending(l, user) })
}

// detectPending runs the scheduled detection of a user now.
func (h *Hub) detectPending(l *locState, user string) {
	l.mu.Lock()
	sp, ok := l.pending[user]
	delete(l.pending, user)
	delete(l.timers, user)
	if !ok || l.ctx.Err() != nil {
		l.mu.Unlock()
		return
	}
	l.wg.Add(1)
	l.mu.Unlock()
	defer l.wg.Done()
	l.work.Lock()
	defer l.work.Unlock()
	if _, err := l.derive.Rebuild(user, h.userTZ(user), sp[0], sp[1]); err != nil {
		h.log.Warn("location detection", "user", user, "err", err)
	}
}

// flushDetection runs every scheduled detection now (tests, shutdown-free).
func (h *Hub) flushDetection() {
	l := h.loc
	l.mu.Lock()
	var users []string
	for u, t := range l.timers {
		t.Stop()
		users = append(users, u)
	}
	l.mu.Unlock()
	for _, u := range users {
		h.detectPending(l, u)
	}
}

func (h *Hub) importLoop(l *locState) {
	defer l.wg.Done()
	for {
		select {
		case <-l.ctx.Done():
			return
		case j := <-l.queue:
			h.runImport(l, j)
		}
	}
}

// runImport parses an upload; only the detection afterwards excludes other writers,
// so the API stays responsive during a long import.
func (h *Hub) runImport(l *locState, j importJob) {
	defer os.Remove(j.path)
	m := j.imp
	m.State, m.StartedAt = location.ImportRunning, time.Now().UnixMilli()
	_ = l.store.SaveImport(j.user, m)
	f, err := os.Open(j.path)
	if err == nil {
		im := &location.Importer{D: l.derive, User: j.user, TZ: h.userTZ(j.user), Thin: l.cfg.thin, Import: m, Context: l.ctx,
			Progress: func(m *location.Import) { _ = l.store.SaveImport(j.user, m) }}
		err = im.Run(f)
		f.Close()
		if a, b := im.Span(); err == nil && a != 0 {
			l.work.Lock()
			_, err = l.derive.Rebuild(j.user, im.TZ, a, b)
			l.work.Unlock()
		}
	}
	m.FinishedAt = time.Now().UnixMilli()
	switch {
	case err == nil:
		m.State, m.BytesDone = location.ImportDone, m.Size
	case location.Stopped(err):
		m.State, m.Error = location.ImportFailed, "interrupted by a hub restart; upload the file again"
	default:
		m.State, m.Error = location.ImportFailed, errText(err)
		h.log.Warn("location import", "user", j.user, "import", m.ID, "err", err)
	}
	_ = l.store.SaveImport(j.user, m)
}

// errText is a user-facing error: validation text as is, anything else generic.
func errText(err error) string {
	var le location.Error
	var re records.Error
	if errors.As(err, &le) || errors.As(err, &re) {
		return err.Error()
	}
	return "internal error"
}
