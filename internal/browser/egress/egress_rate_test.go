package egress

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A page looping over refused destinations is slowed down: beyond the refusal rate
// every answer waits refuseDelay.
func TestServerRefusalTarpit(t *testing.T) {
	old := refuseDelay
	refuseDelay = 300 * time.Millisecond
	t.Cleanup(func() { refuseDelay = old })
	p := New(Rules{}, &fakeResolver{}, "")
	var blocked atomic.Int64
	p.OnBlocked = func(LogEntry) { blocked.Add(1) }
	sock := startProxy(t, p)
	t0 := time.Now()
	var wg sync.WaitGroup
	for i := range 120 {
		wg.Go(func() {
			c := dialProxy(t, sock)
			connect(t, c, fmt.Sprintf("127.0.0.%d:443", 1+i%200))
		})
	}
	wg.Wait()
	if d := time.Since(t0); d < refuseDelay {
		t.Fatalf("120 refusals answered in %v", d)
	}
	if blocked.Load() != 120 {
		t.Fatalf("%d reported", blocked.Load())
	}
}

// Requests beyond request_rate wait for their turn.
func TestServerRequestRate(t *testing.T) {
	t.Setenv(TestEnv, "1")
	u := startUpstream(t)
	r := testRules(u)
	r.Config.RequestRate = 10 // burst 40
	p := New(r, &fakeResolver{}, "")
	sock := startProxy(t, p)
	t0 := time.Now()
	for range 55 {
		c := dialProxy(t, sock)
		fmt.Fprintf(c, "GET http://127.0.0.1:%d/ HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n", u.port())
		if _, err := c.Read(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		c.Close()
	}
	if d := time.Since(t0); d < time.Second {
		t.Fatalf("55 requests at 10/s with a burst of 40 took %v", d)
	}
}
