// Package transcripts is the worker side of the continuous transcript ingestion
// (DESIGN §34): it finds Claude Code's JSONL transcripts, keeps per-file offsets and
// identity in a state file, and ships complete new lines in bounded batches. A batch
// counts only once the hub acknowledged it, so a crash, a lost connection or a slow
// hub re-sends lines (which the hub deduplicates) and never skips any.
package transcripts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/history"
	"github.com/kinginu/mado/internal/proto"
)

// Dir is one Claude Code config dir; Default marks the user's own ~/.claude.
type Dir struct {
	Path    string
	Default bool
}

// Options configure a Syncer. Zero values take the defaults noted.
type Options struct {
	Dirs []Dir
	// Include and Exclude are patterns matched against the transcript's cwd and its
	// path: a plain path or one ending in /** matches that directory and below, any
	// other pattern is a filepath.Match glob. Exclude wins.
	Include, Exclude []string
	// BackfillDays: a file seen for the first time whose mtime is older is skipped up
	// to its current end; only lines added later are shipped. 0 = everything.
	BackfillDays int
	StatePath    string
	BatchBytes   int   // default 1 MiB; with Auto the cap of the automatic size
	MaxLine      int   // default 8 MiB; longer lines become a mado_oversize placeholder
	BytesPerSec  int64 // 0 = unlimited
	// Auto sizes batches from the time each takes to be acknowledged (pacer), so that
	// live frames sharing the connection wait at most about TargetDelay.
	Auto        bool
	TargetDelay time.Duration // default 150ms
	// LiveRecent reports live session traffic on the connection (smaller batches).
	LiveRecent func() bool
	// Parts reports that the hub takes a long line in pieces (proto.IngestFeatureParts).
	Parts func() bool
	// OnProgress is called after each acknowledged batch and at the start of a scan.
	OnProgress func()
	// RecheckUnreadable is how often a file the worker may not read is tried again
	// (default 1h); in between it is counted, not opened.
	RecheckUnreadable time.Duration
	// Defer reports a conversation that must not be shipped yet (a live mado session's,
	// or any new file while a mado session has not reported its conversation id).
	Defer func(claudeSessionID string, isNew bool) bool
	Now   func() time.Time
	Log   *slog.Logger
}

// Sender ships one batch and returns the hub's acknowledgement.
type Sender func(ctx context.Context, b *proto.IngestBatch) (*proto.IngestAck, error)

// SendError is a batch that was not acknowledged; the scan stops and the caller backs off.
type SendError struct {
	Err        error
	RetryAfter time.Duration
}

func (e *SendError) Error() string { return "ingest send: " + e.Err.Error() }
func (e *SendError) Unwrap() error { return e.Err }

const (
	headMax     = 4096 // bytes hashed at the start of a file
	tailMax     = 4096 // bytes hashed before the acknowledged offset
	maxErrors   = 20
	saveEvery   = 2 * time.Second
	cwdScanMax  = 256 << 10
	stateFormat = 1
)

// FileState is what the worker remembers of one transcript.
type FileState struct {
	Path      string `json:"path"`
	ConfigDir string `json:"config_dir"`
	Default   bool   `json:"default,omitempty"`
	SessionID string `json:"claude_session_id"`
	CWD       string `json:"cwd,omitempty"`
	// Identity: device and inode, a hash of the first HeadLen bytes and a hash of the
	// bytes [TailOff, Offset) just before the acknowledged offset.
	Dev      uint64 `json:"dev"`
	Ino      uint64 `json:"ino"`
	HeadLen  int    `json:"head_len"`
	HeadHash string `json:"head_hash"`
	TailOff  int64  `json:"tail_off"`
	TailHash string `json:"tail_hash,omitempty"`
	// Offset is the byte after the last acknowledged line.
	Offset int64 `json:"offset"`
	Gen    int   `json:"gen"`
	Size   int64 `json:"size"`
	MTime  int64 `json:"mtime"`
	// Skipped: outside the backfill horizon at first sight (Offset was set to its end).
	Skipped  bool      `json:"skipped,omitempty"`
	Excluded bool      `json:"excluded,omitempty"`
	Hub      string    `json:"hub_session,omitempty"` // the external session the hub reported
	Acked    time.Time `json:"acked,omitempty"`
	Err      string    `json:"err,omitempty"`
	ErrAt    time.Time `json:"err_at,omitempty"`
	// Unreadable: the last open failed for lack of permission (at UnreadableAt).
	Unreadable   bool      `json:"unreadable,omitempty"`
	UnreadableAt time.Time `json:"unreadable_at,omitempty"`
}

