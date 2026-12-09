package pmtiles

import (
	"container/list"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
)

// maxDirDepth bounds root plus leaf levels followed per lookup, as the reference
// readers do, so a cyclic directory cannot loop forever.
const maxDirDepth = 4

// Archive is an open local PMTiles file. Its methods are safe for concurrent use.
type Archive struct {
	path   string
	f      *os.File
	size   int64
	header Header
	root   []Entry
	leaves *dirCache
}

// Open opens a PMTiles v3 archive and reads its header and root directory.
func Open(path string) (*Archive, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	a, err := newArchive(path, f)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return a, nil
}

func newArchive(path string, f *os.File) (*Archive, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	head := make([]byte, HeaderLen)
	if _, err := f.ReadAt(head, 0); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, ErrNotPMTiles
		}
		return nil, err
	}
	h, err := decodeHeader(head)
	if err != nil {
		return nil, err
	}
	if err := h.checkSections(uint64(st.Size())); err != nil {
		return nil, err
	}
	if err := checkInternalCompression(h.InternalCompression); err != nil {
		return nil, err
	}
	a := &Archive{path: path, f: f, size: st.Size(), header: h, leaves: newDirCache(1 << 19)}
	a.root, err = a.readDir(h.RootOffset, h.RootLength)
	if err != nil {
		return nil, fmt.Errorf("root directory: %w", err)
	}
	return a, nil
}

// Header returns the archive header.
func (a *Archive) Header() Header { return a.header }

// Path returns the path the archive was opened from.
func (a *Archive) Path() string { return a.path }

// Size returns the file size in bytes.
func (a *Archive) Size() int64 { return a.size }

// Close closes the file.
func (a *Archive) Close() error { return a.f.Close() }

// Metadata returns the decompressed JSON metadata.
func (a *Archive) Metadata() ([]byte, error) {
	b, err := a.readAt(a.header.MetadataOffset, a.header.MetadataLength)
	if err != nil {
		return nil, err
	}
	return decompress(a.header.InternalCompression, b)
}

func (a *Archive) readAt(off, n uint64) ([]byte, error) {
	if off > uint64(a.size) || n > uint64(a.size)-off {
		return nil, fmt.Errorf("pmtiles: range [%d,+%d) outside the %d-byte archive", off, n, a.size)
	}
	b := make([]byte, n)
	if _, err := a.f.ReadAt(b, int64(off)); err != nil {
		return nil, err
	}
	return b, nil
}

func (a *Archive) readDir(off, n uint64) ([]Entry, error) {
	b, err := a.readAt(off, n)
	if err != nil {
		return nil, err
	}
	if b, err = decompress(a.header.InternalCompression, b); err != nil {
		return nil, err
	}
	return decodeDirectory(b)
}

func (a *Archive) leaf(e Entry) ([]Entry, error) {
	off := a.header.LeafDirsOffset + e.Offset
	if dir, ok := a.leaves.get(off); ok {
		return dir, nil
	}
	dir, err := a.readDir(off, uint64(e.Length))
	if err != nil {
		return nil, fmt.Errorf("leaf directory at %d: %w", off, err)
	}
	a.leaves.put(off, dir)
	return dir, nil
}

// Tile returns the stored bytes of z/x/y, still compressed with
// Header().TileCompression. ok is false when the archive has no such tile.
func (a *Archive) Tile(z uint8, x, y uint32) (data []byte, ok bool, err error) {
	if z > maxZoom || uint64(x) >= 1<<z || uint64(y) >= 1<<z {
		return nil, false, nil
	}
	if z < a.header.MinZoom || z > a.header.MaxZoom {
		return nil, false, nil
	}
	e, ok, err := a.lookup(ZxyToID(z, x, y))
	if !ok || err != nil {
		return nil, false, err
	}
	data, err = a.readAt(a.header.TileDataOffset+e.Offset, uint64(e.Length))
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

// lookup finds the tile entry holding id, following leaf directories.
func (a *Archive) lookup(id uint64) (Entry, bool, error) {
	dir := a.root
	for range maxDirDepth {
		e, ok := findEntry(dir, id)
		if !ok {
			return Entry{}, false, nil
		}
		if e.RunLength > 0 {
			return e, true, nil
		}
		var err error
		if dir, err = a.leaf(e); err != nil {
			return Entry{}, false, err
		}
	}
	return Entry{}, false, fmt.Errorf("pmtiles: %s: directories nested deeper than %d levels", a.path, maxDirDepth)
}

// Walk calls fn for every tile entry in tile id order, expanding leaf directories.
func (a *Archive) Walk(fn func(Entry) error) error {
	var walk func(dir []Entry, depth int) error
	walk = func(dir []Entry, depth int) error {
		if depth >= maxDirDepth {
			return fmt.Errorf("pmtiles: %s: directories nested deeper than %d levels", a.path, maxDirDepth)
		}
		for _, e := range dir {
			if e.RunLength > 0 {
				if err := fn(e); err != nil {
					return err
				}
				continue
			}
			leaf, err := a.leaf(e)
			if err != nil {
				return err
			}
			if err := walk(leaf, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(a.root, 0)
}

// dirCache is a small LRU of decoded leaf directories keyed by file offset and
// capped by the total number of entries held.
type dirCache struct {
	mu      sync.Mutex
	max     int
	held    int
	order   *list.List
	entries map[uint64]*list.Element
}

type cachedDir struct {
	off uint64
	dir []Entry
}

func newDirCache(maxEntries int) *dirCache {
	return &dirCache{max: maxEntries, order: list.New(), entries: map[uint64]*list.Element{}}
}

func (c *dirCache) get(off uint64) ([]Entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.entries[off]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*cachedDir).dir, true
}

func (c *dirCache) put(off uint64, dir []Entry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[off]; ok || len(dir) > c.max {
		return
	}
	c.entries[off] = c.order.PushFront(&cachedDir{off, dir})
	c.held += len(dir)
	for c.held > c.max {
		el := c.order.Back()
		d := el.Value.(*cachedDir)
		c.order.Remove(el)
		delete(c.entries, d.off)
		c.held -= len(d.dir)
	}
}
