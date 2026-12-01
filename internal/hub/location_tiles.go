package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The map tile proxy (DESIGN §30.12): phones load raster tiles from the hub, which
// fetches them from [location.map] tiles and keeps them on disk, so the CSP stays
// 'self' and the tile server sees one polite client instead of every browser.

const (
	defaultTileURL         = "https://tile.openstreetmap.org/{z}/{x}/{y}.png"
	defaultTileAttribution = "© OpenStreetMap contributors"
	defaultTileUserAgent   = "mado-tile-proxy/1.0 (self-hosted personal hub; on-disk tile cache)"
	maxTileBytes           = 1 << 20
)

// LocationMapConfig is [location.map]: the map of the day page.
type LocationMapConfig struct {
	// Tiles is a raster tile URL template with {z}, {x}, {y}; "" turns the map off.
	Tiles       *string `toml:"tiles"`       // default the OpenStreetMap tile server
	Attribution string  `toml:"attribution"` // shown on the map, default "© OpenStreetMap contributors"
	MaxZoom     int     `toml:"max_zoom"`    // default 19
	CacheMB     int     `toml:"cache_mb"`    // on-disk cache cap, default 300
	CacheTTL    string  `toml:"cache_ttl"`   // a cached tile is fresh this long, default 168h
	UserAgent   string  `toml:"user_agent"`  // sent upstream
	Concurrency int     `toml:"concurrency"` // parallel upstream requests, default 2

	ttl time.Duration
}

func (c *LocationMapConfig) applyDefaults() error {
	if c.Tiles == nil {
		s := defaultTileURL
		c.Tiles = &s
	}
	*c.Tiles = strings.TrimSpace(*c.Tiles)
	if t := *c.Tiles; t != "" {
		if !strings.HasPrefix(t, "https://") && !strings.HasPrefix(t, "http://") {
			return fmt.Errorf("[location.map] tiles: an http(s) URL template")
		}
		for _, p := range []string{"{z}", "{x}", "{y}"} {
			if !strings.Contains(t, p) {
				return fmt.Errorf("[location.map] tiles: the template needs %s", p)
			}
		}
	}
	if c.Attribution == "" {
		c.Attribution = defaultTileAttribution
	}
	if c.MaxZoom == 0 {
		c.MaxZoom = 19
	}
	if c.MaxZoom < 0 || c.MaxZoom > 22 {
		return fmt.Errorf("[location.map] max_zoom: 0..22")
	}
	if c.CacheMB == 0 {
		c.CacheMB = 300
	}
	if c.CacheMB < 0 {
		return fmt.Errorf("[location.map] cache_mb: not negative")
	}
	if c.CacheTTL == "" {
		c.CacheTTL = "168h"
	}
	d, err := time.ParseDuration(c.CacheTTL)
	if err != nil || d <= 0 {
		return fmt.Errorf("[location.map] cache_ttl: a duration such as 168h")
	}
	if strings.Contains(*c.Tiles, "tile.openstreetmap.org") && d < 7*24*time.Hour {
		return fmt.Errorf("[location.map] cache_ttl: the OpenStreetMap tile policy asks for at least 7 days (168h)")
	}
	c.ttl = d
	if c.UserAgent == "" {
		c.UserAgent = defaultTileUserAgent
	}
	if c.Concurrency <= 0 {
		c.Concurrency = 2
	}
	return nil
}

// tileCache is the on-disk cache: z/x/y.png files whose mtime is the fetch time, and
// an in-memory index of sizes and last use for the least-recently-used eviction.
type tileCache struct {
	cfg    *LocationMapConfig
	dir    string
	client *http.Client
	sem    chan struct{}

	mu       sync.Mutex
	used     map[string]tileEntry // relative path -> entry
	total    int64
	inflight map[string]*tileCall
}

type tileEntry struct {
	size int64
	use  time.Time
}

type tileCall struct {
	done chan struct{}
	body []byte
	err  error
}

var errTileUpstream = errors.New("the tile server failed")

// tileCacheDir is base/<hash of the template>: a changed template starts an empty
// cache, and the caches of earlier templates are removed.
func tileCacheDir(base, template string) string {
	sum := sha256.Sum256([]byte(template))
	name := hex.EncodeToString(sum[:6])
	if es, err := os.ReadDir(base); err == nil {
		for _, e := range es {
			if e.Name() != name {
				os.RemoveAll(filepath.Join(base, e.Name()))
			}
		}
	}
	return filepath.Join(base, name)
}

func newTileCache(cfg *LocationMapConfig, dir string) (*tileCache, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	c := &tileCache{cfg: cfg, dir: dir, client: &http.Client{Timeout: 15 * time.Second},
		sem: make(chan struct{}, cfg.Concurrency), used: map[string]tileEntry{}, inflight: map[string]*tileCall{}}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.HasSuffix(p, ".tmp") {
			os.Remove(p)
			return nil
		}
		if fi, err := d.Info(); err == nil {
			rel, _ := filepath.Rel(dir, p)
			c.used[rel] = tileEntry{size: fi.Size(), use: fi.ModTime()}
			c.total += fi.Size()
		}
		return nil
	})
	c.mu.Lock()
	c.evict()
	c.mu.Unlock()
	return c, nil
}