type stateFile struct {
	Format int                   `json:"format"`
	Files  map[string]*FileState `json:"files"`
}

// Syncer is the engine; Scan is not reentrant (one loop goroutine calls it).
type Syncer struct {
	opt Options

	files    map[string]*FileState // loop goroutine only
	dirty    bool
	lastSave time.Time
	lastSend time.Time

	pacer *pacer // nil unless Auto

	mu      sync.Mutex
	status  proto.IngestStatus
	shipped int64
	rw      rateWindow
}

// New loads the state file (a missing or unreadable one starts empty).
func New(opt Options) *Syncer {
	if opt.BatchBytes <= 0 {
		opt.BatchBytes = 1 << 20
	}
	if opt.MaxLine <= 0 {
		opt.MaxLine = 8 << 20
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	if opt.RecheckUnreadable <= 0 {
		opt.RecheckUnreadable = time.Hour
	}
	s := &Syncer{opt: opt, files: map[string]*FileState{}}
	if opt.Auto {
		s.pacer = newPacer(opt.BatchBytes, opt.TargetDelay, opt.LiveRecent)
	}
	if b, err := os.ReadFile(opt.StatePath); err == nil {
		var sf stateFile
		if json.Unmarshal(b, &sf) == nil && sf.Format == stateFormat && sf.Files != nil {
			s.files = sf.Files
		} else {
			opt.Log.Warn("ingest state unreadable; starting over (the hub deduplicates)", "file", opt.StatePath)
		}
	}
	s.status.Enabled = true
	for _, d := range opt.Dirs {
		s.status.Dirs = append(s.status.Dirs, d.Path)
	}
	return s
}

// Status is the latest scan's summary.
func (s *Syncer) Status() proto.IngestStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.status
	st.Shipped = s.shipped
	st.Errors = append([]proto.IngestError(nil), s.status.Errors...)
	st.Dirs = append([]string(nil), s.status.Dirs...)
	if s.status.ErrorKinds != nil {
		st.ErrorKinds = map[string]int{}
		for k, v := range s.status.ErrorKinds {
			st.ErrorKinds[k] = v
		}
	}
	st.Rate = s.rw.rate(s.opt.Now())
	st.ETASec = 0
	if st.Rate > 0 && st.Backlog > 0 {
		st.ETASec = st.Backlog / st.Rate
	}
	if s.pacer != nil {
		st.ChunkKB = s.pacer.size() >> 10
	}
	return st
}

func (s *Syncer) progress() {
	if s.opt.OnProgress != nil {
		s.opt.OnProgress()
	}
}

// errorKind groups a file's error for the status: permissions are counted apart.
func errorKind(err string) string {
	switch {
	case strings.Contains(err, "no such file"):
		return "vanished"
	case strings.Contains(err, "permission denied"):
		return "permissions"
	}
	return "read"
}

// SetBackoff records the caller's wait after a failed send ("" when none).
func (s *Syncer) SetBackoff(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d <= 0 {
		s.status.Backoff = ""
	} else {
		s.status.Backoff = d.Round(time.Second).String()
	}
}

// State returns a copy of one file's state (tests and the status page).
func (s *Syncer) State(path string) (FileState, bool) {
	f, ok := s.files[path]
	if !ok {
		return FileState{}, false
	}
	return *f, true
}

var reUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type found struct {
	path, dir, projectDir, sessionID string
	def                              bool
	size, mtime                      int64
	dev, ino                         uint64
}

