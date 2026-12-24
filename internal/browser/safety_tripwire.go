package browser

import (
	"hash/fnv"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Tripwire flags text read on one site that is about to leave for another (DESIGN
// §36.22): the hub remembers hashes of the page text the model read per chat session,
// in memory, and checks outgoing URLs and typed values against them. It is a tripwire
// for the obvious case (a long verbatim copy), not a guarantee: encoded, paraphrased
// or short pieces pass, and nothing survives a hub restart.
type Tripwire struct {
	// MinLen is the shortest copied run that counts, in letters and digits (default 40).
	MinLen int

	mu       sync.Mutex
	sessions map[string]*tripSession
}

type tripSession struct {
	excerpts []tripExcerpt
	used     time.Time
}

type tripExcerpt struct {
	host   string
	hashes map[uint64]struct{}
}

const (
	tripStride      = 4    // a window is kept at every 4th position
	tripExcerpts    = 24   // per session, the newest
	tripSessions    = 500  // sessions kept, the least recently used dropped
	tripMaxRunes    = 6e4  // text remembered per excerpt
	tripDefaultMin  = 40   // letters and digits
	tripMaxOutgoing = 16e3 // runes of an outgoing string checked
)

// NewTripwire returns an empty tripwire.
func NewTripwire() *Tripwire { return &Tripwire{sessions: map[string]*tripSession{}} }

func (w *Tripwire) k() int {
	if w.MinLen > 0 {
		return w.MinLen
	}
	return tripDefaultMin
}

// Remember records text the model read on host in a chat session.
func (w *Tripwire) Remember(sessionID, host, text string) {
	r := tripNorm(text)
	k := w.k()
	if len(r) < k {
		return
	}
	if len(r) > tripMaxRunes {
		r = r[:tripMaxRunes]
	}
	ex := tripExcerpt{host: strings.ToLower(host), hashes: map[uint64]struct{}{}}
	for i := 0; i+k <= len(r); i += tripStride {
		ex.hashes[runeHash(r[i:i+k])] = struct{}{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.sessions[sessionID]
	if s == nil {
		if len(w.sessions) >= tripSessions {
			w.dropOldest()
		}
		s = &tripSession{}
		w.sessions[sessionID] = s
	}
	s.used = time.Now()
	s.excerpts = append(s.excerpts, ex)
	if len(s.excerpts) > tripExcerpts {
		s.excerpts = s.excerpts[len(s.excerpts)-tripExcerpts:]
	}
}

func (w *Tripwire) dropOldest() {
	oldest, at := "", time.Time{}
	for id, s := range w.sessions {
		if oldest == "" || s.used.Before(at) {
			oldest, at = id, s.used
		}
	}
	delete(w.sessions, oldest)
}

// Check reports whether outgoing (a URL, or a value to type on destHost) carries a
// run of at least MinLen letters and digits read on another site of the session; it
// returns that site's host.
func (w *Tripwire) Check(sessionID, destHost, outgoing string) (from string, hit bool) {
	r := tripNorm(outgoing)
	k := w.k()
	if len(r) < k+tripStride-1 {
		return "", false
	}
	if len(r) > tripMaxOutgoing {
		r = r[:tripMaxOutgoing]
	}
	destHost = strings.ToLower(destHost)
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.sessions[sessionID]
	if s == nil {
		return "", false
	}
	for i := 0; i+k <= len(r); i++ {
		h := runeHash(r[i : i+k])
		for j := len(s.excerpts) - 1; j >= 0; j-- {
			ex := s.excerpts[j]
			if sameSite(ex.host, destHost) {
				continue
			}
			if _, ok := ex.hashes[h]; ok {
				return ex.host, true
			}
		}
	}
	return "", false
}

// Forget drops a session's memory.
func (w *Tripwire) Forget(sessionID string) {
	w.mu.Lock()
	delete(w.sessions, sessionID)
	w.mu.Unlock()
}

// sameSite: equal hosts, or one a subdomain of the other.
func sameSite(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return a == b || strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a)
}

// tripNorm decodes URL escapes, folds width and case and keeps letters and digits.
func tripNorm(s string) []rune {
	for i := 0; i < 3 && strings.Contains(s, "%"); i++ {
		d, err := url.PathUnescape(strings.ReplaceAll(s, "+", " "))
		if err != nil {
			break
		}
		s = d
	}
	s = strings.ToLower(norm.NFKC.String(s))
	out := make([]rune, 0, len(s))
	for _, c := range s {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			out = append(out, c)
		}
	}
	return out
}

func runeHash(r []rune) uint64 {
	h := fnv.New64a()
	var b [4]byte
	for _, c := range r {
		b[0], b[1], b[2], b[3] = byte(c), byte(c>>8), byte(c>>16), byte(c>>24)
		h.Write(b[:])
	}
	return h.Sum64()
}
