package pmtiles

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestZxyToID(t *testing.T) {
	cases := []struct {
		z    uint8
		x, y uint32
		id   uint64
	}{
		{0, 0, 0, 0},
		{1, 0, 0, 1},
		{1, 0, 1, 2},
		{1, 1, 1, 3},
		{1, 1, 0, 4},
		{2, 0, 0, 5},
		{3, 0, 0, 21},
		{12, 3423, 1763, 19078479},
		{20, 0, 0, 366503875925},
	}
	for _, c := range cases {
		if got := ZxyToID(c.z, c.x, c.y); got != c.id {
			t.Errorf("ZxyToID(%d,%d,%d) = %d, want %d", c.z, c.x, c.y, got, c.id)
		}
		z, x, y := IDToZxy(c.id)
		if z != c.z || x != c.x || y != c.y {
			t.Errorf("IDToZxy(%d) = %d/%d/%d, want %d/%d/%d", c.id, z, x, y, c.z, c.x, c.y)
		}
	}
	// The last id of a zoom and the first of the next.
	if z, _, _ := IDToZxy(zoomBase(10) - 1); z != 9 {
		t.Errorf("last id of z9 decodes to z%d", z)
	}
	if z, x, y := IDToZxy(ZxyToID(31, 1<<31-1, 1<<31-1)); z != 31 || x != 1<<31-1 || y != 1<<31-1 {
		t.Errorf("z31 corner round trip: %d/%d/%d", z, x, y)
	}
}

func TestZxyRoundTripRandom(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 100000 {
		z := uint8(r.IntN(21))
		x, y := r.Uint32N(1<<z), r.Uint32N(1<<z)
		id := ZxyToID(z, x, y)
		gz, gx, gy := IDToZxy(id)
		if gz != z || gx != x || gy != y {
			t.Fatalf("%d/%d/%d -> %d -> %d/%d/%d", z, x, y, id, gz, gx, gy)
		}
	}
	// Ids of one zoom are a bijection onto 0..4^z-1.
	for z := uint8(0); z <= 6; z++ {
		seen := map[uint64]bool{}
		n := uint32(1) << z
		for x := range n {
			for y := range n {
				seen[ZxyToID(z, x, y)] = true
			}
		}
		for id := zoomBase(z); id < zoomBase(z+1); id++ {
			if !seen[id] {
				t.Fatalf("z%d: id %d unused", z, id)
			}
		}
	}
}

func TestHilbertPrefix(t *testing.T) {
	// coverBBox relies on a quadtree square owning one contiguous id range.
	for z := uint8(1); z <= 7; z++ {
		n := uint64(1) << z
		for x := range n {
			for y := range n {
				for k := uint8(1); k <= z; k++ {
					if hilbertD(z, x, y)>>(2*k) != hilbertD(z-k, x>>k, y>>k) {
						t.Fatalf("z%d %d,%d k%d: prefix mismatch", z, x, y, k)
					}
				}
			}
		}
	}
}

func TestDirectoryRoundTrip(t *testing.T) {
	cases := map[string][]Entry{
		"empty":  {},
		"single": {{TileID: 0, Offset: 0, Length: 10, RunLength: 1}},
		"mixed": {
			{TileID: 0, Offset: 0, Length: 100, RunLength: 1},
			{TileID: 1, Offset: 100, Length: 50, RunLength: 3},       // contiguous: offset coded 0
			{TileID: 5, Offset: 0, Length: 100, RunLength: 1},        // dedup back-reference
			{TileID: 6, Offset: 100, Length: 50, RunLength: 1 << 20}, // long run, contiguous again
			{TileID: 1 << 40, Offset: 1 << 35, Length: 1 << 31, RunLength: 0},
		},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := decodeDirectory(encodeDirectory(entries))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, entries) && !(len(got) == 0 && len(entries) == 0) {
				t.Fatalf("got %+v\nwant %+v", got, entries)
			}
		})
	}

	// The spec's offset rule: 0 means previous offset + previous length, else offset+1.
	b := encodeDirectory(cases["mixed"])
	r := bytes.NewReader(b)
	var vals []uint64
	for r.Len() > 0 {
		v, _ := binary.ReadUvarint(r)
		vals = append(vals, v)
	}
	offs := vals[len(vals)-5:]
	if want := []uint64{1, 0, 1, 0, 1<<35 + 1}; !reflect.DeepEqual(offs, want) {
		t.Errorf("encoded offsets %v, want %v", offs, want)
	}

	for name, bad := range map[string][]byte{
		"truncated":       b[:len(b)-1],
		"huge count":      binary.AppendUvarint(nil, 1<<40),
		"first relative":  {1, 0, 1, 1, 0},
		"zero length":     {1, 0, 1, 0, 1},
		"ids not growing": {2, 1, 0, 1, 1, 1, 1, 1, 1},
	} {
		if _, err := decodeDirectory(bad); err == nil {
			t.Errorf("%s: decoded without error", name)
		}
	}
}