// discover lists <dir>/projects/*/<uuid>.jsonl; subagent transcripts in deeper
// directories and symlinks are left out (as the import did, DESIGN §14).
func (s *Syncer) discover() []found {
	var out []found
	for _, d := range s.opt.Dirs {
		projs, err := os.ReadDir(filepath.Join(d.Path, "projects"))
		if err != nil {
			continue
		}
		for _, p := range projs {
			if !p.IsDir() {
				continue
			}
			dir := filepath.Join(d.Path, "projects", p.Name())
			ents, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, e := range ents {
				id, ok := strings.CutSuffix(e.Name(), ".jsonl")
				if !ok || !reUUID.MatchString(id) || !e.Type().IsRegular() {
					continue
				}
				fi, err := e.Info()
				if err != nil {
					continue
				}
				dev, ino := inode(fi)
				out = append(out, found{path: filepath.Join(dir, e.Name()), dir: d.Path, projectDir: p.Name(), sessionID: id,
					def: d.Default, size: fi.Size(), mtime: fi.ModTime().UnixNano(), dev: dev, ino: ino})
			}
		}
	}
	return out
}

// Scan does one pass: every new or changed file is checked and shipped up to its last
// complete line. A SendError stops the pass; other per-file errors are recorded.
func (s *Syncer) Scan(ctx context.Context, send Sender) error {
	now := s.opt.Now()
	all := s.discover()
	// Known files that grew first (live tails), then new files newest first.
	sort.SliceStable(all, func(i, j int) bool {
		_, ki := s.files[all[i].path]
		_, kj := s.files[all[j].path]
		if ki != kj {
			return ki
		}
		return all[i].mtime > all[j].mtime
	})
	seen := map[string]bool{}
	var st proto.IngestStatus
	var scanErr error
	// Progress during the scan: totals from what is known before shipping anything.
	done := func(fs *FileState, f found) bool {
		return fs != nil && (fs.Excluded || fs.Offset >= f.size)
	}
	recheck := func(fs *FileState) bool {
		return fs != nil && fs.Unreadable && now.Sub(fs.UnreadableAt) < s.opt.RecheckUnreadable
	}
	var total, acked int64
	var filesDone int
	for _, f := range all {
		fs := s.files[f.path]
		switch {
		case recheck(fs) || (fs != nil && fs.Excluded):
		case fs != nil:
			total, acked = total+f.size, acked+min(fs.Offset, f.size)
		default:
			total += f.size
		}
		if done(fs, f) {
			filesDone++
		}
	}
	s.mu.Lock()
	// "Scanning" means work to ship: a scan that finds nothing new does not flicker the page.
	s.status.Scanning, s.status.Files, s.status.FilesDone, s.status.BytesTotal, s.status.BytesAcked = total > acked, len(all), filesDone, total, acked
	s.status.Backlog = total - acked
	s.mu.Unlock()
	s.progress()
	for _, f := range all {
		seen[f.path] = true
		if ctx.Err() != nil {
			scanErr = ctx.Err()
			break
		}
		fs, known := s.files[f.path]
		wasDone := done(fs, f)
		if recheck(fs) {
			st.Unreadable++
			continue
		}
		if s.opt.Defer != nil && s.opt.Defer(f.sessionID, !known) {
			st.Deferred++
			if known {
				st.Backlog += max(0, f.size-fs.Offset)
			} else {
				st.Backlog += f.size
			}
			continue
		}
		if !known {
			fs = &FileState{Path: f.path}
			s.files[f.path] = fs
			s.dirty = true
		}
		fs.ConfigDir, fs.Default, fs.SessionID = f.dir, f.def, f.sessionID
		if scanErr == nil {
			err := s.syncFile(ctx, fs, f, !known || fs.HeadHash == "", now, send) // never opened counts as new
			var se *SendError
			switch {
			case err == nil:
				fs.Unreadable = false
			case errors.As(err, &se):
				scanErr = err
			case errors.Is(err, iofs.ErrPermission):
				// Counted, not an error: tried again after RecheckUnreadable.
				fs.Unreadable, fs.UnreadableAt, fs.Err = true, now, ""
				s.dirty = true
			default:
				fs.Err, fs.ErrAt = err.Error(), now
				s.dirty = true
			}
		}
		if fs.Unreadable {
			st.Unreadable++
			s.mu.Lock()
			s.status.BytesTotal -= f.size - min(fs.Offset, f.size)
			s.status.Backlog = s.status.BytesTotal - s.status.BytesAcked
			s.mu.Unlock()
			continue
		}
		if !wasDone && done(fs, f) {
			s.mu.Lock()
			s.status.FilesDone++
			s.mu.Unlock()
		}
		switch {
		case fs.Excluded:
			st.Excluded++
		case fs.Skipped && fs.Offset >= fs.Size:
			st.Skipped++
		case fs.Offset >= f.size:
			st.Tracked++
		default:
			st.Pending++
			st.Backlog += f.size - fs.Offset
		}
	}
	if scanErr == nil {
		for p := range s.files {
			if !seen[p] {
				delete(s.files, p) // gone; if it comes back it is sent again and deduplicated
				s.dirty = true
			}
		}
	}
	st.Files = len(all)
	var errs []proto.IngestError
	kinds := map[string]int{}
	for _, fs := range s.files {
		if fs.Err != "" {
			errs = append(errs, proto.IngestError{Path: fs.Path, Error: fs.Err, At: fs.ErrAt})
			kinds[errorKind(fs.Err)]++
		}
	}
	if st.Unreadable > 0 {
		kinds["unreadable (permissions)"] = st.Unreadable
	}
	sort.Slice(errs, func(i, j int) bool { return errs[i].At.After(errs[j].At) })
	if len(errs) > maxErrors {
		errs = errs[:maxErrors]
	}
	s.save(true)
	s.mu.Lock()
	st.Enabled, st.Dirs, st.LastScan, st.LastAck, st.Errors, st.Backoff = true, s.status.Dirs, now, s.status.LastAck, errs, s.status.Backoff
	if len(kinds) > 0 {
		st.ErrorKinds = kinds
	}
	// Totals of the state after the scan: what is shipped or left of the readable files.
	for _, f := range all {
		fs := s.files[f.path]
		if fs == nil || fs.Excluded || fs.Unreadable {
			continue
		}
		st.BytesTotal += f.size
		st.BytesAcked += min(fs.Offset, f.size)
		if fs.Offset >= f.size {
			st.FilesDone++
		}
	}
	st.FilesDone += st.Excluded
	s.status = st
	s.mu.Unlock()
	return scanErr
}

