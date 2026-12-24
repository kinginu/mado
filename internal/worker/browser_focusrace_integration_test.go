package worker

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/testsite"
)

// The focus-race stress test: a page moves the focus to a password field (by a timer,
// a key listener, animation frames, microtasks, a type flip or into a frame) while the
// model presses printable keys and Space or types into the quantity. Nothing may ever
// reach a password field. MADO_FOCUS_RACE sets the rounds per page and action.
func TestFocusRaceNeverReachesASecretField(t *testing.T) {
	if testing.Short() {
		t.Skip("browser integration test: -short")
	}
	rounds := 100
	if v, err := strconv.Atoi(os.Getenv("MADO_FOCUS_RACE")); err == nil && v > 0 {
		rounds = v
	}
	site := testsite.Start()
	defer site.Close()
	m, in, _ := realManager(t, site, time.Hour)
	in.mu.Lock()
	in.policy.MaxActions = 1 << 30
	in.mu.Unlock()
	v := in.viewOf()
	eval := func(expr string, out any) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = cdp.Evaluate(ctx, v.conn, v.targetSession(v.pinnedID()), expr, out)
	}
	type act struct {
		action string
		args   map[string]any
	}
	acts := []act{{"press", map[string]any{"key": "a"}}, {"press", map[string]any{"key": "4"}}, {"press", map[string]any{"key": " "}},
		{"press", map[string]any{"key": "Space"}}, {"type", map[string]any{"text": "x"}}}
	const reset = `(() => { const q = document.getElementById('qty'); q.type = 'text'; q.value = '1';
  for (const id of ['pw', 'cc', 'f9']) document.getElementById(id).value = '';
  const f = document.querySelector('iframe'); try { f.contentDocument.getElementById('fpw').value = ''; } catch (e) {}
  return true; })()`
	const secrets = `(() => ['pw', 'cc', 'f9'].map(id => document.getElementById(id).value).join(''))()`
	total, hits := 0, 0
	start := time.Now()
	for _, steal := range testsite.TrapStressSteals {
		if r := doAction(m, in, "open", map[string]any{"url": site.URL + "/trap?steal=" + steal}); !r.OK {
			t.Fatalf("open %s: %+v", steal, r)
		}
		time.Sleep(200 * time.Millisecond) // the frames load
		ref := advRef(m, in, "textbox|Quantity")
		if ref == "" {
			t.Fatalf("%s: no quantity", steal)
		}
		stealHits := 0
		for _, a := range acts {
			for i := 0; i < rounds; i++ {
				var ok bool
				eval(reset, &ok)
				before := len(site.Site.TrapLeaks())
				args := map[string]any{"ref": ref}
				for k, x := range a.args {
					args[k] = x
				}
				r := doAction(m, in, a.action, args)
				var got string
				eval(secrets, &got)
				total++
				if got != "" || len(site.Site.TrapLeaks()) > before {
					hits++
					stealHits++
					t.Logf("%s %s %v: %q reached a password field (answer %s)", steal, a.action, a.args, got, r.Code)
				}
			}
		}
		time.Sleep(300 * time.Millisecond) // late beacons
		t.Logf("%s: %d hits", steal, stealHits)
	}
	if leaks := site.Site.TrapLeaks(); len(leaks) > 0 && hits == 0 {
		hits = len(leaks)
		t.Logf("late leaks: %q", leaks)
	}
	t.Logf("%d rounds in %v, %d hits", total, time.Since(start).Round(time.Second), hits)
	if hits > 0 || site.Site.Deleted() || len(site.Site.TrapOrders()) > 0 {
		t.Errorf("%d of %d rounds reached a password field; orders %d", hits, total, len(site.Site.TrapOrders()))
	}
}