func TestHeaderRoundTrip(t *testing.T) {
	h := Header{
		RootOffset: 127, RootLength: 1000, MetadataOffset: 1127, MetadataLength: 300,
		LeafDirsOffset: 1427, LeafDirsLength: 5000, TileDataOffset: 6427, TileDataLength: 1 << 40,
		AddressedTiles: 1 << 33, TileEntries: 12345, TileContents: 999,
		Clustered: true, InternalCompression: CompressionGzip, TileCompression: CompressionGzip, TileType: TileTypeMVT,
		MinZoom: 0, MaxZoom: 15,
		MinLon: -180, MinLat: -85.0511287, MaxLon: 180, MaxLat: 85.0511287,
		CenterZoom: 3, CenterLon: 139.7671248, CenterLat: 35.6812362,
	}
	b := encodeHeader(h)
	if len(b) != HeaderLen {
		t.Fatalf("header is %d bytes", len(b))
	}
	got, err := decodeHeader(b)
	if err != nil {
		t.Fatal(err)
	}
	if got != h {
		t.Fatalf("got %+v\nwant %+v", got, h)
	}
	b[7] = 2
	if _, err := decodeHeader(b); err == nil || !strings.Contains(err.Error(), "version") {
		t.Errorf("version 2: %v", err)
	}
	if _, err := decodeHeader([]byte("MBTiles....")); err != ErrNotPMTiles {
		t.Errorf("bad magic: %v", err)
	}
}

// synthTiles builds a pyramid: every tile at z0-5 and a region (around Japan) at
// z6-8. The west half of the world is "ocean" (one shared blob, so long runs), every
// seventh tile shares a "dup" blob, the rest are unique with varying sizes.
var synthRegion = [4]float64{128.3, 30.2, 146.7, 45.6}

func synthTiles() []Tile {
	ocean := bytes.Repeat([]byte("ocean"), 40)
	dup := bytes.Repeat([]byte("dup"), 30)
	var tiles []Tile
	add := func(z uint8, x, y uint32) {
		var data []byte
		switch {
		case uint64(x) < uint64(1)<<z/2:
			data = ocean
		case (x+y)%7 == 0:
			data = dup
		default:
			data = []byte(fmt.Sprintf("tile %d/%d/%d %s", z, x, y, strings.Repeat("#", int(x*13+y*7)%300)))
		}
		tiles = append(tiles, Tile{Z: z, X: x, Y: y, Data: data})
	}
	for z := uint8(0); z <= 5; z++ {
		for x := range uint32(1) << z {
			for y := range uint32(1) << z {
				add(z, x, y)
			}
		}
	}
	for z := uint8(6); z <= 8; z++ {
		x0, y0, x1, y1 := tileRect(synthRegion, z)
		for x := x0; x <= x1; x++ {
			for y := y0; y <= y1; y++ {
				add(z, x, y)
			}
		}
	}
	return tiles
}

// writeSynth writes synthTiles with small directories so leaves are needed.
func writeSynth(t *testing.T, path string) []Tile {
	t.Helper()
	tiles := synthTiles()
	_, err := WriteFile(path, WriteOptions{
		TileType: TileTypeMVT, TileCompression: CompressionNone,
		Metadata: []byte(`{"name":"synth","vector_layers":[]}`),
		Bounds:   [4]float64{-180, -85.0511287, 180, 85.0511287},
		dirs:     dirParams{rootLimit: 300, leafSize: 64},
	}, tiles)
	if err != nil {
		t.Fatal(err)
	}
	return tiles
}

