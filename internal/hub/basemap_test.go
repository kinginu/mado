package hub

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/pmtiles"
)

// The vector basemap: tiles, glyphs, status and the fetch job (DESIGN §30.12).

func gz(t *testing.T, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return b.Bytes()
}

func tileXY(lon, lat float64, z uint8) (uint32, uint32) {
	n := math.Exp2(float64(z))
	r := lat * math.Pi / 180
	return uint32((lon + 180) / 360 * n), uint32((1 - math.Log(math.Tan(r)+1/math.Cos(r))/math.Pi) / 2 * n)
}

// writeArchive writes an MVT archive of gzip tiles: all tiles to worldZ, then the tile
// under (lon, lat) for each zoom to deepZ; data is "<label> z/x/y" or what data returns.
func writeArchive(t *testing.T, path, label string, worldZ, deepZ uint8, lon, lat float64, bounds [4]float64, meta string,
	data func(z uint8, x, y uint32) []byte) {
	t.Helper()
	if data == nil {
		data = func(z uint8, x, y uint32) []byte { return gz(t, fmt.Sprintf("%s %d/%d/%d", label, z, x, y)) }
	}
	var tiles []pmtiles.Tile
	for z := uint8(0); z <= deepZ; z++ {
		if z <= worldZ {
			for x := range uint32(1) << z {
				for y := range uint32(1) << z {
					tiles = append(tiles, pmtiles.Tile{Z: z, X: x, Y: y, Data: data(z, x, y)})
				}
			}
			continue
		}
		x, y := tileXY(lon, lat, z)
		tiles = append(tiles, pmtiles.Tile{Z: z, X: x, Y: y, Data: data(z, x, y)})
	}
	var m []byte
	if meta != "" {
		m = []byte(meta)
	}
	if _, err := pmtiles.WriteFile(path, pmtiles.WriteOptions{TileType: pmtiles.TileTypeMVT, TileCompression: pmtiles.CompressionGzip,
		Bounds: bounds, Metadata: m}, tiles); err != nil {
		t.Fatal(err)
	}
}

const tokyoLon, tokyoLat = 139.75, 35.68

type tileResp struct {
	status int
	hdr    http.Header
	body   []byte
}

