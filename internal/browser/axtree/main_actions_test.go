package axtree

import (
	"context"
	"flag"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser/axtree/axtest"
)

// The integration tests share one development Chromium container (axtest.Image,
// a stand-in for the real Runtime) and skip cleanly without Docker or the image.
var chromeAddr, chromeSkip string

func TestMain(m *testing.M) {
	flag.Parse()
	stop := func() {}
	if testing.Short() && os.Getenv("MADO_ACT_CDP") == "" {
		chromeSkip = "-short"
	} else {
		var err error
		chromeAddr, stop, chromeSkip, err = axtest.StartChromium()
		if err != nil {
			fmt.Fprintln(os.Stderr, "chromium:", err)
			os.Exit(1)
		}
	}
	code := m.Run()
	stop()
	os.Exit(code)
}

type env struct {
	t     *testing.T
	ctx   context.Context
	conn  *axtest.Conn
	page  *Page
	sites *axtest.Sites
}

func newEnv(t *testing.T) *env {
	t.Helper()
	if chromeAddr == "" {
		t.Skip("browser integration test: " + chromeSkip)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	ws, err := axtest.BrowserWSURL(ctx, chromeAddr)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := axtest.DialURL(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	tid, err := conn.NewPage(ctx, "about:blank")
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(ctx, conn, tid, Options{HandleDialogs: true})
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, ctx: ctx, conn: conn, page: p, sites: axtest.StartSites(t)}
	t.Cleanup(func() {
		p.Close()
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if ts, err := conn.Targets(c); err == nil {
			for _, x := range ts {
				if x.Type == "page" {
					_ = conn.Call(c, "", "Target.closeTarget", map[string]any{"targetId": x.TargetID}, nil)
				}
			}
		}
		// Keep one blank page so the browser stays up for the next test.
		_, _ = conn.NewPage(c, "about:blank")
		conn.Close()
	})
	return e
}

func (e *env) open(path string) State {
	e.t.Helper()
	st, _, err := e.page.Open(e.ctx, e.sites.URL+path)
	if err != nil {
		e.t.Fatalf("open %s: %v", path, err)
	}
	return st
}

func (e *env) snap(interactive bool) Snap {
	e.t.Helper()
	s, err := e.page.Snapshot(e.ctx, SnapOptions{Interactive: interactive})
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}
