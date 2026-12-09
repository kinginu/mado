package hub

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/pmtiles"
)

// The vector basemap (DESIGN §30.12): Protomaps PMTiles files in the tiles directory,
// served per tile from the most detailed file that has it. Viewing never leaves the
// hub; an area is fetched from Protomaps only when someone asks for it.

// Version is the hub's build version, sent in the User-Agent of a basemap fetch.
var Version = "dev"

// BasemapConfig is [basemap]: the self-hosted vector basemap.
type BasemapConfig struct {
	// Dir holds the *.pmtiles files; default "tiles" beside the database.
	Dir string `toml:"dir"`
	// Source of a fetch: "" means the newest Protomaps build from IndexURL; else a
	// fixed http(s) URL or a local path of a v4 basemap archive.
	Source   string `toml:"source"`
	IndexURL string `toml:"index_url"`
	// FetchMaxMB caps one fetch started from the browser (default 500); the CLI has none.
	FetchMaxMB int `toml:"fetch_max_mb"`
	// FetchTimeout bounds one browser fetch (default 1h).
	FetchTimeout string `toml:"fetch_timeout"`
}

const (
	defaultBuildIndex  = "https://build-metadata.protomaps.dev/builds.json"
	defaultBuildBase   = "https://build.protomaps.com/"
	basemapAttribution = `<a href="https://github.com/protomaps/basemaps">Protomaps</a> © <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a>`
	// The vendored style (@protomaps/basemaps 5) draws this major version of the tile schema.
	basemapSchemaMajor = 4
	basemapMaxZoom     = 15
	// A browser fetch above this many tiles at its deepest zoom is refused before planning.
	maxFetchTiles = 200_000
)

func (c *BasemapConfig) maxBytes() int64 {
	if c.FetchMaxMB <= 0 {
		return 500 << 20
	}
	return int64(c.FetchMaxMB) << 20
}

func (c *BasemapConfig) timeout() time.Duration {
	if d, err := time.ParseDuration(c.FetchTimeout); err == nil && d > 0 {
		return d
	}
	return time.Hour
}

func (c *BasemapConfig) validate() error {
	if c.FetchTimeout != "" {
		if d, err := time.ParseDuration(c.FetchTimeout); err != nil || d <= 0 {
			return fmt.Errorf("[basemap] fetch_timeout: a duration such as 1h")
		}
	}
	if c.FetchMaxMB < 0 {
		return fmt.Errorf("[basemap] fetch_max_mb: not negative")
	}
	return nil
}

// TilesDir is where the basemap files live.
func (c *Config) TilesDir() string {
	if c.Basemap.Dir != "" {
		return expandHome(c.Basemap.Dir)
	}
	return filepath.Join(filepath.Dir(c.DBPath), "tiles")
}

type basemapState struct {
	dir       string
	buildBase string // tests point the index's keys at their own server

	mu      sync.Mutex
	set     *pmtiles.Set // nil until the directory exists
	seen    time.Time    // mtime of dir at the last reload
	checked time.Time    // last look at dir
	gen     string       // changes with the set's contents; busts browser caches
	job     *tileJob     // the running or last fetch
}

// tileJob is a fetch started from the browser; one runs at a time.
type tileJob struct {
	ID       string     `json:"id"`
	State    string     `json:"state"` // running, done, failed, canceled
	BBox     [4]float64 `json:"bbox"`
	MaxZoom  int        `json:"max_zoom"`
	Done     int64      `json:"done"`
	Total    int64      `json:"total"`
	Planned  int64      `json:"planned,omitempty"` // archive size; also set when refused as too large
	TooLarge bool       `json:"too_large,omitempty"`
	Limit    int64      `json:"limit,omitempty"` // the cap a too-large plan exceeded
	Error    string     `json:"error,omitempty"`
	File     string     `json:"file,omitempty"`
	Started  int64      `json:"started"`
	Ended    int64      `json:"ended,omitempty"`

	cancel context.CancelFunc
}

