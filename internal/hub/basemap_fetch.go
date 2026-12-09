package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/pmtiles"
)

// TileFetchOptions is one basemap fetch, shared by POST /api/tiles/fetch and
// `mado hub tiles fetch|base`.
type TileFetchOptions struct {
	Dir      string // the tiles directory; created when missing
	Source   string // "": the newest build from IndexURL; else a fixed URL or local path
	IndexURL string // "": the Protomaps build index
	// BuildBase prefixes an index key to make the archive URL; "" is build.protomaps.com.
	BuildBase string
	BBox      [4]float64
	MinZoom   int
	MaxZoom   int
	Name      string // file name without .pmtiles; "" derives one from area, zooms and build
	DryRun    bool
	MaxBytes  int64 // 0: no cap
	Progress  func(done, total int64)
	// Client is for the index and the archive; nil uses the pmtiles defaults.
	Client *http.Client
}

// TileFetchResult describes what a fetch did or, dry, would do.
type TileFetchResult struct {
	Source  string // the archive read
	Version string // its basemap schema version, when known
	File    string // name in the tiles directory
	Planned int64  // archive size
	Tiles   uint64
	Extract pmtiles.ExtractResult
}

type buildEntry struct {
	Key     string `json:"key"`
	Size    int64  `json:"size"`
	Version string `json:"version"`
}

// newestBuild reads the build index and returns its greatest key.
func newestBuild(ctx context.Context, client *http.Client, index string) (buildEntry, error) {
	var none buildEntry
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, index, nil)
	if err != nil {
		return none, err
	}
	req.Header.Set("User-Agent", basemapUserAgent())
	resp, err := client.Do(req)
	if err != nil {
		return none, fmt.Errorf("build index: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return none, fmt.Errorf("build index %s: %s", index, resp.Status)
	}
	var builds []buildEntry
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&builds); err != nil {
		return none, fmt.Errorf("build index %s: %w", index, err)
	}
	for _, b := range builds {
		if b.Key > none.Key && safeKey(b.Key) {
			none = b
		}
	}
	if none.Key == "" {
		return none, fmt.Errorf("build index %s lists no build", index)
	}
	return none, nil
}

// safeKey keeps an index key from escaping the build base URL.
func safeKey(k string) bool {
	return k != "" && !strings.ContainsAny(k, "/?#\\") && !strings.Contains(k, "..")
}

func basemapUserAgent() string {
	return "mado-hub/" + Version + " (self-hosted; on-demand basemap extract)"
}

// checkSchema refuses a schema other than the one the vendored style draws.
func checkSchema(version string) error {
	major, _, _ := strings.Cut(strings.TrimPrefix(version, "v"), ".")
	if n, err := strconv.Atoi(major); err != nil || n != basemapSchemaMajor {
		return fmt.Errorf("the source is basemap schema version %q; this hub's style draws version %d.x only", version, basemapSchemaMajor)
	}
	return nil
}

// archiveVersion is the "version" of an archive's metadata, "" when it has none.
func archiveVersion(path string) (string, error) {
	a, err := pmtiles.Open(path)
	if err != nil {
		return "", err
	}
	defer a.Close()
	raw, err := a.Metadata()
	if err != nil {
		return "", err
	}
	var m struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(raw, &m)
	return m.Version, nil
}

// tileFileName is area_<w>_<s>_<e>_<n>_z<min>-<max>_<build>.pmtiles, or the given name, in safe characters.
func tileFileName(o TileFetchOptions, build string) string {
	if o.Name != "" {
		return safeFileName(o.Name) + ".pmtiles"
	}
	return areaPrefix(o.BBox, o.MinZoom, o.MaxZoom) + safeFileName(build) + ".pmtiles"
}

// areaPrefix is what two fetches of the same area and zooms share.
func areaPrefix(b [4]float64, minZ, maxZ int) string {
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', 3, 64) }
	return fmt.Sprintf("area_%s_%s_%s_%s_z%d-%d_", f(b[0]), f(b[1]), f(b[2]), f(b[3]), minZ, maxZ)
}

func safeFileName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "._")
	if len(out) > 80 {
		out = out[:80]
	}
	if out == "" {
		out = "custom"
	}
	return out
}

// FetchTiles extracts an area of a Protomaps basemap into the tiles directory. The new
// file replaces one of the same name atomically, and an older build of the same area
// and zooms is removed. A hub notices the new file on its next look at the directory.
func FetchTiles(ctx context.Context, o TileFetchOptions) (TileFetchResult, error) {
	var res TileFetchResult
	if err := checkBBox(o.BBox); err != nil {
		return res, err
	}
	if o.MinZoom < 0 || o.MaxZoom > 22 || o.MinZoom > o.MaxZoom {
		return res, fmt.Errorf("zooms %d-%d: want 0 <= min <= max <= 22", o.MinZoom, o.MaxZoom)
	}
	client := o.Client
	if client == nil {
		client = &http.Client{Transport: http.DefaultTransport}
	}
	build := ""
	switch src := o.Source; {
	case src == "":
		index := o.IndexURL
		if index == "" {
			index = defaultBuildIndex
		}
		b, err := newestBuild(ctx, client, index)
		if err != nil {
			return res, err
		}
		if err := checkSchema(b.Version); err != nil {
			return res, err
		}
		base := o.BuildBase
		if base == "" {
			base = defaultBuildBase
		}
		res.Source, res.Version = strings.TrimRight(base, "/")+"/"+b.Key, b.Version
		build = strings.TrimSuffix(b.Key, ".pmtiles")
	case strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://"):
		res.Source = src
		build = strings.TrimSuffix(filepath.Base(src), ".pmtiles")
	default:
		v, err := archiveVersion(src)
		if err != nil {
			return res, err
		}
		if err := checkSchema(v); err != nil {
			return res, err
		}
		res.Source, res.Version = src, v
		build = strings.TrimSuffix(filepath.Base(src), ".pmtiles")
	}
	res.File = tileFileName(o, build)
	if !o.DryRun {
		if err := os.MkdirAll(o.Dir, 0o755); err != nil {
			return res, err
		}
	}
	out := filepath.Join(o.Dir, res.File)
	ex, err := pmtiles.Extract(ctx, pmtiles.ExtractOptions{
		Source: res.Source, BBox: o.BBox, MinZoom: uint8(o.MinZoom), MaxZoom: uint8(o.MaxZoom),
		Output: out, DryRun: o.DryRun, MaxBytes: o.MaxBytes, Progress: o.Progress,
		HTTPClient: o.Client, UserAgent: basemapUserAgent(),
	})
	res.Extract, res.Planned, res.Tiles = ex, ex.Bytes, ex.Tiles
	var tl *pmtiles.TooLargeError
	if errors.As(err, &tl) {
		res.Planned = tl.Planned
	}
	if err != nil || o.DryRun {
		return res, err
	}
	// A fixed URL's schema is known only from the metadata it carried along.
	if res.Version == "" {
		v, err := archiveVersion(out)
		if err == nil {
			err = checkSchema(v)
		}
		if err != nil {
			os.Remove(out)
			return res, err
		}
		res.Version = v
	}
	if o.Name == "" {
		prefix := areaPrefix(o.BBox, o.MinZoom, o.MaxZoom)
		if old, _ := filepath.Glob(filepath.Join(o.Dir, prefix+"*.pmtiles")); len(old) > 0 {
			for _, p := range old {
				if filepath.Base(p) != res.File {
					os.Remove(p)
				}
			}
		}
	}
	return res, nil
}
