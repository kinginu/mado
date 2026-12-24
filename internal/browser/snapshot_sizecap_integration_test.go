package browser_test

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/egress"
)

// An interactive snapshot over the cap keeps its headings and dialog, cuts long
// containers to their first items, and each "(+N more, use scope=…)" selector, passed
// back as scope, shows the items it stands for (DESIGN §36.27).
func TestSnapshotSizeCapRealBrowser(t *testing.T) {
	_, ep, _ := browsertest.StartBrowser(t, egress.Rules{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn, err := cdp.Dial(ctx, ep.Dial, ep.WSPath)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var b strings.Builder
	b.WriteString(`<title>Cap</title><div role="dialog" aria-label="Cookies"><button>Reject all</button><button>Accept all</button></div>`)
	b.WriteString(`<nav id="site-nav"><ul>`)
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&b, `<li><a href="/n/%d">Section %d</a></li>`, i, i)
	}
	b.WriteString(`</ul></nav><main><h1>Results</h1><div class="x"><ol>`)
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&b, `<li><button>Item %d</button></li>`, i)
	}
	b.WriteString(`</ol></div><h2>End</h2></main>`)
	tid, err := cdp.CreateTarget(ctx, conn, "about:blank")
	if err != nil {
		t.Fatal(err)
	}
	sid, err := conn.Attach(ctx, tid)
	if err != nil {
		t.Fatal(err)
	}
	if err := cdp.Navigate(ctx, conn, sid, "data:text/html,"+url.PathEscape(b.String())); err != nil {
		t.Fatal(err)
	}
	snap := browser.NewSnapshotter(conn, browser.Tab{ID: tid}, "")
	const max = 4000
	s, err := snap.Snapshot(ctx, browser.SnapshotOptions{InteractiveOnly: true, MaxChars: max})
	if err != nil {
		t.Fatal(err)
	}
	if s.Truncated || len(s.Text) > max {
		t.Fatalf("truncated %v, %d bytes\n%s", s.Truncated, len(s.Text), s.Text)
	}
	for _, want := range []string{`button "Reject all"`, `button "Accept all"`, `heading "Results"`, `heading "End"`, `link "Section 0"`, `button "Item 0"`} {
		if !strings.Contains(s.Text, want) {
			t.Errorf("missing %s in\n%s", want, s.Text)
		}
	}
	markers := regexp.MustCompile(`\(\+(\d+) more, use scope="((?:[^"\\]|\\.)*)"\)`).FindAllStringSubmatch(s.Text, -1)
	if len(markers) != 2 {
		t.Fatalf("markers %v in\n%s", markers, s.Text)
	}
	for i, m := range markers {
		sc, err := snap.Snapshot(ctx, browser.SnapshotOptions{InteractiveOnly: true, Scope: strings.ReplaceAll(m[2], `\"`, `"`)})
		if err != nil {
			t.Fatalf("scope %q: %v", m[2], err)
		}
		last := []string{`link "Section 299"`, `button "Item 199"`}[i]
		if !strings.Contains(sc.Text, last) || strings.Contains(sc.Text, "more, use scope") || sc.Truncated {
			t.Errorf("scope %q:\n%s", m[2], sc.Text)
		}
	}
	// Under the cap nothing changes: the same page without the lists has no marker.
	small, err := snap.Snapshot(ctx, browser.SnapshotOptions{InteractiveOnly: true, Scope: "main", MaxChars: 1 << 20})
	if err != nil || strings.Contains(small.Text, "more, use scope") {
		t.Fatalf("%v\n%s", err, small.Text)
	}
}
