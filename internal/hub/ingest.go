package hub

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/proto"
)

// IngestConfig is hub.toml's [ingest] (DESIGN §34.9).
type IngestConfig struct {
	// Enabled defaults to true: workers with the ingest capability are asked for
	// their transcripts.
	Enabled *bool `toml:"enabled"`
	// Owners maps a machine name to the user (e-mail or sub) its transcripts belong
	// to. Without an entry, an owner set on the machine page counts, else the hub's
	// only user, else the machine's batches are refused until an owner is set.
	Owners map[string]string `toml:"owners"`
	// RetentionDays deletes external sessions whose last line is older (0 = never).
	RetentionDays int `toml:"retention_days"`
}

func (c *IngestConfig) applyDefaults() error {
	if c.Enabled == nil {
		on := true
		c.Enabled = &on
	}
	if c.RetentionDays < 0 {
		return fmt.Errorf("[ingest] retention_days: not negative (0 = keep everything)")
	}
	return nil
}

func (c *IngestConfig) on() bool { return c.Enabled != nil && *c.Enabled }

const (
	ingestMaxLines  = 20000
	ingestMaxBytes  = 24 << 20
	ingestRetryOff  = time.Hour
	ingestRetryNoOw = 10 * time.Minute
	recordEvery     = 2 * time.Second // the first storage pass after start-up
	recordMinGap    = 100 * time.Millisecond
	recordIdle      = time.Minute // between looks for work once there is none
	storagePassStep = 200         // events converted per step
)

var reClaudeID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// sessionRecord is the hub's state for §34: one batch is stored at a time, and the
// background pass that moves old events' bodies out and retires expired sessions.
type sessionRecord struct {
	mu         sync.Mutex // one batch at a time
	stop, done chan struct{}
}

func (h *Hub) setupSessionRecord() error {
	if err := h.cfg.Ingest.applyDefaults(); err != nil {
		return err
	}
	h.rec = &sessionRecord{stop: make(chan struct{}), done: make(chan struct{})}
	go h.recordLoop()
	return nil
}

func (h *Hub) closeSessionRecord() {
	if h.rec == nil {
		return
	}
	select {
	case <-h.rec.stop:
		return
	default:
	}
	close(h.rec.stop)
	<-h.rec.done
}

// recordLoop runs the storage pass (DESIGN §34.6) until no session from before it is
// left, and the retention once an hour.
func (h *Hub) recordLoop() {
	defer close(h.rec.done)
	t := time.NewTimer(recordEvery)
	defer t.Stop()
	var lastRetention time.Time
	skipped, _ := h.store.StoragePassSkipped()
	for {
		select {
		case <-h.rec.stop:
			return
		case <-t.C:
		}
		t0 := time.Now()
		h.store.bg.Lock()
		more, err := h.store.MigrateStorageStep(storagePassStep)
		if err != nil {
			h.log.Warn("storage pass", "err", err)
			more = false
		}
		if n, last := h.store.StoragePassSkipped(); n > skipped {
			h.log.Warn("storage pass: rows left in their older layout", "count", n, "last", last)
			skipped = n
		}
		merged, err := h.store.CompactColdStep()
		h.store.bg.Unlock()
		if err != nil {
			h.log.Warn("storage compaction", "err", err)
			merged = false
		}
		if time.Since(lastRetention) >= time.Hour {
			h.retainExternal(time.Now())
			lastRetention = time.Now()
		}
		switch {
		case more || merged:
			// Busy at most a fifth of the time: the database stays free for live traffic.
			t.Reset(max(recordMinGap, 4*time.Since(t0)))
		default:
			t.Reset(recordIdle)
		}
	}
}

// retainExternal deletes external sessions past [ingest] retention_days.
func (h *Hub) retainExternal(now time.Time) {
	days := h.cfg.Ingest.RetentionDays
	if days <= 0 {
		return
	}
	ids, err := h.store.ExternalSessionsBefore(tsString(now.AddDate(0, 0, -days)))
	if err != nil {
		h.log.Error("ingest retention", "err", err)
		return
	}
	for _, id := range ids {
		if _, err := h.store.DeleteSession(id); err != nil {
			h.log.Error("ingest retention: delete", "session", id, "err", err)
		}
	}
	if len(ids) > 0 {
		h.log.Info("ingest retention: deleted external sessions", "sessions", len(ids), "days", days)
		h.store.Audit("", "ingest_retention", fmt.Sprintf("%d sessions older than %d days", len(ids), days))
	}
}

