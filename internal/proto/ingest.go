package proto

import (
	"fmt"
	"time"
)

// Continuous transcript ingestion (DESIGN §34): the worker tails Claude Code's JSONL
// transcripts and ships new lines; the hub stores them as external sessions and
// acknowledges each batch. The worker keeps the offsets; the hub deduplicates by line
// key, so a batch sent twice stores nothing twice.

// Frame types.
const (
	TIngestBatch  = "ingest_batch"  // worker -> hub
	TIngestStatus = "ingest_status" // worker -> hub
	TIngestAck    = "ingest_ack"    // hub -> worker
	TIngestRescan = "ingest_rescan" // hub -> worker
)

// CapIngest is the hello capability of a worker that runs the ingestion.
const CapIngest = "ingest"

// IngestFile names a transcript file and what the worker knows of it.
type IngestFile struct {
	Path            string `json:"path"`
	ConfigDir       string `json:"config_dir"`
	DefaultConfig   bool   `json:"default_config,omitempty"` // ConfigDir is the user's own ~/.claude
	ClaudeSessionID string `json:"claude_session_id"`
	CWD             string `json:"cwd,omitempty"` // from the file's first line with a cwd, else the decoded directory
	Size            int64  `json:"size"`
	MTime           int64  `json:"mtime"` // unix nanoseconds
}

// IngestBatch carries complete lines (without the newline) read from byte From up to
// End. Gen counts the times the worker started the file over (rotation, truncation,
// rewrite); a batch with From 0 and Gen > 0 is such a restart.
type IngestBatch struct {
	Header
	File  IngestFile `json:"file"`
	Gen   int        `json:"gen"`
	From  int64      `json:"from"`
	End   int64      `json:"end"`
	Lines []string   `json:"lines"`
	// Part: Lines holds one piece of a single long line (only to a hub that offered
	// IngestFeatureParts). Pieces are acknowledged with Partial until the last one,
	// whose ack is the line's.
	Part *IngestPart `json:"part,omitempty"`
}

// IngestPart places a piece of a line: Off is the number of bytes of the line before
// it, Total the line's length; pieces are cut on UTF-8 boundaries.
type IngestPart struct {
	Off   int64 `json:"off"`
	Total int64 `json:"total"`
}

// IngestFeatureParts: the hub reassembles a long line sent in pieces (IngestBatch.Part).
const IngestFeatureParts = "parts"

// IngestAck answers one batch (Ref = the batch's frame id). OK means every line is
// stored, a duplicate or deliberately skipped; the worker then advances to End.
// RetryAfterMS asks the worker to wait before it sends again (overload, no owner).
type IngestAck struct {
	Header
	Ref          string `json:"ref"`
	OK           bool   `json:"ok"`
	Error        string `json:"error,omitempty"`
	RetryAfterMS int64  `json:"retry_after_ms,omitempty"`
	SessionID    string `json:"session_id,omitempty"` // the external session the file maps to, if any
	Stored       int    `json:"stored"`
	Duplicate    int    `json:"duplicate"`
	Covered      int    `json:"covered"` // lines a mado-started session already has
	Dropped      int    `json:"dropped"`
	Partial      bool   `json:"partial,omitempty"` // a piece of a line was taken; nothing stored yet
}

// IngestError is one file's latest failure.
type IngestError struct {
	Path  string    `json:"path"`
	Error string    `json:"error"`
	At    time.Time `json:"at"`
}

// IngestStatus is the worker's view, sent after hello, after each scan that changed
// something and at least every few minutes.
type IngestStatus struct {
	Header
	Enabled  bool          `json:"enabled"`
	Dirs     []string      `json:"dirs"`
	Files    int           `json:"files"`    // transcripts found
	Tracked  int           `json:"tracked"`  // shipped up to their end
	Pending  int           `json:"pending"`  // with lines not acknowledged yet
	Skipped  int           `json:"skipped"`  // outside the backfill horizon at first sight
	Excluded int           `json:"excluded"` // by the include/exclude patterns
	Deferred int           `json:"deferred"` // conversations of live mado sessions, shipped when they end
	Backlog  int64         `json:"backlog"`  // bytes not acknowledged yet
	LastScan time.Time     `json:"last_scan"`
	LastAck  time.Time     `json:"last_ack"`
	Shipped  int64         `json:"shipped"` // bytes acknowledged since the worker started
	Errors   []IngestError `json:"errors,omitempty"`
	Backoff  string        `json:"backoff,omitempty"` // the wait after a failed send, while it lasts

	// Progress, sent during a scan too (absent from workers before it).
	Scanning   bool           `json:"scanning,omitempty"`
	FilesDone  int            `json:"files_done,omitempty"`  // files shipped to their end, skipped or excluded
	BytesTotal int64          `json:"bytes_total,omitempty"` // size of the readable files to ship
	BytesAcked int64          `json:"bytes_acked,omitempty"` // of which acknowledged
	Rate       int64          `json:"rate,omitempty"`        // acknowledged bytes per second, last minute
	ETASec     int64          `json:"eta_sec,omitempty"`     // backlog / rate, 0 when unknown
	ChunkKB    int            `json:"chunk_kb,omitempty"`    // the current batch size of the automatic pacing
	Unreadable int            `json:"unreadable,omitempty"`  // files the worker may not read (permissions), checked hourly
	ErrorKinds map[string]int `json:"error_kinds,omitempty"` // files per kind of error
}

// IngestRescan asks the worker to scan now. Features lists what the hub accepts
// beyond the first release (IngestFeatureParts); old workers ignore it.
type IngestRescan struct {
	Header
	Features []string `json:"features,omitempty"`
}

func init() {
	typeOf[TIngestBatch] = func() Frame { return &IngestBatch{} }
	typeOf[TIngestStatus] = func() Frame { return &IngestStatus{} }
	typeOf[TIngestAck] = func() Frame { return &IngestAck{} }
	typeOf[TIngestRescan] = func() Frame { return &IngestRescan{} }
	for _, name := range []string{TIngestBatch, TIngestStatus, TIngestAck, TIngestRescan} {
		nameOf[fmt.Sprintf("%T", typeOf[name]())] = name
	}
}