// rawGet asks with the session but without the transport's own gzip handling.
func (x *chatHub) rawGet(t *testing.T, path string, hdr map[string]string) tileResp {
	t.Helper()
	c := &http.Client{Jar: x.c.Jar, Transport: &http.Transport{DisableCompression: true}}
	req, _ := http.NewRequest("GET", x.srv.URL+path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return tileResp{resp.StatusCode, resp.Header, b}
}

type tilesStatus struct {
	Map      map[string]any `json:"map"`
	Coverage []coverageView `json:"coverage"`
	Job      *tileJob       `json:"job"`
	CanFetch bool           `json:"can_fetch"`
}

func TestBasemapTilesStatusAndGlyphs(t *testing.T) {
	x := newChatHub(t)
	dir := filepath.Join(x.dir, "tiles")
	if x.h.basemap == nil || x.h.basemap.dir != dir {
		t.Fatalf("tiles dir %+v", x.h.basemap)
	}
	// No directory: the raster map of [location.map] stays exactly as it was.
	var st tilesStatus
	x.getJSON(t, "/api/tiles/status", &st)
	if st.Map["kind"] != "raster" || st.Map["tiles"] != "/api/loc/tiles/{z}/{x}/{y}.png" || len(st.Coverage) != 0 || !st.CanFetch {
		t.Fatalf("status without tiles: %+v", st)
	}
	var ls struct{ Map map[string]any }
	x.getJSON(t, "/api/loc/status", &ls)
	if ls.Map["kind"] != "raster" {
		t.Fatalf("loc status without tiles: %v", ls.Map)
	}
	if r := x.rawGet(t, "/api/tiles/0/0/0.mvt", nil); r.status != 404 {
		t.Fatalf("tile without archives: %d", r.status)
	}

	os.MkdirAll(dir, 0o755)
	writeArchive(t, filepath.Join(dir, "world.pmtiles"), "world", 2, 2, 0, 0, [4]float64{-180, -85, 180, 85}, "", nil)
	writeArchive(t, filepath.Join(dir, "tokyo.pmtiles"), "tokyo", 0, 6, tokyoLon, tokyoLat, [4]float64{139.6, 35.5, 139.9, 35.8}, "", nil)
	// The hub looks again on its own once the throttle has passed.
	x.h.basemap.mu.Lock()
	x.h.basemap.checked = time.Time{}
	x.h.basemap.mu.Unlock()
	x.getJSON(t, "/api/tiles/status", &st)
	if st.Map["kind"] != "vector" || st.Map["max_zoom"] != float64(6) || st.Map["min_zoom"] != float64(0) ||
		!strings.HasPrefix(st.Map["tiles"].(string), "/api/tiles/{z}/{x}/{y}.mvt?g=") ||
		!strings.Contains(st.Map["attribution"].(string), "OpenStreetMap") || !strings.Contains(st.Map["attribution"].(string), "Protomaps") ||
		st.Map["glyphs"] != "/api/tiles/glyphs/{fontstack}/{range}.pbf" || len(st.Coverage) != 2 || st.Coverage[0].Name != "tokyo.pmtiles" {
		t.Fatalf("vector status: %+v", st)
	}
	x.getJSON(t, "/api/loc/status", &ls)
	if ls.Map["kind"] != "vector" {
		t.Fatalf("loc status with tiles: %v", ls.Map)
	}

	tx, ty := tileXY(tokyoLon, tokyoLat, 6)
	gzOK := map[string]string{"Accept-Encoding": "gzip, br"}
	cases := []struct {
		path, want string
		status     int
	}{
		{"/api/tiles/0/0/0.mvt", "tokyo 0/0/0", 200}, // the deepest file that has it
		{"/api/tiles/2/0/0.mvt", "world 2/0/0", 200}, // outside tokyo's bounds
		{"/api/tiles/2/0/1", "world 2/0/1", 200},     // no suffix
		{fmt.Sprintf("/api/tiles/6/%d/%d.mvt", tx, ty), fmt.Sprintf("tokyo 6/%d/%d", tx, ty), 200},
		{"/api/tiles/5/0/0.mvt", "", 404},                            // outside every file
		{fmt.Sprintf("/api/tiles/7/%d/%d.mvt", tx*2, ty*2), "", 404}, // deeper than any file
		{"/api/tiles/2/4/0.mvt", "", 404},
		{"/api/tiles/2/0/-1.mvt", "", 404},
		{"/api/tiles/a/0/0.mvt", "", 404},
		{"/api/tiles/31/0/0.mvt", "", 404},
		{"/api/tiles/2/0/0.png", "", 404},
	}
	for _, c := range cases {
		r := x.rawGet(t, c.path, gzOK)
		if r.status != c.status {
			t.Errorf("%s: %d, want %d", c.path, r.status, c.status)
			continue
		}
		if c.status == 404 {
			if r.hdr.Get("Cache-Control") != "no-store" {
				t.Errorf("%s: a miss is cacheable: %q", c.path, r.hdr.Get("Cache-Control"))
			}
			continue
		}
		if r.hdr.Get("Content-Encoding") != "gzip" || r.hdr.Get("Content-Type") != "application/vnd.mapbox-vector-tile" ||
			!strings.HasPrefix(r.hdr.Get("Cache-Control"), "private, max-age=") || r.hdr.Get("ETag") == "" {
			t.Errorf("%s: headers %v", c.path, r.hdr)
		}
		zr, err := gzip.NewReader(bytes.NewReader(r.body))
		if err != nil {
			t.Fatalf("%s: %v", c.path, err)
		}
		if b, _ := io.ReadAll(zr); string(b) != c.want {
			t.Errorf("%s: %q, want %q", c.path, b, c.want)
		}
	}
	// A client without gzip gets the plain bytes.
	r := x.rawGet(t, "/api/tiles/0/0/0.mvt", map[string]string{"Accept-Encoding": "identity"})
	if r.status != 200 || r.hdr.Get("Content-Encoding") != "" || string(r.body) != "tokyo 0/0/0" {
		t.Errorf("identity: %d %v %q", r.status, r.hdr, r.body)
	}
	if r2 := x.rawGet(t, "/api/tiles/0/0/0.mvt", map[string]string{"Accept-Encoding": "gzip;q=0"}); r2.hdr.Get("Content-Encoding") != "" {
		t.Errorf("gzip;q=0 still got gzip")
	}
	g := x.rawGet(t, "/api/tiles/0/0/0.mvt", gzOK)
	if r := x.rawGet(t, "/api/tiles/0/0/0.mvt", map[string]string{"Accept-Encoding": "gzip", "If-None-Match": g.hdr.Get("ETag")}); r.status != 304 {
		t.Errorf("revalidation: %d", r.status)
	}
	if resp, _ := http.Get(x.srv.URL + "/api/tiles/0/0/0.mvt"); resp.StatusCode != 401 {
		t.Errorf("no session: %d", resp.StatusCode)
	}
	if resp, _ := http.Get(x.srv.URL + "/api/tiles/status"); resp.StatusCode != 401 {
		t.Errorf("status without session: %d", resp.StatusCode)
	}

	// Glyphs: a vendored range, an unvendored range and an unvendored font are all 200.
	reg, err := fs.ReadFile(uiFiles, "vendor/protomaps-fonts/Noto Sans Regular/0-255.pbf")
	if err != nil {
		t.Fatal(err)
	}
	med, _ := fs.ReadFile(uiFiles, "vendor/protomaps-fonts/Noto Sans Medium/256-511.pbf")
	glyph := func(stack, rng string) tileResp {
		return x.rawGet(t, "/api/tiles/glyphs/"+url.PathEscape(stack)+"/"+rng, nil)
	}
	if r := glyph("Noto Sans Regular", "0-255.pbf"); r.status != 200 || !bytes.Equal(r.body, reg) || r.hdr.Get("Content-Type") != "application/x-protobuf" {
		t.Errorf("vendored glyphs: %d %d bytes", r.status, len(r.body))
	}
	if r := glyph("Missing Font,Noto Sans Medium", "256-511.pbf"); r.status != 200 || !bytes.Equal(r.body, med) {
		t.Errorf("fallback in the stack: %d %d bytes", r.status, len(r.body))
	}
	for _, c := range [][2]string{{"Noto Sans Regular", "19968-20223.pbf"}, {"Noto Sans Devanagari Regular v1", "0-255.pbf"}} {
		if r := glyph(c[0], c[1]); r.status != 200 || len(r.body) != 0 {
			t.Errorf("%v: %d %d bytes", c, r.status, len(r.body))
		}
	}
	for _, rng := range []string{"0-100.pbf", "1-256.pbf", "65536-65791.pbf", "0-255.json"} {
		if r := glyph("Noto Sans Regular", rng); r.status != 404 {
			t.Errorf("%s: %d", rng, r.status)
		}
	}
	if r := glyph("..", "0-255.pbf"); r.status != 404 {
		t.Errorf("dot-dot font: %d", r.status)
	}

	// Files removed: back to the raster map.
	os.RemoveAll(dir)
	x.h.basemap.refresh(true, t.Logf)
	x.getJSON(t, "/api/tiles/status", &st)
	if st.Map["kind"] != "raster" || len(st.Coverage) != 0 {
		t.Errorf("after removal: %+v", st)
	}
}

// fakeProtomaps serves a build index and archives with range requests.
type fakeProtomaps struct {
	srv     *httptest.Server
	dir     string
	mu      sync.Mutex
	index   string
	hold    atomic.Bool   // block tile-data reads until the request ends
	release chan struct{} // closed to let held reads go
	agents  []string
}

func newFakeProtomaps(t *testing.T) *fakeProtomaps {
	f := &fakeProtomaps{dir: t.TempDir(), release: make(chan struct{})}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.agents = append(f.agents, r.UserAgent())
		idx := f.index
		f.mu.Unlock()
		if r.URL.Path == "/builds.json" {
			w.Write([]byte(idx))
			return
		}
		if f.hold.Load() && !strings.HasPrefix(r.Header.Get("Range"), "bytes=0-") {
			select {
			case <-r.Context().Done():
				return
			case <-f.release:
			}
		}
		http.ServeFile(w, r, filepath.Join(f.dir, filepath.Base(r.URL.Path)))
	}))
	t.Cleanup(func() {
		f.hold.Store(false)
		f.srv.Close()
	})
	return f
}

