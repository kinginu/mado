package pmtiles

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
)

// Entry is one directory entry. RunLength 0 marks a leaf directory, whose Offset is
// relative to the leaf directories section; tile entries are relative to tile data.
type Entry struct {
	TileID    uint64
	Offset    uint64
	Length    uint32
	RunLength uint32
}

// encodeDirectory serializes entries (sorted by TileID) without compression.
func encodeDirectory(entries []Entry) []byte {
	buf := make([]byte, 0, len(entries)*6+binary.MaxVarintLen64)
	buf = binary.AppendUvarint(buf, uint64(len(entries)))
	var last uint64
	for _, e := range entries {
		buf = binary.AppendUvarint(buf, e.TileID-last)
		last = e.TileID
	}
	for _, e := range entries {
		buf = binary.AppendUvarint(buf, uint64(e.RunLength))
	}
	for _, e := range entries {
		buf = binary.AppendUvarint(buf, uint64(e.Length))
	}
	for i, e := range entries {
		// 0 stands for "right after the previous entry", which clustered archives hit often.
		if i > 0 && e.Offset == entries[i-1].Offset+uint64(entries[i-1].Length) {
			buf = binary.AppendUvarint(buf, 0)
		} else {
			buf = binary.AppendUvarint(buf, e.Offset+1)
		}
	}
	return buf
}

var errBadDirectory = errors.New("pmtiles: malformed directory")

// decodeDirectory parses an uncompressed directory.
func decodeDirectory(b []byte) ([]Entry, error) {
	r := bytes.NewReader(b)
	next := func() (uint64, error) {
		v, err := binary.ReadUvarint(r)
		if err != nil {
			return 0, errBadDirectory
		}
		return v, nil
	}
	n, err := next()
	if err != nil {
		return nil, err
	}
	// Each entry takes at least four bytes, so a larger count is corrupt data.
	if n > uint64(len(b))/4 {
		return nil, fmt.Errorf("%w: %d entries in %d bytes", errBadDirectory, n, len(b))
	}
	entries := make([]Entry, n)
	var id uint64
	for i := range entries {
		d, err := next()
		if err != nil {
			return nil, err
		}
		if i > 0 && d == 0 || id+d < id {
			return nil, fmt.Errorf("%w: tile ids not ascending", errBadDirectory)
		}
		id += d
		entries[i].TileID = id
	}
	for i := range entries {
		v, err := next()
		if err != nil {
			return nil, err
		}
		if v > math.MaxUint32 {
			return nil, fmt.Errorf("%w: run length %d", errBadDirectory, v)
		}
		entries[i].RunLength = uint32(v)
	}
	for i := range entries {
		v, err := next()
		if err != nil {
			return nil, err
		}
		if v == 0 || v > math.MaxUint32 {
			return nil, fmt.Errorf("%w: length %d", errBadDirectory, v)
		}
		entries[i].Length = uint32(v)
	}
	for i := range entries {
		v, err := next()
		if err != nil {
			return nil, err
		}
		if v == 0 {
			if i == 0 {
				return nil, fmt.Errorf("%w: first offset is relative", errBadDirectory)
			}
			entries[i].Offset = entries[i-1].Offset + uint64(entries[i-1].Length)
		} else {
			entries[i].Offset = v - 1
		}
	}
	return entries, nil
}

func compress(c Compression, b []byte) ([]byte, error) {
	switch c {
	case CompressionNone:
		return b, nil
	case CompressionGzip:
		var out bytes.Buffer
		zw, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
		if err != nil {
			return nil, err
		}
		if _, err := zw.Write(b); err != nil {
			return nil, err
		}
		if err := zw.Close(); err != nil {
			return nil, err
		}
		return out.Bytes(), nil
	}
	return nil, fmt.Errorf("pmtiles: %s internal compression is not supported", c)
}

// maxInflated caps a decompressed directory or metadata blob against gzip bombs.
const maxInflated = 256 << 20

func decompress(c Compression, b []byte) ([]byte, error) {
	switch c {
	case CompressionNone:
		return b, nil
	case CompressionGzip:
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, fmt.Errorf("pmtiles: gunzip: %w", err)
		}
		out, err := io.ReadAll(io.LimitReader(zr, maxInflated+1))
		if err != nil {
			return nil, fmt.Errorf("pmtiles: gunzip: %w", err)
		}
		if len(out) > maxInflated {
			return nil, errors.New("pmtiles: decompressed block too large")
		}
		return out, nil
	}
	return nil, fmt.Errorf("pmtiles: %s internal compression is not supported", c)
}

func checkInternalCompression(c Compression) error {
	if c != CompressionNone && c != CompressionGzip {
		return fmt.Errorf("pmtiles: %s internal compression is not supported (only none and gzip)", c)
	}
	return nil
}

// findEntry returns the entry that holds id: a tile entry whose run covers it, or the
// leaf directory whose range starts at or before it.
func findEntry(entries []Entry, id uint64) (Entry, bool) {
	i := sort.Search(len(entries), func(i int) bool { return entries[i].TileID > id }) - 1
	if i < 0 {
		return Entry{}, false
	}
	e := entries[i]
	if e.RunLength == 0 || id-e.TileID < uint64(e.RunLength) {
		return e, true
	}
	return Entry{}, false
}

// dirParams tunes directory layout; zero values give the spec's limits.
type dirParams struct {
	rootLimit int // max compressed root size
	leafSize  int // first leaf size tried, in entries
}

// buildDirectories returns the compressed root and the concatenated compressed
// leaves. Leaves grow until the root fits the first 16 KiB of the archive.
func buildDirectories(entries []Entry, c Compression, p dirParams) (root, leaves []byte, err error) {
	if p.rootLimit <= 0 {
		p.rootLimit = maxRootDirLen
	}
	if p.leafSize <= 0 {
		p.leafSize = 4096
	}
	root, err = compress(c, encodeDirectory(entries))
	if err != nil || len(root) <= p.rootLimit {
		return root, nil, err
	}
	for size := p.leafSize; ; size += size/5 + 1 {
		var rootEntries []Entry
		var buf bytes.Buffer
		for i := 0; i < len(entries); i += size {
			chunk := entries[i:min(i+size, len(entries))]
			leaf, err := compress(c, encodeDirectory(chunk))
			if err != nil {
				return nil, nil, err
			}
			rootEntries = append(rootEntries, Entry{TileID: chunk[0].TileID, Offset: uint64(buf.Len()), Length: uint32(len(leaf))})
			buf.Write(leaf)
		}
		root, err = compress(c, encodeDirectory(rootEntries))
		if err != nil {
			return nil, nil, err
		}
		if len(root) <= p.rootLimit {
			return root, buf.Bytes(), nil
		}
		if len(rootEntries) == 1 {
			return nil, nil, errors.New("pmtiles: cannot fit the root directory")
		}
	}
}