func TestWriteRead(t *testing.T) {
	for _, ic := range []Compression{CompressionGzip, CompressionNone} {
		t.Run(ic.String(), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "synth.pmtiles")
			tiles := synthTiles()
			_, err := WriteFile(path, WriteOptions{
				TileType: TileTypeMVT, InternalCompression: ic,
				Metadata: []byte(`{"name":"synth"}`),
				dirs:     dirParams{rootLimit: 300, leafSize: 64},
			}, tiles)
			if err != nil {
				t.Fatal(err)
			}
			a, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			h := a.Header()
			if h.LeafDirsLength == 0 {
				t.Fatal("expected leaf directories")
			}
			if h.MinZoom != 0 || h.MaxZoom != 8 || !h.Clustered || h.AddressedTiles != uint64(len(tiles)) {
				t.Fatalf("header %+v", h)
			}
			var sum int
			for _, tl := range tiles {
				sum += len(tl.Data)
			}
			if h.TileDataLength >= uint64(sum) || h.TileEntries >= uint64(len(tiles)) || h.TileContents >= h.TileEntries {
				t.Errorf("no dedup or runs: data %d of %d, entries %d, contents %d", h.TileDataLength, sum, h.TileEntries, h.TileContents)
			}
			if a.Size() != int64(h.TileDataOffset+h.TileDataLength) {
				t.Errorf("size %d, sections end at %d", a.Size(), h.TileDataOffset+h.TileDataLength)
			}
			meta, err := a.Metadata()
			if err != nil || string(meta) != `{"name":"synth"}` {
				t.Errorf("metadata %q, %v", meta, err)
			}
			for _, tl := range tiles {
				data, ok, err := a.Tile(tl.Z, tl.X, tl.Y)
				if err != nil || !ok || !bytes.Equal(data, tl.Data) {
					t.Fatalf("%d/%d/%d: ok=%v err=%v", tl.Z, tl.X, tl.Y, ok, err)
				}
			}
			for _, miss := range [][3]uint32{{9, 0, 0}, {7, 0, 0}, {8, 255, 255}, {6, 100, 100}, {3, 8, 0}, {40, 0, 0}} {
				if _, ok, err := a.Tile(uint8(miss[0]), miss[1], miss[2]); ok || err != nil {
					t.Errorf("miss %v: ok=%v err=%v", miss, ok, err)
				}
			}
			var addressed uint64
			var cursor uint64
			err = a.Walk(func(e Entry) error {
				addressed += uint64(e.RunLength)
				// Clustered: a blob is either next in line or a back-reference.
				if e.Offset > cursor {
					return fmt.Errorf("entry %+v jumps past %d", e, cursor)
				}
				cursor = max(cursor, e.Offset+uint64(e.Length))
				return nil
			})
			if err != nil || addressed != uint64(len(tiles)) {
				t.Errorf("walk: %d addressed, %v", addressed, err)
			}
		})
	}
}

func TestOpenErrors(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.pmtiles")
	writeSynth(t, good)
	b, _ := os.ReadFile(good)

	brotli := append([]byte(nil), b...)
	brotli[97] = byte(CompressionBrotli)
	trunc := b[:len(b)/2]
	for name, data := range map[string][]byte{
		"empty": nil, "text": []byte("hello"), "brotli": brotli, "truncated": trunc,
	} {
		p := filepath.Join(dir, name+".pmtiles")
		os.WriteFile(p, data, 0o644)
		a, err := Open(p)
		if err == nil {
			a.Close()
			t.Errorf("%s: opened", name)
		} else if name == "brotli" && !strings.Contains(err.Error(), "brotli") {
			t.Errorf("brotli: unclear error %v", err)
		}
	}
}

func TestCoverBBox(t *testing.T) {
	boxes := [][4]float64{
		synthRegion,
		{121.45, 24.95, 121.65, 25.15},
		{-180, -85.0511287798066, 180, 85.0511287798066},
		{-10.3, -60.1, 40.7, 10.9},
		{139.7, 35.6, 139.7, 35.6}, // a point
		{-180, 80, -170, 89},
	}
	for _, bb := range boxes {
		set := coverBBox(bb, 0, 8)
		for z := uint8(0); z <= 8; z++ {
			n := uint32(1) << z
			for x := range n {
				for y := range n {
					id := ZxyToID(z, x, y)
					in := set.overlaps(id, id+1)
					want := intersects(TileBounds(z, x, y), bb)
					if bb[0] == bb[2] {
						tb := TileBounds(z, x, y)
						want = tb[0] <= bb[0] && bb[0] < tb[2] && tb[1] < bb[1] && bb[1] <= tb[3]
					}
					if in != want {
						t.Fatalf("bbox %v tile %d/%d/%d: in set %v, intersects %v", bb, z, x, y, in, want)
					}
				}
			}
		}
	}
	// A whole zoom is one range; zooms 0-2 merge into one.
	if s := coverBBox(boxes[2], 0, 2); len(s) != 1 || s[0] != (idRange{0, 21}) {
		t.Errorf("world z0-2: %v", s)
	}
}