// tile answers a tile from the cache when fresh, else from upstream (one request per
// tile at a time), else a stale copy; errTileUpstream when there is none.
func (c *tileCache) tile(ctx context.Context, z, x, y int) ([]byte, error) {
	rel := filepath.Join(strconv.Itoa(z), strconv.Itoa(x), strconv.Itoa(y)+".png")
	p := filepath.Join(c.dir, rel)
	var stale []byte
	if fi, err := os.Stat(p); err == nil {
		if b, err := os.ReadFile(p); err == nil {
			if time.Since(fi.ModTime()) < c.cfg.ttl {
				c.touch(rel, int64(len(b)))
				return b, nil
			}
			stale = b
		}
	}
	c.mu.Lock()
	call := c.inflight[rel]
	if call == nil {
		call = &tileCall{done: make(chan struct{})}
		c.inflight[rel] = call
		c.mu.Unlock()
		// The fetch outlives the first caller's cancellation: others may wait on it.
		go c.fetch(rel, p, z, x, y, call)
	} else {
		c.mu.Unlock()
	}
	select {
	case <-call.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if call.err != nil {
		if stale != nil {
			c.touch(rel, int64(len(stale)))
			return stale, nil
		}
		return nil, call.err
	}
	return call.body, nil
}

func (c *tileCache) fetch(rel, p string, z, x, y int, call *tileCall) {
	defer func() {
		c.mu.Lock()
		delete(c.inflight, rel)
		c.mu.Unlock()
		close(call.done)
	}()
	c.sem <- struct{}{}
	defer func() { <-c.sem }()
	u := strings.NewReplacer("{z}", strconv.Itoa(z), "{x}", strconv.Itoa(x), "{y}", strconv.Itoa(y)).Replace(*c.cfg.Tiles)
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		call.err = errTileUpstream
		return
	}
	req.Header.Set("User-Agent", c.cfg.UserAgent)
	resp, err := c.client.Do(req)
	if err != nil {
		call.err = errTileUpstream
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		call.err = errTileUpstream
		return
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxTileBytes+1))
	if err != nil || len(b) == 0 || len(b) > maxTileBytes {
		call.err = errTileUpstream
		return
	}
	call.body = b
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	tmp := p + ".tmp"
	if os.WriteFile(tmp, b, 0o600) != nil || os.Rename(tmp, p) != nil {
		os.Remove(tmp)
		return
	}
	c.touch(rel, int64(len(b)))
}

// touch records a use of a cached tile and evicts when the cache is over its cap.
func (c *tileCache) touch(rel string, size int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.used[rel]; ok {
		c.total -= e.size
	}
	c.used[rel] = tileEntry{size: size, use: time.Now()}
	c.total += size
	c.evict()
}

// evict removes the least recently used tiles until the cache is at 90 % of its cap.
func (c *tileCache) evict() {
	limit := int64(c.cfg.CacheMB) << 20
	if c.total <= limit {
		return
	}
	type kv struct {
		rel string
		e   tileEntry
	}
	all := make([]kv, 0, len(c.used))
	for k, e := range c.used {
		all = append(all, kv{k, e})
	}
	slices.SortFunc(all, func(a, b kv) int { return a.e.use.Compare(b.e.use) })
	for _, x := range all {
		if c.total <= limit*9/10 {
			break
		}
		os.Remove(filepath.Join(c.dir, x.rel))
		delete(c.used, x.rel)
		c.total -= x.e.size
	}
}

// size is the cached bytes and tiles (tests).
func (c *tileCache) size() (int64, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.total, len(c.used)
}

// apiLocTile is GET /api/loc/tiles/{z}/{x}/{y}.png.
func (h *Hub) apiLocTile(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	tc := h.loc.tiles
	if tc == nil {
		apiError(w, http.StatusNotFound, "the map is disabled on this hub")
		return
	}
	z, e1 := strconv.Atoi(r.PathValue("z"))
	x, e2 := strconv.Atoi(r.PathValue("x"))
	ys, ok := strings.CutSuffix(r.PathValue("y"), ".png")
	y, e3 := strconv.Atoi(ys)
	if !ok || e1 != nil || e2 != nil || e3 != nil || z < 0 || z > tc.cfg.MaxZoom || x < 0 || y < 0 || x >= 1<<z || y >= 1<<z {
		apiError(w, http.StatusNotFound, "no such tile")
		return
	}
	b, err := tc.tile(r.Context(), z, x, y)
	if err != nil {
		if r.Context().Err() == nil {
			apiError(w, http.StatusServiceUnavailable, "the map tiles are unavailable")
		}
		return
	}
	w.Header().Set("Content-Type", http.DetectContentType(b))
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Write(b)
}