// syncFile checks one file's identity and ships what is new.
func (s *Syncer) syncFile(ctx context.Context, fs *FileState, f found, isNew bool, now time.Time, send Sender) error {
	unchanged := !isNew && f.dev == fs.Dev && f.ino == fs.Ino && f.size == fs.Size && f.mtime == fs.MTime
	if unchanged && !(fs.Excluded || fs.Offset < f.size) {
		return nil
	}
	if !unchanged {
		fh, err := os.Open(f.path)
		if err != nil {
			return err
		}
		reason, err := s.identity(fh, fs, f, isNew)
		fh.Close()
		if err != nil {
			return err
		}
		if reason != "" {
			s.opt.Log.Info("ingest: file starts over", "file", f.path, "reason", reason, "gen", fs.Gen+1)
			fs.Offset, fs.TailOff, fs.TailHash, fs.Skipped = 0, 0, "", false
			fs.Gen++
		}
		fs.Size, fs.MTime = f.size, f.mtime
		s.dirty = true
		if isNew {
			if fs.CWD == "" {
				fs.CWD = readCWD(f.path)
			}
			if fs.CWD == "" {
				fs.CWD = history.DecodeProjectDir(f.projectDir)
			}
			if d := s.opt.BackfillDays; d > 0 && time.Unix(0, f.mtime).Before(now.AddDate(0, 0, -d)) {
				end, err := history.ReadTail(f.path, 0, s.opt.MaxLine, s.opt.BatchBytes, func([]history.Line, int64) error { return nil })
				if err != nil {
					return err
				}
				fs.Skipped, fs.Offset = true, end
				return s.setTail(fs)
			}
		}
	}
	fs.Excluded = s.excluded(fs.CWD, f.path)
	if fs.Excluded || fs.Offset >= f.size {
		return nil
	}
	return s.ship(ctx, fs, f, send)
}