func (h *Hub) setupBasemap() error {
	if err := h.cfg.Basemap.validate(); err != nil {
		return err
	}
	dir := h.cfg.Basemap.Dir
	if dir != "" {
		dir = expandHome(dir)
	} else {
		var dbFile string
		_ = h.store.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&dbFile)
		if dbFile == "" {
			return nil // an in-memory database has no place for tiles
		}
		dir = filepath.Join(filepath.Dir(dbFile), "tiles")
	}
	h.basemap = &basemapState{dir: dir}
	h.basemap.refresh(true, h.log.Warn)
	return nil
}

func (h *Hub) closeBasemap() {
	b := h.basemap
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.job != nil && b.job.cancel != nil {
		b.job.cancel()
	}
	b.mu.Unlock()
	// planWG (waited for in Close) covers the job goroutine; the set closes after it.
}

// refresh reloads the set when the directory changed since the last look: the CLI
// may add files while the hub runs. Without force it looks at most every few seconds.
func (b *basemapState) refresh(force bool, warn func(string, ...any)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !force && time.Since(b.checked) < 3*time.Second {
		return
	}
	b.checked = time.Now()
	fi, err := os.Stat(b.dir)
	if err != nil || !fi.IsDir() {
		if b.set != nil {
			b.set.Close()
			b.set, b.gen = nil, ""
		}
		return
	}
	if !force && b.set != nil && fi.ModTime().Equal(b.seen) {
		return
	}
	var skipped []pmtiles.SkippedFile
	if b.set == nil {
		b.set, skipped, err = pmtiles.OpenSet(b.dir)
	} else {
		skipped, err = b.set.Reload()
	}
	if err != nil {
		warn("basemap: reading the tiles directory", "dir", b.dir, "err", err)
		return
	}
	for _, s := range skipped {
		warn("basemap: skipped a file", "file", s.Name, "err", s.Err)
	}
	b.seen = fi.ModTime()
	sum := sha256.New()
	for _, c := range b.set.Coverage() {
		fmt.Fprintf(sum, "%s %d %d\n", c.Name, c.Size, c.MaxZoom)
	}
	b.gen = hex.EncodeToString(sum.Sum(nil))[:10]
}

// basemapSet is the set when it holds an archive, with its generation.
func (h *Hub) basemapSet() (*pmtiles.Set, string) {
	b := h.basemap
	if b == nil {
		return nil, ""
	}
	b.refresh(false, h.log.Warn)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.set == nil || len(b.set.Coverage()) == 0 {
		return nil, ""
	}
	return b.set, b.gen
}

type coverageView struct {
	Name    string     `json:"name"`
	MinZoom uint8      `json:"min_zoom"`
	MaxZoom uint8      `json:"max_zoom"`
	Bounds  [4]float64 `json:"bounds"`
	Size    int64      `json:"size"`
}

func coverageOf(s *pmtiles.Set) []coverageView {
	cs := s.Coverage()
	out := make([]coverageView, len(cs))
	for i, c := range cs {
		out[i] = coverageView{c.Name, c.MinZoom, c.MaxZoom, c.Bounds, c.Size}
	}
	return out
}

// vectorMapView is the "map" of the status answers when the tiles directory holds an
// archive; nil otherwise, so the raster map stays as it was.
func (h *Hub) vectorMapView() map[string]any {
	s, gen := h.basemapSet()
	if s == nil {
		return nil
	}
	cov := coverageOf(s)
	minZ := cov[0].MinZoom
	for _, c := range cov {
		minZ = min(minZ, c.MinZoom)
	}
	return map[string]any{"kind": "vector", "tiles": "/api/tiles/{z}/{x}/{y}.mvt?g=" + gen,
		"min_zoom": minZ, "max_zoom": s.MaxZoom(), "attribution": basemapAttribution,
		"glyphs": "/api/tiles/glyphs/{fontstack}/{range}.pbf", "coverage": cov}
}