// machineOwner is the user a machine's transcripts belong to (DESIGN §34.5): the owner
// set on the machine page, else [ingest] owners, else the hub's only user; "" when
// none of these names an existing user.
func (h *Hub) machineOwner(machineID string) string {
	m, err := h.store.Machine(machineID)
	if err != nil {
		return ""
	}
	if sub := h.store.MachineOwner(machineID); sub != "" {
		if _, err := h.store.User(sub); err == nil {
			return sub
		}
	}
	if who := h.cfg.Ingest.Owners[m.Name]; who != "" {
		return h.store.UserSubOf(who)
	}
	return h.store.OnlyUser()
}

func validIngestBatch(m *proto.IngestBatch) error {
	f := m.File
	switch {
	case !proto.CleanAbs(f.Path) || !strings.HasSuffix(f.Path, ".jsonl"):
		return errors.New("bad path")
	case !reClaudeID.MatchString(f.ClaudeSessionID) || filepath.Base(f.Path) != f.ClaudeSessionID+".jsonl":
		return errors.New("bad conversation id")
	case f.ConfigDir != "" && !proto.CleanAbs(f.ConfigDir):
		return errors.New("bad config dir")
	case f.CWD != "" && !strings.HasPrefix(f.CWD, "/"):
		return errors.New("bad cwd")
	case m.From < 0 || m.End < m.From || m.Gen < 0:
		return errors.New("bad range")
	case len(m.Lines) > ingestMaxLines:
		return errors.New("too many lines")
	}
	n := 0
	for _, l := range m.Lines {
		n += len(l)
	}
	if n > ingestMaxBytes {
		return errors.New("batch too large")
	}
	return nil
}

// ingestRescan asks a worker for its transcripts and tells it what this hub accepts.
func ingestRescan() *proto.IngestRescan {
	return &proto.IngestRescan{Features: []string{proto.IngestFeatureParts}}
}

// ingestPiece is a long line being received in pieces (IngestBatch.Part).
type ingestPiece struct {
	path      string
	gen       int
	from, end int64
	total     int64
	buf       []byte
}

// takePiece adds a piece to the connection's line in progress. It reports whether the
// line is complete (m.Lines then holds the whole line) or an error.
func (wc *workerConn) takePiece(m *proto.IngestBatch) (bool, error) {
	p := m.Part
	if len(m.Lines) != 1 || p.Off < 0 || p.Total <= 0 || p.Total > ingestMaxBytes || p.Off+int64(len(m.Lines[0])) > p.Total {
		return false, errors.New("bad piece")
	}
	wc.pieceMu.Lock()
	defer wc.pieceMu.Unlock()
	cur := wc.piece
	if p.Off == 0 {
		cur = &ingestPiece{path: m.File.Path, gen: m.Gen, from: m.From, end: m.End, total: p.Total}
		wc.piece = cur
	}
	if cur == nil || cur.path != m.File.Path || cur.gen != m.Gen || cur.from != m.From || cur.end != m.End ||
		cur.total != p.Total || int64(len(cur.buf)) != p.Off {
		wc.piece = nil
		return false, errors.New("piece out of order; send the line again from its start")
	}
	cur.buf = append(cur.buf, m.Lines[0]...)
	if int64(len(cur.buf)) < p.Total {
		return false, nil
	}
	m.Lines[0], m.Part, wc.piece = string(cur.buf), nil, nil
	return true, nil
}

