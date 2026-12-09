package pmtiles

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
)

// Tile is one tile to write: its address and its stored bytes.
type Tile struct {
	Z    uint8
	X, Y uint32
	Data []byte
}

// WriteOptions describes the archive WriteFile builds.
type WriteOptions struct {
	TileType            TileType
	TileCompression     Compression // recorded only: Data is stored as given
	InternalCompression Compression // none or gzip; zero means gzip
	Metadata            []byte      // JSON object; nil means {}
	// Bounds as [minLon, minLat, maxLon, maxLat]; zero means the union of the
	// deepest zoom's tiles.
	Bounds [4]float64

	dirs dirParams
}

// WriteFile writes tiles as a clustered archive at path. Identical contents are
// stored once and consecutive ids with the same content become one run.
func WriteFile(path string, opts WriteOptions, tiles []Tile) (Header, error) {
	if len(tiles) == 0 {
		return Header{}, errors.New("pmtiles: no tiles to write")
	}
	type item struct {
		id   uint64
		data []byte
	}
	items := make([]item, len(tiles))
	var deepest uint8
	for i, t := range tiles {
		if t.Z > maxZoom || uint64(t.X) >= 1<<t.Z || uint64(t.Y) >= 1<<t.Z {
			return Header{}, fmt.Errorf("pmtiles: tile %d/%d/%d out of range", t.Z, t.X, t.Y)
		}
		if len(t.Data) == 0 || len(t.Data) > math.MaxUint32 {
			return Header{}, fmt.Errorf("pmtiles: tile %d/%d/%d has %d bytes", t.Z, t.X, t.Y, len(t.Data))
		}
		items[i] = item{ZxyToID(t.Z, t.X, t.Y), t.Data}
		deepest = max(deepest, t.Z)
	}
	slices.SortFunc(items, func(a, b item) int { return cmp.Compare(a.id, b.id) })

	var entries []Entry
	var blobs [][]byte
	seen := map[[32]byte]uint64{}
	var next uint64
	for i, it := range items {
		if i > 0 && items[i-1].id == it.id {
			z, x, y := IDToZxy(it.id)
			return Header{}, fmt.Errorf("pmtiles: tile %d/%d/%d given twice", z, x, y)
		}
		sum := sha256.Sum256(it.data)
		off, ok := seen[sum]
		if !ok {
			off = next
			seen[sum] = off
			next += uint64(len(it.data))
			blobs = append(blobs, it.data)
		}
		if n := len(entries); n > 0 {
			last := &entries[n-1]
			if last.Offset == off && last.TileID+uint64(last.RunLength) == it.id && last.RunLength < math.MaxUint32 {
				last.RunLength++
				continue
			}
		}
		entries = append(entries, Entry{TileID: it.id, Offset: off, Length: uint32(len(it.data)), RunLength: 1})
	}

	bounds := opts.Bounds
	if bounds == [4]float64{} {
		bounds = [4]float64{180, 90, -180, -90}
		for _, t := range tiles {
			if t.Z == deepest {
				b := TileBounds(t.Z, t.X, t.Y)
				bounds = [4]float64{min(bounds[0], b[0]), min(bounds[1], b[1]), max(bounds[2], b[2]), max(bounds[3], b[3])}
			}
		}
	}
	ic := opts.InternalCompression
	if ic == CompressionUnknown {
		ic = CompressionGzip
	}
	meta := opts.Metadata
	if meta == nil {
		meta = []byte("{}")
	}
	cmeta, err := compress(ic, meta)
	if err != nil {
		return Header{}, err
	}
	h := Header{
		InternalCompression: ic,
		TileCompression:     opts.TileCompression,
		TileType:            opts.TileType,
		TileContents:        uint64(len(blobs)),
	}
	setBounds(&h, bounds, centerZoomUnset)
	lay, err := buildLayout(h, entries, cmeta, next, opts.dirs)
	if err != nil {
		return Header{}, err
	}

	f, err := os.Create(path)
	if err != nil {
		return Header{}, err
	}
	w := bufio.NewWriterSize(f, 1<<20)
	_, err = w.Write(lay.head)
	for _, b := range blobs {
		if err != nil {
			break
		}
		_, err = w.Write(b)
	}
	if err == nil {
		err = w.Flush()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return Header{}, err
	}
	return lay.header, nil
}

// centerZoomUnset lets buildLayout pick the center zoom (the min zoom).
const centerZoomUnset = 255

// setBounds stores bounds and a center in their middle.
func setBounds(h *Header, b [4]float64, centerZoom uint8) {
	h.MinLon, h.MinLat, h.MaxLon, h.MaxLat = b[0], b[1], b[2], b[3]
	h.CenterLon, h.CenterLat = (b[0]+b[2])/2, (b[1]+b[3])/2
	h.CenterZoom = centerZoom
}

// layout is everything in front of the tile data, ready to write.
type layout struct {
	header Header
	head   []byte // header, root directory, metadata, leaf directories
}

// buildLayout fills in h's zoom range, counts and section offsets for entries
// (sorted by TileID, offsets relative to tile data) and the compressed metadata.
// h must carry the compressions, tile type, bounds and TileContents.
func buildLayout(h Header, entries []Entry, cmeta []byte, tileDataLen uint64, p dirParams) (*layout, error) {
	if len(entries) == 0 {
		return nil, errors.New("pmtiles: no tiles")
	}
	root, leaves, err := buildDirectories(entries, h.InternalCompression, p)
	if err != nil {
		return nil, err
	}
	h.AddressedTiles, h.TileEntries = 0, uint64(len(entries))
	for _, e := range entries {
		h.AddressedTiles += uint64(e.RunLength)
	}
	h.MinZoom, _, _ = IDToZxy(entries[0].TileID)
	last := entries[len(entries)-1]
	h.MaxZoom, _, _ = IDToZxy(last.TileID + uint64(last.RunLength) - 1)
	if h.CenterZoom == centerZoomUnset || h.CenterZoom < h.MinZoom || h.CenterZoom > h.MaxZoom {
		h.CenterZoom = h.MinZoom
	}
	h.Clustered = true
	h.RootOffset = HeaderLen
	h.RootLength = uint64(len(root))
	h.MetadataOffset = h.RootOffset + h.RootLength
	h.MetadataLength = uint64(len(cmeta))
	h.LeafDirsOffset = h.MetadataOffset + h.MetadataLength
	h.LeafDirsLength = uint64(len(leaves))
	h.TileDataOffset = h.LeafDirsOffset + h.LeafDirsLength
	h.TileDataLength = tileDataLen

	head := make([]byte, 0, h.TileDataOffset)
	head = append(head, encodeHeader(h)...)
	head = append(head, root...)
	head = append(head, cmeta...)
	head = append(head, leaves...)
	return &layout{header: h, head: head}, nil
}
