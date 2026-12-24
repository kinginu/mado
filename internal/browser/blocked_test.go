package browser

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser/egress"
)

// 10000 refusals of three hosts and 500 other hosts in one window become a bounded
// number of events whose counts add up to every refusal.
func TestBlockCoalescer(t *testing.T) {
	var mu sync.Mutex
	events, total, hostsInSummary := 0, 0, 0
	c := newBlockCoalescer(func(e egress.LogEntry, n, hosts int) {
		mu.Lock()
		events++
		total += n
		if e.Outcome == OutcomeMany {
			hostsInSummary += hosts
		}
		mu.Unlock()
	})
	c.window = 100 * time.Millisecond
	defer c.close()
	for i := range 10000 {
		c.add(egress.LogEntry{Host: fmt.Sprintf("h%d.example", i%3), Outcome: egress.ReasonPrivate})
	}
	for i := range 500 {
		c.add(egress.LogEntry{Host: fmt.Sprintf("o%d.example", i), Outcome: egress.ReasonNotAllowed})
	}
	time.Sleep(350 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if total != 10500 {
		t.Fatalf("counts add up to %d", total)
	}
	if events > 2*c.maxPerWindow+2 {
		t.Fatalf("%d events", events)
	}
	if hostsInSummary < 480 {
		t.Fatalf("summary names %d hosts", hostsInSummary)
	}
}