// onIngestBatch stores one batch and acknowledges it (DESIGN §34.4). The worker sends
// the next batch only after the ack, so batches of one machine never overlap.
func (h *Hub) onIngestBatch(ctx context.Context, wc *workerConn, m *proto.IngestBatch) {
	ack := &proto.IngestAck{Ref: m.ID}
	defer func() { _ = wc.send(ctx, ack) }()
	if !h.cfg.Ingest.on() {
		ack.Error, ack.RetryAfterMS = "ingest is off on this hub", ingestRetryOff.Milliseconds()
		return
	}
	if m.Part != nil {
		if err := validIngestBatch(m); err != nil {
			ack.Error = err.Error()
			return
		}
		complete, err := wc.takePiece(m)
		if err != nil {
			ack.Error = err.Error()
			return
		}
		if !complete {
			ack.OK, ack.Partial = true, true
			return
		}
	}
	if err := validIngestBatch(m); err != nil {
		ack.Error = err.Error()
		h.log.Warn("bad ingest batch", "machine", wc.machineID, "path", m.File.Path, "err", err)
		return
	}
	owner := h.machineOwner(wc.machineID)
	if owner == "" {
		ack.Error, ack.RetryAfterMS = "this machine has no owner on the hub; set one on its machine page or in [ingest] owners",
			ingestRetryNoOw.Milliseconds()
		return
	}
	h.rec.mu.Lock()
	defer h.rec.mu.Unlock()
	spans, err := h.store.madoSpans(wc.machineID, m.File.ClaudeSessionID)
	if err != nil {
		ack.Error, ack.RetryAfterMS = "internal error", time.Minute.Milliseconds()
		h.log.Error("ingest: mado sessions", "err", err)
		return
	}
	res, err := h.store.StoreIngest(wc.machineID, owner, m, spans, time.Now())
	if err != nil {
		ack.Error, ack.RetryAfterMS = "internal error", time.Minute.Milliseconds()
		h.log.Error("ingest: store", "machine", wc.machineID, "path", m.File.Path, "err", err)
		return
	}
	ack.OK, ack.SessionID = true, res.SessionID
	ack.Stored, ack.Duplicate, ack.Covered, ack.Dropped = res.Stored, res.Dup, res.Covered, res.Dropped
	if res.Stored > 0 {
		h.ingestDigestBaseline(res.SessionID, res.Owner)
		if h.broker.watching(res.SessionID) {
			for _, e := range res.Events {
				if data := h.eventJSONLite(res.SessionID, e); data != "" {
					h.broker.publish(res.SessionID, sseMsg{event: "block", id: strconv.FormatInt(e.Seq, 10), data: data})
				}
			}
		}
	}
}

// ingestDigestBaseline keeps the backfill from flooding the digester (DESIGN §34.8):
// lines older than backfill_days count as digested, by their own timestamps.
func (h *Hub) ingestDigestBaseline(sid, owner string) {
	d := h.digests
	if d == nil {
		return
	}
	cut := tsString(time.Now().AddDate(0, 0, -*d.cfg.BackfillDays))
	if _, err := d.db.Exec(`INSERT OR IGNORE INTO chat_digest_state(session_id, owner_sub, digested_seq) VALUES(?,?,0)`, sid, owner); err != nil {
		h.log.Warn("ingest: digest state", "err", err)
		return
	}
	if _, err := d.db.Exec(`UPDATE chat_digest_state SET digested_seq=MAX(digested_seq, `+digestedBefore("?")+`) WHERE session_id=?`,
		sid, cut, sid, sid); err != nil {
		h.log.Warn("ingest: digest baseline", "err", err)
	}
}

// digestedBefore is SQL for the last seq of a session's leading run of events older
// than a cut-off (args: session id, cut, session id). Event times are not monotonic in
// a transcript, so a stale line late in the file must not mark the newer ones digested.
func digestedBefore(sid string) string {
	return `COALESCE((SELECT MIN(seq)-1 FROM events WHERE session_id=` + sid + ` AND ts>=?),
		(SELECT COALESCE(MAX(seq),0) FROM events WHERE session_id=` + sid + `))`
}

// --- store helpers

// MachineOwner is the owner set on the machine page, "" when none.
func (s *Store) MachineOwner(machineID string) string {
	var sub string
	_ = s.db.QueryRow(`SELECT COALESCE(owner_sub,'') FROM machines WHERE id=?`, machineID).Scan(&sub)
	return sub
}

func (s *Store) SetMachineOwner(machineID, sub string) error {
	_, err := s.db.Exec(`UPDATE machines SET owner_sub=? WHERE id=?`, sub, machineID)
	return err
}

// UserSubOf resolves an e-mail or a sub to a known user's sub, "" when unknown.
func (s *Store) UserSubOf(who string) string {
	var sub string
	err := s.db.QueryRow(`SELECT sub FROM users WHERE sub=? OR lower(email)=lower(?) ORDER BY sub=? DESC LIMIT 1`, who, who, who).Scan(&sub)
	if err != nil {
		return ""
	}
	return sub
}

// OnlyUser is the sub of the hub's single user, "" when there are none or several.
func (s *Store) OnlyUser() string {
	var n int
	var sub sql.NullString
	if s.db.QueryRow(`SELECT COUNT(*), MAX(sub) FROM users`).Scan(&n, &sub) != nil || n != 1 {
		return ""
	}
	return sub.String
}

// ExternalSessionsBefore lists external sessions whose last line is older than ts.
func (s *Store) ExternalSessionsBefore(ts string) ([]string, error) {
	rows, err := s.db.Query(`SELECT id FROM sessions WHERE origin=? AND COALESCE(last_ts,'')<>'' AND last_ts<? LIMIT 1000`, OriginExternal, ts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
