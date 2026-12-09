package pmtiles

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestLiveExtract runs a real extract, by hand only:
//
//	PMTILES_LIVE_SOURCE=https://build.protomaps.com/<key>.pmtiles PMTILES_LIVE_OUT=/tmp/x.pmtiles \
//	  [PMTILES_LIVE_BBOX=minLon,minLat,maxLon,maxLat] [PMTILES_LIVE_MAXZOOM=15] \
//	  [PMTILES_LIVE_COMPARE=other.pmtiles] go test -run TestLiveExtract -v ./internal/pmtiles/
//
// With PMTILES_LIVE_COMPARE it checks that both archives hold the same tiles with
// the same decompressed bytes. Please do not loop it against the Protomaps build server.
func TestLiveExtract(t *testing.T) {
	source, out := os.Getenv("PMTILES_LIVE_SOURCE"), os.Getenv("PMTILES_LIVE_OUT")
	if source == "" || out == "" {
		t.Skip("set PMTILES_LIVE_SOURCE and PMTILES_LIVE_OUT to run")
	}
	bbox := [4]float64{121.45, 24.95, 121.65, 25.15}
	if v := os.Getenv("PMTILES_LIVE_BBOX"); v != "" {
		parts := strings.Split(v, ",")
		if len(parts) != 4 {
			t.Fatalf("bad PMTILES_LIVE_BBOX %q", v)
		}
		for i, p := range parts {
			f, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
			if err != nil {
				t.Fatal(err)
			}
			bbox[i] = f
		}
	}
	maxZ := uint8(15)
	if v := os.Getenv("PMTILES_LIVE_MAXZOOM"); v != "" {
		z, err := strconv.Atoi(v)
		if err != nil {
			t.Fatal(err)
		}
		maxZ = uint8(z)
	}
	start := time.Now()
	res, err := Extract(context.Background(), ExtractOptions{
		Source: source, BBox: bbox, MaxZoom: maxZ, Output: out, UserAgent: "mado-pmtiles-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("extract: %d tiles, %d entries, %d contents, %d bytes, %d requests, %d transferred, %v",
		res.Tiles, res.Entries, res.TileContents, res.Bytes, res.Requests, res.Transferred, time.Since(start).Round(time.Millisecond))

	other := os.Getenv("PMTILES_LIVE_COMPARE")
	if other == "" {
		return
	}
	a, err := Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open(other)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ids := func(x *Archive) []uint64 {
		var out []uint64
		if err := x.Walk(func(e Entry) error {
			for id := e.TileID; id < e.TileID+uint64(e.RunLength); id++ {
				out = append(out, id)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	ia, ib := ids(a), ids(b)
	t.Logf("compare: ours %d tiles, %s %d tiles", len(ia), other, len(ib))
	if len(ia) != len(ib) {
		t.Fatalf("tile counts differ: %d vs %d", len(ia), len(ib))
	}
	unzip := func(x *Archive, d []byte) []byte {
		if x.Header().TileCompression != CompressionGzip {
			return d
		}
		zr, err := gzip.NewReader(bytes.NewReader(d))
		if err != nil {
			t.Fatal(err)
		}
		u, err := io.ReadAll(zr)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	for i, id := range ia {
		if ib[i] != id {
			t.Fatalf("tile sets differ at %d: id %d vs %d", i, id, ib[i])
		}
		z, x, y := IDToZxy(id)
		da, oka, erra := a.Tile(z, x, y)
		db, okb, errb := b.Tile(z, x, y)
		if !oka || !okb || erra != nil || errb != nil {
			t.Fatalf("%d/%d/%d: %v %v %v %v", z, x, y, oka, okb, erra, errb)
		}
		if !bytes.Equal(unzip(a, da), unzip(b, db)) {
			t.Fatalf("%d/%d/%d: decompressed bytes differ", z, x, y)
		}
	}
	t.Logf("compare: all %d tiles identical after decompression", len(ia))
}
