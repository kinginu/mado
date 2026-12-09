package pmtiles

import (
	"bytes"
	"context"
	"errors"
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

func TestSet(t *testing.T) {
	dir := t.TempDir()
	region := [4]float64{128.3, 30.2, 146.7, 45.6}
	var world, local []Tile
	for z := uint8(0); z <= 4; z++ {
		for x := range uint32(1) << z {
			for y := range uint32(1) << z {
				world = append(world, Tile{z, x, y, []byte("world")})
			}
		}
	}
	for z := uint8(0); z <= 10; z++ {
		x0, y0, x1, y1 := tileRect(region, z)
		for x := x0; x <= x1; x++ {
			for y := y0; y <= y1; y++ {
				local = append(local, Tile{z, x, y, []byte("region")})
			}
		}
	}
	mustWrite := func(name string, tiles []Tile, bounds [4]float64) {
		t.Helper()
		if _, err := WriteFile(filepath.Join(dir, name), WriteOptions{TileType: TileTypeMVT, TileCompression: CompressionGzip, Bounds: bounds}, tiles); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("world.pmtiles", world, [4]float64{-180, -85, 180, 85})
	mustWrite("japan.pmtiles", local, region)
	os.WriteFile(filepath.Join(dir, "broken.pmtiles"), []byte("not an archive"), 0o644)
	os.WriteFile(filepath.Join(dir, "partial.pmtiles.part"), []byte("being written"), 0o644)

	s, skipped, err := OpenSet(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(skipped) != 1 || skipped[0].Name != "broken.pmtiles" {
		t.Fatalf("skipped %+v", skipped)
	}
	cov := s.Coverage()
	if len(cov) != 2 || cov[0].Name != "japan.pmtiles" || cov[0].MaxZoom != 10 || cov[1].Name != "world.pmtiles" || cov[0].Size <= 0 {
		t.Fatalf("coverage %+v", cov)
	}
	if s.MaxZoom() != 10 {
		t.Errorf("max zoom %d", s.MaxZoom())
	}

	cases := []struct {
		name    string
		z       uint8
		x, y    uint32
		archive string // "" = no tile
	}{
		{"tokyo z3 from region", 3, 0, 0, "japan.pmtiles"},
		{"tokyo z10", 10, 0, 0, "japan.pmtiles"},
		{"tokyo z11 beyond all", 11, 0, 0, ""},
		{"atlantic z2", 2, 1, 1, "world.pmtiles"},
		{"atlantic z4", 4, 7, 6, "world.pmtiles"},
		{"atlantic z5", 5, 15, 12, ""},
		{"out of range", 3, 9, 0, ""},
	}
	for _, c := range cases {
		x, y := c.x, c.y
		if strings.HasPrefix(c.name, "tokyo") {
			x, y, _, _ = tileRect([4]float64{139.7, 35.6, 139.7, 35.6}, c.z)
		}
		tile, ok, err := s.Tile(c.z, x, y)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.archive == "" {
			if ok {
				t.Errorf("%s: got a tile from %s", c.name, tile.Archive)
			}
			continue
		}
		if !ok || tile.Archive != c.archive || tile.Compression != CompressionGzip || tile.Type != TileTypeMVT {
			t.Errorf("%s: ok=%v %+v, want from %s", c.name, ok, tile, c.archive)
		}
	}

	// Reload: a new file appears, one goes away, unchanged ones stay open.
	var extra []Tile
	for x := range uint32(4) {
		extra = append(extra, Tile{2, x, 0, []byte("arctic")})
	}
	mustWrite("arctic.pmtiles", extra, [4]float64{-180, 66, 180, 85})
	os.Remove(filepath.Join(dir, "world.pmtiles"))
	skipped, err = s.Reload()
	if err != nil || len(skipped) != 1 {
		t.Fatalf("reload: %v %+v", err, skipped)
	}
	names := []string{}
	for _, c := range s.Coverage() {
		names = append(names, c.Name)
	}
	if strings.Join(names, ",") != "japan.pmtiles,arctic.pmtiles" {
		t.Fatalf("after reload: %v", names)
	}
	if tile, ok, _ := s.Tile(2, 1, 0); !ok || tile.Archive != "arctic.pmtiles" {
		t.Errorf("arctic tile: ok=%v %+v", ok, tile)
	}
	if _, ok, _ := s.Tile(2, 1, 1); ok {
		t.Error("removed world archive still serves")
	}
}

// expectedExtract lists the source tiles an extract of bbox at minZ..maxZ must hold.
func expectedExtract(tiles []Tile, bbox [4]float64, minZ, maxZ uint8) map[uint64][]byte {
	want := map[uint64][]byte{}
	for _, tl := range tiles {
		if tl.Z >= minZ && tl.Z <= maxZ && intersects(TileBounds(tl.Z, tl.X, tl.Y), bbox) {
			want[ZxyToID(tl.Z, tl.X, tl.Y)] = tl.Data
		}
	}
	return want
}

// checkExtract opens out and compares it tile by tile with want.
func checkExtract(t *testing.T, out string, want map[uint64][]byte, srcMeta []byte) Header {
	t.Helper()
	a, err := Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	got := map[uint64]bool{}
	var cursor uint64
	err = a.Walk(func(e Entry) error {
		if e.Offset > cursor {
			t.Errorf("not clustered at %+v", e)
		}
		cursor = max(cursor, e.Offset+uint64(e.Length))
		for id := e.TileID; id < e.TileID+uint64(e.RunLength); id++ {
			got[id] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Errorf("extract has %d tiles, want %d", len(got), len(want))
	}
	var sum int
	distinct := map[string]bool{}
	for id, data := range want {
		sum += len(data)
		distinct[string(data)] = true
		z, x, y := IDToZxy(id)
		b, ok, err := a.Tile(z, x, y)
		if err != nil || !ok || !bytes.Equal(b, data) {
			t.Fatalf("tile %d/%d/%d: ok=%v err=%v", z, x, y, ok, err)
		}
	}
	h := a.Header()
	if len(distinct) < len(want) && h.TileDataLength >= uint64(sum) {
		t.Errorf("tile data %d bytes, sum of tiles %d: dedup lost", h.TileDataLength, sum)
	}
	if h.AddressedTiles != uint64(len(want)) || !h.Clustered || a.Size() != int64(h.TileDataOffset+h.TileDataLength) {
		t.Errorf("header %+v size %d", h, a.Size())
	}
	meta, _ := a.Metadata()
	if !bytes.Equal(meta, srcMeta) {
		t.Errorf("metadata %q", meta)
	}
	return h
}

// rangeServer serves path with http.ServeContent; hook may alter each request.
func rangeServer(t *testing.T, path string, hook func(w http.ResponseWriter, r *http.Request) bool) (*httptest.Server, *atomic.Int64) {
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if hook != nil && hook(w, r) {
			return
		}
		f, err := os.Open(path)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer f.Close()
		if w.Header().Get("ETag") == "" {
			w.Header().Set("ETag", `"v1"`)
		}
		http.ServeContent(w, r, "", time.Time{}, f)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func TestExtract(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.pmtiles")
	tiles := writeSynth(t, src)
	srcMeta := []byte(`{"name":"synth","vector_layers":[]}`)
	srv, hits := rangeServer(t, src, nil)

	bbox := [4]float64{135.1, 33.9, 140.2, 36.8}
	cases := []struct {
		name       string
		source     string
		bbox       [4]float64
		minZ, maxZ uint8
		dirs       dirParams
	}{
		{"local z0-8", src, bbox, 0, 8, dirParams{}},
		{"http z0-8", srv.URL + "/src.pmtiles", bbox, 0, 8, dirParams{}},
		{"local z2-7 small leaves", src, bbox, 2, 7, dirParams{rootLimit: 30, leafSize: 4}},
		{"maxzoom clamped", src, bbox, 0, 14, dirParams{}},
		{"west ocean", src, [4]float64{-150, -40, -20, 40}, 0, 5, dirParams{}},
		{"bbox past source bounds", src, [4]float64{120, 30, 200, 89}, 0, 8, dirParams{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out.pmtiles")
			opts := ExtractOptions{Source: c.source, BBox: c.bbox, MinZoom: c.minZ, MaxZoom: c.maxZ, Output: out, dirs: c.dirs}
			dry := opts
			dry.DryRun = true
			plan, err := Extract(context.Background(), dry)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatal("dry run wrote the output")
			}
			var last, total int64
			opts.Progress = func(done, tot int64) { last, total = done, tot }
			res, err := Extract(context.Background(), opts)
			if err != nil {
				t.Fatal(err)
			}
			st, _ := os.Stat(out)
			if res.Bytes != st.Size() || plan.Bytes != res.Bytes || plan.Tiles != res.Tiles {
				t.Errorf("sizes: dry %d, real %d, file %d", plan.Bytes, res.Bytes, st.Size())
			}
			if last != total || total == 0 {
				t.Errorf("progress ended at %d/%d", last, total)
			}
			if res.Requests == 0 || res.Transferred <= 0 {
				t.Errorf("result %+v", res)
			}
			b := c.bbox
			b[2], b[3] = min(b[2], 180), min(b[3], 85.0511287)
			want := expectedExtract(tiles, b, c.minZ, min(c.maxZ, 8))
			h := checkExtract(t, out, want, srcMeta)
			if res.Tiles != uint64(len(want)) || h.MaxLon > 180 || h.MinLon != b[0] {
				t.Errorf("result %+v header %+v", res, h)
			}
			if c.dirs.leafSize > 0 && h.LeafDirsLength == 0 {
				t.Error("expected leaf directories in the output")
			}
			if _, err := os.Stat(out + ".part"); !os.IsNotExist(err) {
				t.Error(".part left behind")
			}
		})
	}
	if hits.Load() == 0 {
		t.Error("http source never hit")
	}
}

func TestExtractRefusals(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.pmtiles")
	writeSynth(t, src)
	bbox := [4]float64{135.1, 33.9, 140.2, 36.8}
	base := ExtractOptions{Source: src, BBox: bbox, MaxZoom: 8, backoff: time.Millisecond}

	noFiles := func(t *testing.T, out string) {
		t.Helper()
		for _, p := range []string{out, out + ".part"} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("%s exists", p)
			}
		}
	}

	t.Run("max bytes", func(t *testing.T) {
		opts := base
		opts.Output = filepath.Join(t.TempDir(), "out.pmtiles")
		opts.MaxBytes = 1000
		res, err := Extract(context.Background(), opts)
		var tl *TooLargeError
		if !errors.As(err, &tl) || tl.Max != 1000 || tl.Planned != res.Bytes || tl.Planned <= 1000 {
			t.Fatalf("err %v res %+v", err, res)
		}
		noFiles(t, opts.Output)
	})

	t.Run("cancel mid-transfer", func(t *testing.T) {
		opts := base
		opts.Output = filepath.Join(t.TempDir(), "out.pmtiles")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		opts.Progress = func(done, total int64) { cancel() }
		_, err := Extract(ctx, opts)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v", err)
		}
		noFiles(t, opts.Output)
	})

	t.Run("range ignored", func(t *testing.T) {
		srv, _ := rangeServer(t, src, func(w http.ResponseWriter, r *http.Request) bool {
			b, _ := os.ReadFile(src)
			w.Write(b)
			return true
		})
		opts := base
		opts.Source = srv.URL
		opts.Output = filepath.Join(t.TempDir(), "out.pmtiles")
		_, err := Extract(context.Background(), opts)
		if !errors.Is(err, ErrRangeIgnored) {
			t.Fatalf("err %v", err)
		}
		noFiles(t, opts.Output)
	})

	t.Run("etag changes", func(t *testing.T) {
		var n atomic.Int64
		srv, _ := rangeServer(t, src, func(w http.ResponseWriter, r *http.Request) bool {
			if n.Add(1) > 2 {
				w.Header().Set("ETag", `"v2"`)
			}
			return false
		})
		opts := base
		opts.Source = srv.URL
		opts.Output = filepath.Join(t.TempDir(), "out.pmtiles")
		_, err := Extract(context.Background(), opts)
		if !errors.Is(err, ErrSourceChanged) {
			t.Fatalf("err %v", err)
		}
		noFiles(t, opts.Output)
	})

	t.Run("transient 503 is retried", func(t *testing.T) {
		var mu sync.Mutex
		failed := map[string]bool{}
		srv, hits := rangeServer(t, src, func(w http.ResponseWriter, r *http.Request) bool {
			// Fail the first attempt at every range after the header read.
			mu.Lock()
			defer mu.Unlock()
			rg := r.Header.Get("Range")
			if !strings.HasPrefix(rg, "bytes=0-") && !failed[rg] {
				failed[rg] = true
				http.Error(w, "busy", http.StatusServiceUnavailable)
				return true
			}
			return false
		})
		opts := base
		opts.Source = srv.URL
		opts.Output = filepath.Join(t.TempDir(), "out.pmtiles")
		res, err := Extract(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		if int64(res.Requests) != hits.Load() {
			t.Errorf("%d requests counted, server saw %d", res.Requests, hits.Load())
		}
	})

	t.Run("truncated body is retried", func(t *testing.T) {
		var n atomic.Int64
		srv, hits := rangeServer(t, src, func(w http.ResponseWriter, r *http.Request) bool {
			if n.Add(1) == 2 {
				// Serve the right headers, then hang up after a few body bytes.
				f, _ := os.Open(src)
				defer f.Close()
				w.Header().Set("ETag", `"v1"`)
				http.ServeContent(&truncWriter{ResponseWriter: w, left: 5}, r, "", time.Time{}, f)
				return true
			}
			return false
		})
		opts := base
		opts.Source = srv.URL
		opts.Output = filepath.Join(t.TempDir(), "out.pmtiles")
		res, err := Extract(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		if int64(res.Requests) != hits.Load() || n.Load() < 3 {
			t.Errorf("%d requests counted, server saw %d", res.Requests, hits.Load())
		}
	})

	t.Run("bad content range", func(t *testing.T) {
		srv, _ := rangeServer(t, src, func(w http.ResponseWriter, r *http.Request) bool {
			w.Header().Set("ETag", `"v1"`)
			w.Header().Set("Content-Range", "bytes 10-99999/100000")
			w.WriteHeader(http.StatusPartialContent)
			return true
		})
		opts := base
		opts.Source = srv.URL
		opts.Output = filepath.Join(t.TempDir(), "out.pmtiles")
		if _, err := Extract(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "asked for bytes") {
			t.Fatalf("err %v", err)
		}
	})

	t.Run("bad inputs", func(t *testing.T) {
		for name, mut := range map[string]func(*ExtractOptions){
			"inverted bbox":  func(o *ExtractOptions) { o.BBox = [4]float64{10, 0, 0, 10} },
			"zooms inverted": func(o *ExtractOptions) { o.MinZoom = 5; o.MaxZoom = 3 },
			"no output":      func(o *ExtractOptions) { o.Output = "" },
			"zoom past src":  func(o *ExtractOptions) { o.MinZoom = 9; o.MaxZoom = 12; o.Output = "x" },
			"missing src":    func(o *ExtractOptions) { o.Source = "/nonexistent.pmtiles"; o.Output = "x" },
		} {
			opts := base
			mut(&opts)
			if _, err := Extract(context.Background(), opts); err == nil {
				t.Errorf("%s: no error", name)
			}
		}
	})
}

func TestMergeItems(t *testing.T) {
	items := []copyItem{{src: 0, len: 100}, {src: 100, len: 100}, {src: 203, len: 100}, {src: 5000, len: 100}}
	reqs := mergeItems(items)
	// 3 bytes of gap fit the 5% budget of 400 bytes; 4697 do not.
	if len(reqs) != 2 || reqs[0].off != 0 || reqs[0].end != 303 || len(reqs[0].items) != 3 || reqs[1].off != 5000 {
		t.Fatalf("%+v", reqs)
	}
}

// truncWriter passes through only the first left body bytes.
type truncWriter struct {
	http.ResponseWriter
	left int
}

func (w *truncWriter) Write(p []byte) (int, error) {
	if w.left <= 0 {
		return 0, errors.New("hung up")
	}
	n := min(len(p), w.left)
	w.left -= n
	w.ResponseWriter.Write(p[:n])
	if n < len(p) {
		return n, errors.New("hung up")
	}
	return n, nil
}