// identity fills in a new file's identity, or returns why a known file must start over.
func (s *Syncer) identity(fh *os.File, fs *FileState, f found, isNew bool) (string, error) {
	n := int(min(f.size, headMax))
	head := make([]byte, n)
	if _, err := io.ReadFull(fh, head); err != nil {
		return "", err
	}
	sum := hashHex(head)
	if isNew {
		fs.Dev, fs.Ino, fs.HeadLen, fs.HeadHash = f.dev, f.ino, n, sum
		return "", nil
	}
	var reason string
	switch {
	case f.dev != fs.Dev || f.ino != fs.Ino:
		reason = "replaced"
	case f.size < fs.Offset || f.size < int64(fs.HeadLen):
		reason = "truncated"
	case hashHex(head[:fs.HeadLen]) != fs.HeadHash:
		reason = "rewritten"
	case fs.TailHash != "" && fs.Offset > fs.TailOff:
		b := make([]byte, fs.Offset-fs.TailOff)
		if _, err := fh.ReadAt(b, fs.TailOff); err != nil {
			return "", err
		}
		if hashHex(b) != fs.TailHash {
			reason = "rewritten"
		}
	}
	fs.Dev, fs.Ino, fs.HeadLen, fs.HeadHash = f.dev, f.ino, n, sum
	return reason, nil
}

// setTail hashes the bytes just before Offset.
func (s *Syncer) setTail(fs *FileState) error {
	fs.TailOff, fs.TailHash = fs.Offset, ""
	if fs.Offset == 0 {
		return nil
	}
	fh, err := os.Open(fs.Path)
	if err != nil {
		return err
	}
	defer fh.Close()
	fs.TailOff = max(0, fs.Offset-tailMax)
	b := make([]byte, fs.Offset-fs.TailOff)
	if _, err := fh.ReadAt(b, fs.TailOff); err != nil {
		return err
	}
	fs.TailHash = hashHex(b)
	return nil
}

func (s *Syncer) ship(ctx context.Context, fs *FileState, f found, send Sender) error {
	file := proto.IngestFile{Path: f.path, ConfigDir: fs.ConfigDir, DefaultConfig: fs.Default, ClaudeSessionID: fs.SessionID,
		CWD: fs.CWD, Size: f.size, MTime: f.mtime}
	// one sends a batch, waits for its ack and feeds the pacer.
	one := func(b *proto.IngestBatch, n int) (*proto.IngestAck, error) {
		s.pace(ctx, n)
		t0 := time.Now()
		ack, err := send(ctx, b)
		if err != nil {
			return nil, &SendError{Err: err}
		}
		if s.pacer != nil {
			s.pacer.observe(n, time.Since(t0))
		}
		if !ack.OK {
			return nil, &SendError{Err: errors.New(ack.Error), RetryAfter: time.Duration(ack.RetryAfterMS) * time.Millisecond}
		}
		return ack, nil
	}
	emit := func(lines []history.Line, end int64) error {
		b := &proto.IngestBatch{File: file, Gen: fs.Gen, From: fs.Offset, End: end, Lines: make([]string, len(lines))}
		n := 0
		for i, l := range lines {
			b.Lines[i] = string(l.Raw)
			n += len(l.Raw)
		}
		var ack *proto.IngestAck
		var err error
		if len(lines) == 1 && s.pacer != nil && n > s.pacer.size() && s.opt.Parts != nil && s.opt.Parts() {
			ack, err = s.shipPieces(lines[0].Raw, b, one)
		} else {
			ack, err = one(b, n)
		}
		if err != nil {
			return err
		}
		now := s.opt.Now()
		s.mu.Lock()
		s.shipped += end - fs.Offset
		s.status.LastAck = now
		if s.status.Scanning {
			s.status.BytesAcked += end - fs.Offset
			s.status.Backlog = max(0, s.status.BytesTotal-s.status.BytesAcked)
		}
		s.rw.add(now, end-fs.Offset)
		s.mu.Unlock()
		fs.Offset, fs.Hub, fs.Acked, fs.Err = end, ack.SessionID, now, ""
		if err := s.setTail(fs); err != nil {
			return err
		}
		s.dirty = true
		s.save(false)
		s.progress()
		return nil
	}
	size := func() int {
		if s.pacer != nil {
			return s.pacer.size()
		}
		return s.opt.BatchBytes
	}
	end, err := history.ReadTailFunc(f.path, fs.Offset, s.opt.MaxLine, size, emit)
	if err != nil {
		return err
	}
	if end > fs.Offset {
		// Only blank lines after the last batch: nothing to acknowledge.
		fs.Offset = end
		s.dirty = true
		return s.setTail(fs)
	}
	return nil
}

