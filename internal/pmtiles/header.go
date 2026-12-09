// Package pmtiles reads, writes and extracts PMTiles v3 archives
// (github.com/protomaps/PMTiles, spec/v3/spec.md) with the standard library only.
// Reading serves tiles from local files; Extract cuts a bbox and zoom range out of a
// local or remote (HTTP Range) archive into a new local one.
package pmtiles

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// HeaderLen is the fixed size of a v3 header.
const HeaderLen = 127

// rootFetchLen is the prefix that holds the header and the whole root directory.
const rootFetchLen = 16384

// maxRootDirLen is the largest compressed root directory a writer may emit.
const maxRootDirLen = rootFetchLen - HeaderLen

var magic = []byte("PMTiles")

// Compression is the compression of the directories, the metadata or the tiles.
type Compression uint8

// Compressions of the spec.
const (
	CompressionUnknown Compression = 0
	CompressionNone    Compression = 1
	CompressionGzip    Compression = 2
	CompressionBrotli  Compression = 3
	CompressionZstd    Compression = 4
)

func (c Compression) String() string {
	switch c {
	case CompressionNone:
		return "none"
	case CompressionGzip:
		return "gzip"
	case CompressionBrotli:
		return "brotli"
	case CompressionZstd:
		return "zstd"
	}
	return "unknown"
}

// ContentEncoding is the HTTP Content-Encoding of a tile stored with c, or "" for none.
func (c Compression) ContentEncoding() string {
	switch c {
	case CompressionGzip:
		return "gzip"
	case CompressionBrotli:
		return "br"
	case CompressionZstd:
		return "zstd"
	}
	return ""
}

// TileType is the format of the tiles.
type TileType uint8

// Tile types of the spec.
const (
	TileTypeUnknown TileType = 0
	TileTypeMVT     TileType = 1
	TileTypePNG     TileType = 2
	TileTypeJPEG    TileType = 3
	TileTypeWebP    TileType = 4
	TileTypeAVIF    TileType = 5
	TileTypeMLT     TileType = 6
)

func (t TileType) String() string {
	switch t {
	case TileTypeMVT:
		return "mvt"
	case TileTypePNG:
		return "png"
	case TileTypeJPEG:
		return "jpeg"
	case TileTypeWebP:
		return "webp"
	case TileTypeAVIF:
		return "avif"
	case TileTypeMLT:
		return "mlt"
	}
	return "unknown"
}

// ContentType is the HTTP Content-Type of a tile of type t.
func (t TileType) ContentType() string {
	switch t {
	case TileTypeMVT:
		return "application/vnd.mapbox-vector-tile"
	case TileTypePNG:
		return "image/png"
	case TileTypeJPEG:
		return "image/jpeg"
	case TileTypeWebP:
		return "image/webp"
	case TileTypeAVIF:
		return "image/avif"
	case TileTypeMLT:
		return "application/vnd.maplibre-vector-tile"
	}
	return "application/octet-stream"
}

// Header is the decoded 127-byte archive header. Positions are in degrees.
type Header struct {
	RootOffset, RootLength         uint64
	MetadataOffset, MetadataLength uint64
	LeafDirsOffset, LeafDirsLength uint64
	TileDataOffset, TileDataLength uint64

	AddressedTiles uint64 // tiles before run-length encoding
	TileEntries    uint64 // directory entries with RunLength > 0
	TileContents   uint64 // distinct tile blobs; 0 means unknown

	Clustered           bool
	InternalCompression Compression
	TileCompression     Compression
	TileType            TileType

	MinZoom, MaxZoom uint8
	MinLon, MinLat   float64
	MaxLon, MaxLat   float64

	CenterZoom           uint8
	CenterLon, CenterLat float64
}

// Bounds returns [minLon, minLat, maxLon, maxLat].
func (h Header) Bounds() [4]float64 {
	return [4]float64{h.MinLon, h.MinLat, h.MaxLon, h.MaxLat}
}

func toE7(v float64) int32 {
	return int32(math.Round(v * 1e7))
}

func fromE7(v int32) float64 {
	return float64(v) / 1e7
}

