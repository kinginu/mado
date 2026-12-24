package worker

import (
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser/testsite"
)

// A page's window.open: the popup loads and the opener stays responsive.
func TestRealWindowOpenPopup(t *testing.T) {
	site := testsite.Start()
	defer site.Close()
	m, in, _ := realManager(t, site, time.Hour)
	if r := doAction(m, in, "open", map[string]string{"url": site.URL + "/newtab"}); !r.OK {
		t.Fatalf("open: %+v", r)
	}
	start := time.Now()
	r := doAction(m, in, "click", map[string]string{"ref": realRef(t, m, in, "button", "Open a window")})
	if !r.OK || time.Since(start) > 8*time.Second {
		t.Fatalf("click on window.open: %+v after %v", r, time.Since(start))
	}
	deadline := time.Now().Add(10 * time.Second)
	var tabs string
	for time.Now().Before(deadline) {
		tabs = string(doAction(m, in, "tabs", map[string]string{"op": "list"}).Data)
		if strings.Count(tabs, `"host":"127.0.0.1`) >= 2 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if strings.Count(tabs, `"host":"127.0.0.1`) < 2 {
		t.Fatalf("the popup did not load: %s", tabs)
	}
	start = time.Now()
	if r := doAction(m, in, "open", map[string]string{"url": site.URL + "/slow?ms=300"}); !r.OK || time.Since(start) > 8*time.Second {
		t.Fatalf("the opener after the popup: %+v after %v", r, time.Since(start))
	}
}