// shipPieces sends one long line in pieces of the pacer's size; the hub acknowledges
// each piece as partial and the last one as the line's batch, which it returns.
func (s *Syncer) shipPieces(raw []byte, b *proto.IngestBatch, one func(*proto.IngestBatch, int) (*proto.IngestAck, error)) (*proto.IngestAck, error) {
	total := int64(len(raw))
	for off := 0; ; {
		n := cutUTF8(raw[off:], s.pacer.size())
		p := *b
		p.Lines, p.Part = []string{string(raw[off : off+n])}, &proto.IngestPart{Off: int64(off), Total: total}
		ack, err := one(&p, n)
		if err != nil {
			return nil, err
		}
		off += n
		if off >= len(raw) {
			return ack, nil
		}
		if !ack.Partial {
			return nil, &SendError{Err: errors.New("the hub did not take a piece of a long line")}
		}
	}
}

// cutUTF8 is at most n bytes of b ending on a character boundary (at least one byte).
func cutUTF8(b []byte, n int) int {
	if n >= len(b) {
		return len(b)
	}
	k := n
	for k > 0 && !utf8.RuneStart(b[k]) {
		k--
	}
	if k == 0 {
		return n
	}
	return k
}

// pace waits so that shipping stays under BytesPerSec.
func (s *Syncer) pace(ctx context.Context, n int) {
	if s.opt.BytesPerSec <= 0 {
		return
	}
	need := time.Duration(float64(n) / float64(s.opt.BytesPerSec) * float64(time.Second))
	wait := need - time.Since(s.lastSend)
	if wait > 0 {
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
	s.lastSend = time.Now()
}

// save writes the state file (always when final, else at most every saveEvery).
func (s *Syncer) save(final bool) {
	if !s.dirty || s.opt.StatePath == "" || (!final && time.Since(s.lastSave) < saveEvery) {
		return
	}
	b, err := json.Marshal(stateFile{Format: stateFormat, Files: s.files})
	if err == nil {
		err = writeAtomic(s.opt.StatePath, b)
	}
	if err != nil {
		s.opt.Log.Warn("ingest: save state", "file", s.opt.StatePath, "err", err)
		return
	}
	s.dirty, s.lastSave = false, time.Now()
}

func writeAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".ingest-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// excluded applies the include and exclude patterns to a transcript.
func (s *Syncer) excluded(cwd, path string) bool {
	for _, p := range s.opt.Exclude {
		if Match(p, cwd, path) {
			return true
		}
	}
	if len(s.opt.Include) == 0 {
		return false
	}
	for _, p := range s.opt.Include {
		if Match(p, cwd, path) {
			return false
		}
	}
	return true
}

// Match reports whether pattern matches the cwd or the path (see Options.Include).
func Match(pattern, cwd, path string) bool {
	pattern = filepath.Clean(pattern)
	under := func(p, base string) bool {
		return p != "" && (p == base || strings.HasPrefix(p, strings.TrimSuffix(base, "/")+"/"))
	}
	if base, ok := strings.CutSuffix(pattern, "/**"); ok {
		return under(cwd, base) || under(path, base)
	}
	if !strings.ContainsAny(pattern, "*?[") {
		return under(cwd, pattern) || under(path, pattern)
	}
	m1, _ := filepath.Match(pattern, cwd)
	m2, _ := filepath.Match(pattern, path)
	return m1 || m2
}

// readCWD is the cwd of the first line that has one, within the first lines.
func readCWD(path string) string {
	var cwd string
	stop := errors.New("stop")
	_, _ = history.ReadTail(path, 0, cwdScanMax, cwdScanMax, func(lines []history.Line, end int64) error {
		for _, l := range lines {
			if e := history.ParseEntry(l.Raw); e.CWD != "" {
				cwd = e.CWD
				return stop
			}
		}
		if end >= cwdScanMax {
			return stop
		}
		return nil
	})
	return cwd
}

func hashHex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// String is for logs.
func (f FileState) String() string {
	return fmt.Sprintf("%s off=%d gen=%d", f.Path, f.Offset, f.Gen)
}