func (f *fakeProtomaps) setIndex(s string) {
	f.mu.Lock()
	f.index = s
	f.mu.Unlock()
}

func (x *chatHub) waitTileJob(t *testing.T) *tileJob {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var st tilesStatus
		x.getJSON(t, "/api/tiles/status", &st)
		if st.Job != nil && st.Job.State != "running" {
			return st.Job
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the fetch did not end")
	return nil
}

func TestBasemapFetchJob(t *testing.T) {
	x := newChatHub(t)
	dir := x.h.basemap.dir
	pm := newFakeProtomaps(t)
	// A 256 KiB random tile per address puts any area above a 1 MB cap.
	const tileSize = 256 << 10
	big := func(z uint8, x, y uint32) []byte {
		b := make([]byte, tileSize)
		rand.Read(b)
		return b
	}
	writeArchive(t, filepath.Join(pm.dir, "20261201.pmtiles"), "", 2, 10, tokyoLon, tokyoLat, [4]float64{-180, -85, 180, 85},
		`{"name":"Protomaps Basemap","version":"4.13.0"}`, big)
	pm.setIndex(`[{"key":"20261101.pmtiles","version":"4.12.0"},{"key":"20261201.pmtiles","size":1,"version":"4.13.0"}]`)
	x.h.cfg.Basemap.IndexURL = pm.srv.URL + "/builds.json"
	x.h.basemap.buildBase = pm.srv.URL

	// Bad requests never start a job.
	for _, body := range []any{
		map[string]any{"bbox": []float64{140, 35, 139, 36}},
		map[string]any{"bbox": []float64{139, 35, 140}},
		map[string]any{"bbox": []float64{-190, 35, 140, 36}},
		map[string]any{"bbox": []float64{139, 35, 140, 89}},
		map[string]any{"bbox": []float64{139, 35, 140, 36}, "max_zoom": 16},
		map[string]any{"bbox": []float64{-180, -85, 180, 85}}, // the world at z15
	} {
		if st := x.do(t, "POST", "/api/tiles/fetch", body, nil); st != 400 {
			t.Errorf("%v: %d", body, st)
		}
	}

	area := []float64{139.74, 35.67, 139.76, 35.69}
	var job tileJob
	if st := x.do(t, "POST", "/api/tiles/fetch", map[string]any{"bbox": area, "max_zoom": 10}, &job); st != 202 || job.State != "running" {
		t.Fatalf("start: %d %+v", st, job)
	}
	done := x.waitTileJob(t)
	if done.State != "done" || done.File == "" || !strings.Contains(done.File, "20261201") || done.Planned <= 0 || done.Done != done.Total {
		t.Fatalf("job %+v", done)
	}
	if _, err := os.Stat(filepath.Join(dir, done.File)); err != nil {
		t.Fatal(err)
	}
	var st tilesStatus
	x.getJSON(t, "/api/tiles/status", &st)
	if st.Map["kind"] != "vector" || len(st.Coverage) != 1 || st.Coverage[0].MaxZoom != 10 || st.Coverage[0].Name != done.File {
		t.Fatalf("coverage after the fetch: %+v", st)
	}
	tx, ty := tileXY(tokyoLon, tokyoLat, 10)
	if r := x.rawGet(t, fmt.Sprintf("/api/tiles/10/%d/%d.mvt", tx, ty), map[string]string{"Accept-Encoding": "gzip"}); r.status != 200 || len(r.body) != tileSize {
		t.Errorf("fetched tile: %d %d", r.status, len(r.body))
	}
	pm.mu.Lock()
	for _, ua := range pm.agents {
		if !strings.HasPrefix(ua, "mado-hub/") {
			t.Errorf("user agent %q", ua)
		}
	}
	pm.mu.Unlock()
	rows, _ := x.store.AuditAll(20)
	found := false
	for _, r := range rows {
		found = found || (r.Action == "tiles_fetch" && strings.Contains(r.Detail, "done"))
	}
	if !found {
		t.Errorf("no audit entry: %+v", rows)
	}

	// Above the cap: refused with the planned size, nothing written.
	x.h.cfg.Basemap.FetchMaxMB = 1
	x.do(t, "POST", "/api/tiles/fetch", map[string]any{"bbox": []float64{139, 35, 141, 36}, "max_zoom": 10}, nil)
	j := x.waitTileJob(t)
	if j.State != "failed" || !j.TooLarge || j.Limit != 1<<20 || j.Planned <= 1<<20 || !strings.Contains(j.Error, "MB") || !strings.Contains(j.Error, "mado hub tiles fetch") {
		t.Errorf("too large: %+v", j)
	}
	x.h.cfg.Basemap.FetchMaxMB = 0

	// A second fetch while one runs is refused; cancel leaves no file.
	pm.hold.Store(true)
	other := []float64{139.0, 35.0, 139.02, 35.02}
	if st := x.do(t, "POST", "/api/tiles/fetch", map[string]any{"bbox": other, "max_zoom": 10}, &job); st != 202 {
		t.Fatalf("start held: %d", st)
	}
	if st := x.do(t, "POST", "/api/tiles/fetch", map[string]any{"bbox": area}, nil); st != 409 {
		t.Errorf("second job: %d", st)
	}
	if st := x.do(t, "DELETE", "/api/tiles/fetch", nil, nil); st != 204 {
		t.Errorf("cancel: %d", st)
	}
	if j := x.waitTileJob(t); j.State != "canceled" || j.ID != job.ID {
		t.Errorf("canceled job %+v", j)
	}
	if st := x.do(t, "DELETE", "/api/tiles/fetch", nil, nil); st != 404 {
		t.Errorf("cancel with nothing running: %d", st)
	}
	pm.hold.Store(false)
	files, _ := os.ReadDir(dir)
	if len(files) != 1 || files[0].Name() != done.File {
		t.Errorf("files after the cancel: %v", files)
	}

	// The same area from a newer build replaces the older file.
	os.Rename(filepath.Join(pm.dir, "20261201.pmtiles"), filepath.Join(pm.dir, "20261215.pmtiles"))
	pm.setIndex(`[{"key":"20261215.pmtiles","version":"4.14.0"}]`)
	x.do(t, "POST", "/api/tiles/fetch", map[string]any{"bbox": area, "max_zoom": 10}, nil)
	if j := x.waitTileJob(t); j.State != "done" || !strings.Contains(j.File, "20261215") {
		t.Fatalf("newer build: %+v", j)
	}
	files, _ = os.ReadDir(dir)
	if len(files) != 1 || !strings.Contains(files[0].Name(), "20261215") {
		t.Errorf("older build kept: %v", files)
	}

	// A schema the vendored style does not draw is refused.
	pm.setIndex(`[{"key":"20261215.pmtiles","version":"5.0.0"}]`)
	x.do(t, "POST", "/api/tiles/fetch", map[string]any{"bbox": other, "max_zoom": 10}, nil)
	if j := x.waitTileJob(t); j.State != "failed" || !strings.Contains(j.Error, "schema") {
		t.Errorf("schema 5: %+v", j)
	}

	// Admins only.
	x.store.db.Exec(`UPDATE users SET is_admin=0`)
	if st := x.do(t, "POST", "/api/tiles/fetch", map[string]any{"bbox": area}, nil); st != 403 {
		t.Errorf("not an admin: %d", st)
	}
	x.getJSON(t, "/api/tiles/status", &st)
	if st.CanFetch {
		t.Errorf("can_fetch for a non-admin")
	}
}

func TestFetchTilesFixedSources(t *testing.T) {
	pm := newFakeProtomaps(t)
	v4 := filepath.Join(pm.dir, "v4.pmtiles")
	v3 := filepath.Join(pm.dir, "v3.pmtiles")
	writeArchive(t, v4, "v4", 2, 8, tokyoLon, tokyoLat, [4]float64{-180, -85, 180, 85}, `{"version":"4.1.0"}`, nil)
	writeArchive(t, v3, "v3", 2, 8, tokyoLon, tokyoLat, [4]float64{-180, -85, 180, 85}, `{"version":"3.9.0"}`, nil)
	dir := filepath.Join(t.TempDir(), "tiles")
	ctx := context.Background()
	bbox := [4]float64{139.7, 35.6, 139.8, 35.7}

	// A local file: checked before, named by the caller, replaced in place.
	for range 2 {
		res, err := FetchTiles(ctx, TileFetchOptions{Dir: dir, Source: v4, BBox: bbox, MaxZoom: 8, Name: "tokyo center/x"})
		if err != nil || res.File != "tokyo_center_x.pmtiles" || res.Version != "4.1.0" {
			t.Fatalf("local: %v %+v", err, res)
		}
	}
	if _, err := FetchTiles(ctx, TileFetchOptions{Dir: dir, Source: v3, BBox: bbox, MaxZoom: 8}); err == nil || !strings.Contains(err.Error(), "schema") {
		t.Errorf("local v3: %v", err)
	}
	// A fixed URL: the schema shows only after the copy, which is then removed.
	_, err := FetchTiles(ctx, TileFetchOptions{Dir: dir, Source: pm.srv.URL + "/v3.pmtiles", BBox: bbox, MaxZoom: 8})
	if err == nil || !strings.Contains(err.Error(), "schema") {
		t.Errorf("url v3: %v", err)
	}
	res, err := FetchTiles(ctx, TileFetchOptions{Dir: dir, Source: pm.srv.URL + "/v4.pmtiles", BBox: bbox, MaxZoom: 8})
	if err != nil || res.Version != "4.1.0" || res.File != "area_139.700_35.600_139.800_35.700_z0-8_v4.pmtiles" {
		t.Fatalf("url v4: %v %+v", err, res)
	}
	// Dry run: a plan and nothing on disk.
	dry, err := FetchTiles(ctx, TileFetchOptions{Dir: dir, Source: v4, BBox: [4]float64{0, 0, 1, 1}, MaxZoom: 8, DryRun: true})
	if err != nil || dry.Planned <= 0 {
		t.Fatalf("dry: %v %+v", err, dry)
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 2 {
		t.Errorf("files %v", files)
	}
	var tl *pmtiles.TooLargeError
	if _, err := FetchTiles(ctx, TileFetchOptions{Dir: dir, Source: v4, BBox: bbox, MaxZoom: 8, MaxBytes: 10}); !errors.As(err, &tl) {
		t.Errorf("cap: %v", err)
	}
	if _, err := FetchTiles(ctx, TileFetchOptions{Dir: dir, Source: v4, BBox: [4]float64{170, 0, -170, 1}, MaxZoom: 8}); err == nil {
		t.Errorf("antimeridian bbox accepted")
	}
	pm.setIndex(`[]`)
	if _, err := FetchTiles(ctx, TileFetchOptions{Dir: dir, IndexURL: pm.srv.URL + "/builds.json", BBox: bbox, MaxZoom: 8}); err == nil {
		t.Errorf("empty index accepted")
	}
	pm.setIndex(`[{"key":"../etc/passwd","version":"4.0.0"}]`)
	if _, err := FetchTiles(ctx, TileFetchOptions{Dir: dir, IndexURL: pm.srv.URL + "/builds.json", BBox: bbox, MaxZoom: 8}); err == nil {
		t.Errorf("unsafe key accepted")
	}
}