func encodeHeader(h Header) []byte {
	b := make([]byte, HeaderLen)
	copy(b, magic)
	b[7] = 3
	le := binary.LittleEndian
	le.PutUint64(b[8:], h.RootOffset)
	le.PutUint64(b[16:], h.RootLength)
	le.PutUint64(b[24:], h.MetadataOffset)
	le.PutUint64(b[32:], h.MetadataLength)
	le.PutUint64(b[40:], h.LeafDirsOffset)
	le.PutUint64(b[48:], h.LeafDirsLength)
	le.PutUint64(b[56:], h.TileDataOffset)
	le.PutUint64(b[64:], h.TileDataLength)
	le.PutUint64(b[72:], h.AddressedTiles)
	le.PutUint64(b[80:], h.TileEntries)
	le.PutUint64(b[88:], h.TileContents)
	if h.Clustered {
		b[96] = 1
	}
	b[97] = byte(h.InternalCompression)
	b[98] = byte(h.TileCompression)
	b[99] = byte(h.TileType)
	b[100] = h.MinZoom
	b[101] = h.MaxZoom
	le.PutUint32(b[102:], uint32(toE7(h.MinLon)))
	le.PutUint32(b[106:], uint32(toE7(h.MinLat)))
	le.PutUint32(b[110:], uint32(toE7(h.MaxLon)))
	le.PutUint32(b[114:], uint32(toE7(h.MaxLat)))
	b[118] = h.CenterZoom
	le.PutUint32(b[119:], uint32(toE7(h.CenterLon)))
	le.PutUint32(b[123:], uint32(toE7(h.CenterLat)))
	return b
}

// ErrNotPMTiles reports data that does not start with a PMTiles v3 header.
var ErrNotPMTiles = errors.New("pmtiles: not a PMTiles archive")

func decodeHeader(b []byte) (Header, error) {
	var h Header
	if len(b) < HeaderLen || string(b[:7]) != string(magic) {
		return h, ErrNotPMTiles
	}
	if b[7] != 3 {
		return h, fmt.Errorf("pmtiles: unsupported spec version %d (want 3)", b[7])
	}
	le := binary.LittleEndian
	h.RootOffset = le.Uint64(b[8:])
	h.RootLength = le.Uint64(b[16:])
	h.MetadataOffset = le.Uint64(b[24:])
	h.MetadataLength = le.Uint64(b[32:])
	h.LeafDirsOffset = le.Uint64(b[40:])
	h.LeafDirsLength = le.Uint64(b[48:])
	h.TileDataOffset = le.Uint64(b[56:])
	h.TileDataLength = le.Uint64(b[64:])
	h.AddressedTiles = le.Uint64(b[72:])
	h.TileEntries = le.Uint64(b[80:])
	h.TileContents = le.Uint64(b[88:])
	h.Clustered = b[96] == 1
	h.InternalCompression = Compression(b[97])
	h.TileCompression = Compression(b[98])
	h.TileType = TileType(b[99])
	h.MinZoom = b[100]
	h.MaxZoom = b[101]
	h.MinLon = fromE7(int32(le.Uint32(b[102:])))
	h.MinLat = fromE7(int32(le.Uint32(b[106:])))
	h.MaxLon = fromE7(int32(le.Uint32(b[110:])))
	h.MaxLat = fromE7(int32(le.Uint32(b[114:])))
	h.CenterZoom = b[118]
	h.CenterLon = fromE7(int32(le.Uint32(b[119:])))
	h.CenterLat = fromE7(int32(le.Uint32(b[123:])))
	if h.MinZoom > h.MaxZoom {
		return h, fmt.Errorf("pmtiles: min zoom %d above max zoom %d", h.MinZoom, h.MaxZoom)
	}
	if h.MaxZoom > maxZoom {
		return h, fmt.Errorf("pmtiles: max zoom %d above %d", h.MaxZoom, maxZoom)
	}
	return h, nil
}

// checkSections verifies that every section lies inside an archive of size bytes.
func (h Header) checkSections(size uint64) error {
	sections := []struct {
		name     string
		off, len uint64
	}{
		{"root directory", h.RootOffset, h.RootLength},
		{"metadata", h.MetadataOffset, h.MetadataLength},
		{"leaf directories", h.LeafDirsOffset, h.LeafDirsLength},
		{"tile data", h.TileDataOffset, h.TileDataLength},
	}
	for _, s := range sections {
		if s.off > size || s.len > size-s.off {
			return fmt.Errorf("pmtiles: %s [%d,+%d) outside the %d-byte archive", s.name, s.off, s.len, size)
		}
	}
	return nil
}