func (h *Hub) basemapRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/tiles/status", h.requireAPI(h.apiTilesStatus))
	mux.HandleFunc("GET /api/tiles/glyphs/{stack}/{range}", h.requireAPI(h.apiTilesGlyphs))
	mux.HandleFunc("GET /api/tiles/{z}/{x}/{y}", h.requireAPI(h.apiTile))
	mux.HandleFunc("POST /api/tiles/fetch", h.requireAdminAPI(h.apiTilesFetch))
	mux.HandleFunc("DELETE /api/tiles/fetch", h.requireAdminAPI(h.apiTilesCancel))
}

// apiTilesStatus is GET /api/tiles/status: the map config whether or not the location
// history is on, the coverage, and the fetch job.
func (h *Hub) apiTilesStatus(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	out := map[string]any{"map": nil, "coverage": []coverageView{}, "job": nil, "can_fetch": false}
	if m := h.mapView(); m != nil {
		out["map"] = m
	}
	if s, _ := h.basemapSet(); s != nil {
		out["coverage"] = coverageOf(s)
	}
	if b := h.basemap; b != nil {
		out["can_fetch"] = ws.User.IsAdmin
		b.mu.Lock()
		if b.job != nil {
			j := *b.job
			out["job"] = &j
		}
		b.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, out)
}

// apiTile is GET /api/tiles/{z}/{x}/{y}[.mvt]. A miss is a 404 that is never cached:
// MapLibre then draws the parent tile overscaled, and a later fetch shows up at once.
func (h *Hub) apiTile(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	miss := func() {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "no such tile", http.StatusNotFound)
	}
	z, e1 := strconv.Atoi(r.PathValue("z"))
	x, e2 := strconv.Atoi(r.PathValue("x"))
	ys, _ := strings.CutSuffix(r.PathValue("y"), ".mvt")
	y, e3 := strconv.Atoi(ys)
	if e1 != nil || e2 != nil || e3 != nil || z < 0 || z > 30 || x < 0 || y < 0 || int64(x) >= 1<<z || int64(y) >= 1<<z {
		miss()
		return
	}
	s, _ := h.basemapSet()
	if s == nil {
		miss()
		return
	}
	t, ok, err := s.Tile(uint8(z), uint32(x), uint32(y))
	if err != nil && !ok {
		h.log.Warn("basemap tile", "z", z, "x", x, "y", y, "err", err)
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "the tile could not be read", http.StatusInternalServerError)
		return
	}
	if !ok {
		miss()
		return
	}
	data, enc := t.Data, t.Compression.ContentEncoding()
	if enc != "" && !acceptsEncoding(r, enc) {
		if t.Compression != pmtiles.CompressionGzip {
			http.Error(w, "the tile's encoding is not accepted", http.StatusNotAcceptable)
			return
		}
		zr, err := gzip.NewReader(bytes.NewReader(data))
		if err == nil {
			data, err = io.ReadAll(io.LimitReader(zr, 16<<20))
		}
		if err != nil {
			http.Error(w, "the tile could not be read", http.StatusInternalServerError)
			return
		}
		enc = ""
	}
	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	hd := w.Header()
	hd.Set("Vary", "Accept-Encoding")
	hd.Set("ETag", etag)
	// The URL carries the set's generation, so a long life is safe.
	hd.Set("Cache-Control", "private, max-age=86400")
	if ct := t.Type.ContentType(); ct != "" {
		hd.Set("Content-Type", ct)
	}
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if enc != "" {
		hd.Set("Content-Encoding", enc)
	}
	hd.Set("Content-Length", strconv.Itoa(len(data)))
	w.Write(data)
}

