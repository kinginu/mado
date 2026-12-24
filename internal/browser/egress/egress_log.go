package egress

import (
	"encoding/json"
	"os"
	"sync"
)

// The destination log: JSON lines in logs/<key>.jsonl rotated at logRotate bytes into
// <path>.1 (two files kept), and the newest ringSize entries in memory for Recent. A
// tunnel shows in memory when it opens and reaches the file when it closes, with bytes.
var (
	logRotate = int64(10 << 20)
	ringSize  = 1000
)

type destLog struct {
	path string

	mu   sync.Mutex
	f    *os.File
	size int64
	ring []LogEntry
	seqs []uint64 // the sequence number of each ring slot
	seq  uint64
	next int
	full bool
}

func newDestLog(path string) *destLog {
	return &destLog{path: path, ring: make([]LogEntry, ringSize), seqs: make([]uint64, ringSize)}
}

// add records a finished attempt (a refusal, a plain request) in memory and the file.
func (l *destLog) add(e LogEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.push(e)
	l.write(e)
}

// open records a tunnel that opened (memory only) and returns its handle for done.
func (l *destLog) open(e LogEntry) uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.push(e)
}

// done updates an open tunnel's entry with its bytes and writes its line.
func (l *destLog) done(seq uint64, e LogEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.seqs {
		if l.seqs[i] == seq {
			l.ring[i] = e
			break
		}
	}
	l.write(e)
}

func (l *destLog) push(e LogEntry) uint64 {
	l.seq++
	l.ring[l.next], l.seqs[l.next] = e, l.seq
	if l.next = (l.next + 1) % len(l.ring); l.next == 0 {
		l.full = true
	}
	return l.seq
}

func (l *destLog) write(e LogEntry) {
	if l.path == "" {
		return
	}
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	b = append(b, '\n')
	if l.f != nil && l.size+int64(len(b)) > logRotate {
		l.f.Close()
		l.f = nil
		_ = os.Rename(l.path, l.path+".1")
	}
	if l.f == nil {
		f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		st, _ := f.Stat()
		l.f, l.size = f, 0
		if st != nil {
			l.size = st.Size()
		}
	}
	n, _ := l.f.Write(b)
	l.size += int64(n)
}

// recent returns up to n entries, newest first.
func (l *destLog) recent(n int) []LogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	have := l.next
	if l.full {
		have = len(l.ring)
	}
	if n <= 0 || n > have {
		n = have
	}
	out := make([]LogEntry, 0, n)
	for i := 1; i <= n; i++ {
		out = append(out, l.ring[(l.next-i+len(l.ring))%len(l.ring)])
	}
	return out
}

func (l *destLog) close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil {
		err := l.f.Close()
		l.f = nil
		return err
	}
	return nil
}
