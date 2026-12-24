package worker

import (
	"strings"
	"testing"
)

// A page that has not named itself yet carries its URL as the title; the query and
// fragment stay out of the events.
func TestEventTitleDropsTheURLsQuery(t *testing.T) {
	for _, c := range []struct{ raw, title, want string }{
		{"http://127.0.0.1:8080/fields?token=SECRET#frag", "127.0.0.1:8080/fields?token=SECRET#frag", "127.0.0.1:8080/fields"},
		{"https://shop.test/a?x=1", "https://shop.test/a?x=1", "shop.test/a"},
		{"https://shop.test/a#k", "shop.test/a#k", "shop.test/a"},
		{"https://shop.test/a?x=1", "Checkout", "Checkout"},
		{"https://shop.test/a", "shop.test/a", "shop.test/a"},
		// Chromium's display form: escapes undone, the host in Unicode.
		{"https://shop.test/a?q=SECRET%20word", "shop.test/a?q=SECRET word", "shop.test/a"},
		{"https://xn--bcher-kva.example/a?t=SECRET", "bücher.example/a?…", "xn--bcher-kva.example/a"},
		{"https://shop.test/a#SECRET%21", "shop.test/a#SECRET!", "shop.test/a"},
	} {
		got := eventTitle(c.raw, c.title)
		if got != c.want {
			t.Errorf("%s %q: %q", c.raw, c.title, got)
		}
		if ev := navEvent("t1", c.raw, c.title); strings.Contains(ev.Title, "SECRET") {
			t.Error(ev.Title)
		}
	}
}