// acceptsEncoding reads Accept-Encoding without q-value subtleties: q=0 refuses.
func acceptsEncoding(r *http.Request, enc string) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(name), enc) || strings.TrimSpace(name) == "*" {
			q := strings.ReplaceAll(strings.TrimSpace(params), " ", "")
			return q != "q=0" && q != "q=0.0" && q != "q=0.00" && q != "q=0.000"
		}
	}
	return false
}

var glyphRange = regexp.MustCompile(`^(\d{1,5})-(\d{1,5})\.pbf$`)

// apiTilesGlyphs is GET /api/tiles/glyphs/{fontstack}/{range}.pbf. Ranges that are not
// vendored answer an empty glyph set, so MapLibre neither logs errors nor drops labels;
// CJK text is drawn from the browser's own fonts (localIdeographFontFamily).
func (h *Hub) apiTilesGlyphs(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	m := glyphRange.FindStringSubmatch(r.PathValue("range"))
	if m == nil {
		http.NotFound(w, r)
		return
	}
	lo, _ := strconv.Atoi(m[1])
	hi, _ := strconv.Atoi(m[2])
	if lo%256 != 0 || hi != lo+255 || hi > 65535 {
		http.NotFound(w, r)
		return
	}
	var body []byte
	for _, font := range strings.Split(r.PathValue("stack"), ",") {
		font = strings.TrimSpace(font)
		if font == "" || strings.ContainsAny(font, "/\\") || strings.Contains(font, "..") {
			continue
		}
		if b, err := fs.ReadFile(uiFiles, "vendor/protomaps-fonts/"+font+"/"+m[0]); err == nil {
			body = b
			break
		}
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Header().Set("ETag", `"`+uiVersion+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Write(body)
}

// checkBBox validates a fetch area: finite, ordered, inside Web Mercator.
func checkBBox(b [4]float64) error {
	for _, v := range b {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return errors.New("bbox: not a number")
		}
	}
	const maxLat = 85.0511
	if b[0] < -180 || b[2] > 180 || b[1] < -maxLat || b[3] > maxLat {
		return fmt.Errorf("bbox: outside -180..180, -%v..%v", maxLat, maxLat)
	}
	if !(b[0] < b[2] && b[1] < b[3]) {
		return errors.New("bbox: want west,south,east,north with west < east and south < north (no antimeridian crossing)")
	}
	return nil
}

// tilesAtZoom counts the tiles a bbox touches at zoom z.
func tilesAtZoom(b [4]float64, z int) int64 {
	n := math.Exp2(float64(z))
	tx := func(lon float64) int64 { return int64(math.Min(n-1, math.Floor((lon+180)/360*n))) }
	ty := func(lat float64) int64 {
		r := lat * math.Pi / 180
		return int64(math.Min(n-1, math.Max(0, math.Floor((1-math.Log(math.Tan(r)+1/math.Cos(r))/math.Pi)/2*n))))
	}
	return (tx(b[2]) - tx(b[0]) + 1) * (ty(b[1]) - ty(b[3]) + 1)
}

// apiTilesFetch is POST /api/tiles/fetch {bbox:[w,s,e,n], max_zoom?}: one background
// fetch at a time, capped by [basemap] fetch_max_mb; progress in GET /api/tiles/status.
func (h *Hub) apiTilesFetch(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	b := h.basemap
	if b == nil {
		apiError(w, http.StatusNotFound, "the basemap has no tiles directory on this hub")
		return
	}
	var in struct {
		BBox    []float64 `json:"bbox"`
		MaxZoom *int      `json:"max_zoom"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if len(in.BBox) != 4 {
		apiError(w, http.StatusBadRequest, "bbox: four numbers west,south,east,north")
		return
	}
	bbox := [4]float64(in.BBox)
	if err := checkBBox(bbox); err != nil {
		apiError(w, http.StatusBadRequest, err.Error())
		return
	}
	maxZ := basemapMaxZoom
	if in.MaxZoom != nil {
		if *in.MaxZoom < 0 || *in.MaxZoom > basemapMaxZoom {
			apiError(w, http.StatusBadRequest, fmt.Sprintf("max_zoom: 0..%d", basemapMaxZoom))
			return
		}
		maxZ = *in.MaxZoom
	}
	if n := tilesAtZoom(bbox, maxZ); n > maxFetchTiles {
		apiError(w, http.StatusBadRequest, fmt.Sprintf("the area is too large to fetch here (%d tiles at zoom %d); zoom in, or use `mado hub tiles fetch` on the hub", n, maxZ))
		return
	}
	b.mu.Lock()
	if b.job != nil && b.job.State == "running" {
		b.mu.Unlock()
		apiError(w, http.StatusConflict, "another fetch is running")
		return
	}
	if h.planCtx.Err() != nil {
		b.mu.Unlock()
		apiError(w, http.StatusServiceUnavailable, "the hub is stopping")
		return
	}
	ctx, cancel := context.WithTimeout(h.planCtx, h.cfg.Basemap.timeout())
	job := &tileJob{ID: "tf-" + strconv.FormatInt(time.Now().UnixMilli(), 36), State: "running", BBox: bbox, MaxZoom: maxZ,
		Started: time.Now().UnixMilli(), cancel: cancel}
	b.job = job
	h.planWG.Add(1)
	b.mu.Unlock()
	user := ws.User.Sub
	go func() {
		defer h.planWG.Done()
		defer cancel()
		res, err := FetchTiles(ctx, TileFetchOptions{
			Dir: b.dir, Source: h.cfg.Basemap.Source, IndexURL: h.cfg.Basemap.IndexURL, BuildBase: b.buildBase,
			BBox: bbox, MaxZoom: maxZ, MaxBytes: h.cfg.Basemap.maxBytes(),
			Progress: func(done, total int64) {
				b.mu.Lock()
				job.Done, job.Total = done, total
				b.mu.Unlock()
			},
		})
		b.mu.Lock()
		job.Ended = time.Now().UnixMilli()
		job.Planned = res.Planned
		var tl *pmtiles.TooLargeError
		switch {
		case err == nil:
			job.State, job.File = "done", res.File
		case errors.As(err, &tl):
			job.State, job.Planned, job.TooLarge, job.Limit = "failed", tl.Planned, true, tl.Max
			job.Error = fmt.Sprintf("the area would be %s, above this hub's %s limit for a fetch from the browser; use `mado hub tiles fetch` on the hub for bigger areas",
				humanBytes(tl.Planned), humanBytes(tl.Max))
		case errors.Is(err, context.Canceled):
			job.State, job.Error = "canceled", "canceled"
		case errors.Is(err, context.DeadlineExceeded):
			job.State, job.Error = "failed", "the fetch took longer than [basemap] fetch_timeout"
		default:
			job.State, job.Error = "failed", err.Error()
		}
		job.cancel = nil
		state, file := job.State, job.File
		b.mu.Unlock()
		if state == "failed" {
			h.log.Warn("basemap fetch failed", "bbox", bbox, "err", err)
		}
		b.refresh(true, h.log.Warn)
		h.store.Audit(user, "tiles_fetch", fmt.Sprintf("%s %s %v z%d %s", job.ID, state, bbox, maxZ, file))
	}()
	writeJSON(w, http.StatusAccepted, job)
}

// apiTilesCancel is DELETE /api/tiles/fetch: stops the running fetch; its partial file is removed.
func (h *Hub) apiTilesCancel(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	b := h.basemap
	if b == nil {
		apiError(w, http.StatusNotFound, "no fetch is running")
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.job == nil || b.job.State != "running" || b.job.cancel == nil {
		apiError(w, http.StatusNotFound, "no fetch is running")
		return
	}
	b.job.cancel()
	w.WriteHeader(http.StatusNoContent)
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%d KB", (n+1023)/1024)
	}
}
