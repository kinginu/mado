package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// M27b: the tile proxy, the QR code and records that span days (DESIGN §30.12).

type fakeTiles struct {
	srv      *httptest.Server
	hits     atomic.Int32
	inflight atomic.Int32
	peak     atomic.Int32
	fail     atomic.Bool
	delay    time.Duration
	mu       sync.Mutex
	agents   []string
	paths    []string
}

func newFakeTiles(t *testing.T, delay time.Duration) *fakeTiles {
	f := &fakeTiles{delay: delay}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		n := f.inflight.Add(1)
		defer f.inflight.Add(-1)
		for {
			p := f.peak.Load()
			if n <= p || f.peak.CompareAndSwap(p, n) {
				break
			}
		}
		f.mu.Lock()
		f.agents = append(f.agents, r.UserAgent())
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()
		time.Sleep(f.delay)
		if f.fail.Load() {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		// A PNG signature and the path, 1 KiB in all, so sizes are predictable.
		b := append([]byte("\x89PNG\r\n\x1a\n"+r.URL.Path+"|"), make([]byte, 1024)...)
		w.Write(b[:1024])
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func tileCfg(t *testing.T, upstream string, mb int, ttl string) *LocationMapConfig {
	t.Helper()
	tpl := upstream + "/{z}/{x}/{y}.png"
	c := &LocationMapConfig{Tiles: &tpl, CacheMB: mb, CacheTTL: ttl, MaxZoom: 5}
	if err := c.applyDefaults(); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTileCacheHitMissStaleAndFailure(t *testing.T) {
	up := newFakeTiles(t, 0)
	dir := t.TempDir()
	tc, err := newTileCache(tileCfg(t, up.srv.URL, 10, "1h"), dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	b, err := tc.tile(ctx, 3, 1, 2)
	if err != nil || !strings.Contains(string(b), "/3/1/2.png") || up.hits.Load() != 1 {
		t.Fatalf("miss: %v %q hits %d", err, b[:20], up.hits.Load())
	}
	if _, err := tc.tile(ctx, 3, 1, 2); err != nil || up.hits.Load() != 1 {
		t.Fatalf("hit went upstream: %v %d", err, up.hits.Load())
	}
	if _, err := os.Stat(filepath.Join(dir, "3", "1", "2.png")); err != nil {
		t.Fatal("not on disk:", err)
	}
	if !strings.HasPrefix(up.agents[0], "mado-tile-proxy/") {
		t.Errorf("user agent %q", up.agents[0])
	}
	// A stale tile is fetched again; when the upstream fails the stale copy is served.
	old := time.Now().Add(-2 * time.Hour)
	os.Chtimes(filepath.Join(dir, "3", "1", "2.png"), old, old)
	if _, err := tc.tile(ctx, 3, 1, 2); err != nil || up.hits.Load() != 2 {
		t.Fatalf("stale not refreshed: %v %d", err, up.hits.Load())
	}
	os.Chtimes(filepath.Join(dir, "3", "1", "2.png"), old, old)
	up.fail.Store(true)
	if b, err := tc.tile(ctx, 3, 1, 2); err != nil || !strings.Contains(string(b), "/3/1/2.png") {
		t.Fatalf("stale fallback: %v", err)
	}
	// Nothing cached and the upstream down: the error the handler turns into 503.
	if _, err := tc.tile(ctx, 3, 0, 0); err != errTileUpstream {
		t.Fatalf("failure: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "3", "0", "0.png")); err == nil {
		t.Error("a failure was cached")
	}
	// A restart reads the cache back.
	tc2, _ := newTileCache(tc.cfg, dir)
	if n, k := tc2.size(); k != 1 || n != 1024 {
		t.Errorf("reloaded index %d bytes %d tiles", n, k)
	}
}

func TestTileCacheDirPerTemplate(t *testing.T) {
	base := t.TempDir()
	a := tileCacheDir(base, "https://a.example/{z}/{x}/{y}.png")
	os.MkdirAll(filepath.Join(a, "1", "0"), 0o700)
	os.WriteFile(filepath.Join(a, "1", "0", "0.png"), []byte("x"), 0o600)
	if again := tileCacheDir(base, "https://a.example/{z}/{x}/{y}.png"); again != a {
		t.Fatalf("not stable: %s %s", a, again)
	}
	if _, err := os.Stat(filepath.Join(a, "1", "0", "0.png")); err != nil {
		t.Fatal("the same template lost its cache")
	}
	b := tileCacheDir(base, "https://b.example/{z}/{x}/{y}.png")
	if b == a {
		t.Fatal("two templates share a cache")
	}
	if _, err := os.Stat(a); err == nil {
		t.Error("the old template's cache was kept")
	}
}

func TestTileCacheEvictsLeastRecentlyUsed(t *testing.T) {
	up := newFakeTiles(t, 0)
	dir := t.TempDir()
	tc, _ := newTileCache(tileCfg(t, up.srv.URL, 1, "1h"), dir) // 1 MiB = 1024 tiles of 1 KiB
	ctx := context.Background()
	for i := 0; i < 1024; i++ {
		if _, err := tc.tile(ctx, 10, i, 0); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if n, k := tc.size(); k != 1024 || n != 1<<20 {
		t.Fatalf("before the cap: %d %d", n, k)
	}
	tc.tile(ctx, 10, 0, 0) // used again: the newest now
	tc.tile(ctx, 10, 0, 1) // over the cap: evict down to 90 %
	n, k := tc.size()
	if n > 9<<20/10 || k < 900 {
		t.Fatalf("after eviction: %d bytes %d tiles", n, k)
	}
	if _, err := os.Stat(filepath.Join(dir, "10", "0", "0.png")); err != nil {
		t.Error("the recently used tile was evicted")
	}
	if _, err := os.Stat(filepath.Join(dir, "10", "1", "0.png")); err == nil {
		t.Error("the least recently used tile was kept")
	}
	files := 0
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			files++
		}
		return nil
	})
	if files != k {
		t.Errorf("%d files on disk, index has %d", files, k)
	}
}

func TestTileCacheSingleflightAndConcurrency(t *testing.T) {
	up := newFakeTiles(t, 50*time.Millisecond)
	tc, _ := newTileCache(tileCfg(t, up.srv.URL, 10, "1h"), t.TempDir())
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := tc.tile(context.Background(), 4, i%4, 0); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if h := up.hits.Load(); h != 4 {
		t.Errorf("20 requests of 4 tiles made %d upstream requests", h)
	}
	if p := up.peak.Load(); p > 2 {
		t.Errorf("%d upstream requests at once, limit 2", p)
	}
}

func TestTileRouteAuthZoomAndOff(t *testing.T) {
	x := newChatHub(t)
	up := newFakeTiles(t, 0)
	tc, _ := newTileCache(tileCfg(t, up.srv.URL, 10, "1h"), t.TempDir())
	x.h.loc.tiles = tc
	get := func(c *http.Client, p string) (int, string, string) {
		resp, err := c.Get(x.srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
	}
	if st, ct, b := get(x.c, "/api/loc/tiles/2/1/3.png"); st != 200 || ct != "image/png" || !strings.Contains(b, "/2/1/3.png") {
		t.Fatalf("tile: %d %s", st, ct)
	}
	if st, _, _ := get(http.DefaultClient, "/api/loc/tiles/2/1/3.png"); st != 401 {
		t.Errorf("no session: %d", st)
	}
	for _, p := range []string{"/api/loc/tiles/6/0/0.png", "/api/loc/tiles/2/4/0.png", "/api/loc/tiles/2/0/-1.png",
		"/api/loc/tiles/2/0/0.jpg", "/api/loc/tiles/a/0/0.png"} {
		if st, _, _ := get(x.c, p); st != 404 {
			t.Errorf("%s: %d", p, st)
		}
	}
	if up.hits.Load() != 1 {
		t.Errorf("refused tiles went upstream: %d", up.hits.Load())
	}
	up.fail.Store(true)
	if st, _, _ := get(x.c, "/api/loc/tiles/2/0/0.png"); st != 503 {
		t.Errorf("upstream down: %d", st)
	}
	var s struct{ Map map[string]any }
	x.getJSON(t, "/api/loc/status", &s)
	if s.Map["tiles"] != "/api/loc/tiles/{z}/{x}/{y}.png" || s.Map["max_zoom"] != float64(5) || s.Map["attribution"] != "© OpenStreetMap contributors" {
		t.Errorf("status map %v", s.Map)
	}
	x.h.loc.tiles = nil // tiles = ""
	if st, _, _ := get(x.c, "/api/loc/tiles/2/1/3.png"); st != 404 {
		t.Errorf("map off: %d", st)
	}
	s.Map = nil
	x.getJSON(t, "/api/loc/status", &s)
	if s.Map != nil {
		t.Errorf("map off in status: %v", s.Map)
	}
}

func TestLocationMapConfig(t *testing.T) {
	var c LocationConfig
	if err := c.applyDefaults(); err != nil || *c.Map.Tiles != defaultTileURL || c.Map.CacheMB != 300 || c.Map.ttl != 7*24*time.Hour || c.Map.MaxZoom != 19 {
		t.Fatalf("defaults: %v %+v", err, c.Map)
	}
	if err := c.applyDefaults(); err != nil || *c.Map.Tiles != defaultTileURL {
		t.Fatalf("not idempotent: %v", err)
	}
	off := ""
	c2 := LocationConfig{Map: LocationMapConfig{Tiles: &off}}
	if err := c2.applyDefaults(); err != nil || *c2.Map.Tiles != "" {
		t.Fatalf("off: %v", err)
	}
	c4 := LocationConfig{Map: LocationMapConfig{CacheTTL: "24h"}}
	if err := c4.applyDefaults(); err == nil {
		t.Error("a day's cache_ttl accepted for OpenStreetMap")
	}
	for _, bad := range []string{"tile.example.org/{z}/{x}/{y}.png", "https://tile.example.org/{z}/{x}.png"} {
		b := bad
		c3 := LocationConfig{Map: LocationMapConfig{Tiles: &b}}
		if err := c3.applyDefaults(); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestLocationQR(t *testing.T) {
	x := newChatHub(t)
	link := "owntracks:///config?inline=" + strings.Repeat("eyJfdHlwZSI6ImNvbmZpZ3VyYXRpb24i", 12)
	resp := apiRaw(t, x, "POST", "/api/loc/qr", map[string]any{"text": link})
	if resp.code != 200 || resp.ct != "image/svg+xml" || !strings.HasPrefix(resp.body, "<svg") || !strings.Contains(resp.body, "M4 4h1v1h-1z") {
		t.Fatalf("qr: %d %s %.80s", resp.code, resp.ct, resp.body)
	}
	if r := apiRaw(t, x, "POST", "/api/loc/qr", map[string]any{"text": ""}); r.code != 400 {
		t.Errorf("empty: %d", r.code)
	}
	if r := apiRaw(t, x, "POST", "/api/loc/qr", map[string]any{"text": strings.Repeat("a", 3000)}); r.code != 400 {
		t.Errorf("too long: %d", r.code)
	}
}

type rawResp struct {
	code     int
	ct, body string
}

func apiRaw(t *testing.T, x *chatHub, method, path string, body any) rawResp {
	t.Helper()
	js, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, x.srv.URL+path, strings.NewReader(string(js)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", x.srv.URL)
	req.Header.Set("X-CSRF-Token", x.csrf)
	resp, err := x.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return rawResp{resp.StatusCode, resp.Header.Get("Content-Type"), string(b)}
}

// A stay over midnight shows on both days of /api/days, once each, and /api/loc/days agrees.
func TestDaysShowSpanningStays(t *testing.T) {
	x := newChatHub(t)
	if st := x.do(t, "PATCH", "/api/me", map[string]any{"timezone": "Asia/Tokyo"}, nil); st != 200 {
		t.Fatalf("tz %d", st)
	}
	var v map[string]any
	if st := x.do(t, "POST", "/api/records", map[string]any{"type": "stay", "ts": "2026-11-21 21:00",
		"data": map[string]any{"lat": 35.68, "lon": 139.76, "end": "2026-11-22T07:40:00+09:00", "duration": 38400}}, &v); st != 201 {
		t.Fatalf("stay %d %v", st, v)
	}
	x.do(t, "POST", "/api/records", map[string]any{"type": "weight", "ts": "2026-11-22 07:00", "data": map[string]any{"kg": 70}}, nil)
	for _, c := range []struct {
		date string
		n    int
	}{{"2026-11-21", 1}, {"2026-11-22", 2}, {"2026-11-23", 0}} {
		var d struct{ Records []map[string]any }
		x.getJSON(t, "/api/days/"+c.date, &d)
		stays := 0
		for _, r := range d.Records {
			if r["type"] == "stay" {
				stays++
				if r["id"] != v["id"] || r["date"] != "2026-11-21" {
					t.Errorf("%s: %v", c.date, r)
				}
			}
		}
		if len(d.Records) != c.n || (c.n > 0 && stays != 1) {
			t.Errorf("%s: %d records, %d stays", c.date, len(d.Records), stays)
		}
		var ld struct{ Stays []map[string]any }
		x.getJSON(t, "/api/loc/days/"+c.date, &ld)
		if (len(ld.Stays) == 1) != (stays == 1) {
			t.Errorf("%s: loc/days has %d stays, days %d", c.date, len(ld.Stays), stays)
		}
	}
}

// prev and next of both day routes count the days a stay runs into.
func TestDaysNeighboursCountSpans(t *testing.T) {
	x := newChatHub(t)
	x.do(t, "PATCH", "/api/me", map[string]any{"timezone": "Asia/Tokyo"}, nil)
	if st := x.do(t, "POST", "/api/records", map[string]any{"type": "stay", "ts": "2026-11-21 20:00",
		"data": map[string]any{"lat": 35.68, "lon": 139.76, "end": "2026-11-23T09:00:00+09:00", "duration": 133200}}, nil); st != 201 {
		t.Fatalf("stay %d", st)
	}
	for _, path := range []string{"/api/days/", "/api/loc/days/"} {
		for _, c := range []struct{ date, prev, next string }{
			{"2026-11-20", "", "2026-11-21"}, {"2026-11-21", "", "2026-11-22"}, {"2026-11-22", "2026-11-21", "2026-11-23"},
			{"2026-11-24", "2026-11-23", ""},
		} {
			var d struct{ Prev, Next string }
			x.getJSON(t, path+c.date, &d)
			if d.Prev != c.prev || d.Next != c.next {
				t.Errorf("%s%s: prev %q next %q, want %q %q", path, c.date, d.Prev, d.Next, c.prev, c.next)
			}
		}
	}
}
