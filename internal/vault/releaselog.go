package vault

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"time"
)

// The worker's own release log (DESIGN §32.8): one JSON line per release attempt and
// one per outcome, appended and never rewritten, so the hub is not the only witness.

const releaseLogName = "releases.log"

// LogEntry is one line. It never holds a secret.
type LogEntry struct {
	Time      time.Time `json:"time"`
	User      string    `json:"user"`
	Account   string    `json:"account,omitempty"`
	RequestID string    `json:"request_id"`
	Item      string    `json:"item"`
	Origin    string    `json:"origin"`
	Outcome   string    `json:"outcome"` // "started", then a reason code
}

type releaseLog struct {
	mu   sync.Mutex
	path string
}

func (l *releaseLog) append(e LogEntry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(e)
	_, err = f.Write(append(b, '\n'))
	if serr := f.Sync(); err == nil {
		err = serr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// requestIDs are the ids the log has seen, so a restarted worker still refuses replays.
func (l *releaseLog) requestIDs() (map[string]bool, error) {
	seen := map[string]bool{}
	f, err := os.Open(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return seen, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var e LogEntry
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.RequestID != "" {
			seen[e.RequestID] = true
		}
	}
	return seen, sc.Err()
}

// ReadLog returns the entries of a release log (for `mado vault log`).
func ReadLog(dir string) ([]LogEntry, error) {
	f, err := os.Open(dir + "/" + releaseLogName)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []LogEntry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e LogEntry
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			out = append(out, e)
		}
	}
	return out, sc.Err()
}
