package browser_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/egress"
)

// Two heavy public pages back to back in one instance through the real proxy (one
// load each, as a browser would): the second navigation must load. Needs Internet;
// MADO_BROWSER_INTERNET=1 runs it, MADO_HEAVY_URLS overrides the two pages.
func TestHeavyPagesBackToBack(t *testing.T) {
	if os.Getenv("MADO_BROWSER_INTERNET") != "1" {
		t.Skip("set MADO_BROWSER_INTERNET=1 to load public pages")
	}
	urls := []string{"https://www.asahi.com/", "https://www.yahoo.co.jp/"}
	if v := os.Getenv("MADO_HEAVY_URLS"); v != "" {
		urls = strings.Fields(v)
	}
	rt, ep, key := browsertest.StartBrowser(t, egress.Rules{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	d, err := cdp.Dial(ctx, ep.Dial, ep.WSPath) // the worker's client: page events are large
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	id, err := cdp.CreateTarget(ctx, d, "about:blank")
	if err != nil {
		t.Fatal(err)
	}
	sid, err := d.Attach(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	eval := func(expr string) string {
		var r struct {
			Result struct {
				Value any `json:"value"`
			} `json:"result"`
		}
		_ = d.Call(ctx, sid, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true}, &r)
		s, _ := r.Result.Value.(string)
		return s
	}
	for i, u := range urls {
		var nav struct{ ErrorText string }
		if err := d.Call(ctx, sid, "Page.navigate", map[string]any{"url": u}, &nav); err != nil {
			t.Fatal(err)
		}
		if nav.ErrorText != "" {
			t.Fatalf("page %d %s: %s", i+1, u, nav.ErrorText)
		}
		for j := 0; j < 300 && eval("document.readyState") != "complete"; j++ {
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(3 * time.Second) // late subresources
		limit, hosts, conns := 0, map[string]bool{}, 0
		for _, e := range rt.Destinations(key, 1000) {
			hosts[e.Host] = true
			conns++
			if e.Outcome == egress.ReasonLimit {
				limit++
			}
		}
		t.Logf("page %d %s: title %q; so far %d hosts, %d connections, %d capacity refusals", i+1, u, eval("document.title"),
			len(hosts), conns, limit)
		if eval("document.title") == "" || strings.Contains(eval("document.body ? document.body.innerText : ''"), "ERR_TUNNEL") {
			t.Fatalf("page %d did not load", i+1)
		}
	}
}
